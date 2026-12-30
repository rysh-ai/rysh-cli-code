// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// Guarded typing (A4-3e, security read 13282): `rysh steer` types into an
// agent's pane only while that agent shows no open prompt. Enter on a
// permission prompt approves the tool, and a menu may take one plain key as
// its answer, so the pane is looked at before the text and before EVERY Enter.
//
// What stays open: a prompt that appears between the last look and the key.
// Nothing here can close that; the keys go to a program that redraws.
//
// `rysh ansa send` and messages between panes do not use this yet (E-177).

// ansaLook reports why the pane must not be typed into now, or nil. A nil
// ansaLook never objects.
type ansaLook func() error

// check runs the look. typed says whether the text is already on the line.
func (l ansaLook) check(typed bool) error {
	if l == nil {
		return nil
	}
	if err := l(); err != nil {
		return &ansaHeldError{why: err, typed: typed}
	}
	return nil
}

// ansaHeldError is a guarded send that stopped before its Enter.
type ansaHeldError struct {
	why   error
	typed bool
}

func (e *ansaHeldError) Error() string {
	if e.typed {
		return e.why.Error() + "; the text is on its input line and Enter was not pressed"
	}
	return e.why.Error() + "; nothing was typed"
}

var errAnsaPromptOpen = errors.New("the agent is waiting for an answer to its own prompt")

// ansaPromptLook reads the pane afresh: its needs-you state (claude's own
// hooks, held approvals) and its screen. The state alone may be half a second
// old, and the screen alone misses prompts it does not recognise. What cannot
// be read counts as not ready.
func ansaPromptLook(pub *msg.NATSPublisher, screen func(string) ([]string, error), paneID string) ansaLook {
	return func() error {
		reply, err := pub.Request(msg.T("pane", paneID, "snapshot"), &msg.MsgGetPaneSnapshot{LayoutOnly: true}, ansaProbeTimeout)
		if err != nil {
			return fmt.Errorf("the pane's state could not be read (%w)", err)
		}
		snap, ok := reply.(*msg.MsgPaneSnapshotReply)
		if !ok {
			return errors.New("the pane's state could not be read")
		}
		if strings.TrimSpace(snap.Snapshot.Program) == "" {
			return errors.New("the agent is no longer running in the pane")
		}
		if _, needs := domain.PaneNeedsYou(snap.Snapshot.Meta); needs {
			return errAnsaPromptOpen
		}
		rows, err := screen(paneID)
		if err != nil {
			return fmt.Errorf("the pane's screen could not be read (%w)", err)
		}
		plain := make([]string, len(rows))
		blank := true
		for i, r := range rows {
			plain[i] = stripAnsiEscapes(r)
			blank = blank && strings.TrimSpace(plain[i]) == ""
		}
		if blank {
			return errors.New("the pane's screen is empty")
		}
		if agentPromptShown(plain, true) {
			return errAnsaPromptOpen
		}
		return nil
	}
}

// ansaTypedText returns text as it may be typed into an agent's composer, or
// why it may not. The composer gives some characters a meaning of their own:
// a first !, / or # is shell, command or memory mode, a last backslash makes
// Enter a new line, and a last @word opens a file menu that takes the Enter.
func ansaTypedText(text string) (string, error) {
	if !utf8.ValidString(text) {
		return "", errors.New("the text is not valid UTF-8")
	}
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text)
	for _, r := range text {
		if (r < 0x20 && r != '\t' && r != '\n') || (r >= 0x7f && r < 0xa0) {
			return "", errors.New("the text holds a control character")
		}
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", errors.New("the text is empty")
	}
	if strings.ContainsRune("!/#", rune(text[0])) {
		return "", errors.New("a text that starts with !, / or # is a command to the agent, not a message")
	}
	if strings.HasSuffix(text, `\`) {
		return "", errors.New("a message that ends in a backslash is not submitted by Enter")
	}
	words := strings.Fields(text)
	if strings.HasPrefix(words[len(words)-1], "@") {
		return "", errors.New("a message that ends in an @ word opens the agent's file menu")
	}
	return text, nil
}

// deliverGuarded is Route's delivery for a steer. nil is success.
func (r *ansaRouter) deliverGuarded(target ansaPane, text, program string) *msg.MsgAnsaRouteResult {
	if program == "" {
		// The agent left since the caller looked: typed now, the text would run
		// as a shell command.
		return msg.AnsaRefusal(msg.AnsaErrHeld, "no agent is running in pane %s any more; nothing was typed", target.ID)
	}
	typed, err := ansaTypedText(text)
	if err != nil {
		return msg.AnsaRefusal(msg.AnsaErrBadText, "%v; nothing was typed", err)
	}
	err = r.tr.DeliverGuarded(target.ID, typed, program)
	var held *ansaHeldError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &held):
		return msg.AnsaRefusal(msg.AnsaErrHeld, "pane %s: %v", target.ID, held)
	default:
		return msg.AnsaRefusal(msg.AnsaErrPublishFailed, "delivery to pane %s failed: %v", target.ID, err)
	}
}

func ansaTypeGuarded(pub *msg.NATSPublisher, screen func(string) ([]string, error), paneID, text, program string) error {
	look := ansaPromptLook(pub, screen, paneID)
	if err := ansaTypeLooked(pub, paneID, text, look); err != nil {
		return err
	}
	return ansaConfirmLooked(pub, screen, paneID, text, program, look)
}

func (t *natsAnsaTransport) DeliverGuarded(paneID, text, program string) error {
	return ansaTypeGuarded(t.pub, t.Screen, paneID, text, program)
}

func (t *workspaceAnsaTransport) DeliverGuarded(paneID, text, program string) error {
	return ansaTypeGuarded(t.w.pub, t.Screen, paneID, text, program)
}
