// SPDX-License-Identifier: Apache-2.0

package main

// `rysh login [--server <url>]` (PD-CLI-LOGIN, sprint 0.2.35): after signing
// up on a product site the user runs one command. It is the device flow of
// ##upstream login (PHONE-SIGNIN): this computer shows a code and a link, the
// signed-in browser approves it, and the minted key and the workspace it
// resolves to are saved per user (internal/productlogin), so `rysh sandbox`
// works from any directory with no config file edited. The default server
// follows the invoked name: aipod signs in to aipod.run, corpex to
// corpex.cloud, ry and rysh to the rysh server. Every line goes through
// progname, so a product build never prints "rysh".

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
	"github.com/rysh-ai/rysh-cli-code/internal/productlogin"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
	"github.com/rysh-ai/rysh-cli-code/internal/upstream"
)

const loginUsage = "usage: rysh login [--server <url>]"

// loginDeps are login's network calls; a test replaces them.
type loginDeps struct {
	device func(context.Context, upstream.DeviceLoginOpts) (upstream.DeviceGrant, error)
	info   func(config.UpstreamConfig) (upstream.WorkspaceInfo, error)
	// claim spends a company connect code for its read-only key (corpex
	// binding via login); the same claim `connect` makes.
	claim func(server, code string) (*connectClaim, error)
}

// productLoginDir is where this binary keeps its sign-in.
func productLoginDir() (string, error) { return productlogin.Dir(progname.Name()) }

