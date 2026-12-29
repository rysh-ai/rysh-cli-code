// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/productlogin"
	"github.com/rysh-ai/rysh-cli-code/internal/upstream"
)

const testWS = "11111111-2222-3333-4444-555555555555"

func fakeLoginDeps(key string, devErr, infoErr error) loginDeps {
	return loginDeps{
		device: func(_ context.Context, o upstream.DeviceLoginOpts) (upstream.DeviceGrant, error) {
			o.Show(upstream.DeviceCode{UserCode: "ABCD-EFGH", VerificationURI: o.Base + "/device", VerificationURIComplete: o.Base + "/device#ABCD-EFGH", ExpiresIn: 600})
			return upstream.DeviceGrant{APIKey: key}, devErr
		},
		info: func(up config.UpstreamConfig) (upstream.WorkspaceInfo, error) {
			if infoErr != nil {
				return upstream.WorkspaceInfo{}, infoErr
			}
			return upstream.WorkspaceInfo{Name: "home", ID: testWS}, nil
		},
	}
}

// PD-CLI-LOGIN: after the code is approved, the key and the workspace it
// resolves to are saved per user, and the screen shows the code and the link
// but never the key.
func TestLoginSavesAfterApprove(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "aipod")
	var out bytes.Buffer
	if err := loginWith(context.Background(), fakeLoginDeps("key-secret", nil, nil), "https://aipod.run", dir, "box", &out); err != nil {
		t.Fatal(err)
	}
	l, err := productlogin.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if l.URL != "https://aipod.run" || l.WorkspaceID != testWS || l.APIKey != "key-secret" {
		t.Fatalf("saved %+v", l)
	}
	s := out.String()
	for _, want := range []string{"ABCD-EFGH", "https://aipod.run/device"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "key-secret") {
		t.Fatalf("output shows the key:\n%s", s)
	}
}

// A failed approve or an unresolved workspace saves nothing, and says so.
func TestLoginSavesNothingOnFailure(t *testing.T) {
	for name, d := range map[string]loginDeps{
		"device": fakeLoginDeps("", errors.New("expired"), nil),
		"info":   fakeLoginDeps("key-secret", nil, errors.New("401")),
	} {
		dir := filepath.Join(t.TempDir(), "aipod")
		err := loginWith(context.Background(), d, "https://aipod.run", dir, "box", &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "nothing was saved") {
			t.Errorf("%s: err = %v, want one saying nothing was saved", name, err)
		}
		if _, serr := os.Stat(filepath.Join(dir, "login.yaml")); serr == nil {
			t.Errorf("%s: login.yaml was written", name)
		}
	}
}

// A key is only ever sent over https (plain http only to this machine).
func TestLoginRefusesPlainHTTP(t *testing.T) {
	err := loginWith(context.Background(), fakeLoginDeps("k", nil, nil), "http://aipod.run", filepath.Join(t.TempDir(), "aipod"), "box", &bytes.Buffer{})
	if err == nil {
		t.Fatal("login accepted a plain http server")
	}
}

// The sandbox command takes the project's connection when the project names a
// server, else the per-user sign-in; with neither it says to run login, and no
// line names the project config file.
func TestSandboxConnFromLogin(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "aipod")
	at := func() (string, error) { return dir, nil }

	_, err := sandboxConn(config.Config{}, at)
	if err == nil || !strings.Contains(err.Error(), "rysh login") || strings.Contains(err.Error(), "rysh.config.yaml") {
		t.Fatalf("no sign-in: err = %v, want one naming rysh login and no config file", err)
	}

	if err := productlogin.Save(dir, productlogin.Login{URL: "https://aipod.run", WorkspaceID: testWS, APIKey: "k1"}); err != nil {
		t.Fatal(err)
	}
	c, err := sandboxConn(config.Config{}, at)
	if err != nil || c.URL != "https://aipod.run" || c.APIKey != "k1" || c.WorkspaceID != testWS {
		t.Fatalf("from login: %+v, %v", c, err)
	}

	var cfg config.Config
	cfg.Upstream.URL, cfg.Upstream.APIKey, cfg.Upstream.Workspace = "https://example.test", "k2", "w2"
	c, err = sandboxConn(cfg, at)
	if err != nil || c.URL != "https://example.test" || c.APIKey != "k2" {
		t.Fatalf("project config should win: %+v, %v", c, err)
	}
}

// fakeCompanyLogin is a corpex sign-in whose approver named a company: the
// grant carries a one-time connect code, and claim records what it spent.
func fakeCompanyLogin(claimErr error, claims *[]string) loginDeps {
	d := fakeLoginDeps("key-secret", nil, nil)
	inner := d.device
	d.device = func(ctx context.Context, o upstream.DeviceLoginOpts) (upstream.DeviceGrant, error) {
		g, err := inner(ctx, o)
		g.CompanyConnectCode = "rcc_one-time-code"
		return g, err
	}
	d.claim = func(server, code string) (*connectClaim, error) {
		*claims = append(*claims, server+" "+code)
		if claimErr != nil {
			return nil, claimErr
		}
		c := &connectClaim{ServerURL: server, APIKey: "rysh_connect-key", WorkspaceID: testWS}
		c.Company.ID, c.Company.Name, c.Company.Slug, c.Company.FQDN = "c1", "Acme Ltd", "acme", "acme.corpex.cloud"
		return c, nil
	}
	return d
}

