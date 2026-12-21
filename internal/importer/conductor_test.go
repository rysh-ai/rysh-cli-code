// SPDX-License-Identifier: Apache-2.0

package importer

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

const conductorRoot = fixtureHome + "/src/shop"

func conductorFixture(t *testing.T) ConductorInput {
	t.Helper()
	return ConductorInput{
		Root:      conductorRoot,
		Worktrees: readFixture(t, "conductor-worktrees.txt"),
		Settings:  readFixture(t, "conductor-settings.toml"),
	}
}

// conductorExport is the export line every pane of workspace ws gets.
func conductorExport(ws, wsPath string, port int) string {
	return "export CONDUCTOR_WORKSPACE_NAME='" + ws + "' CONDUCTOR_WORKSPACE_PATH=\"$HOME\"/'" + wsPath +
		"' CONDUCTOR_ROOT_PATH=\"$HOME\"/'src/shop' CONDUCTOR_DEFAULT_BRANCH='main' CONDUCTOR_IS_LOCAL=1 CONDUCTOR_PORT=" + strconv.Itoa(port)
}

// conductorEnv is conductorExport followed by a run script.
func conductorEnv(ws, wsPath string, port int) string {
	return conductorExport(ws, wsPath, port) + " && "
}

func TestParseConductor(t *testing.T) {
	p, err := ParseConductor(conductorFixture(t), fixtureHome)
	if err != nil {
		t.Fatal(err)
	}
	if p.Source != "conductor" || p.Name != "shop" {
		t.Errorf("source, name = %q, %q", p.Source, p.Name)
	}
	lane := func(ws, wsPath string, port int) string {
		dir := "$HOME/" + wsPath
		return "[" + dir + "|" + conductorExport(ws, wsPath, port) + ", " +
			dir + "|" + conductorEnv(ws, wsPath, port) + "pnpm dev --port $CONDUCTOR_PORT, " +
			dir + "/packages/ui|" + conductorEnv(ws, wsPath, port) + "pnpm storybook '--no-open' '--ci']"
	}
	// Lanes are sorted by workspace name; the main checkout, the prunable
	// oslo and the worktree outside Conductor's folders are not workspaces.
	assertShape(t, p, []string{"conductor shop: " + strings.Join([]string{
		lane("lima", "src/shop/.conductor/lima", 55100),
		lane("tokyo", "conductor/workspaces/shop/tokyo", 55110),
		lane("warsaw-v2", "conductor/workspaces/shop/warsaw-v2", 55120),
	}, " ")})
	var names []string
	for _, l := range p.Tabs[0].Lanes {
		names = append(names, l.Panes[0].Name, l.Panes[1].Name, l.Panes[2].Name)
	}
	want := []string{
		"lima (old-lima)", "lima run dev", "lima run storybook",
		"tokyo (agent/tokyo)", "tokyo run dev", "tokyo run storybook",
		"warsaw-v2 (detached)", "warsaw-v2 run dev", "warsaw-v2 run storybook",
	}
	if strings.Join(names, "|") != strings.Join(want, "|") {
		t.Errorf("pane names = %q, want %q", names, want)
	}
	for _, sub := range []string{
		`setup script "pnpm install" was not run`,
		`archive script "./script/workspace-archive.sh" was not imported`,
		`run scripts hidden in Conductor get no pane: "deploy"`,
		`run scripts for cloud workspaces only get no pane: "cloudonly"`,
		`oslo`,
		`CONDUCTOR_PORT`,
	} {
		if !hasNote(p, sub) {
			t.Errorf("no note with %q; notes = %q", sub, p.Notes)
		}
	}
	if strings.Contains(strings.Join(p.Inputs, " "), fixtureHome) {
		t.Errorf("inputs must show $HOME paths: %q", p.Inputs)
	}
}

func TestParseConductor_LegacyJSONNonconcurrent(t *testing.T) {
	in := conductorFixture(t)
	in.Settings = nil
	in.ConductorJSON = readFixture(t, "conductor.json")
	p, err := ParseConductor(in, fixtureHome)
	if err != nil {
		t.Fatal(err)
	}
	// nonconcurrent: the workspaces share one resource, so no run pane starts
	// on its own; the run panes only set the CONDUCTOR_* variables (CM-2), and
	// a note gives the command.
	dir := "$HOME/conductor/workspaces/shop/tokyo"
	env := conductorExport("tokyo", "conductor/workspaces/shop/tokyo", 55110)
	if got := shape(p)[0]; !strings.Contains(got, "["+dir+"|"+env+", "+dir+"|"+env+"]") {
		t.Errorf("tokyo lane = %s", got)
	}
	if !hasNote(p, "nonconcurrent") || !hasNote(p, "npm run dev -- --port $CONDUCTOR_PORT") || !hasNote(p, `setup script "npm ci"`) {
		t.Errorf("notes = %q", p.Notes)
	}
}

