// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

func (w *WorkspaceActor) handleEmailCommand(out *strings.Builder, args []string) error {
	subcommand := "status"
	if len(args) > 0 {
		subcommand = strings.ToLower(args[0])
	}
	switch subcommand {
	case "status":
		provider := w.cfg.Email.Provider
		if provider == "" {
			provider = "imap-smtp"
		}
		fmt.Fprintf(out, "Email provider: %s\n", provider)
		var required map[string]bool
		if provider == "mailgun" {
			required = map[string]bool{
				"mailgun_domain":              w.cfg.Email.MailgunDomain != "",
				"mailgun_base_url":            w.cfg.Email.MailgunBaseURL != "",
				"mailgun_api_key":             w.cfg.Email.MailgunAPIKey != "",
				"mailgun_webhook_signing_key": w.cfg.Email.MailgunWebhookSigningKey != "",
			}
		} else {
			required = map[string]bool{
				"address": w.cfg.Email.Address != "", "imap_host": w.cfg.Email.IMAPHost != "",
				"smtp_host": w.cfg.Email.SMTPHost != "", "username": w.cfg.Email.Username != "",
				"password": w.cfg.Email.Password != "",
			}
		}
		missing := make([]string, 0)
		for _, name := range []string{"address", "imap_host", "smtp_host", "username", "password", "mailgun_domain", "mailgun_base_url", "mailgun_api_key", "mailgun_webhook_signing_key"} {
			if configured, relevant := required[name]; relevant && !configured {
				missing = append(missing, name)
			}
		}
		if len(missing) == 0 {
			out.WriteString("Configuration: ready (secret values hidden)\n")
		} else {
			fmt.Fprintf(out, "Missing: %s\n", strings.Join(missing, ", "))
		}
		return nil
	case "use":
		if len(args) != 2 {
			return fmt.Errorf("usage: ##email use <imap-smtp|mailgun>")
		}
		provider := strings.ToLower(args[1])
		if provider != "imap-smtp" && provider != "mailgun" {
			return fmt.Errorf("email provider must be imap-smtp or mailgun")
		}
		path := config.ConfigPath(w.cfg.ConfigFile)
		if err := config.SetEmailProvider(path, provider); err != nil {
			return fmt.Errorf("save email provider: %w", err)
		}
		w.cfg.Email.Provider = provider
		fmt.Fprintf(out, "Email provider saved as %s in %s. Restart existing humanoid adapters to apply it.\n", provider, path)
		return nil
	case "threads", "thread":
		return w.handleEmailThreads(out, subcommand, args[1:])
	default:
		return fmt.Errorf("usage: ##email [status] | ##email use <imap-smtp|mailgun> | ##email threads [<address>] | ##email thread <id>")
	}
}

// handleEmailThreads serves `##email threads [<address>]` (the workspace's
// conversations, newest first) and `##email thread <id>` (one, headers only).
// EM-CONV: the store is filled by the e-mail humanoids as admitted mail comes in.
func (w *WorkspaceActor) handleEmailThreads(out *strings.Builder, sub string, args []string) error {
	if w.cfg.RyshDir == "" {
		return fmt.Errorf("no rysh directory for this workspace")
	}
	err := channels.EnsureEmailRoot(w.cfg.RyshDir)
	var st *channels.EmailThreadStore
	if err == nil {
		st, err = channels.SharedEmailThreads(channels.EmailThreadsDir(w.cfg.RyshDir))
	}
	if err != nil {
		return fmt.Errorf("open e-mail threads: %w", err)
	}
	if sub == "thread" {
		if len(args) != 1 {
			return fmt.Errorf("usage: ##email thread <id>")
		}
		th, ok := st.Thread(args[0])
		if !ok {
			return fmt.Errorf("no e-mail thread %q (##email threads lists them)", args[0])
		}
		fmt.Fprintf(out, "%s  %s  %s\n", th.ID, th.Customer, plainLine(th.Subject))
		for _, m := range th.Messages {
			fmt.Fprintf(out, "  %s  %s  %s  %s\n", m.Date.UTC().Format("2006-01-02 15:04"), plainLine(m.From), plainLine(m.MessageID), plainLine(m.Subject))
		}
		return nil
	}
	if len(args) > 1 {
		return fmt.Errorf("usage: ##email threads [<address>]")
	}
	customer := ""
	if len(args) == 1 {
		customer = args[0]
	}
	list := st.Threads(customer)
	if len(list) == 0 {
		out.WriteString("No e-mail threads yet.\n")
		return nil
	}
	for _, th := range list {
		last := th.Messages[len(th.Messages)-1].Date
		for _, m := range th.Messages {
			if m.Date.After(last) {
				last = m.Date
			}
		}
		fmt.Fprintf(out, "%s  %s  %d message(s), last %s  %s\n", th.ID, plainLine(th.Customer), len(th.Messages),
			last.UTC().Format("2006-01-02 15:04"), plainLine(th.Subject))
	}
	return nil
}

// plainLine drops control characters (C0, DEL, C1) from text that came from
// outside mail, so a subject cannot move the cursor or recolour a pane.
func plainLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return -1
		}
		return r
	}, s)
}
