// SPDX-License-Identifier: Apache-2.0

package channels

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Validate checks the e-mail credentials without reading any mail; see
// ValidateIdentity.
func (e *EmailAdapter) Validate(ctx context.Context) error {
	_, err := e.ValidateIdentity(ctx)
	return err
}

// ValidateIdentity is the e-mail analogue of Slack's auth.test: one IMAP
// connection that sends LOGIN and then LOGOUT, nothing else. No mailbox is
// selected, searched or fetched, and the IDLE loop is not started. The dial
// goes through dialIMAP, so a read_only safety guard still applies. The
// identity is the mailbox address. An error never carries the password.
func (e *EmailAdapter) ValidateIdentity(ctx context.Context) (BotIdentity, error) {
	cfg := e.emailCfg()
	switch {
	case cfg.Address == "":
		return BotIdentity{}, errors.New("email: address is required")
	case cfg.IMAPHost == "":
		return BotIdentity{}, errors.New("email: imap_host is required")
	case cfg.Username == "":
		return BotIdentity{}, errors.New("email: username is required")
	case cfg.Password == "":
		return BotIdentity{}, errors.New("email: password is required")
	}
	for field, v := range map[string]string{"username": cfg.Username, "password": cfg.Password} {
		if strings.Contains(v, "${") {
			return BotIdentity{}, fmt.Errorf("email: %s is required (its ${…} reference is unset — add it with ##secret new or export it)", field)
		}
	}
	port := cfg.IMAPPort
	if port == 0 {
		port = 993
	}
	addr := fmt.Sprintf("%s:%d", cfg.IMAPHost, port)
	conn, err := e.dialIMAP(addr)
	if err != nil {
		return BotIdentity{}, fmt.Errorf("email: IMAP %s unreachable: %w", addr, err)
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	hide := func(err error) error {
		return errors.New(strings.ReplaceAll(err.Error(), cfg.Password, "[REDACTED]"))
	}
	imap := newIMAPClient(conn)
	if _, err := imap.readResponse(""); err != nil {
		return BotIdentity{}, fmt.Errorf("email: IMAP greeting: %w", hide(err))
	}
	if err := imap.command("LOGIN", fmt.Sprintf(`"%s" "%s"`, cfg.Username, cfg.Password)); err != nil {
		return BotIdentity{}, fmt.Errorf("email: IMAP login refused: %w", hide(err))
	}
	_ = imap.command("LOGOUT", "")
	return BotIdentity{Username: cfg.Address}, nil
}