func TestParseConductor_SettingsWinOverJSONAndLocalWinsOverShared(t *testing.T) {
	in := conductorFixture(t)
	in.ConductorJSON = readFixture(t, "conductor.json")
	in.SettingsLocal = []byte("[scripts]\nrun = \"make serve\"\n")
	p, err := ParseConductor(in, fixtureHome)
	if err != nil {
		t.Fatal(err)
	}
	lane := p.Tabs[0].Lanes[0]
	if len(lane.Panes) != 2 || !strings.HasSuffix(lane.Panes[1].Command, " && make serve") || lane.Panes[1].Name != "lima run run" {
		t.Errorf("the local run must replace the shared ones: %+v", lane.Panes)
	}
	if !hasNote(p, "conductor.json was ignored") {
		t.Errorf("notes = %q", p.Notes)
	}
	// setup from the shared file survives a local file that does not set it.
	if !hasNote(p, `setup script "pnpm install"`) {
		t.Errorf("notes = %q", p.Notes)
	}
}

func TestParseConductor_NoScriptsAndWorkspacesDir(t *testing.T) {
	in := ConductorInput{Root: conductorRoot, Worktrees: readFixture(t, "conductor-worktrees.txt"), WorkspacesDir: fixtureHome + "/other-worktrees"}
	p, err := ParseConductor(in, fixtureHome)
	if err != nil {
		t.Fatal(err)
	}
	// --workspaces replaces the default folders: only shop-hotfix is there.
	assertShape(t, p, []string{"conductor shop: [$HOME/other-worktrees/shop-hotfix|export CONDUCTOR_WORKSPACE_NAME='shop-hotfix' CONDUCTOR_WORKSPACE_PATH=\"$HOME\"/'other-worktrees/shop-hotfix' CONDUCTOR_ROOT_PATH=\"$HOME\"/'src/shop' CONDUCTOR_DEFAULT_BRANCH='main' CONDUCTOR_IS_LOCAL=1 CONDUCTOR_PORT=55100]"})
}

func TestParseConductor_Errors(t *testing.T) {
	none := []byte("worktree /fixture-home/src/shop\nHEAD 1111111111111111111111111111111111111111\nbranch refs/heads/main\n\n")
	if _, err := ParseConductor(ConductorInput{Root: conductorRoot, Worktrees: none}, fixtureHome); err == nil ||
		!strings.Contains(err.Error(), "--workspaces") || !strings.Contains(err.Error(), "$HOME/conductor/workspaces") {
		t.Errorf("no workspaces must name where it looked and --workspaces, got %v", err)
	}
	in := conductorFixture(t)
	in.Settings = []byte("[scripts\n")
	if _, err := ParseConductor(in, fixtureHome); err == nil || !strings.Contains(err.Error(), "settings.toml") {
		t.Errorf("bad TOML must name the file, got %v", err)
	}
	in = conductorFixture(t)
	in.Settings, in.ConductorJSON = nil, []byte("{")
	if _, err := ParseConductor(in, fixtureHome); err == nil || !strings.Contains(err.Error(), "conductor.json") {
		t.Errorf("bad JSON must name the file, got %v", err)
	}
	in = conductorFixture(t)
	in.Settings = []byte("[scripts.run.x]\nargs = [\"a\"]\n")
	if _, err := ParseConductor(in, fixtureHome); err == nil || !strings.Contains(err.Error(), `"x"`) {
		t.Errorf("a run script with no command must be an error naming it, got %v", err)
	}
}

func TestConductorPreviewGolden(t *testing.T) {
	p, err := ParseConductor(conductorFixture(t), fixtureHome)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "conductor.preview.txt", []byte(p.Text()))
	golden(t, "conductor.rysh", []byte(Script(p)))
}

// --- S1 CI polish (0.2.20, branch-only pre-work) ---------------------------

// porcelainFor lists the main checkout and one worktree per path.
func porcelainFor(paths ...string) []byte {
	var b strings.Builder
	b.WriteString("worktree " + conductorRoot + "\nHEAD 1111111111111111111111111111111111111111\nbranch refs/heads/main\n\n")
	for i, p := range paths {
		b.WriteString("worktree " + p + "\nHEAD 2222222222222222222222222222222222222222\nbranch refs/heads/b" + strconv.Itoa(i) + "\n\n")
	}
	return []byte(b.String())
}

