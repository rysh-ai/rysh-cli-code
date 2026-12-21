// SPDX-License-Identifier: Apache-2.0

package meeting

import (
	"errors"
	"net/http"
	"testing"
)

// This package's tests swap http.DefaultTransport for fakes; only they may.
func init() { allowSwappedDefaultTransport = true }

// security-lead-rysh-code 16136 LOW-3: in a binary, a default transport that is
// not an *http.Transport (a wrapper that may carry a proxy) is refused, not used.
func TestKeyTransportRefusesAnUnknownDefaultTransport(t *testing.T) {
	prev, prevAllow := http.DefaultTransport, allowSwappedDefaultTransport
	t.Cleanup(func() { http.DefaultTransport, allowSwappedDefaultTransport = prev, prevAllow })
	allowSwappedDefaultTransport = false
	seen := 0
	http.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		seen++
		return &http.Response{StatusCode: 204, Body: http.NoBody, Header: http.Header{}}, nil
	})
	res, err := newHTTPClient().Get("https://eu-central-1.recall.ai/api/v1/bot/")
	if err == nil {
		res.Body.Close()
		t.Fatal("key request went through an unknown default transport; want refused")
	}
	if !errors.Is(err, errUnknownDefaultTransport) {
		t.Errorf("error %v; want errUnknownDefaultTransport", err)
	}
	if seen != 0 {
		t.Errorf("unknown default transport saw %d requests; want 0", seen)
	}
}
