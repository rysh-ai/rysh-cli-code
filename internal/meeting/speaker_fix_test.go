// SPDX-License-Identifier: Apache-2.0

package meeting

import (
	"net/http"
	"testing"
	"time"
)

// security-lead-rysh-code 16132 MED-1: the clients that carry the Recall and
// TTS keys must not follow HTTP(S)_PROXY / ALL_PROXY from the environment.
// They go through keyTransport, which uses a proxy-free copy of the default
// transport (a test that swaps http.DefaultTransport for a fake still sees
// every request).
func TestMeetingKeyClientsIgnoreEnvProxies(t *testing.T) {
	for _, tc := range []struct {
		name   string
		c      *http.Client
		header time.Duration
	}{{"newHTTPClient", newHTTPClient(), 0}, {"streamingHTTPClient", streamingHTTPClient(), 10 * time.Second}} {
		k, ok := tc.c.Transport.(*keyTransport)
		if !ok {
			t.Errorf("%s: transport %T; want *keyTransport (nil means DefaultTransport, which reads proxy env)", tc.name, tc.c.Transport)
			continue
		}
		e := k.effective()
		if e == nil || e.Proxy != nil {
			t.Errorf("%s: effective transport %v; want one with no Proxy func", tc.name, e)
			continue
		}
		if e.ResponseHeaderTimeout != tc.header {
			t.Errorf("%s: ResponseHeaderTimeout %v; want %v", tc.name, e.ResponseHeaderTimeout, tc.header)
		}
		if tc.c.CheckRedirect == nil {
			t.Errorf("%s: redirects followed; want refused", tc.name)
		}
	}
}

// A fake http.DefaultTransport (the agents_add and registry_lock tests) still
// sees the key clients' requests.
func TestKeyTransportUsesASwappedDefaultTransport(t *testing.T) {
	prev := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = prev })
	seen := 0
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seen++
		return &http.Response{StatusCode: 204, Body: http.NoBody, Header: http.Header{}}, nil
	})
	res, err := newHTTPClient().Get("https://eu-central-1.recall.ai/api/v1/bot/")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if seen != 1 {
		t.Errorf("fake default transport saw %d requests; want 1", seen)
	}
}

// 16132 LOW-2: provider text loses C0, DEL and C1 control characters.
func TestPrintableDropsC1Controls(t *testing.T) {
	if got := printable(" a\u0085b\u009bc\x1bd\x7fe "); got != "abcde" {
		t.Errorf("printable = %q; want %q", got, "abcde")
	}
}
