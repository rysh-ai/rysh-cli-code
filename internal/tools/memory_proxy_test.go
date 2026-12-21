// SPDX-License-Identifier: Apache-2.0

package tools

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
)

// 15521 MED-1 / ledger 1621 MK-1: the key-carrying memory client never goes
// through an environment proxy. net/http reads the proxy variables once per
// process and never proxies loopback, so the check runs in a child test
// process started with the proxy set to a recording listener, against a
// non-loopback gateway name: the listener must see no connection.
func TestMemoryKeyNeverGoesThroughAnEnvProxy(t *testing.T) {
	if os.Getenv("RYSH_MEMPROXY_CHILD") == "1" {
		memoryProxyChild(t)
		return
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var conns atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns.Add(1)
			c.Close()
		}
	}()
	proxy := "http://" + ln.Addr().String()
	cmd := exec.Command(os.Args[0], "-test.run=^TestMemoryKeyNeverGoesThroughAnEnvProxy$", "-test.count=1")
	cmd.Env = append(os.Environ(), "RYSH_MEMPROXY_CHILD=1", "HTTPS_PROXY="+proxy, "https_proxy="+proxy,
		"HTTP_PROXY="+proxy, "http_proxy="+proxy, "NO_PROXY=", "no_proxy=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	if n := conns.Load(); n != 0 {
		t.Fatalf("the env proxy got %d connection(s) carrying the gateway call", n)
	}
}

func memoryProxyChild(t *testing.T) {
	const gw = "https://gateway.invalid/api/family/llm"
	req, _ := http.NewRequest(http.MethodPost, gw+"/v1/memory", nil)
	if u, err := http.ProxyFromEnvironment(req); err != nil || u == nil {
		t.Fatalf("precondition: this process does not see the proxy (%v %v); the check would prove nothing", u, err)
	}
	m := NewMemoryTools(gw, "rfk_test", memOn)
	if m == nil {
		t.Fatal("no memory tools")
	}
	m.Block(context.Background(), "hi")
	_, _ = m.Remember().Execute(context.Background(), json.RawMessage(`{"text":"Has a dog."}`))
	// The loopback fake still gets the call.
	g := newFakeMemGateway(t)
	lm := NewMemoryTools(g.srv.URL+"/api/family/llm", "rfk_test", memOn)
	lm.Block(context.Background(), "hi")
	if out, _ := lm.Remember().Execute(context.Background(), json.RawMessage(`{"text":"Has a dog."}`)); out.Content != "Remembered [f-1a2b]." {
		t.Fatalf("the gateway fake did not answer: %+v", out)
	}
}
