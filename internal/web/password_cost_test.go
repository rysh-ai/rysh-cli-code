// SPDX-License-Identifier: Apache-2.0

package web

import (
	"path/filepath"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// productPasswordCost is passwordCost as the product has it, read by TestMain
// before it lowers the cost for this package's tests.
var productPasswordCost int

// FLK-WEB-LOGIN-RACE: the product keeps bcrypt.DefaultCost for web passwords;
// only the tests hash at MinCost.
func TestProductPasswordCostIsDefault(t *testing.T) {
	if productPasswordCost != bcrypt.DefaultCost {
		t.Errorf("product password cost = %d, want bcrypt.DefaultCost %d", productPasswordCost, bcrypt.DefaultCost)
	}
}

// FLK-WEB-LOGIN-RACE: a password saved in a test hashes at the lowered cost,
// so a test login is cheap even under -race load.
func TestSavedPasswordUsesPasswordCost(t *testing.T) {
	c, err := saveCredentialsFile(filepath.Join(t.TempDir(), "web-credentials.json"), "halil", "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	cost, err := bcrypt.Cost([]byte(c.PasswordHash))
	if err != nil {
		t.Fatal(err)
	}
	if cost != passwordCost || cost != bcrypt.MinCost {
		t.Errorf("saved hash cost = %d, want passwordCost (MinCost %d in tests)", cost, bcrypt.MinCost)
	}
	if !c.Verify("halil", "s3cret") || c.Verify("halil", "wrong") {
		t.Error("a MinCost hash must still verify the right password only")
	}
}
