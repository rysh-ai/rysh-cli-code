// SPDX-License-Identifier: Apache-2.0

package familyserve

import (
	"strings"
	"testing"
)

// FS-1 (h351): a run that ends done or paused with no reply but with an
// error output is a failed turn carrying that error, never an empty reply;
// every error that leaves serve is scrubbed of credential shapes.
func TestPhaseEnd_EmptyReplyWithErrorIsAnError(t *testing.T) {
	for _, phase := range []string{"done", "paused"} {
		st, e := phaseEnd(phase, "", "\n[LLM error: provider not configured]\n")
		if st != StatusError || !strings.Contains(e, "provider not configured") {
			t.Errorf("%s with no reply and an error: status %q error %q, want %q carrying the error", phase, st, e, StatusError)
		}
		if st, e := phaseEnd(phase, " \n", "boom"); st != StatusError || e != "boom" {
			t.Errorf("%s with a blank reply and an error: status %q error %q", phase, st, e)
		}
	}
}

func TestPhaseEnd_ReplyOrNoErrorStaysDone(t *testing.T) {
	cases := []struct{ phase, text, errText string }{
		{"done", "Hello.", ""},
		{"done", "Hello.", "a tool failed on the way"},
		{"paused", "half a reply", "a tool failed on the way"},
		{"done", "", ""},
		{"done", "", " \n"},
	}
	for _, c := range cases {
		if st, e := phaseEnd(c.phase, c.text, c.errText); st != StatusDone || e != "" {
			t.Errorf("phaseEnd(%q, %q, %q) = %q, %q, want done and no error", c.phase, c.text, c.errText, st, e)
		}
	}
	if st, _ := phaseEnd("cancelled", "", "boom"); st != StatusCancelled {
		t.Errorf("cancelled = %q", st)
	}
	if st, e := phaseEnd("error", "", ""); st != StatusError || e != "the agent's run failed" {
		t.Errorf("error with no text = %q, %q", st, e)
	}
}

func TestPhaseEnd_ErrorIsScrubbedOfCredentials(t *testing.T) {
	key := "sk-ant-" + strings.Repeat("Ab3_", 12) // built at run time: no key shape in the source
	for _, phase := range []string{"error", "done", "paused"} {
		st, e := phaseEnd(phase, "", "[LLM error: 401 bad key "+key+"]")
		if st != StatusError || strings.Contains(e, key) || strings.Contains(e, key[7:]) {
			t.Errorf("%s: status %q error %q still carries the key", phase, st, e)
		}
	}
}
