// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/agentenv"
	"github.com/rysh-ai/rysh-cli-code/internal/courier"
)

// codex_steer.go — N3-CX Codex (out/n3/N3-CX-codex-steer-design.md, root
// a88a0fedd). `##codex --steerable` types `rysh codex-host` (behind codex's
// static scrub) so the TUI runs on an app-server rysh started on a unix
// socket in <rysh-dir>/codex (0700). codex-host hands the socket back through
// a one-use 0600 file; the daemon adopts it, keeps it in memory and stamps
// codex.app_server, so the courier steers the running turn (RouteCodexSteer).
// Off (a sandbox, no rysh dir, a path too long) or after a restart, nothing
// is stamped and messages reach codex on its next turn, as before.

// nativeAgentSteerableFlag opts a codex pane into mid-turn delivery. It is
// rysh's, never codex's: stripped before the args are stamped or typed.
const nativeAgentSteerableFlag = "--steerable"

// codexSteerHandoffTimeout bounds the wait for codex-host's handoff (its own
// socket wait is 15 s).
const codexSteerHandoffTimeout = 30 * time.Second

// maxCodexSteerSocket matches agentenv's unix socket path cap.
const maxCodexSteerSocket = 100

// codexSteerServers holds the adopted socket of each --steerable pane. The
// courier reads a socket only from here.
var codexSteerServers = struct {
	sync.Mutex
	m map[string]string
}{m: map[string]string{}}

func init() {
	courier.CodexAppServer = func(paneID string) string {
		codexSteerServers.Lock()
		defer codexSteerServers.Unlock()
		return codexSteerServers.m[paneID]
	}
}

func forgetCodexSteerServer(paneID string) {
	codexSteerServers.Lock()
	delete(codexSteerServers.m, paneID)
	codexSteerServers.Unlock()
}

// codexSteerLaunch is what a --steerable launch adds: the handoff path ("" for
// plain codex), the stamp to send now (cleared until the new server is
// adopted) and the status line.
type codexSteerLaunch struct {
	Handoff string
	Meta    [][2]string
	Note    string
}

// nativeAgentStripSteerable removes --steerable from the args.
func nativeAgentStripSteerable(args []string) ([]string, bool) {
	out, on := make([]string, 0, len(args)), false
	for _, a := range args {
		if strings.TrimSpace(a) == nativeAgentSteerableFlag {
			on = true
			continue
		}
		out = append(out, a)
	}
	return out, on
}

// prepareCodexSteerLaunch plans a --steerable launch in ryshDir.
func prepareCodexSteerLaunch(ryshDir, paneID string) codexSteerLaunch {
	forgetCodexSteerServer(paneID)
	clear := [][2]string{{courier.MetaCodexAppServer, ""}}
	off := func(why string) codexSteerLaunch {
		return codexSteerLaunch{Meta: clear, Note: "off (" + why + "): messages reach codex on its next turn"}
	}
	if ryshDir == "" {
		return off("no rysh directory for the app-server socket")
	}
	dir := filepath.Join(ryshDir, "codex")
	handoff := filepath.Join(dir, paneID+".json")
	if len(strings.TrimSuffix(handoff, ".json")+".sock") > maxCodexSteerSocket {
		return off("the socket path would be too long")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil || os.Chmod(dir, 0o700) != nil {
		return off("cannot make the app-server directory")
	}
	_ = os.Remove(handoff) // never adopt a stale one
	return codexSteerLaunch{Handoff: handoff, Meta: clear,
		Note: "on once codex's app-server is up: messages to this pane steer the running turn"}
}

// adoptCodexSteerHandoff waits for codex-host's handoff, removes it, checks it
// (a private regular file naming this pane's own socket, which is live) and
// registers the socket; it returns the stamp to send.
func adoptCodexSteerHandoff(paneID, path string, timeout time.Duration) ([][2]string, error) {
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Lstat(path); err == nil {
			break
		}
		if time.Now().After(deadline) {
			return nil, errors.New("no handoff from codex-host (codex runs without mid-turn delivery)")
		}
		time.Sleep(50 * time.Millisecond)
	}
	fi, err := os.Lstat(path)
	raw, rerr := os.ReadFile(path)
	_ = os.Remove(path)
	if err != nil || rerr != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 || len(raw) > 4<<10 {
		return nil, errors.New("the handoff is not a private regular file")
	}
	var h struct {
		Socket string `json:"socket"`
	}
	if json.Unmarshal(raw, &h) != nil {
		return nil, errors.New("the handoff is unreadable")
	}
	want := strings.TrimSuffix(path, ".json") + ".sock"
	if h.Socket != want {
		return nil, errors.New("the handoff names another socket")
	}
	if si, err := os.Lstat(want); err != nil || si.Mode()&os.ModeSocket == 0 {
		return nil, errors.New("the app-server socket is not there")
	}
	codexSteerServers.Lock()
	codexSteerServers.m[paneID] = want
	codexSteerServers.Unlock()
	return [][2]string{{courier.MetaCodexAppServer, want}}, nil
}

// codexSteerLine is the --steerable launch line: codex-host behind codex's
// static scrub, and on a host without rysh plain codex with the same scrub.
//
//	test -x BIN && env -u … BIN codex-host --handoff H -- CMD || test -x BIN || STOP || env -u … CMD
func codexSteerLine(handoff, stop, cmd string) string {
	bin := agentenv.Binary()
	sp := agentenv.StaticPrefix()
	if bin == "" {
		return sp + " " + cmd
	}
	q := shellQuoteAnyShell(agentenv.ShellSlashes(bin))
	guard := ""
	if stop != "" {
		guard = " || " + stop
	}
	return "test -x " + q + " && " + sp + " " + q + " codex-host --handoff " + shellQuoteAnyShell(agentenv.ShellSlashes(handoff)) + " -- " + cmd +
		" || test -x " + q + guard + " || " + sp + " " + cmd
}
