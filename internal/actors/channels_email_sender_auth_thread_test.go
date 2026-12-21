// SPDX-License-Identifier: Apache-2.0

package actors

// MAIL-IN round 1 (2026-12-07, records root 939754ffb): the owner's own mail to
// his own Gmail carried no Authentication-Results, so it was refused as
// unauthenticated (correct), and the owner notice went out with no thread. The
// email adapter then titles it "Re: (no subject)", and the read-only guard
// refuses any subject without its tag: the owner never learned why nothing
// answered. The notice must answer in the refused mail's thread, so the adapter
// titles it "Re: <that mail's subject>", which carries the tag.

import "testing"

func TestEmailSenderAuthNoticeAnswersInTheRefusedMailsThread(t *testing.T) {
	h, capture := senderAuthHumanoid(t)
	h.handleInboundMessage(senderAuthMail(saOwner, "fail", "no-authentication-results", "<self-1@mail.gmail.com>"))
	notServed(t, h, "a mail with no Authentication-Results")
	if len(capture.sent) != 1 {
		t.Fatalf("owner notices = %d; want 1", len(capture.sent))
	}
	if got := capture.sent[0].ThreadID; got != "<self-1@mail.gmail.com>" {
		t.Errorf("notice ThreadID = %q; want the refused mail's thread %q (no thread = untagged subject, refused by the read-only guard)", got, "<self-1@mail.gmail.com>")
	}
}
