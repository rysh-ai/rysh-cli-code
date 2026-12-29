// SPDX-License-Identifier: Apache-2.0

// Package crashreport sends a crash report the desktop app built (design 154,
// CRASH-REPORT). The app never holds the server key: it runs
// `rysh crash-report send <file>`, which sends with the stored login.
//
// Claims ruling C-1..C-5 (.rysh/reports/claims.md, 2026-12-05): local-only
// blocks it with no override (C-3); only a report the user could read on disk
// in pending/ is sent (C-4), and only if it holds nothing but the contract
// fields (C-2). The server (rysh-server e7aba6e1) re-checks the same contract.
package crashreport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// Path is this sender's name in localonly.Paths.
const Path = "crash-reports"

// Conn is the signed-in rysh server and key.
type Conn struct{ URL, Key string }

// Result is what a send did: the server's status (0 when nothing was sent)
// and, on 201, where the report now is.
type Result struct {
	Status   int
	SentPath string
}

const maxBytes = 16 << 10

// ErrSentNotMoved: the server took the report (201) but it could not be moved
// to sent/; it must not be sent again.
var ErrSentNotMoved = errors.New("crash report: sent (HTTP 201), but not moved to sent/")

// Enabled reads the desktop app's setting in dir/settings.json: on only when
// sendCrashReports is the boolean true (claims C-1).
func Enabled(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		return false
	}
	var v map[string]any
	if json.Unmarshal(b, &v) != nil {
		return false
	}
	on, _ := v["sendCrashReports"].(bool)
	return on
}

// Send re-checks file against the contract and POSTs it to the signed-in
// server; on 201 it moves the file from pending/ to sent/, on anything else
// it stays in pending/.
func Send(ctx context.Context, c Conn, dir, file string) (Result, error) {
	if err := localonly.Check(Path); err != nil {
		return Result{}, err
	}
	if !Enabled(dir) {
		return Result{}, errors.New("crash reports are off: turn them on in the desktop app (Help → Send Crash Reports)")
	}
	real, err := pendingFile(dir, file)
	if err != nil {
		return Result{}, err
	}
	body, err := readReport(real)
	if err != nil {
		return Result{}, err
	}
	base, key := strings.TrimRight(strings.TrimSpace(c.URL), "/"), strings.TrimSpace(c.Key)
	if base == "" || key == "" {
		return Result{}, errors.New("not signed in: run rysh login")
	}
	bu, err := url.Parse(base)
	if err != nil || bu.Host == "" {
		return Result{}, fmt.Errorf("crash report: %q is not a server url", base)
	}
	if !(bu.Scheme == "https" || (bu.Scheme == "http" && loopback(bu.Hostname()))) {
		return Result{}, fmt.Errorf("crash report: %s is not https (or http to this computer); the key is not sent there", bu.Host)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/me/crash-reports", bytes.NewReader(body))
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client().Do(req)
	if err != nil {
		return Result{}, fmt.Errorf("crash report: %w (kept in pending)", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode != http.StatusCreated {
		return Result{Status: resp.StatusCode}, fmt.Errorf("crash report: the server answered HTTP %d; kept in pending", resp.StatusCode)
	}
	sent := filepath.Join(filepath.Dir(filepath.Dir(real)), "sent")
	if err := os.MkdirAll(sent, 0o700); err != nil {
		return Result{Status: resp.StatusCode}, fmt.Errorf("%w: %v", ErrSentNotMoved, err)
	}
	to := filepath.Join(sent, filepath.Base(real))
	if err := os.Rename(real, to); err != nil {
		return Result{Status: resp.StatusCode}, fmt.Errorf("%w: %v", ErrSentNotMoved, err)
	}
	return Result{Status: resp.StatusCode, SentPath: filepath.Join(dir, "sent", filepath.Base(real))}, nil
}

// pendingFile resolves file (symlinks too) and refuses anything that is not a
// regular .json file directly in dir/pending.
func pendingFile(dir, file string) (string, error) {
	pending, err := filepath.EvalSymlinks(filepath.Join(dir, "pending"))
	if err != nil {
		return "", fmt.Errorf("crash report: no pending directory: %w", err)
	}
	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		return "", fmt.Errorf("crash report: %w", err)
	}
	if filepath.Dir(real) != pending || filepath.Ext(real) != ".json" {
		return "", errors.New("crash report: only a .json report in the pending directory is sent")
	}
	if fi, err := os.Lstat(real); err != nil || !fi.Mode().IsRegular() {
		return "", errors.New("crash report: not a regular file")
	}
	return real, nil
}

// client never follows a redirect (the key would go with it) and never uses a
// proxy named in the environment.
func client() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	return &http.Client{
		Transport:     tr,
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func loopback(h string) bool {
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
