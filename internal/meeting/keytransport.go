// SPDX-License-Identifier: Apache-2.0

package meeting

// keyTransport carries the Recall and TTS keys (security-lead-rysh-code 16132
// MED-1): never through a proxy from the environment. It uses a proxy-free
// copy of http.DefaultTransport, rebuilt if that transport is replaced. A
// default transport that is not an *http.Transport is refused, except in this
// package's tests, whose fakes then see the requests.

import (
	"errors"
	"net/http"
	"sync"
	"time"
)

type keyTransport struct {
	headerTimeout time.Duration
	mu            sync.Mutex
	base          *http.Transport // the default transport the copy came from
	copy          *http.Transport
}

// allowSwappedDefaultTransport is set only by this package's tests (a _test.go
// init), which swap http.DefaultTransport for fakes.
var allowSwappedDefaultTransport bool

var errUnknownDefaultTransport = errors.New("meeting: http.DefaultTransport is not an *http.Transport; key request refused")

var (
	recallKeyTransport = &keyTransport{}
	streamKeyTransport = &keyTransport{headerTimeout: 10 * time.Second}
)

func (k *keyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if e := k.effective(); e != nil {
		return e.RoundTrip(r)
	}
	if allowSwappedDefaultTransport {
		return http.DefaultTransport.RoundTrip(r)
	}
	// A wrapper could carry a proxy (16136 LOW-3): refuse, and close the body
	// as a RoundTripper must.
	if r.Body != nil {
		r.Body.Close()
	}
	return nil, errUnknownDefaultTransport
}

// effective is the transport a request uses now; nil when the default
// transport is a test fake.
func (k *keyTransport) effective() *http.Transport {
	t, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.base != t {
		c := t.Clone()
		c.Proxy = nil
		if k.headerTimeout > 0 {
			c.ResponseHeaderTimeout = k.headerTimeout
		}
		k.base, k.copy = t, c
	}
	return k.copy
}
