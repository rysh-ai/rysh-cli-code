// SPDX-License-Identifier: Apache-2.0

package browserpane

// Design 120 S3b: every pane browser starts behind its own egress proxy. The
// session sets one egress source (SetEgressSource); a launch with no source,
// or whose proxy does not start, starts no browser (fail closed).

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/rysh-ai/rysh-cli-code/internal/browserpane/egress"
	"github.com/rysh-ai/rysh-cli-code/internal/ownports"
)

// ErrNoEgress: no egress source is set, so no pane browser may start.
var ErrNoEgress = errors.New("browser pane: no egress proxy for this session, the browser does not start")

// EgressSource gives a pane's egress proxy config at launch.
type EgressSource func(paneID string) (egress.Config, error)

var egressSource atomic.Pointer[EgressSource]

// SetEgressSource sets the session's egress source; nil clears it.
func SetEgressSource(src EgressSource) {
	if src == nil {
		egressSource.Store(nil)
		return
	}
	egressSource.Store(&src)
}

// LaunchPaneBrowser starts paneID's egress proxy from the session's source,
// then the browser behind it on that port.
func LaunchPaneBrowser(paneID string, launch func(proxyPort int, onDevToolsPort func(int)) (Browser, error)) (Browser, error) {
	src := egressSource.Load()
	if src == nil {
		return nil, ErrNoEgress
	}
	cfg, err := (*src)(paneID)
	if err != nil {
		return nil, fmt.Errorf("browser pane: egress for %s: %w", paneID, err)
	}
	return LaunchBehindEgress(cfg, launch)
}

// devTools is a browser that knows its DevTools port (*cdp.Browser).
type devTools interface{ DevToolsPort() int }

// LaunchBehindEgress starts the proxy, then the browser with its port and a
// hook it calls with its DevTools port as soon as that is known, before its
// first page loads (cdp.LaunchOptions.OnDevToolsPort). No
// proxy, no browser. The pane-port exception never covers the session's own
// listeners or the browser's own DevTools port (security-lead 15214 MED-1).
// The browser it returns closes the proxy after itself.
func LaunchBehindEgress(cfg egress.Config, launch func(proxyPort int, onDevToolsPort func(int)) (Browser, error)) (Browser, error) {
	if cfg.Rules == nil {
		return nil, ErrNoEgress
	}
	var devPort atomic.Int64
	rules := cfg.Rules
	cfg.Rules = func() egress.Rules {
		r := rules()
		if lp := r.LoopbackPorts; lp != nil {
			r.LoopbackPorts = func() []int {
				dp := int(devPort.Load())
				if dp <= 0 {
					return nil // DevTools port not known yet: no pane port (15218 LOW-2)
				}
				return slices.DeleteFunc(slices.Clone(lp()), func(p int) bool {
					return p <= 0 || p == dp || ownports.Has(p)
				})
			}
		}
		return r
	}
	p, err := egress.Start(cfg)
	if err != nil {
		return nil, fmt.Errorf("browser pane: egress proxy did not start, the browser does not start: %w", err)
	}
	b, err := launch(p.Port(), func(port int) {
		if port > 0 {
			devPort.Store(int64(port))
		}
	})
	if err == nil && b == nil {
		err = errors.New("browser pane: launch returned no browser")
	}
	if err != nil {
		p.Close()
		return nil, err
	}
	if d, ok := b.(devTools); ok && devPort.Load() <= 0 {
		devPort.Store(int64(d.DevToolsPort()))
	}
	return &egressed{Browser: b, proxy: p}, nil
}

// egressed is a browser with the proxy it runs behind.
type egressed struct {
	Browser
	proxy *egress.Proxy
	once  sync.Once
}

func (e *egressed) Close() {
	e.once.Do(func() {
		e.Browser.Close()
		e.proxy.Close()
	})
}
