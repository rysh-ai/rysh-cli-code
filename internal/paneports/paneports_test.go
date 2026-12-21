// SPDX-License-Identifier: Apache-2.0

package paneports

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// A fake process table: pane p1's shell 100 runs a dev server (110) whose
// worker (111) listens too; pane p2's shell 200 runs nothing that listens. A
// stranger (900, not under any pane) listens on 5432: a local database the
// session must never list or forward.
var fakeProcs = []Proc{
	{PID: 1, PPID: 0, Command: "launchd"},
	{PID: 100, PPID: 1, Command: "zsh"},
	{PID: 110, PPID: 100, Command: "node"},
	{PID: 111, PPID: 110, Command: "node"},
	{PID: 200, PPID: 1, Command: "bash"},
	{PID: 900, PPID: 1, Command: "postgres"},
}

func TestOwnedListsOnlyPaneOwnedListeners(t *testing.T) {
	socks := []Socket{
		{PID: 110, Addr: "127.0.0.1", Port: 5173},
		{PID: 110, Addr: "::1", Port: 5173}, // same port on both loopbacks: one row
		{PID: 111, Addr: "*", Port: 3000},
		{PID: 900, Addr: "127.0.0.1", Port: 5432},
		{PID: 111, Addr: "192.168.1.20", Port: 8081},
	}
	got := Owned(map[string]int{"p1": 100, "p2": 200}, fakeProcs, socks)
	want := []Listener{
		{Port: 3000, Addr: "*", Pane: "p1", PID: 111, Command: "node"},
		{Port: 5173, Addr: "127.0.0.1", Pane: "p1", PID: 110, Command: "node"},
		{Port: 8081, Addr: "192.168.1.20", Pane: "p1", PID: 111, Command: "node"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Owned =\n %+v\nwant\n %+v", got, want)
	}
	if !got[0].Loopback() || !got[1].Loopback() || got[2].Loopback() {
		t.Errorf("Loopback = %v %v %v, want true true false", got[0].Loopback(), got[1].Loopback(), got[2].Loopback())
	}
	if Owned(map[string]int{"gone": 4242}, fakeProcs, socks) != nil {
		t.Error("a pane whose shell is not in the table owns nothing")
	}
}

// The scan runs tools only by their fixed paths: no PATH lookup, and a tool
// that is not configured fails the scan instead of falling back.
//
// The tools are fakes, so their paths need only be absolute on this host:
// wintest.AbsPath keeps the unix literals on unix and makes them C:\ paths on
// Windows, where "/bin/ps" is not absolute and the scan rightly fails closed
// (G10 Windows run).
func TestScanUsesFixedToolPathsAndFailsClosed(t *testing.T) {
	ps, lsof := wintest.AbsPath("/bin/ps"), wintest.AbsPath("/usr/sbin/lsof")
	var ran []string
	tools := Tools{
		PS:   ps,
		Lsof: lsof,
		Run: func(path string, args ...string) ([]byte, error) {
			ran = append(ran, path+" "+strings.Join(args, " "))
			switch path {
			case ps:
				return []byte("    1     0 launchd\n  100     1 zsh\n  110   100 /usr/local/bin/node server.js\n  900     1 postgres\n"), nil
			case lsof:
				return []byte("p110\nf20\nn127.0.0.1:5173\nf21\nn[::1]:5173\np900\nf3\nn127.0.0.1:5432\n"), nil
			}
			return nil, errors.New("unexpected tool " + path)
		},
	}
	got, err := tools.Scan(map[string]int{"p1": 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Port != 5173 || got[0].Pane != "p1" || got[0].PID != 110 {
		t.Fatalf("Scan = %+v, want one row p1:5173 pid 110", got)
	}
	if len(ran) != 2 || !strings.HasPrefix(ran[1], lsof+" -nP -iTCP -sTCP:LISTEN -a -p ") ||
		!strings.Contains(ran[1], "100") || !strings.Contains(ran[1], "110") || strings.Contains(ran[1], "900") {
		t.Fatalf("tools run = %q, want ps then lsof limited to the pane tree", ran)
	}

	for _, bad := range []Tools{
		{PS: "", Lsof: lsof, Run: tools.Run},
		{PS: "ps", Lsof: lsof, Run: tools.Run},
		{PS: ps, Run: tools.Run},
	} {
		if _, err := bad.Scan(map[string]int{"p1": 100}); err == nil {
			t.Errorf("Scan with tools %+v succeeded, want a closed failure", bad)
		}
	}
	// lsof exits 1 when nothing listens: that is an empty list, not an error.
	quiet := tools
	quiet.Run = func(path string, args ...string) ([]byte, error) {
		if path == ps {
			return tools.Run(path, args...)
		}
		return nil, errors.New("exit status 1")
	}
	if got, err := quiet.Scan(map[string]int{"p1": 100}); err != nil || len(got) != 0 {
		t.Errorf("Scan with no listener = %+v, %v; want empty, nil", got, err)
	}
	if got, err := tools.Scan(nil); err != nil || got != nil {
		t.Errorf("Scan with no panes = %+v, %v; want nil, nil (no tool run)", got, err)
	}
}

// Linux reads /proc: LISTEN rows of net/tcp and net/tcp6, matched to the pane
// tree's socket inodes.
func TestScanProcMatchesSocketInodes(t *testing.T) {
	root := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(root, "net"), 0o755))
	// 0100007F:1435 = 127.0.0.1:5173 LISTEN (0A), inode 5001; 00000000:0BB8 = *:3000 LISTEN, inode 5002;
	// 0100007F:1538 = 127.0.0.1:5432 LISTEN, inode 9001 (held by a stranger); an ESTABLISHED row (01) is skipped.
	must(os.WriteFile(filepath.Join(root, "net", "tcp"), []byte(
		"  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"+
			"   0: 0100007F:1435 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 5001 1\n"+
			"   1: 00000000:0BB8 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 5002 1\n"+
			"   2: 0100007F:1538 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 9001 1\n"+
			"   3: 0100007F:1435 0100007F:C350 01 00000000:00000000 00:00000000 00000000  1000        0 5003 1\n"), 0o644))
	must(os.WriteFile(filepath.Join(root, "net", "tcp6"), []byte(
		"  sl  local_address remote_address st tx_queue rx_queue tr tm->when retrnsmt uid timeout inode\n"), 0o644))
	for pid, inodes := range map[string][]string{"110": {"5001", "5002"}, "900": {"9001"}} {
		fd := filepath.Join(root, pid, "fd")
		must(os.MkdirAll(fd, 0o755))
		for i, in := range inodes {
			must(os.Symlink("socket:["+in+"]", filepath.Join(fd, string(rune('3'+i)))))
		}
	}
	tools := Tools{
		PS:      wintest.AbsPath("/bin/ps"), // a fake: absolute on this host, see above
		ProcDir: root,
		Run: func(path string, args ...string) ([]byte, error) {
			return []byte("  100     1 bash\n  110   100 python3\n  900     1 postgres\n"), nil
		},
	}
	got, err := tools.Scan(map[string]int{"p1": 100})
	if err != nil {
		t.Fatal(err)
	}
	want := []Listener{
		{Port: 3000, Addr: "*", Pane: "p1", PID: 110, Command: "python3"},
		{Port: 5173, Addr: "127.0.0.1", Pane: "p1", PID: 110, Command: "python3"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Scan(/proc) =\n %+v\nwant\n %+v", got, want)
	}
}
