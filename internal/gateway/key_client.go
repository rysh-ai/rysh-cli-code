// SPDX-License-Identifier: Apache-2.0

package gateway

import (
	"errors"
	"net"
	"net/http"
)

// key_client.go — security-lead-rysh-code 15776 MED-1 (and 15779: daemon
// registration): every ledger call carries the workspace key (authorize sets X-API-Key and Authorization), and
// Go keeps X-API-Key on a redirect to another host. So the ledger's client
// follows no redirect (a 3xx comes back as the answer, which every caller
// already treats as a failure), takes no proxy from the environment, and
// sends only over https or to a loopback http server.

// errInsecureUpstream: the key would leave over plain http to another host.
var errInsecureUpstream = errors.New("gateway: the upstream must be https (or a loopback http)")

// keyHTTPClient is the client for every ledger call that carries the
// workspace key.
func keyHTTPClient() *http.Client {
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = nil
	return &http.Client{
		Timeout:       httpTimeout,
		Transport:     &keyTransport{base: base},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// keyTransport refuses a plain http request to a host that is not loopback
// before any dial.
type keyTransport struct{ base *http.Transport }

func (t *keyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !keySchemeOK(req) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, errInsecureUpstream
	}
	return t.base.RoundTrip(req)
}

func keySchemeOK(req *http.Request) bool {
	switch req.URL.Scheme {
	case "https":
		return true
	case "http":
		h := req.URL.Hostname()
		if h == "localhost" {
			return true
		}
		ip := net.ParseIP(h)
		return ip != nil && ip.IsLoopback()
	}
	return false
}
