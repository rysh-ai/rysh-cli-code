// SPDX-License-Identifier: Apache-2.0

package proxy

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestBudgetFailClosed(t *testing.T) {
	failing := func(string, interface{}, time.Duration) (interface{}, error) { return nil, errors.New("ledger down") }
	open := &budgetChecker{request: failing, cache: map[string]budgetEntry{}, now: time.Now}
	if ok, _ := open.check("p1", ""); !ok {
		t.Error("default must stay fail-open")
	}
	closed := &budgetChecker{request: failing, cache: map[string]budgetEntry{}, now: time.Now}
	closed.failClosed.Store(true)
	ok, r := closed.check("p1", "")
	if ok || r.Scope != budgetScopeUnchecked {
		t.Fatalf("fail-closed allowed: %v %+v", ok, r)
	}
	if m := budgetMessage(r); !strings.Contains(m, "could not be checked") || !strings.Contains(m, "budget_fail_closed") {
		t.Errorf("message = %q", m)
	}
	// No ledger wired at all is the same unknown: refused when fail-closed.
	unwired := &budgetChecker{cache: map[string]budgetEntry{}, now: time.Now}
	unwired.failClosed.Store(true)
	if ok, _ := unwired.check("p1", ""); ok {
		t.Error("an unwired ledger was allowed under fail-closed")
	}
	if ok, _ := (&budgetChecker{cache: map[string]budgetEntry{}, now: time.Now}).check("p1", ""); !ok {
		t.Error("an unwired ledger must stay allowed by default")
	}
}
