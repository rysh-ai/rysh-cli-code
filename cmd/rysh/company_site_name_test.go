// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/company"
)

// Corpex login company (sprint 0.2.36): a company bound by `corpex login` talks
// to the product host (dev.corpex.cloud), so the owner-facing hints name that
// host and the MCP servers carry the product's name, never rysh. The fixed
// clause the desktop app parses keeps its exact shape.

func TestCompanySiteNameIsTheServerHost(t *testing.T) {
	for in, want := range map[string]string{
		"https://dev.corpex.cloud":   "dev.corpex.cloud",
		"https://corpex.cloud/":      "corpex.cloud",
		"https://dev.rysh.ai":        "dev.rysh.ai",
		"https://aipod.run:443/base": "aipod.run",
		"":                           "rysh.ai",
		"not a url":                  "rysh.ai",
	} {
		if got := companySiteName(in); got != want {
			t.Errorf("companySiteName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCompanyWriteMissingTickNamesTheCompanySite(t *testing.T) {
	w := &fakeWriter{}
	tools := newCompanyWriteTools(w, "co-1")
	tools.site = "dev.corpex.cloud"
	text, isErr := tools.call(context.Background(), "company_order_status",
		json.RawMessage(`{"order_id":"00000000-0000-4000-8000-0000000000c1","status":"ready"}`))
	if !isErr || len(w.writes) != 0 {
		t.Fatalf("no tick: isErr=%v writes=%v %s", isErr, w.writes, text)
	}
	if !strings.Contains(text, "Overview on dev.corpex.cloud.") || strings.Contains(text, "rysh") {
		t.Errorf("hint does not name the company's host: %s", text)
	}
	if !strings.Contains(text, "missing permission order.status (allow it at /ai-native-company/co-1/overview#connected-devices)") {
		t.Errorf("the app's fixed clause changed: %s", text)
	}
}

func TestCompanyBooksNotEnabledNamesTheCompanySite(t *testing.T) {
	tools, _ := booksTools(t, &fakeBooks{err: company.ErrBooksNotEnabled})
	tools.site = "dev.corpex.cloud"
	text, isErr := tools.call(context.Background(), "company_ledger", nil)
	if !isErr || !strings.Contains(text, "services on dev.corpex.cloud") || strings.Contains(text, "rysh") {
		t.Errorf("not_enabled hint does not name the company's host: isErr=%v %s", isErr, text)
	}
}

func TestCompanyMCPServerNamesTheProgram(t *testing.T) {
	for _, c := range []struct {
		prog  string
		write bool
		want  string
	}{
		{"corpex", false, "corpex-company"},
		{"corpex", true, "corpex-company-write"},
		{"rysh", false, "rysh-company"},
		{"ry", true, "ry-company-write"},
	} {
		if got := companyServerName(c.prog, c.write); got != c.want {
			t.Errorf("companyServerName(%q, %v) = %q, want %q", c.prog, c.write, got, c.want)
		}
	}
}

func TestCompanyToolDescriptionsNameNoProduct(t *testing.T) {
	for _, specs := range [][]companyToolSpec{companyToolSpecs, companyWriteToolSpecs} {
		for _, s := range specs {
			if strings.Contains(strings.ToLower(s.Description), "rysh") {
				t.Errorf("%s description names rysh: %s", s.Name, s.Description)
			}
		}
	}
}