func runLoginCmd(args []string) error {
	args, server := extractStringFlag(args, "--server")
	if len(args) > 1 {
		return errors.New(progname.Rewrite(loginUsage))
	}
	if strings.TrimSpace(server) == "" {
		server = productlogin.DefaultServer(progname.Name())
	}
	dir, err := productLoginDir()
	if err != nil {
		return fmt.Errorf("login: no place to save the sign-in: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	label, _ := os.Hostname()
	d := loginDeps{device: upstream.DeviceLoginGrant, info: upstream.FetchWorkspaceInfo,
		claim: func(server, code string) (*connectClaim, error) {
			return claimCompany(server, code, connectVehicle, defaultConnectDevice())
		}}
	return loginWith(ctx, d, server, dir, label, os.Stdout)
}

// loginWith runs one sign-in against server and saves it under dir. Nothing is
// saved unless the code was approved and the key resolved to a workspace. The
// key is never printed.
func loginWith(ctx context.Context, d loginDeps, server, dir, label string, out io.Writer) error {
	fail := func(err error) error {
		return errors.New(progname.Rewrite(fmt.Sprintf("login: %v (nothing was saved)", err)))
	}
	base, err := upstream.CheckKeyBase(server)
	if err != nil {
		return fail(err)
	}
	grant, err := d.device(ctx, upstream.DeviceLoginOpts{Base: base, Label: label, Show: func(c upstream.DeviceCode) {
		fmt.Fprint(out, renderLoginCode(c))
	}})
	if err != nil {
		return fail(err)
	}
	key := grant.APIKey
	info, err := d.info(config.UpstreamConfig{URL: base, APIKey: key})
	if err != nil {
		return fail(err)
	}
	if err := productlogin.Save(dir, productlogin.Login{URL: base, WorkspaceID: info.ID, APIKey: key}); err != nil {
		return fail(err)
	}
	fmt.Fprintf(out, "signed in to %s, workspace %s\nsaved in %s\n", base, info.Name, dir)
	// A company binding belongs to the sign-in whose approval named it: a new
	// sign-in drops the older one first, so company commands never keep
	// talking to the company of an earlier sign-in. Its key stays valid on the
	// server until the owner revokes it.
	old, oldErr := productlogin.LoadCompany(dir)
	if removed, err := productlogin.RemoveCompany(dir); err != nil {
		return errors.New(progname.Rewrite(fmt.Sprintf("login: signed in, but the earlier company binding could not be removed: %v", err)))
	} else if removed {
		name := "an earlier company"
		if oldErr == nil {
			name = old.Name
		}
		fmt.Fprintf(out, "removed the binding to %s from this computer; revoke its key from the company page\n", name)
	}
	if grant.CompanyConnectCode == "" {
		return nil
	}
	// The approver named a company: spend its one-time code for the
	// read-only connect key, on the server just signed in to. The sign-in
	// above stays whatever happens here.
	notBound := func(err error) error {
		return errors.New(progname.Rewrite(fmt.Sprintf("login: signed in, but the company was not bound: %v", err)))
	}
	if d.claim == nil {
		return notBound(errors.New("no claim"))
	}
	claim, err := d.claim(base, grant.CompanyConnectCode)
	if err != nil {
		return notBound(err)
	}
	c := productlogin.Company{ID: claim.Company.ID, Name: claim.Company.Name, Slug: claim.Company.Slug, FQDN: claim.Company.FQDN,
		Server: claim.ServerURL, WorkspaceID: claim.WorkspaceID, APIKey: claim.APIKey}
	if err := productlogin.SaveCompany(dir, c); err != nil {
		return notBound(err)
	}
	fmt.Fprintf(out, "company %s (%s), read-only key; revoke it from the company page\n", claim.Company.Name, claim.Company.FQDN)
	return nil
}

// renderLoginCode is what the terminal shows while the browser approves.
func renderLoginCode(c upstream.DeviceCode) string {
	var b strings.Builder
	link := c.VerificationURIComplete
	if link == "" {
		link = c.VerificationURI
	}
	b.WriteString("\nSign in this computer\n")
	if q, err := channels.QRHalfBlocks(link); err == nil && link != "" {
		b.WriteString(q)
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "  open %s and enter %s (or scan the code)\n", c.VerificationURI, c.UserCode)
	b.WriteString("  check the code on the page matches before you approve\n")
	fmt.Fprintf(&b, "  the code expires in %d min; Ctrl-C stops waiting\n", (c.ExpiresIn+59)/60)
	return b.String()
}

// sandboxConn is the hosted connection for rysh sandbox: the project's own
// when its config names a server or a key, else the per-user sign-in. With
// neither, the error says to run login and names no config file.
func sandboxConn(cfg config.Config, loginDir func() (string, error)) (hosted.Conn, error) {
	conn := hosted.Conn{URL: cfg.Upstream.URL, APIKey: cfg.Upstream.APIKey, WorkspaceID: cfg.Upstream.Workspace}
	if strings.TrimSpace(conn.URL) != "" || strings.TrimSpace(conn.APIKey) != "" {
		return conn, nil
	}
	dir, err := loginDir()
	if err != nil {
		return hosted.Conn{}, err
	}
	l, err := productlogin.Load(dir)
	if errors.Is(err, productlogin.ErrNone) {
		return hosted.Conn{}, errors.New(progname.Rewrite("not signed in: run rysh login"))
	}
	if err != nil {
		return hosted.Conn{}, err
	}
	return hosted.Conn{URL: l.URL, APIKey: l.APIKey, WorkspaceID: l.WorkspaceID}, nil
}

// companyConfigFromLogin is the company binding for `company` commands: the
// directory's (or --config's) when it has one, else the one the per-user
// sign-in carries (corpex binding via login, sprint 0.2.36).
func companyConfigFromLogin(cfg config.Config, loginDir func() (string, error)) (config.Config, error) {
	if cfg.Company.Enabled() && strings.TrimSpace(cfg.Upstream.APIKey) != "" {
		return cfg, nil
	}
	dir, err := loginDir()
	if err != nil {
		return cfg, err
	}
	c, err := productlogin.LoadCompany(dir)
	if errors.Is(err, productlogin.ErrNone) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	cfg.Company = config.CompanyConfig{ID: c.ID, Name: c.Name, Slug: c.Slug, FQDN: c.FQDN, Server: c.Server}
	cfg.Upstream.URL, cfg.Upstream.APIKey, cfg.Upstream.Workspace = c.Server, c.APIKey, c.WorkspaceID
	return cfg, nil
}
