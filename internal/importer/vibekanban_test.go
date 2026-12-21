// SPDX-License-Identifier: Apache-2.0

package importer

import (
	"strings"
	"testing"
)

// IMPORT-PACK (sprint 0.2.26, design 065 §vibe-kanban). RED first: written
// before vibekanban.go. The input is what `sqlite3 -readonly -json db.sqlite
// VibeKanbanQuery` prints for Vibe Kanban's tasks table (schema at
// BloopAI/vibe-kanban crates/db/migrations, last migration 20260317120000).

func TestVibeKanbanTasksToTaskboardPlan(t *testing.T) {
	p, err := ParseVibeKanban(readFixture(t, "vibe-kanban-rows.json"), "db.sqlite", "shop")
	if err != nil {
		t.Fatal(err)
	}
	if p.Source != "vibe-kanban" || p.Name != "shop" {
		t.Errorf("source/name = %q/%q", p.Source, p.Name)
	}
	// todo, inprogress and inreview become open board tasks; done and
	// cancelled are counted in a note, not imported; the blog project is not
	// this project.
	var titles []string
	for _, k := range p.Tasks {
		titles = append(titles, k.Title)
	}
	if len(p.Tasks) != 3 || p.Tasks[0].Title != "Fix checkout total" || p.Tasks[2].Title != "Review PR 12" {
		t.Fatalf("tasks = %q", titles)
	}
	if p.Tasks[1].Status != "inprogress" || p.Tasks[2].Status != "inreview" {
		t.Errorf("status kept for the preview: %+v", p.Tasks)
	}
	if !strings.Contains(strings.Join(p.Notes, "\n"), "not imported: 1 done, 1 cancelled") {
		t.Errorf("notes = %q", p.Notes)
	}
	ch := p.Changes("")
	if len(ch) != 1 || ch[0].Path != ".rysh/imports/vibe-kanban-shop.rysh" {
		t.Fatalf("changes = %+v", ch)
	}
	s := string(ch[0].Data)
	if strings.Count(s, "##task add ") != 3 {
		t.Errorf("want 3 ##task add lines:\n%s", s)
	}
	// Imported text is never on a ## line: it is a single-quoted assignment
	// the ## line names by variable (the layout script rule).
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "##") && (strings.Contains(line, "checkout") || strings.Contains(line, "Rounding")) {
			t.Errorf("imported text on a ## line: %q", line)
		}
	}
}

func TestVibeKanbanTitleCannotCarryFlagsBodyOrMentions(t *testing.T) {
	p, err := ParseVibeKanban(readFixture(t, "vibe-kanban-rows.json"), "db.sqlite", "shop")
	if err != nil {
		t.Fatal(err)
	}
	got := p.Tasks[1].Title
	// ##task add splits title from body at " -- ", reads --repo as a flag and
	// pings every @name: none of that may come from imported text.
	for _, bad := range []string{" -- ", "--repo", "@"} {
		if strings.Contains(got, bad) {
			t.Errorf("title %q still has %q", got, bad)
		}
	}
	if !strings.Contains(got, "Add dark mode") {
		t.Errorf("title lost its words: %q", got)
	}
	for _, k := range p.Tasks {
		if strings.ContainsAny(k.Title, "\n\r") || strings.Contains(k.Body, "@") {
			t.Errorf("title must be one line and body mention-free: %+v", k)
		}
	}
}

func TestVibeKanbanAllProjectsWhenNoneNamed(t *testing.T) {
	p, err := ParseVibeKanban(readFixture(t, "vibe-kanban-rows.json"), "db.sqlite", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Tasks) != 4 || p.Changes("")[0].Path != ".rysh/imports/vibe-kanban.rysh" {
		t.Errorf("tasks=%d changes=%+v", len(p.Tasks), p.Changes(""))
	}
}

func TestVibeKanbanRefusesUnknownShape(t *testing.T) {
	if _, err := ParseVibeKanban(readFixture(t, "vibe-kanban-unknown-status.json"), "db.sqlite", ""); err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Errorf("an unknown status must refuse and name it, got %v", err)
	}
	if _, err := ParseVibeKanban([]byte(`[{"project":"x","status":"todo"}]`), "db.sqlite", ""); err == nil {
		t.Error("a row without a title must refuse (schema changed)")
	}
	if _, err := ParseVibeKanban([]byte(`{"not":"rows"}`), "db.sqlite", ""); err == nil {
		t.Error("non-array input must refuse")
	}
}

func TestVibeKanbanNamedProjectMissing(t *testing.T) {
	if _, err := ParseVibeKanban(readFixture(t, "vibe-kanban-rows.json"), "db.sqlite", "nope"); err == nil || !strings.Contains(err.Error(), "shop") {
		t.Errorf("an unknown --project must list the projects found, got %v", err)
	}
}

// security-lead 15487 LOW-2: format characters (bidi overrides, zero-width)
// and control characters are dropped from imported task text. The runes are
// built from code points so the source holds none of them.
func TestVibeKanbanDropsFormatAndControlRunes(t *testing.T) {
	rlo, zwsp, esc := string(rune(0x202e)), string(rune(0x200b)), string(rune(0x1b))
	got := taskText("Fix"+zwsp+" checkout"+rlo+" total"+esc+"[31m", taskTitleMax)
	if got != "Fix checkout total[31m" {
		t.Errorf("taskText = %q", got)
	}
}
