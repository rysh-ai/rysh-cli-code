// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/productlogin"
)

func saveOldCompany(t *testing.T, dir string) {
	t.Helper()
	old := productlogin.Company{ID: "c0", Name: "Old Co", Slug: "old", FQDN: "old.corpex.cloud", Server: "https://corpex.cloud",
		WorkspaceID: testWS, APIKey: "rysh_old-connect-key"}
	if err := productlogin.SaveCompany(dir, old); err != nil {
		t.Fatal(err)
	}
}

// A sign-in whose approval named no company leaves no older binding behind:
// company commands would otherwise keep talking to the company of an earlier
// sign-in (dev e2e note 2026-12-22). The screen names the company dropped and
// never its key.
func TestLoginWithoutACompanyDropsTheOlderBinding(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "corpex")
	saveOldCompany(t, dir)
	var out bytes.Buffer
	if err := loginWith(context.Background(), fakeLoginDeps("key-secret", nil, nil), "https://corpex.cloud", dir, "box", &out); err != nil {
		t.Fatal(err)
	}
	if _, err := productlogin.LoadCompany(dir); !errors.Is(err, productlogin.ErrNone) {
		t.Fatalf("LoadCompany err = %v, want ErrNone (older binding dropped)", err)
	}
	s := out.String()
	if !strings.Contains(s, "Old Co") || strings.Contains(s, "rysh_old-connect-key") {
		t.Fatalf("output must name the dropped company and not its key:\n%s", s)
	}
}

// A refused claim keeps the sign-in but no older binding either.
func TestLoginClaimFailureDropsTheOlderBinding(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "corpex")
	saveOldCompany(t, dir)
	var claims []string
	err := loginWith(context.Background(), fakeCompanyLogin(errors.New("this code was already used"), &claims), "https://corpex.cloud", dir, "box", &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "not bound") {
		t.Fatalf("err = %v, want not bound", err)
	}
	if _, cerr := productlogin.LoadCompany(dir); !errors.Is(cerr, productlogin.ErrNone) {
		t.Fatalf("LoadCompany err = %v, want ErrNone (older binding dropped)", cerr)
	}
}

// A sign-in that binds a company replaces the older one.
func TestLoginWithACompanyReplacesTheOlderBinding(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "corpex")
	saveOldCompany(t, dir)
	var claims []string
	if err := loginWith(context.Background(), fakeCompanyLogin(nil, &claims), "https://corpex.cloud", dir, "box", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	c, err := productlogin.LoadCompany(dir)
	if err != nil || c.ID != "c1" || c.APIKey != "rysh_connect-key" {
		t.Fatalf("binding = id %q err %v, want the new company c1 with its key", c.ID, err)
	}
}
