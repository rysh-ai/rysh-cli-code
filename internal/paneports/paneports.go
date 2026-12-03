// SPDX-License-Identifier: Apache-2.0

// Package paneports lists the TCP listeners a session's panes own (design 120
// S2): a dev server started in a pane shows up, a database some other program
// runs does not. The web UI lists them and can forward one, so the list is a
// security boundary: only sockets held by a pane's process tree are shown.
//
// Tools run by fixed path only (no PATH lookup); a tool that is not set up
// fails the scan.
package paneports

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// Listener is one listening TCP port held by a pane's process tree.
type Listener struct {
	Port    int    `json:"port"`
	Addr    string `json:"addr"` // the bound address; "*" = every address
	Pane    string `json:"pane"`
	PID     int    `json:"pid"`
	Command string `json:"command"`
}

// Loopback reports whether the listener answers on a loopback address: it is
// bound to every address or to a loopback one.
func (l Listener) Loopback() bool {
	if l.Addr == "*" || strings.EqualFold(l.Addr, "localhost") {
		return true
	}
	ip := net.ParseIP(l.Addr)
	return ip != nil && ip.IsLoopback()
}

// Proc is one row of the process table.
type Proc struct {
	PID, PPID int
	Command   string
}

// Socket is one listening TCP socket and the process holding it.
type Socket struct {
	PID  int
	Addr string
	Port int
}

// Owned keeps the sockets held by each pane's process tree (the pane's shell
// pid and every descendant), one row per pane and port, sorted by port then
// pane. A port bound on several addresses is one row: "*" if any bind is a
// wildcard, else the first loopback, else the first address.
func Owned(roots map[string]int, procs []Proc, socks []Socket) []Listener {
	trees := paneOf(roots, procs)
	if len(trees) == 0 {
		return nil
	}
	cmd := map[int]string{}
	for _, p := range procs {
		cmd[p.PID] = p.Command
	}
	type key struct {
		pane string
		port int
	}
	rows := map[key]*Listener{}
	for _, s := range socks {
		pane, ok := trees[s.PID]
		if !ok || s.Port <= 0 {
			continue
		}
		k := key{pane, s.Port}
		l := rows[k]
		if l == nil {
			rows[k] = &Listener{Port: s.Port, Addr: s.Addr, Pane: pane, PID: s.PID, Command: cmd[s.PID]}
			continue
		}
		if better(s.Addr, l.Addr) {
			l.Addr, l.PID, l.Command = s.Addr, s.PID, cmd[s.PID]
		}
	}
	if len(rows) == 0 {
		return nil
	}
	out := make([]Listener, 0, len(rows))
	for _, l := range rows {
		out = append(out, *l)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Port != out[j].Port {
			return out[i].Port < out[j].Port
		}
		return out[i].Pane < out[j].Pane
	})
	return out
}

// better reports whether bind address a should replace b in a merged row.
func better(a, b string) bool {
	if b == "*" {
		return false
	}
	if a == "*" {
		return true
	}
	return Listener{Addr: a}.Loopback() && !(Listener{Addr: b}.Loopback())
}

// paneOf maps every pid in a pane's process tree to that pane. A pid under
// two roots (one pane's shell started inside another's) goes to the nearest.
func paneOf(roots map[string]int, procs []Proc) map[int]string {
	children := map[int][]int{}
	alive := map[int]bool{}
	for _, p := range procs {
		alive[p.PID] = true
		if p.PPID != p.PID {
			children[p.PPID] = append(children[p.PPID], p.PID)
		}
	}
	// Walk the roots deepest-first so a nested pane's tree claims its own pids.
	type root struct {
		pane  string
		pid   int
		depth int
	}
	parent := map[int]int{}
	for _, p := range procs {
		parent[p.PID] = p.PPID
	}
	var rs []root
	for pane, pid := range roots {
		if pid <= 0 || !alive[pid] {
			continue
		}
		d := 0
		for cur, seen := pid, map[int]bool{}; parent[cur] != 0 && !seen[cur]; cur = parent[cur] {
			seen[cur] = true
			d++
		}
		rs = append(rs, root{pane, pid, d})
	}
	sort.Slice(rs, func(i, j int) bool {
		if rs[i].depth != rs[j].depth {
			return rs[i].depth > rs[j].depth
		}
		return rs[i].pane < rs[j].pane
	})
	out := map[int]string{}
	for _, r := range rs {
		stack := []int{r.pid}
		for len(stack) > 0 {
			pid := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if _, taken := out[pid]; taken {
				continue
			}
			out[pid] = r.pane
			stack = append(stack, children[pid]...)
		}
	}
	return out
}

