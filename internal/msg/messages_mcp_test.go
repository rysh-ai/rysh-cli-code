// SPDX-License-Identifier: Apache-2.0

package msg

import (
	"encoding/json"
	"testing"
)

// T3-5b live run 2 (rysh-cli t3w-mcp-smoke a6995067): the MCP server checks
// the daemon's approval digest against the args Claude sent, but the daemon
// digests the args after the gate message's JSON trip, where json.Marshal
// compacts a json.RawMessage and escapes < > & (">>" arrives as
// "\u003e\u003e"). Every approved write with such args was refused after the
// human approved it. The digest must be the same on both sides of the trip.
func TestMCPGateDigestSurvivesTheWireTrip(t *testing.T) {
	for _, args := range []string{
		`{"pane":"p1","input":"printf ok >> /tmp/from-claude","wait_approval":true}`,
		`{"pane":"p1","input":"cat <in && echo done"}`,
		`{"pane": "p1", "input": "ls"}`,
		"{\n  \"pane\": \"p1\",\n  \"input\": \"ls\"\n}",
		"{\"pane\":\"p1\",\"input\":\"line sep\"}",
		`{"pane":"p1","input":"ls"}`,
	} {
		sent := &MsgCLIMCPGate{Tool: "send_input", Args: json.RawMessage(args), Target: "p1", ShellCommand: "ls", Caller: "mcp-http", WaitApproval: true}
		b, err := json.Marshal(sent)
		if err != nil {
			t.Fatalf("marshal %s: %v", args, err)
		}
		got := new(MsgCLIMCPGate)
		if err := json.Unmarshal(b, got); err != nil {
			t.Fatalf("unmarshal %s: %v", args, err)
		}
		if a, d := MCPGateDigest(sent.Tool, sent.Target, sent.Args, sent.ShellCommand), MCPGateDigest(got.Tool, got.Target, got.Args, got.ShellCommand); a != d {
			t.Errorf("args %s: digest of the call sent %s != digest of the call the daemon got %s (args on arrival %s)", args, a, d, got.Args)
		}
	}
}

// Canonical args must not merge calls that differ: a changed value, key or
// order is still a different digest.
func TestMCPGateDigestStillSeparatesDifferentArgs(t *testing.T) {
	base := MCPGateDigest("send_input", "p1", []byte(`{"pane":"p1","input":"ls"}`), "ls")
	for _, args := range []string{
		`{"pane":"p1","input":"ls "}`,
		`{"pane":"p2","input":"ls"}`,
		`{"input":"ls","pane":"p1"}`,
		`{"pane":"p1","input":"ls","mode":"shell"}`,
		`{"pane":"p1","input":"ls >> x"}`,
		`{"pane":"p1","input":"ls","input":"ls"}`,
	} {
		if MCPGateDigest("send_input", "p1", []byte(args), "ls") == base {
			t.Errorf("args %s share a digest with the base call", args)
		}
	}
	// security-lead 15446 F-2/F-4: args are never decoded to a map and
	// re-encoded, so duplicate keys stay in the digest and never merge.
	if MCPGateDigest("send_input", "p1", []byte(`{"pane":"p1","input":"ls","input":"rm -rf x"}`), "rm -rf x") ==
		MCPGateDigest("send_input", "p1", []byte(`{"pane":"p1","input":"rm -rf x"}`), "rm -rf x") {
		t.Error("SECURITY: duplicate-key args share a digest with the merged call")
	}
}

// security-lead 15446 F-1: args that are not JSON get no digest at all (""),
// so no approval can name them and the MCP server refuses them; never a
// digest of the raw bytes.
func TestMCPGateDigestRefusesArgsThatAreNotJSON(t *testing.T) {
	for _, args := range []string{`{"input":"l`, `{"input":"ls"} trailing`, `not json`, `{"input":"ls",}`} {
		if d := MCPGateDigest("send_input", "p1", []byte(args), "ls"); d != "" {
			t.Errorf("args %q got digest %s; want none", args, d)
		}
	}
	if d := MCPGateDigest("send_input", "p1", nil, "ls"); d == "" {
		t.Error("a call with no args must still have a digest")
	}
}

