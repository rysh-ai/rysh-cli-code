// SPDX-License-Identifier: Apache-2.0

package productlogin

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A new sign-in drops the older company binding: RemoveCompany takes both
// files away (LoadCompany is ErrNone after), says it removed one, and on a
// directory with none says so and fails nothing.
func TestRemoveCompanyDropsTheBinding(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "corpex")
	in := Company{ID: "c1", Name: "Acme Ltd", Slug: "acme", FQDN: "acme.corpex.cloud", Server: "https://corpex.cloud",
		WorkspaceID: "11111111-2222-3333-4444-555555555555", APIKey: "rysh_connect-key"}
	if err := SaveCompany(dir, in); err != nil {
		t.Fatal(err)
	}
	removed, err := RemoveCompany(dir)
	if err != nil || !removed {
		t.Fatalf("RemoveCompany = %v, %v; want true, nil", removed, err)
	}
	if _, err := LoadCompany(dir); !errors.Is(err, ErrNone) {
		t.Fatalf("LoadCompany after remove err = %v, want ErrNone", err)
	}
	for _, f := range []string{"company.yaml", "company_key"} {
		if _, err := os.Lstat(filepath.Join(dir, f)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still there (err %v)", f, err)
		}
	}
	removed, err = RemoveCompany(dir)
	if err != nil || removed {
		t.Fatalf("RemoveCompany on none = %v, %v; want false, nil", removed, err)
	}
}
