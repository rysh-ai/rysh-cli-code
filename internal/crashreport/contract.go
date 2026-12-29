// SPDX-License-Identifier: Apache-2.0

package crashreport

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
)

// The contract both sides test (design 154, "The contract both sides test" and
// "Server as built"). The lists match rysh-cli-app electron/crashReport.ts and
// rysh-server's crash report handler: a change here is a change there.
var (
	goPanics = []string{
		"invalid memory address or nil pointer dereference", "index out of range", "slice bounds out of range",
		"integer divide by zero", "concurrent map writes", "concurrent map read and map write",
		"concurrent map iteration and map write", "out of memory", "stack overflow",
		"all goroutines are asleep - deadlock!", "close of closed channel", "send on closed channel",
	}
	electronReasons = []string{"abnormal-exit", "killed", "crashed", "oom", "launch-failed", "integrity-failure", "memory-eviction", "other"}
	childTypes      = []string{"Utility", "Zygote", "Sandbox helper", "GPU", "Pepper Plugin", "Pepper Plugin Broker", "Unknown", "other"}
	oses            = []string{"darwin", "linux", "win32", "windows"}
	arches          = []string{"arm64", "x64", "amd64", "ia32", "386", "arm"}

	frameChars = regexp.MustCompile(`^[A-Za-z0-9_./()*$<>\[\]-]{1,200}$`)
	goLast     = regexp.MustCompile(`^[A-Za-z0-9_-]+\.[A-Za-z_(]`)
	host       = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)+$`)
	version    = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.+-]+)?$`)
)

const maxFrames = 40
const maxUptime = 10 * 366 * 24 * 3600

type report struct {
	Kind    *string   `json:"kind"`
	Panic   *string   `json:"panic"`
	Frames  *[]string `json:"frames"`
	Version *string   `json:"version"`
	OS      *string   `json:"os"`
	Arch    *string   `json:"arch"`
	UptimeS *int64    `json:"uptime_s"`
}

// readReport reads and checks one report; it returns the bytes to send.
func readReport(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxBytes {
		return nil, errors.New("crash report: over 16 KB")
	}
	var r report
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("crash report: not a report: %w", err)
	}
	if dec.More() || dec.InputOffset() != int64(len(bytes.TrimRight(b, " \t\r\n"))) {
		return nil, errors.New("crash report: data after the report")
	}
	if err := r.check(); err != nil {
		return nil, fmt.Errorf("crash report: %w", err)
	}
	return b, nil
}

func (r report) check() error {
	if r.Kind == nil || r.Panic == nil || r.Frames == nil || r.Version == nil || r.OS == nil || r.Arch == nil || r.UptimeS == nil {
		return errors.New("a field is missing")
	}
	kind, panicMsg, frames := *r.Kind, *r.Panic, *r.Frames
	var frameOK func(string) bool
	switch {
	case kind == "go-panic" || kind == "go-fatal":
		frameOK = goFrame
	case kind == "main-exception":
		frameOK = jsFrame
	case strings.HasPrefix(kind, "renderer-gone:"):
		if !slices.Contains(electronReasons, strings.TrimPrefix(kind, "renderer-gone:")) {
			return errors.New("kind")
		}
	case strings.HasPrefix(kind, "child-gone:"):
		p := strings.Split(strings.TrimPrefix(kind, "child-gone:"), ":")
		if len(p) != 2 || !slices.Contains(childTypes, p[0]) || !slices.Contains(electronReasons, p[1]) {
			return errors.New("kind")
		}
	default:
		return errors.New("kind")
	}
	if frameOK == nil {
		if len(frames) != 0 || panicMsg != "other" {
			return errors.New("a process-gone report carries no frames and panic other")
		}
	} else {
		if panicMsg != "other" && !(strings.HasPrefix(kind, "go-") && slices.Contains(goPanics, panicMsg)) {
			return errors.New("panic")
		}
		if len(frames) > maxFrames {
			return errors.New("frames")
		}
		for _, f := range frames {
			if f != "?" && !frameOK(f) {
				return errors.New("frames")
			}
		}
	}
	if len(*r.Version) > 32 || !version.MatchString(*r.Version) {
		return errors.New("version")
	}
	if !slices.Contains(oses, *r.OS) {
		return errors.New("os")
	}
	if !slices.Contains(arches, *r.Arch) {
		return errors.New("arch")
	}
	if *r.UptimeS < 0 || *r.UptimeS > maxUptime {
		return errors.New("uptime_s")
	}
	return nil
}

func pathLike(f string) bool {
	return !frameChars.MatchString(f) || strings.HasPrefix(f, "/") || strings.HasPrefix(f, "~") || strings.HasPrefix(f, ".") ||
		strings.Contains(f, "//") || strings.HasSuffix(f, ".go") || strings.HasSuffix(f, ".js") || strings.HasSuffix(f, ".ts")
}

func goFrame(f string) bool {
	if pathLike(f) {
		return false
	}
	parts := strings.Split(f, "/")
	if !goLast.MatchString(parts[len(parts)-1]) {
		return false
	}
	return len(parts) == 1 || !strings.Contains(parts[0], ".") || host.MatchString(parts[0])
}

func jsFrame(f string) bool { return !pathLike(f) && !strings.Contains(f, "/") }
