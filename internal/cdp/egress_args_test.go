// SPDX-License-Identifier: Apache-2.0

package cdp

import (
	"strings"
	"testing"
)

// Design 120 S3: a pane browser started behind the egress proxy sends every
// request and WebRTC path through it: the proxy flag, no loopback bypass, no
// QUIC, no non-proxied UDP, no DNS prefetch. Without a proxy port the command
// line is as before.
func TestLaunchArgsCarryTheEgressProxy(t *testing.T) {
	want := []string{
		"--proxy-server=http://127.0.0.1:4321",
		"--proxy-bypass-list=<-loopback>",
		"--disable-quic",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--dns-prefetch-disable",
	}
	for _, headless := range []bool{true, false} {
		args := launchArgs(LaunchOptions{UserDataDir: "/tmp/x", Headless: headless, ProxyPort: 4321})
		for _, w := range want {
			found := false
			for _, a := range args {
				found = found || a == w
			}
			if !found {
				t.Errorf("headless=%v: argv lacks %s: %v", headless, w, args)
			}
		}
	}
	plain := strings.Join(launchArgs(LaunchOptions{UserDataDir: "/tmp/x", Headless: true}), " ")
	for _, w := range want {
		if strings.Contains(plain, strings.SplitN(w, "=", 2)[0]) {
			t.Errorf("argv without a proxy port carries %s: %s", w, plain)
		}
	}
}