// corpex binding via login (sprint 0.2.36): when the approval named a
// company, login claims its connect code once, on the server it signed in to,
// and saves the company binding beside the sign-in; the screen names the
// company and shows neither the key nor the code.
func TestLoginBindsTheCompanyTheApprovalNamed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "corpex")
	var claims []string
	var out bytes.Buffer
	if err := loginWith(context.Background(), fakeCompanyLogin(nil, &claims), "https://corpex.cloud", dir, "box", &out); err != nil {
		t.Fatal(err)
	}
	if len(claims) != 1 || claims[0] != "https://corpex.cloud rcc_one-time-code" {
		t.Fatalf("claims = %q, want one claim of the code on https://corpex.cloud", claims)
	}
	if l, err := productlogin.Load(dir); err != nil || l.APIKey != "key-secret" {
		t.Fatalf("sign-in: err %v, key kept %v", err, l.APIKey == "key-secret")
	}
	c, err := productlogin.LoadCompany(dir)
	if err != nil {
		t.Fatalf("company binding: %v", err)
	}
	want := productlogin.Company{ID: "c1", Name: "Acme Ltd", Slug: "acme", FQDN: "acme.corpex.cloud",
		Server: "https://corpex.cloud", WorkspaceID: testWS, APIKey: "rysh_connect-key"}
	if c != want {
		t.Fatalf("company binding = %+v, want %+v", c, want)
	}
	s := out.String()
	if !strings.Contains(s, "Acme Ltd") {
		t.Errorf("output does not name the company:\n%s", s)
	}
	for _, secret := range []string{"rysh_connect-key", "rcc_one-time-code", "key-secret"} {
		if strings.Contains(s, secret) {
			t.Fatalf("output shows a credential:\n%s", s)
		}
	}
}

// An approval that named no company claims nothing and binds none.
func TestLoginWithoutACompanyCodeBindsNone(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "corpex")
	d := fakeLoginDeps("key-secret", nil, nil)
	d.claim = func(string, string) (*connectClaim, error) { t.Fatal("claim called with no code"); return nil, nil }
	if err := loginWith(context.Background(), d, "https://corpex.cloud", dir, "box", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if _, err := productlogin.LoadCompany(dir); !errors.Is(err, productlogin.ErrNone) {
		t.Fatalf("LoadCompany err = %v, want ErrNone", err)
	}
}

// A refused claim keeps the sign-in (the key works for everything else) and
// says the company was not bound; no binding is written.
func TestLoginCompanyClaimFailureKeepsTheSignIn(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "corpex")
	var claims []string
	err := loginWith(context.Background(), fakeCompanyLogin(errors.New("this code was already used"), &claims), "https://corpex.cloud", dir, "box", &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "company") || !strings.Contains(err.Error(), "not bound") ||
		!strings.Contains(err.Error(), "already used") {
		t.Fatalf("err = %v, want one saying the company was not bound, with the claim's reason", err)
	}
	if _, lerr := productlogin.Load(dir); lerr != nil {
		t.Fatalf("the sign-in was not kept: %v", lerr)
	}
	if _, cerr := productlogin.LoadCompany(dir); !errors.Is(cerr, productlogin.ErrNone) {
		t.Fatalf("LoadCompany err = %v, want ErrNone", cerr)
	}
}

// company commands: the directory's own binding wins; with none, the one the
// sign-in carries; with neither, the config is returned as it was (the caller
// says the directory is not bound).
func TestCompanyConfigFromLogin(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "corpex")
	at := func() (string, error) { return dir, nil }

	got, err := companyConfigFromLogin(config.Config{}, at)
	if err != nil || got.Company.Enabled() {
		t.Fatalf("no binding anywhere: err %v, bound %v", err, got.Company.Enabled())
	}
	if err := productlogin.SaveCompany(dir, productlogin.Company{ID: "c1", Name: "Acme Ltd", Slug: "acme", FQDN: "acme.corpex.cloud",
		Server: "https://corpex.cloud", WorkspaceID: testWS, APIKey: "rysh_connect-key"}); err != nil {
		t.Fatal(err)
	}
	got, err = companyConfigFromLogin(config.Config{}, at)
	if err != nil {
		t.Fatal(err)
	}
	if got.Company.ID != "c1" || got.Company.Server != "https://corpex.cloud" || got.Upstream.URL != "https://corpex.cloud" ||
		got.Upstream.APIKey != "rysh_connect-key" || got.Upstream.Workspace != testWS {
		t.Fatalf("from the sign-in: company %+v, upstream url %q workspace %q key ok %v",
			got.Company, got.Upstream.URL, got.Upstream.Workspace, got.Upstream.APIKey == "rysh_connect-key")
	}
	own := config.Config{}
	own.Company = config.CompanyConfig{ID: "c9", Server: "https://letchat.ai"}
	own.Upstream.APIKey = "rysh_own-key"
	got, err = companyConfigFromLogin(own, at)
	if err != nil || got.Company.ID != "c9" || got.Upstream.APIKey != "rysh_own-key" {
		t.Fatalf("the directory's own binding did not win: err %v company %q", err, got.Company.ID)
	}
}