// Tools is the scan's tool seam. Paths are absolute and fixed: an empty or
// relative path means the tool is not available, and the scan fails.
type Tools struct {
	PS      string // process table: `ps -Ao pid=,ppid=,comm=`
	Lsof    string // macOS sockets: `lsof -nP -iTCP -sTCP:LISTEN -a -p <pids> -Fpn`
	ProcDir string // Linux sockets: <ProcDir>/net/tcp{,6} and <ProcDir>/<pid>/fd
	Run     func(path string, args ...string) ([]byte, error)
}

// DefaultTools is the host's tool set: ps and lsof on macOS, ps and /proc on
// Linux. Other systems get no tools, so a scan fails.
func DefaultTools() Tools {
	run := func(path string, args ...string) ([]byte, error) { return exec.Command(path, args...).Output() }
	switch runtime.GOOS {
	case "darwin":
		return Tools{PS: "/bin/ps", Lsof: "/usr/sbin/lsof", Run: run}
	case "linux":
		return Tools{PS: "/bin/ps", ProcDir: "/proc", Run: run}
	}
	return Tools{Run: run}
}

// Scan lists the listeners owned by the panes in roots (pane id -> shell pid).
func (t Tools) Scan(roots map[string]int) ([]Listener, error) {
	if len(roots) == 0 {
		return nil, nil
	}
	if !filepath.IsAbs(t.PS) || t.Run == nil {
		return nil, errors.New("port list: no ps at a fixed path on this system")
	}
	if !filepath.IsAbs(t.Lsof) && !filepath.IsAbs(t.ProcDir) {
		return nil, errors.New("port list: no socket source (lsof or /proc) at a fixed path on this system")
	}
	out, err := t.Run(t.PS, "-Ao", "pid=,ppid=,comm=")
	if err != nil {
		return nil, fmt.Errorf("port list: ps: %w", err)
	}
	procs := parsePS(out)
	tree := paneOf(roots, procs)
	if len(tree) == 0 {
		return []Listener{}, nil
	}
	pids := make([]int, 0, len(tree))
	for pid := range tree {
		pids = append(pids, pid)
	}
	sort.Ints(pids)

	var socks []Socket
	if filepath.IsAbs(t.Lsof) {
		strs := make([]string, len(pids))
		for i, p := range pids {
			strs[i] = strconv.Itoa(p)
		}
		raw, err := t.Run(t.Lsof, "-nP", "-iTCP", "-sTCP:LISTEN", "-a", "-p", strings.Join(strs, ","), "-Fpn")
		if err != nil && len(raw) == 0 {
			// lsof exits 1 when no process in the set holds a listening socket.
			return []Listener{}, nil
		}
		socks = parseLsof(raw)
	} else {
		socks, err = procSockets(t.ProcDir, pids)
		if err != nil {
			return nil, err
		}
	}
	if l := Owned(roots, procs, socks); l != nil {
		return l, nil
	}
	return []Listener{}, nil
}

// parsePS reads `ps -Ao pid=,ppid=,comm=`; the command is the program's base
// name.
func parsePS(out []byte) []Proc {
	var procs []Proc
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		cmd := ""
		if len(f) > 2 {
			cmd = filepath.Base(f[2])
		}
		procs = append(procs, Proc{PID: pid, PPID: ppid, Command: cmd})
	}
	return procs
}

