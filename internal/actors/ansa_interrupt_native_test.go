// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"errors"
	"reflect"
	"testing"
)

// C6 (sprint 0.2.18, boat-api): rysh's own agent runs inside the daemon, so the pane it works in has no foreground
// program and ESC reaches only the shell. An interrupt must therefore also stop the native turn and withdraw the
// approval it holds, or the pane goes on saying "needs you" and the run never stops (sandbox v1 interrupt route).

func TestInterruptStopsANativeTurnAndWithdrawsItsApproval(t *testing.T) {
	const p = "11111111-2222-3333-4444-555555555555"
	tr := &fakeAnsaTransport{panes: []ansaPane{{ID: p, Meta: map[string]string{}}}, turnInFlight: true}
	r := &ansaRouter{tr: tr}
	if res := r.Interrupt(p); !res.OK {
		t.Fatalf("interrupt refused: %+v", res)
	}
	if !reflect.DeepEqual(tr.interrupted, []string{p}) {
		t.Errorf("ESC: %v, want the gesture still sent once", tr.interrupted)
	}
	if want := []string{"withdraw " + p, "cancel " + p}; !reflect.DeepEqual(tr.turnOps, want) {
		t.Errorf("turn ops %v, want %v (withdraw the held approval, then cancel the turn)", tr.turnOps, want)
	}
}

// C6 run 3d (sbx-kvm, 11-12): on a slow guest the 900 ms turn-status request goes unanswered while the agent waits
// on its approval, and ansaTurnStatus reads that as "not in flight". The withdrawal must not depend on it: it is
// sent on every interrupt (the pane acts only if it really holds a native approval); the cancel still needs a
// turn the status saw.
func TestInterruptWithdrawsEvenWhenTheTurnStatusReadsIdle(t *testing.T) {
	const p = "11111111-2222-3333-4444-555555555555"
	for name, tr := range map[string]*fakeAnsaTransport{
		"harness pane":           {panes: []ansaPane{{ID: p, Meta: map[string]string{}}}, program: "claude"},
		"status slow (reads no)": {panes: []ansaPane{{ID: p, Meta: map[string]string{}}}},
		"status error":           {panes: []ansaPane{{ID: p, Meta: map[string]string{}}}, turnInFlight: true, turnStatusErr: errors.New("nats: timeout")},
	} {
		r := &ansaRouter{tr: tr}
		if res := r.Interrupt(p); !res.OK {
			t.Fatalf("%s: interrupt refused: %+v", name, res)
		}
		if len(tr.interrupted) != 1 || !reflect.DeepEqual(tr.turnOps, []string{"withdraw " + p}) {
			t.Errorf("%s: ESC %v, turn ops %v; want ESC + withdraw, no cancel", name, tr.interrupted, tr.turnOps)
		}
	}
}
