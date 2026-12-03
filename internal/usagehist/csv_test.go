// SPDX-License-Identifier: Apache-2.0

package usagehist

import (
	"bytes"
	"encoding/csv"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

var csvRows = []Row{
	{Day: "2026-11-21", Harness: HarnessClaude, Model: "claude-opus-4-8", Workspace: "/w/a", In: 10, Out: 20, CacheRead: 30, CacheWrite: 40, Replies: 2, CostMicroUSD: 1_234_567, CostKnown: true},
	{Day: "2026-11-21", Harness: HarnessCodex, Model: "other", Workspace: "/w/=cmd", In: 1, Out: 2, Replies: 1},
}

func TestTheCSVHeaderIsFixed(t *testing.T) {
	var b bytes.Buffer
	if err := WriteCSV(&b, csvRows); err != nil {
		t.Fatal(err)
	}
	recs, err := csv.NewReader(&b).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	want := "day,harness,model,workspace,in_tokens,out_tokens,cache_read,cache_write,replies,list_cost_usd,cost_known"
	if got := strings.Join(recs[0], ","); got != want {
		t.Fatalf("header = %q, want %q", got, want)
	}
	if got := strings.Join(recs[1], ","); got != "2026-11-21,claude,claude-opus-4-8,a,10,20,30,40,2,1.234567,true" {
		t.Fatalf("row = %q", got)
	}
}

func TestTheCSVWorkspaceIsTheBasenameOnly(t *testing.T) {
	var b bytes.Buffer
	if err := WriteCSV(&b, csvRows); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "/w/") {
		t.Fatalf("a full workspace path reached the CSV:\n%s", b.String())
	}
}

func TestTheCSVFormulaGuardHolds(t *testing.T) {
	var b bytes.Buffer
	if err := WriteCSV(&b, csvRows); err != nil {
		t.Fatal(err)
	}
	recs, _ := csv.NewReader(&b).ReadAll()
	if got := recs[2][3]; got != "'=cmd" {
		t.Fatalf("workspace cell = %q, want the guarded '=cmd", got)
	}
}

func TestTheCSVFileIsPrivateAndNeverOverwritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.csv")
	if err := WriteCSVFile(path, csvRows); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v, want 0600", fi.Mode().Perm())
		}
	}
	before, _ := os.ReadFile(path)
	err := WriteCSVFile(path, nil)
	if !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second write err = %v, want it refused as existing", err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("an existing CSV was changed")
	}
}

func TestGroupFoldsRowsByTheChosenKey(t *testing.T) {
	rows := []Row{
		{Day: "2026-11-20", Harness: HarnessClaude, Model: "m1", Workspace: "/w/a", In: 1, Replies: 1, CostMicroUSD: 10, CostKnown: true},
		{Day: "2026-11-21", Harness: HarnessClaude, Model: "m1", Workspace: "/w/b", In: 2, Replies: 1, CostMicroUSD: 20, CostKnown: true},
		{Day: "2026-11-21", Harness: HarnessCodex, Model: "m2", Workspace: "/w/a", In: 4, Replies: 1},
	}
	byModel, err := Group(rows, "model")
	if err != nil {
		t.Fatal(err)
	}
	if len(byModel) != 2 || byModel[0].Model != "m1" || byModel[0].In != 3 || byModel[0].CostMicroUSD != 30 || !byModel[0].CostKnown {
		t.Fatalf("by model = %+v", byModel)
	}
	if byModel[1].CostKnown {
		t.Fatal("a group with an unpriced model reads as fully priced")
	}
	byWS, _ := Group(rows, "workspace")
	if len(byWS) != 2 || byWS[0].Workspace != "/w/a" || byWS[0].In != 5 {
		t.Fatalf("by workspace = %+v", byWS)
	}
	byDay, _ := Group(rows, "day")
	if len(byDay) != 2 || byDay[1].Day != "2026-11-21" || byDay[1].In != 6 || byDay[1].Replies != 2 {
		t.Fatalf("by day = %+v", byDay)
	}
	if _, err := Group(rows, "member"); err == nil {
		t.Fatal("an unknown grouping was accepted")
	}
}
