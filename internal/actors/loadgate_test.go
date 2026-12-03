// SPDX-License-Identifier: Apache-2.0

package actors

import "testing"

// The load gate for tests that start real Chromium or exec the test binary
// (rysh-sprinter 11-19: they FAIL under a loaded AFFECTED run and PASS alone;
// company-infra's run failed them at load1 ~15 on 18 CPUs, under taskpolicy
// -b). A timeout is skipped, never passed, only while load1 is at least half
// the CPU count; below that it stays red.
func TestLoadGateSkipsOnlyABusyMachine(t *testing.T) {
	for _, c := range []struct {
		load  float64
		ok    bool
		cpus  int
		gated bool
	}{
		{30, true, 18, true},
		{15, true, 18, true},
		{9, true, 18, true},
		{8.9, true, 18, false},
		{2, true, 18, false},
		{1, true, 1, true},
		{99, false, 18, false}, // load unknown: stay red
		{30, true, 0, false},   // no CPU count: stay red
	} {
		if got := loadGated(c.load, c.ok, c.cpus); got != c.gated {
			t.Errorf("loadGated(%v, %v, %d) = %v, want %v", c.load, c.ok, c.cpus, got, c.gated)
		}
	}
}

func TestParseLoad1(t *testing.T) {
	for in, want := range map[string]float64{
		"{ 14.60 9.23 8.07 }\n":        14.60, // darwin sysctl -n vm.loadavg
		"0.52 0.58 0.59 1/389 12345\n": 0.52,  // linux /proc/loadavg
		"{ 3,25 2,10 1,00 }":           -1,    // a locale comma is not guessed at
		"":                             -1,
		"{ }":                          -1,
	} {
		got, ok := parseLoad1(in)
		if want < 0 {
			if ok {
				t.Errorf("parseLoad1(%q) = %v, want no value", in, got)
			}
			continue
		}
		if !ok || got != want {
			t.Errorf("parseLoad1(%q) = %v %v, want %v", in, got, ok, want)
		}
	}
}