func TestParseConductor_ManyWorkspacesSplitAcrossTabs(t *testing.T) {
	var paths []string
	for i := 0; i < 9; i++ {
		paths = append(paths, fixtureHome+"/conductor/workspaces/shop/ws"+strconv.Itoa(i))
	}
	p, err := ParseConductor(ConductorInput{Root: conductorRoot, Worktrees: porcelainFor(paths...)}, fixtureHome)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Tabs) != 2 || p.Tabs[0].Name != "conductor shop" || p.Tabs[1].Name != "conductor shop (2)" ||
		len(p.Tabs[0].Lanes) != conductorLanesPerTab || len(p.Tabs[1].Lanes) != 9-conductorLanesPerTab {
		t.Fatalf("tabs = %q", shape(p))
	}
	if !hasNote(p, "9 workspaces") {
		t.Errorf("notes = %q", p.Notes)
	}
}

func TestParseConductor_SameNameInBothFolders(t *testing.T) {
	p, err := ParseConductor(ConductorInput{Root: conductorRoot, Worktrees: porcelainFor(
		fixtureHome+"/conductor/workspaces/shop/tokyo",
		conductorRoot+"/.conductor/tokyo",
	)}, fixtureHome)
	if err != nil {
		t.Fatal(err)
	}
	lanes := p.Tabs[0].Lanes
	if len(lanes) != 2 || lanes[0].Panes[0].Name != "tokyo (b0)" || lanes[1].Panes[0].Name != "tokyo (legacy) (b1)" {
		t.Errorf("a legacy workspace with a taken name must be told apart: %q, %q", lanes[0].Panes[0].Name, lanes[len(lanes)-1].Panes[0].Name)
	}
}

func TestParseConductor_RunCwdMustStayInTheWorkspace(t *testing.T) {
	in := ConductorInput{Root: conductorRoot, Worktrees: porcelainFor(fixtureHome + "/conductor/workspaces/shop/oslo"),
		Settings: []byte("[scripts.run.up]\ncommand = \"make up\"\noptions = { cwd = \"../../../etc\" }\n[scripts.run.abs]\ncommand = \"make abs\"\noptions = { cwd = \"/tmp\" }\n[scripts.run.ok]\ncommand = \"make ok\"\noptions = { cwd = \"./web/../api\" }\n")}
	p, err := ParseConductor(in, fixtureHome)
	if err != nil {
		t.Fatal(err)
	}
	ws := "$HOME/conductor/workspaces/shop/oslo"
	want := map[string]string{"oslo run up": ws, "oslo run abs": ws, "oslo run ok": ws + "/api"}
	for _, pane := range p.Tabs[0].Lanes[0].Panes[1:] {
		if pane.Cwd != want[pane.Name] {
			t.Errorf("%s: cwd %q, want %q", pane.Name, pane.Cwd, want[pane.Name])
		}
	}
	if !hasNote(p, `run script "up": options.cwd "../../../etc" is outside the workspace`) || !hasNote(p, `run script "abs": options.cwd "/tmp" is outside the workspace`) {
		t.Errorf("notes = %q", p.Notes)
	}
}

func TestParseConductor_QuotesAndSpacesInPaths(t *testing.T) {
	ws := fixtureHome + "/conductor/workspaces/shop/it's a $test"
	in := ConductorInput{Root: conductorRoot, Worktrees: porcelainFor(ws), Settings: []byte("[scripts]\nrun = \"npm start\"\n")}
	p, err := ParseConductor(in, fixtureHome)
	if err != nil {
		t.Fatal(err)
	}
	// The pane shell gets the path single-quoted ($ not expanded, ' escaped)...
	shell := paneStartText(p.Tabs[0].Lanes[0].Panes[0])
	if want := `cd -- "$HOME"/'conductor/workspaces/shop/it'\''s a $test' && export CONDUCTOR_WORKSPACE_NAME='it'\''s a $test' `; !strings.HasPrefix(shell, want) {
		t.Errorf("pane text = %s\nwant         %s", shell, want)
	}
	// ...and the script's own single-quoted assignment hands bash that text
	// back unchanged (checked by bash itself).
	wintest.NeedTool(t, "bash") // G10: the Windows host has no bash; a stated skip, never a pass
	for _, pane := range p.Tabs[0].Lanes[0].Panes {
		text := paneStartText(pane)
		out, err := exec.Command("bash", "-c", "c="+shellQuote(text)+"; printf %s \"$c\"").Output()
		if err != nil || string(out) != text {
			t.Errorf("bash round trip: %v\n got  %s\n want %s", err, out, text)
		}
	}
	if strings.Contains(p.Tabs[0].Lanes[0].Panes[1].Command, `CONDUCTOR_WORKSPACE_NAME=it's`) {
		t.Error("the workspace name must be quoted in the export")
	}
}

