// SPDX-License-Identifier: Apache-2.0

package actors

import "time"

// LT-TO (rysh-sprinter, sprint 0.2.21): the bounds of the tests that start real
// processes. On this host a process start can stall for a minute or more
// before the program runs at all (a host exec stall, seen at load1 ~2 and with
// or without slot-run's background QoS; two fake-ffmpeg execs took 70 s on
// 11-19, where they take 0.2 s alone; out/lt-to-findings.md). These bounds
// outlast the usual stall, and a process that never answers still fails.
const slowHostWait = 3 * time.Minute

// testLaunchWaits are the headless browser's launch waits in tests: longer
// than production's headlessLaunchWaits, which a stalled Chromium cold start
// overran on both attempts.
var testLaunchWaits = []time.Duration{90 * time.Second, 90 * time.Second}
