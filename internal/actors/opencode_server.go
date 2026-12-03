// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/courier"
)

// opencode_server.go — N3-CX part 1 (out/n3/N3-CX-design.md). `##opencode`
// asks exec-clean, in the pane, to start opencode's private loopback server
// (agentenv/opencode_server.go) and run the TUI on it under a session id rysh
// chose (`--session`: "Session ID to continue, or to create if it does not
// exist"). exec-clean hands the server's address and password back through a
// one-use 0600 file; the daemon adopts it, keeps the password in memory only
// and stamps opencode.server + opencode.session_id, so the courier steers the
// running turn (RouteOpenCodeSteer). Without that, nothing is stamped and
// messages reach opencode on its next turn, as before.

// openCodeHandoffTimeout bounds the wait for exec-clean's handoff.
const openCodeHandoffTimeout = 30 * time.Second

const base62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// newOpenCodeSessionID is a caller-chosen session id in opencode's shape
// ("ses_" + 26 characters; its schema checks only the "ses" prefix).
func newOpenCodeSessionID() string {
	b := make([]byte, 26)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = base62[int(b[i])%len(base62)]
	}
	return "ses_" + string(b)
}

// openCodeServers holds the adopted server password of each ##opencode pane.
// The courier reads a password only from here: a stamp with no adopted
// server behind it (after a restart, a closed pane) is never sent anything.
var openCodeServers = struct {
	sync.Mutex
	m map[string]string
}{m: map[string]string{}}

func init() {
	courier.OpenCodePassword = func(paneID string) string {
		openCodeServers.Lock()
		defer openCodeServers.Unlock()
		return openCodeServers.m[paneID]
	}
}

// forgetOpenCodeServer drops the pane's password (relaunch, pane closed).
func forgetOpenCodeServer(paneID string) {
	openCodeServers.Lock()
	delete(openCodeServers.m, paneID)
	openCodeServers.Unlock()
}

// openCodeLaunch is what a ##opencode launch adds: the session and handoff
// path (both "" for plain opencode), the stamps to send now (empty values:
// the old ones are cleared until the new server is adopted), and the status
// line.
type openCodeLaunch struct {
	Session, Handoff string
	Meta             [][2]string
	Note             string
}

// prepareOpenCodeLaunch plans the launch: plain opencode when the user's own
// args pick the server or session (--server, --standalone, --session/-s) or
// there is no rysh dir for the handoff.
func prepareOpenCodeLaunch(ryshDir, paneID, extraArgs string) openCodeLaunch {
	forgetOpenCodeServer(paneID)
	clear := [][2]string{{courier.MetaOpenCodeServer, ""}, {courier.MetaOpenCodeSession, ""}}
	off := func(why string) openCodeLaunch {
		return openCodeLaunch{Meta: clear, Note: "off (" + why + "): messages reach opencode on its next turn"}
	}
	for _, f := range strings.Fields(extraArgs) {
		name, _, _ := strings.Cut(f, "=")
		switch name {
		case "--server", "--standalone", "--session", "-s":
			return off("your " + name + " picks the server or session")
		}
	}
	if ryshDir == "" {
		return off("no rysh directory for the server handoff")
	}
	dir := filepath.Join(ryshDir, "opencode")
	if err := os.MkdirAll(dir, 0o700); err != nil || os.Chmod(dir, 0o700) != nil {
		return off("cannot make the server handoff directory")
	}
	handoff := filepath.Join(dir, paneID+".json")
	_ = os.Remove(handoff) // never adopt a stale one
	return openCodeLaunch{
		Session: newOpenCodeSessionID(), Handoff: handoff, Meta: clear,
		Note: "on once opencode's private server is up: messages to this pane steer the running turn",
	}
}

// adoptOpenCodeHandoff waits for exec-clean's handoff, removes it, checks it
// (a private regular file, a loopback URL, a password) and registers the
// password; it returns the stamps to send.
func adoptOpenCodeHandoff(paneID, path, session string, timeout time.Duration) ([][2]string, error) {
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Lstat(path); err == nil {
			break
		}
		if time.Now().After(deadline) {
			return nil, errors.New("no handoff from exec-clean (opencode runs on its own server)")
		}
		time.Sleep(50 * time.Millisecond)
	}
	fi, err := os.Lstat(path)
	raw, rerr := os.ReadFile(path)
	_ = os.Remove(path) // it holds the password: read once, then gone
	if err != nil || rerr != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 || len(raw) > 4<<10 {
		return nil, errors.New("the handoff is not a private regular file")
	}
	var h struct {
		URL      string `json:"url"`
		Password string `json:"password"`
	}
	if json.Unmarshal(raw, &h) != nil || h.Password == "" {
		return nil, errors.New("the handoff is unreadable")
	}
	if err := courier.OpenCodeLoopback(h.URL); err != nil {
		return nil, err
	}
	openCodeServers.Lock()
	openCodeServers.m[paneID] = h.Password
	openCodeServers.Unlock()
	return [][2]string{{courier.MetaOpenCodeServer, h.URL}, {courier.MetaOpenCodeSession, session}}, nil
}