// parseLsof reads `lsof -Fpn`: a p<pid> line, then n<addr>:<port> lines.
func parseLsof(out []byte) []Socket {
	var socks []Socket
	pid := 0
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		switch line[0] {
		case 'p':
			pid, _ = strconv.Atoi(line[1:])
		case 'n':
			i := strings.LastIndexByte(line, ':')
			if i < 1 || pid == 0 {
				continue
			}
			port, err := strconv.Atoi(line[i+1:])
			if err != nil {
				continue
			}
			addr := strings.Trim(line[1:i], "[]")
			if addr == "*" || addr == "::" || addr == "0.0.0.0" {
				addr = "*"
			}
			socks = append(socks, Socket{PID: pid, Addr: addr, Port: port})
		}
	}
	return socks
}

// procSockets reads Linux /proc: LISTEN rows of net/tcp and net/tcp6 by
// inode, then each pid's socket fds.
func procSockets(dir string, pids []int) ([]Socket, error) {
	type bind struct {
		addr string
		port int
	}
	byInode := map[string]bind{}
	for _, name := range []string{"tcp", "tcp6"} {
		data, err := os.ReadFile(filepath.Join(dir, "net", name))
		if err != nil {
			if name == "tcp6" && errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("port list: %w", err)
		}
		sc := bufio.NewScanner(bytes.NewReader(data))
		for sc.Scan() {
			f := strings.Fields(sc.Text())
			if len(f) < 10 || f[3] != "0A" { // 0A = TCP_LISTEN
				continue
			}
			addr, port, ok := procAddr(f[1])
			if ok {
				byInode[f[9]] = bind{addr, port}
			}
		}
	}
	var socks []Socket
	for _, pid := range pids {
		fdDir := filepath.Join(dir, strconv.Itoa(pid), "fd")
		ents, err := os.ReadDir(fdDir)
		if err != nil {
			continue // exited, or not ours to read
		}
		for _, e := range ents {
			target, err := os.Readlink(filepath.Join(fdDir, e.Name()))
			if err != nil || !strings.HasPrefix(target, "socket:[") {
				continue
			}
			if b, ok := byInode[strings.TrimSuffix(strings.TrimPrefix(target, "socket:["), "]")]; ok {
				socks = append(socks, Socket{PID: pid, Addr: b.addr, Port: b.port})
			}
		}
	}
	return socks, nil
}

// procAddr decodes a /proc/net/tcp{,6} local_address ("0100007F:1435").
func procAddr(s string) (string, int, bool) {
	hexIP, hexPort, ok := strings.Cut(s, ":")
	if !ok {
		return "", 0, false
	}
	port, err := strconv.ParseUint(hexPort, 16, 16)
	if err != nil {
		return "", 0, false
	}
	raw, err := hexBytes(hexIP)
	if err != nil || (len(raw) != 4 && len(raw) != 16) {
		return "", 0, false
	}
	// The kernel prints each 32-bit word in host (little-endian) order.
	ip := make(net.IP, len(raw))
	for w := 0; w < len(raw); w += 4 {
		ip[w], ip[w+1], ip[w+2], ip[w+3] = raw[w+3], raw[w+2], raw[w+1], raw[w]
	}
	if ip.IsUnspecified() {
		return "*", int(port), true
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String(), int(port), true
	}
	return ip.String(), int(port), true
}

func hexBytes(s string) ([]byte, error) {
	if len(s)%2 != 0 {
		return nil, errors.New("odd length")
	}
	b := make([]byte, len(s)/2)
	for i := range b {
		v, err := strconv.ParseUint(s[2*i:2*i+2], 16, 8)
		if err != nil {
			return nil, err
		}
		b[i] = byte(v)
	}
	return b, nil
}
