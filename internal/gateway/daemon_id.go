// SPDX-License-Identifier: Apache-2.0

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
)

// TC (founder-tools, root out/founder-tools-tc-api.md): team cost needs
// usage tied to a member, so the daemon asks the server for an id once per
// (workspace, session): POST /api/workspaces/:ws/gateway/daemons with the
// workspace key answers 201 {"daemon_id":"<32 hex>"}, bound to the key's user.
// The id is kept in the rysh dir and used as LedgerClient's daemonID for
// usage batches and leases. Any failure keeps today's id (the session name),
// and that usage counts as "unattributed".

var daemonIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

var daemonFileSafe = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

// registerTimeout bounds the one registration call at daemon start.
const registerTimeout = 5 * time.Second

func daemonIDPath(ryshDir, workspace, session string) string {
	name := "daemon-" + daemonFileSafe.ReplaceAllString(workspace, "_") + "-" + daemonFileSafe.ReplaceAllString(session, "_") + ".json"
	return filepath.Join(ryshDir, "gateway", name)
}

type daemonIDFile struct {
	Workspace string `json:"workspace"`
	Session   string `json:"session"`
	DaemonID  string `json:"daemon_id"`
}

// DaemonIDFor returns the daemon id for (workspace, session): the stored one,
// else one the server mints now (stored for next time), else fallback.
func DaemonIDFor(ctx context.Context, cfg config.UpstreamConfig, ryshDir, session, fallback string) string {
	id, _ := DaemonIDMinted(ctx, cfg, ryshDir, session, fallback)
	return id
}

// DaemonIDMinted is DaemonIDFor that also reports whether the id is the
// server-minted one (true) or the fallback (false). T1b names its answer
// subject only with a minted id.
func DaemonIDMinted(ctx context.Context, cfg config.UpstreamConfig, ryshDir, session, fallback string) (string, bool) {
	id, err := MintDaemonID(ctx, cfg, ryshDir, session)
	if err != nil {
		if !errors.Is(err, errNoUpstream) {
			slog.Warn("gateway: no daemon id from the server; usage counts as unattributed", "err", err)
		}
		return fallback, false
	}
	return id, true
}

// errNoUpstream is an upstream block without a server, workspace or key.
var errNoUpstream = errors.New("no upstream server, workspace or key")

// MintDaemonID is the server-minted id for (workspace, session): the stored
// one, else one the server mints now (stored for next time), else why not
// (an error that never carries the key).
func MintDaemonID(ctx context.Context, cfg config.UpstreamConfig, ryshDir, session string) (string, error) {
	if strings.TrimSpace(cfg.URL) == "" || cfg.Workspace == "" || cfg.APIKey == "" || ryshDir == "" {
		return "", errNoUpstream
	}
	path := daemonIDPath(ryshDir, cfg.Workspace, session)
	// DID-1: the features that start with a session ask at the same time;
	// one mint per file, and the others read what it stored.
	mu := mintLock(path)
	mu.Lock()
	defer mu.Unlock()
	if b, err := os.ReadFile(path); err == nil {
		var f daemonIDFile
		if json.Unmarshal(b, &f) == nil && daemonIDRe.MatchString(f.DaemonID) {
			return f.DaemonID, nil
		}
	}
	id, err := registerDaemon(ctx, cfg)
	if err != nil {
		return "", err
	}
	if err := privfile.MkdirAllOwnerOnly(filepath.Dir(path)); err == nil {
		b, _ := json.Marshal(daemonIDFile{Workspace: cfg.Workspace, Session: session, DaemonID: id})
		_ = privfile.WriteFile(path, b)
	}
	return id, nil
}

// mintLocks holds one lock per daemon id file (a session's daemon is one
// process, so an in-process lock covers every caller).
var mintLocks sync.Map

func mintLock(path string) *sync.Mutex {
	l, _ := mintLocks.LoadOrStore(path, &sync.Mutex{})
	return l.(*sync.Mutex)
}

func registerDaemon(ctx context.Context, cfg config.UpstreamConfig) (string, error) {
	if err := localonly.Check("gateway"); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, registerTimeout)
	defer cancel()
	url := strings.TrimRight(cfg.URL, "/") + "/api/workspaces/" + cfg.Workspace + "/gateway/daemons"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(nil))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	req.Header.Set("X-API-Key", cfg.APIKey)
	resp, err := keyHTTPClient().Do(req) // carries the key: no redirect, no env proxy (15779)
	if err != nil {
		return "", errors.New("could not reach the server")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("register daemon: HTTP %d", resp.StatusCode)
	}
	var out struct {
		DaemonID string `json:"daemon_id"`
	}
	if json.Unmarshal(raw, &out) != nil || !daemonIDRe.MatchString(out.DaemonID) {
		return "", errors.New("register daemon: the server sent no usable id")
	}
	return out.DaemonID, nil
}