// --- Conductor transition fixes (11-25): found importing real repositories --

// A run script that reads CONDUCTOR_PORT inside a file of its own (lawn's
// scripts/dev.sh, chatto's mise.toml) must still get the workspace's port:
// Conductor sets it for every workspace, not only when the command names it.
// Without it, two workspaces fall back to one default port and the second
// dies on EADDRINUSE.
func TestParseConductor_PortForEveryWorkspaceAndPane(t *testing.T) {
	in := ConductorInput{Root: conductorRoot, Worktrees: porcelainFor(
		fixtureHome+"/conductor/workspaces/shop/paris",
		fixtureHome+"/conductor/workspaces/shop/tokyo",
	), Settings: []byte("[scripts]\nrun = \"bash scripts/dev.sh\"\n")}
	p, err := ParseConductor(in, fixtureHome)
	if err != nil {
		t.Fatal(err)
	}
	for i, lane := range p.Tabs[0].Lanes {
		port := "CONDUCTOR_PORT=" + strconv.Itoa(conductorPortBase+10*i)
		for _, pane := range lane.Panes {
			if !strings.Contains(pane.Command, port) {
				t.Errorf("pane %q: %q has no %s", pane.Name, pane.Command, port)
			}
		}
	}
	if got := p.Tabs[0].Lanes[1].Panes[1].Command; !strings.HasSuffix(got, " && bash scripts/dev.sh") {
		t.Errorf("run pane = %q", got)
	}
	// Conductor's workspace terminals have the variables too, not only its
	// scripts: the shell pane exports them.
	if got := p.Tabs[0].Lanes[0].Panes[0].Command; !strings.HasPrefix(got, "export CONDUCTOR_WORKSPACE_NAME='paris'") {
		t.Errorf("shell pane = %q", got)
	}
}

func TestParseConductor_DefaultBranch(t *testing.T) {
	in := ConductorInput{Root: conductorRoot, Worktrees: porcelainFor(fixtureHome + "/conductor/workspaces/shop/paris")}
	p, err := ParseConductor(in, fixtureHome)
	if err != nil {
		t.Fatal(err)
	}
	// No origin HEAD known: the main checkout's branch.
	if got := p.Tabs[0].Lanes[0].Panes[0].Command; !strings.Contains(got, "CONDUCTOR_DEFAULT_BRANCH='main'") {
		t.Errorf("shell pane = %q", got)
	}
	in.DefaultBranch = "trunk"
	if p, err = ParseConductor(in, fixtureHome); err != nil {
		t.Fatal(err)
	}
	if got := p.Tabs[0].Lanes[0].Panes[0].Command; !strings.Contains(got, "CONDUCTOR_DEFAULT_BRANCH='trunk'") {
		t.Errorf("shell pane = %q", got)
	}
}

