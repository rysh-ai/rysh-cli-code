// SPDX-License-Identifier: Apache-2.0

package actors

// sandboxCommandRoute names the handler a ##sandbox (##boat, ##hosted) line
// goes to: "boat" or "hosted". word is the name typed. The boat-only subs
// move and back go to the boat handler under every name. ##boat keeps what
// it does today: bare (its usage text) and attach <sandbox> go to the boat
// handler too. Everything else, under every name, goes to the hosted handler,
// so ##boat list works and ##sandbox attach / ##hosted attach take a run id
// as before. Args reach the handler as typed.
func sandboxCommandRoute(word string, args []string) string {
	if len(args) == 0 {
		if word == "boat" {
			return "boat"
		}
		return "hosted"
	}
	switch args[0] {
	case "move", "back":
		return "boat"
	case "attach":
		if word == "boat" {
			return "boat"
		}
	}
	return "hosted"
}
