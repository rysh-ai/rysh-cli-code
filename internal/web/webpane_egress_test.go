// SPDX-License-Identifier: Apache-2.0

package web

import (
	"context"
	"errors"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/browserpane"
	"github.com/rysh-ai/rysh-cli-code/internal/browserpane/egress"
	"github.com/rysh-ai/rysh-cli-code/internal/cdp"
)

// Design 120 S3b: the web pane's browser starts behind the pane's egress
// proxy, or not at all.
func TestWebPaneBrowserLaunchIsBehindEgress(t *testing.T) {
	var got []cdp.LaunchOptions
	start := func(_ context.Context, o cdp.LaunchOptions) (*cdp.Browser, error) {
		got = append(got, o)
		return nil, errors.New("no chromium in this test")
	}
	browserpane.SetEgressSource(nil)
	t.Cleanup(func() { browserpane.SetEgressSource(nil) })
	if _, err := paneBrowserLaunch(context.Background(), "wp1", start)(t.TempDir(), "about:blank"); !errors.Is(err, browserpane.ErrNoEgress) || len(got) != 0 {
		t.Fatalf("no egress source: err=%v launches=%d, want ErrNoEgress and none", err, len(got))
	}
	asked := ""
	browserpane.SetEgressSource(func(pane string) (egress.Config, error) {
		asked = pane
		return egress.Config{Rules: func() egress.Rules { return egress.Rules{Mode: egress.Open} }}, nil
	})
	if _, err := paneBrowserLaunch(context.Background(), "wp1", start)(t.TempDir(), "about:blank"); err == nil {
		t.Fatal("the fake start fails, so the launch must fail")
	}
	if asked != "wp1" || len(got) != 1 || got[0].ProxyPort <= 0 || got[0].OnDevToolsPort == nil || !got[0].Headless {
		t.Fatalf("asked %q, launches %+v: want one headless launch for wp1 with a proxy port and the DevTools hook", asked, got)
	}
}