// security-lead 1565 MG-3: the approval pane shows the args as text, so a
// \u escape would let a caller spell a word the human cannot read (\u0072m is
// rm), and a repeated key would show two values while Go runs the last. Such
// args get no digest, so no approval can name them; so do escapes of format
// characters. The escapes json.Marshal itself writes (< > & U+2028 U+2029),
// escapes of control characters (JSON must escape them, they spell no word
// and the card shows them as escapes: an approved write may carry ESC or
// Ctrl-C), short escapes and an escaped backslash stay allowed, as does one
// key name in two different objects.
func TestMCPGateDigestRefusesHiddenSpellings(t *testing.T) {
	for _, args := range []string{
		`{"pane":"p1","input":"\u0072m -rf x"}`,
		`{"pane":"p1","input":"ls\u202e x"}`,
		`{"pane":"p1","input":"ls\u200B x"}`,
		`{"pane":"p1","input":"caf\u00e9"}`,
		`{"p\u0061ne":"p1","input":"ls"}`,
		`{"pane":"p1","input":"ls","input":"rm -rf x"}`,
		`{"pane":"p1","opts":{"mode":"shell","mode":"prompt"},"input":"ls"}`,
		`{"pane":"p1","list":[{"k":1,"k":2}],"input":"ls"}`,
	} {
		if d := MCPGateDigest("send_input", "p1", []byte(args), "ls"); d != "" {
			t.Errorf("SECURITY: args %s got digest %s; want none", args, d)
		}
	}
	for _, args := range []string{
		`{"pane":"p1","input":"printf ok \u003e\u003e f \u0026\u0026 cat \u003cg"}`,
		`{"pane":"p1","input":"printf ok \u003E f"}`,
		"{\"pane\":\"p1\",\"input\":\"a b\"}",
		`{"pane":"p1","input":"a\u2028b\u2029c"}`,
		`{"pane":"p1","input":"echo \"q\" \\u0072 a\/b\n\t"}`,
		`{"a":{"k":1},"b":{"k":2},"pane":"p1"}`,
		`{"pane":"p1","input":"ls\u001b[2J\u0007\u0000\u007F\u009b"}`,
	} {
		if d := MCPGateDigest("send_input", "p1", []byte(args), "ls"); d == "" {
			t.Errorf("args %s got no digest; want one", args)
		}
	}
}

// security-lead 15454 LOW-2: the approval pane shows the args with the
// escapes json.Marshal wrote turned back into their characters, display
// only; an escaped backslash and the short escapes stay as they are.
func TestMCPArgsShownReadsAsWritten(t *testing.T) {
	for _, c := range []struct{ args, want string }{
		{`{"pane":"p1","input":"printf ok >> f && cat <g"}`, `{"pane":"p1","input":"printf ok >> f && cat <g"}`},
		{`{ "pane": "p1", "input": "printf ok \u003E f" }`, `{"pane":"p1","input":"printf ok > f"}`},
		{`{"input":"a\\u003Eb \"q\""}`, `{"input":"a\\u003Eb \"q\""}`},
		{"{\"input\":\"a b\"}", `{"input":"a\u2028b"}`},
	} {
		if got := MCPArgsShown([]byte(c.args)); got != c.want {
			t.Errorf("MCPArgsShown(%s) = %s, want %s", c.args, got, c.want)
		}
	}
}

// security-lead 1568 MG-4 / 15464 LOW-3: raw invisible format characters
// (Unicode category Cf: bidi controls, zero-width, BOM, soft hyphen) are
// valid JSON, and a right-to-left override reorders the card text. Args
// holding one in a string or a key get no digest; the line and paragraph
// separators stay allowed and are shown as escapes.
func TestMCPGateDigestRefusesFormatCharacters(t *testing.T) {
	for _, args := range []string{
		"{\"pane\":\"p1\",\"input\":\"ls\u202a x\"}", // U+202A
		"{\"pane\":\"p1\",\"input\":\"ls\u202e x\"}", // U+202E
		"{\"pane\":\"p1\",\"input\":\"ls\u2066 x\"}", // U+2066
		"{\"pane\":\"p1\",\"input\":\"ls\u2069 x\"}", // U+2069
		"{\"pane\":\"p1\",\"input\":\"ls\u200b x\"}", // U+200B
		"{\"pane\":\"p1\",\"input\":\"ls\u200d x\"}", // U+200D
		"{\"pane\":\"p1\",\"input\":\"ls\u200f x\"}", // U+200F
		"{\"pane\":\"p1\",\"input\":\"ls\u2060 x\"}", // U+2060
		"{\"pane\":\"p1\",\"input\":\"ls\u2064 x\"}", // U+2064
		"{\"pane\":\"p1\",\"input\":\"ls\ufeff x\"}", // U+FEFF
		"{\"pane\":\"p1\",\"input\":\"ls\u00ad x\"}", // U+00AD
		"{\"p\u202ene\":\"p1\",\"input\":\"ls\"}",
		"{\"pane\":\"p1\",\"opts\":[{\"k\":\"a\ufeff\"}],\"input\":\"ls\"}",
	} {
		if d := MCPGateDigest("send_input", "p1", []byte(args), "ls"); d != "" {
			t.Errorf("SECURITY: args %+q got digest %s; want none", args, d)
		}
	}
	for _, args := range []string{
		"{\"pane\":\"p1\",\"input\":\"caf\u00e9 \u2028 \u2029 \U0001F600\"}",
	} {
		if d := MCPGateDigest("send_input", "p1", []byte(args), "ls"); d == "" {
			t.Errorf("args %+q got no digest; want one", args)
		}
	}
}
