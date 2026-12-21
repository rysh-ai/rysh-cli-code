// SPDX-License-Identifier: Apache-2.0

package channels

// ASSIST-ONBOARD channels half (sprint 0.2.30, plan out/rysh-assistant-plan-2026-12.md
// 2b): `rysh assistant test --channel email` needs a non-binding e-mail check,
// as Slack has auth.test. It is IMAP LOGIN then LOGOUT and nothing else: no
// mailbox is selected, searched or read, so a test touches no mail.
//   V1 the adapter is an IdentityValidator; its identity is the address, and
//      the server sees LOGIN and LOGOUT only;
//   V2 a refused LOGIN is an error whose text never carries the password;
//   V3 an unresolved ${NAME} password dials nothing.

import (
	"bufio"
	"context"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// loginOnlyIMAP is a loopback IMAP fake that answers LOGIN (OK or NO) and
// LOGOUT, and records every command verb it is sent.
type loginOnlyIMAP struct {
	accept bool
	mu     sync.Mutex
	verbs  []string
	dials  int
}

func (f *loginOnlyIMAP) Dial(string) (net.Conn, error) {
	f.mu.Lock()
	f.dials++
	f.mu.Unlock()
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		w := func(s string) { _, _ = server.Write([]byte(s)) }
		w("* OK fake IMAP ready\r\n")
		r := bufio.NewReader(server)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			tag, rest, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
			verb, _, _ := strings.Cut(rest, " ")
			verb = strings.ToUpper(verb)
			f.mu.Lock()
			f.verbs = append(f.verbs, verb)
			f.mu.Unlock()
			switch {
			case verb == "LOGIN" && f.accept:
				w(tag + " OK LOGIN completed\r\n")
			case verb == "LOGIN":
				w(tag + " NO [AUTHENTICATIONFAILED] Invalid credentials\r\n")
			case verb == "LOGOUT":
				w("* BYE logging out\r\n" + tag + " OK LOGOUT completed\r\n")
				return
			default:
				w(tag + " BAD not in this fake\r\n")
			}
		}
	}()
	return client, nil
}

func (f *loginOnlyIMAP) seen() ([]string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.verbs...), f.dials
}

const validatePassword = "synthetic-app-password-q7"

func validateEmailAdapter(f *loginOnlyIMAP, password string) *EmailAdapter {
	return NewEmailAdapterWithDialerForTest(msg.ChannelConfig{Enabled: true, EmailConfig: &msg.EmailChannelConfig{
		Address: "owner@example.com", IMAPHost: "127.0.0.1", IMAPPort: 993,
		SMTPHost: "127.0.0.1", SMTPPort: 587,
		Username: "owner@example.com", Password: password, AuthservID: "mx.example.com",
	}}, f.Dial)
}

func TestEmailValidateIdentityLogsInAndOutOnly(t *testing.T) {
	f := &loginOnlyIMAP{accept: true}
	v, ok := any(validateEmailAdapter(f, validatePassword)).(IdentityValidator)
	if !ok {
		t.Fatal("EmailAdapter is not a channels.IdentityValidator: rysh assistant test cannot check e-mail")
	}
	id, err := v.ValidateIdentity(context.Background())
	if err != nil {
		t.Fatalf("ValidateIdentity: %v", err)
	}
	if id.Username != "owner@example.com" {
		t.Errorf("identity = %+v, want the address owner@example.com", id)
	}
	verbs, dials := f.seen()
	if dials != 1 || strings.Join(verbs, " ") != "LOGIN LOGOUT" {
		t.Fatalf("dials %d, commands %v: want one dial and LOGIN LOGOUT only (no mailbox touched)", dials, verbs)
	}
}

func TestEmailValidateIdentityRefusedLoginHidesPassword(t *testing.T) {
	f := &loginOnlyIMAP{accept: false}
	v, ok := any(validateEmailAdapter(f, validatePassword)).(IdentityValidator)
	if !ok {
		t.Fatal("EmailAdapter is not a channels.IdentityValidator")
	}
	_, err := v.ValidateIdentity(context.Background())
	if err == nil {
		t.Fatal("a refused LOGIN validated")
	}
	if strings.Contains(err.Error(), validatePassword) {
		t.Fatal("the error text carries the password")
	}
	if verbs, _ := f.seen(); len(verbs) == 0 || verbs[0] != "LOGIN" {
		t.Fatalf("commands %v: want LOGIN first", verbs)
	}
}

func TestEmailValidateIdentityUnresolvedRefDialsNothing(t *testing.T) {
	f := &loginOnlyIMAP{accept: true}
	v, ok := any(validateEmailAdapter(f, "${GMAIL_APP_PASSWORD}")).(IdentityValidator)
	if !ok {
		t.Fatal("EmailAdapter is not a channels.IdentityValidator")
	}
	if _, err := v.ValidateIdentity(context.Background()); err == nil {
		t.Fatal("an unresolved ${NAME} password validated")
	}
	if _, dials := f.seen(); dials != 0 {
		t.Fatalf("dials = %d, want 0 for an unresolved password", dials)
	}
}
