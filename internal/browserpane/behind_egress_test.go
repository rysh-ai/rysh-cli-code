// SPDX-License-Identifier: Apache-2.0

package browserpane

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/browserpane/egress"
	"github.com/rysh-ai/rysh-cli-code/internal/ownports"
)

// Design 120 S3b: a pane browser starts only behind its egress proxy.

type portBrowser struct {
	closed  atomic.Int32
	devPort int
}

func (b *portBrowser) Do(string, json.RawMessage) (json.RawMessage, string, error) {
	return nil, "", nil
}
func (b *portBrowser) Close()            { b.closed.Add(1) }
func (b *portBrowser) DevToolsPort() int { return b.devPort }

func openRules() egress.Rules { return egress.Rules{Mode: egress.Open} }

func listening(port int) bool {
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func TestLaunchPaneBrowserWithNoSourceStartsNothing(t *testing.T) {
	SetEgressSource(nil)
	launched := false
	_, err := LaunchPaneBrowser("p1", func(int, func(int)) (Browser, error) { launched = true; return &portBrowser{}, nil })
	if !errors.Is(err, ErrNoEgress) || launched {
		t.Fatalf("no egress source: err=%v launched=%v, want ErrNoEgress and no launch", err, launched)
	}
}

func TestLaunchPaneBrowserAsksTheSourceForThePane(t *testing.T) {
	var asked string
	SetEgressSource(func(pane string) (egress.Config, error) {
		asked = pane
		return egress.Config{Rules: openRules}, nil
	})
	t.Cleanup(func() { SetEgressSource(nil) })
	b, err := LaunchPaneBrowser("p2", func(int, func(int)) (Browser, error) { return &portBrowser{}, nil })
	if err != nil {
		t.Fatal(err)
	}
	b.Close()
	if asked != "p2" {
		t.Errorf("source asked for %q, want p2", asked)
	}
	SetEgressSource(func(string) (egress.Config, error) { return egress.Config{}, errors.New("no policy") })
	launched := false
	if _, err := LaunchPaneBrowser("p2", func(int, func(int)) (Browser, error) { launched = true; return &portBrowser{}, nil }); err == nil || launched {
		t.Errorf("source error: err=%v launched=%v, want an error and no launch", err, launched)
	}
}

func TestLaunchBehindEgressNoRulesStartsNothing(t *testing.T) {
	launched := false
	if _, err := LaunchBehindEgress(egress.Config{}, func(int, func(int)) (Browser, error) { launched = true; return &portBrowser{}, nil }); err == nil || launched {
		t.Fatalf("no rules: err=%v launched=%v, want an error and no launch", err, launched)
	}
}

// The browser gets the port of a live proxy; closing the browser closes both.
func TestLaunchBehindEgressGivesTheProxyPortAndClosesIt(t *testing.T) {
	inner := &portBrowser{}
	got := 0
	b, err := LaunchBehindEgress(egress.Config{Rules: openRules}, func(port int, _ func(int)) (Browser, error) {
		got = port
		if !listening(port) {
			t.Errorf("the proxy is not listening on %d when the browser starts", port)
		}
		return inner, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got <= 0 {
		t.Fatalf("launch got proxy port %d", got)
	}
	b.Close()
	b.Close()
	if inner.closed.Load() != 1 {
		t.Errorf("inner browser closed %d times, want 1", inner.closed.Load())
	}
	if listening(got) {
		t.Errorf("proxy still listening on %d after the browser closed", got)
	}
}

func TestLaunchBehindEgressLaunchFailureClosesTheProxy(t *testing.T) {
	got := 0
	_, err := LaunchBehindEgress(egress.Config{Rules: openRules}, func(port int, _ func(int)) (Browser, error) {
		got = port
		return nil, errors.New("chromium did not start")
	})
	if err == nil || got <= 0 {
		t.Fatalf("err=%v port=%d, want the launch error after a proxy started", err, got)
	}
	if listening(got) {
		t.Errorf("proxy still listening on %d after the launch failed", got)
	}
}

// The pane-port exception never covers the browser's own DevTools port or a
// session listener, even when the pane-port list names them (15214 MED-1).
func TestLaunchBehindEgressNeverOpensDevToolsOrOwnPorts(t *testing.T) {
	const pane, dev, own = 41001, 41002, 41003
	t.Cleanup(ownports.Register(own))
	var mu sync.Mutex
	var dialed []string
	cfg := egress.Config{
		Rules: func() egress.Rules {
			return egress.Rules{Mode: egress.Open, LoopbackPorts: func() []int { return []int{pane, dev, own} }}
		},
		Dial: func(_ context.Context, _, addr string) (net.Conn, error) {
			mu.Lock()
			dialed = append(dialed, addr)
			mu.Unlock()
			c, s := net.Pipe()
			go func() { _, _ = io.Copy(io.Discard, s) }()
			return c, nil
		},
	}
	proxyPort := 0
	b, err := LaunchBehindEgress(cfg, func(port int, _ func(int)) (Browser, error) {
		proxyPort = port
		return &portBrowser{devPort: dev}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for port, want := range map[int]string{pane: " 200 ", dev: " 403 ", own: " 403 "} {
		if got := connect(t, proxyPort, "127.0.0.1:"+strconv.Itoa(port)); !strings.Contains(got, want) {
			t.Errorf("CONNECT 127.0.0.1:%d = %q, want %q", port, got, want)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(dialed) != 1 || dialed[0] != "127.0.0.1:"+strconv.Itoa(pane) {
		t.Errorf("dialed %v, want only the pane port", dialed)
	}
}

// connect sends a CONNECT through the proxy and returns its status line.
func connect(t *testing.T, proxyPort int, target string) string {
	t.Helper()
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(proxyPort), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Write([]byte("CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		t.Fatalf("CONNECT %s: %v", target, err)
	}
	return strings.TrimSpace(line)
}

// 15218 LOW-2: until the browser's DevTools port is known, no loopback port
// counts as the pane's (0 would filter nothing).
func TestLaunchBehindEgressNoPanePortsWhileDevToolsUnknown(t *testing.T) {
	const pane = 41011
	cfg := egress.Config{
		Rules: func() egress.Rules {
			return egress.Rules{Mode: egress.Open, LoopbackPorts: func() []int { return []int{pane} }}
		},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			t.Error("dialed with the DevTools port unknown")
			return nil, errors.New("no dial")
		},
	}
	proxyPort := 0
	b, err := LaunchBehindEgress(cfg, func(port int, _ func(int)) (Browser, error) {
		proxyPort = port
		return &portBrowser{}, nil // DevToolsPort 0
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if got := connect(t, proxyPort, "127.0.0.1:"+strconv.Itoa(pane)); !strings.Contains(got, " 403 ") {
		t.Errorf("CONNECT a pane port with the DevTools port unknown = %q, want 403", got)
	}
}

// The start URL loads inside the launch (cdp.Launch navigates after attaching),
// so a pane port must open as soon as the browser reports its DevTools port,
// not only after launch returns (the real-Chromium recorder test froze on a
// 403 start page).
func TestLaunchBehindEgressPanePortOpenOnceDevToolsReported(t *testing.T) {
	const pane, dev = 41021, 41022
	cfg := egress.Config{
		Rules: func() egress.Rules {
			return egress.Rules{Mode: egress.Open, LoopbackPorts: func() []int { return []int{pane, dev} }}
		},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			c, s := net.Pipe()
			go func() { _, _ = io.Copy(io.Discard, s) }()
			return c, nil
		},
	}
	var during, devDuring string
	b, err := LaunchBehindEgress(cfg, func(port int, onDevToolsPort func(int)) (Browser, error) {
		onDevToolsPort(dev)
		during = connect(t, port, "127.0.0.1:"+strconv.Itoa(pane))
		devDuring = connect(t, port, "127.0.0.1:"+strconv.Itoa(dev))
		return &portBrowser{}, nil // DevToolsPort 0: only the hook told the proxy
	})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if !strings.Contains(during, " 200 ") {
		t.Errorf("CONNECT a pane port during launch, after the DevTools port was reported = %q, want 200", during)
	}
	if !strings.Contains(devDuring, " 403 ") {
		t.Errorf("CONNECT the reported DevTools port during launch = %q, want 403", devDuring)
	}
}