// Every Conductor setting is either imported or named in the preview; none
// is dropped without a word. Environment variables come by NAME only.
func TestParseConductor_EverySettingIsImportedOrNamed(t *testing.T) {
	settings := `"$schema" = "https://conductor.build/schemas/settings.repo.schema.json"
environment_variable_files = [".env.local"]
enterprise_data_privacy = true

[[preview_urls]]
name = "App"
url = "http://app.ws$CONDUCTOR_PORT.localhost:$CONDUCTOR_PORT"

[[preview_urls]]
name = "Mail"
url = "http://localhost:$((CONDUCTOR_PORT + 9))/inbox"

[environment_variables]
SHARED_FLAG = "placeholder-value-1"

[environment_variables.local]
LOCAL_TOKEN = "placeholder-value-2"

[environment_variables.cloud]
CLOUD_ONLY = "placeholder-value-3"

[git]
branch_prefix = "me/"

[prompts]
general = "placeholder-value-4"

[scripts]
run = "mise dev"
`
	in := ConductorInput{Root: conductorRoot, Worktrees: porcelainFor(
		fixtureHome+"/conductor/workspaces/shop/paris",
		fixtureHome+"/conductor/workspaces/shop/tokyo",
	), Settings: []byte(settings)}
	p, err := ParseConductor(in, fixtureHome)
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{
		`preview URL "App"`, "paris http://app.ws55100.localhost:55100", "tokyo http://app.ws55110.localhost:55110",
		`preview URL "Mail"`, "paris http://localhost:55109/inbox", "tokyo http://localhost:55119/inbox",
		"CLOUD_ONLY", ".env.local", "enterprise_data_privacy", "git", "prompts", "AGENTS.md",
	} {
		if !hasNote(p, sub) {
			t.Errorf("no note with %q; notes = %q", sub, p.Notes)
		}
	}
	var names []string
	for _, s := range p.Secrets {
		names = append(names, s.Name)
	}
	if strings.Join(names, ",") != "LOCAL_TOKEN,SHARED_FLAG" {
		t.Errorf("secrets = %q, want LOCAL_TOKEN,SHARED_FLAG", names)
	}
	js, err := p.JSON()
	if err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{p.Text(), string(js), Script(p)} {
		if strings.Contains(out, "placeholder-value") {
			t.Fatal("a Conductor setting's value reached the preview, the JSON or the script")
		}
	}
}

// Conductor reads ~/.conductor/settings.toml under the repository's files and
// an organization's settings.managed.toml over everything.
func TestParseConductor_UserAndManagedLayers(t *testing.T) {
	in := ConductorInput{Root: conductorRoot, Worktrees: porcelainFor(fixtureHome + "/conductor/workspaces/shop/paris"),
		UserSettings:    []byte("[scripts]\nsetup = \"make deps\"\nrun = \"make serve\"\n"),
		Settings:        []byte("[scripts]\nsetup = \"pnpm install\"\n"),
		ManagedSettings: []byte("[scripts]\nrun_mode = \"nonconcurrent\"\n"),
	}
	p, err := ParseConductor(in, fixtureHome)
	if err != nil {
		t.Fatal(err)
	}
	lane := p.Tabs[0].Lanes[0]
	if len(lane.Panes) != 2 || strings.Contains(lane.Panes[1].Command, "make serve") {
		t.Errorf("the user's run must apply, held back by the managed nonconcurrent mode: %+v", lane.Panes)
	}
	if !hasNote(p, `setup script "pnpm install"`) || !hasNote(p, "make serve") || !hasNote(p, "nonconcurrent") {
		t.Errorf("notes = %q", p.Notes)
	}
	inputs := strings.Join(p.Inputs, " | ")
	if !strings.Contains(inputs, "$HOME/.conductor/settings.toml") || !strings.Contains(inputs, "$HOME/.conductor/settings.managed.toml") {
		t.Errorf("inputs = %q", inputs)
	}
}

func TestParseConductor_NoSettingsSaysWhereTheyWent(t *testing.T) {
	in := ConductorInput{Root: conductorRoot, Worktrees: porcelainFor(fixtureHome + "/conductor/workspaces/shop/paris")}
	p, err := ParseConductor(in, fixtureHome)
	if err != nil {
		t.Fatal(err)
	}
	if !hasNote(p, "no Conductor settings file was found") || !hasNote(p, "0.95") {
		t.Errorf("notes = %q", p.Notes)
	}
}

// sales-ch-conductor G1: Conductor's own prompt tells its agents not to write
// .conductor/settings.toml, since current Conductor does not read it. Both
// preview notes say so, and say the file is only for rysh to import.
func TestParseConductor_SettingsFileNoteSaysConductorNoLongerReadsIt(t *testing.T) {
	none := ConductorInput{Root: conductorRoot, Worktrees: porcelainFor(fixtureHome + "/conductor/workspaces/shop/paris")}
	some := none
	some.Settings = readFixture(t, "conductor-settings.toml")
	for name, in := range map[string]ConductorInput{"no settings": none, "settings": some} {
		p, err := ParseConductor(in, fixtureHome)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !hasNote(p, "Conductor no longer reads") || !hasNote(p, "only for rysh to import") || !hasNote(p, "by hand") {
			t.Errorf("%s: notes = %q", name, p.Notes)
		}
		for _, n := range p.Notes {
			if strings.Contains(n, "ask an agent in a Conductor workspace to write") || strings.Contains(n, "ask an agent in one of the Conductor workspaces to write") {
				t.Errorf("%s: note still asks an agent to write the file as if Conductor reads it: %q", name, n)
			}
		}
	}
}
