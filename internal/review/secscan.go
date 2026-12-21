// SPDX-License-Identifier: Apache-2.0

package review

// secscan.go — SEC-REVIEW (sprint 0.2.30, design 139 phase E): the security
// crew on a pull request. The daemon scans the lines the PR adds, from the
// diff it read from the API itself, for three classes: secrets, dependency
// changes and risky commands. It is a fixed scan, not an agent, so nothing in
// the diff can talk it out of a finding. Its findings ride on the PR review as
// line comments, and the merge gate refuses a merge while a class the policy
// names under merge.block_on has a finding.

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/memory"
)

// Security finding classes; merge.block_on names them.
const (
	SecSecret       = "secret"
	SecDependency   = "dependency"
	SecRiskyCommand = "risky_command"
)

// MaxSecFindings caps one scan.
const MaxSecFindings = 100

// SecFinding is one security finding on an added line. Text never holds the
// line's content: a secret's value is never repeated.
type SecFinding struct {
	Class string `json:"class"`
	Path  string `json:"path"`
	Line  int    `json:"line"`
	Rule  string `json:"rule"`
	Text  string `json:"text"`
}

// SecScan is one scan's result.
type SecScan struct {
	Findings []SecFinding `json:"findings"`
	Files    int          `json:"files"`
	Capped   bool         `json:"capped"`
}

// depManifests are dependency manifests and lock files, by base name.
var depManifests = map[string]bool{
	"go.mod": true, "go.sum": true, "go.work": true,
	"package.json": true, "package-lock.json": true, "npm-shrinkwrap.json": true, "yarn.lock": true, "pnpm-lock.yaml": true, "bun.lockb": true,
	"requirements.txt": true, "Pipfile": true, "Pipfile.lock": true, "pyproject.toml": true, "poetry.lock": true, "uv.lock": true, "setup.py": true, "setup.cfg": true,
	"Cargo.toml": true, "Cargo.lock": true, "Gemfile": true, "Gemfile.lock": true, "composer.json": true, "composer.lock": true,
	"pom.xml": true, "build.gradle": true, "build.gradle.kts": true, "gradle.lockfile": true,
	"Package.swift": true, "Package.resolved": true, "Podfile": true, "Podfile.lock": true, "mix.exs": true, "mix.lock": true,
}

// lockFiles hold hashes, not secrets: their lines are not scanned for
// credential shapes (an integrity hash reads as high entropy).
var lockFiles = map[string]bool{
	"go.sum": true, "package-lock.json": true, "npm-shrinkwrap.json": true, "yarn.lock": true, "pnpm-lock.yaml": true,
	"Pipfile.lock": true, "poetry.lock": true, "uv.lock": true, "Cargo.lock": true, "Gemfile.lock": true, "composer.lock": true,
	"gradle.lockfile": true, "Package.resolved": true, "Podfile.lock": true, "mix.lock": true,
}

func isDepManifest(p string) bool {
	b := path.Base(p)
	return depManifests[b] || (strings.HasPrefix(b, "requirements") && strings.HasSuffix(b, ".txt")) || strings.HasSuffix(b, ".csproj")
}

// isExecutable is a file whose lines run as commands: shell scripts, build
// and container files, CI definitions.
func isExecutable(p string) bool {
	b := path.Base(p)
	switch path.Ext(b) {
	case ".sh", ".bash", ".zsh", ".ksh", ".ps1", ".bat", ".cmd", ".mk", ".dockerfile":
		return true
	}
	switch b {
	case "Makefile", "GNUmakefile", "makefile", "Justfile", "justfile", "Taskfile.yml", "Taskfile.yaml",
		"Containerfile", "Jenkinsfile", ".gitlab-ci.yml", "azure-pipelines.yml", "bitbucket-pipelines.yml":
		return true
	}
	if b == "Dockerfile" || strings.HasPrefix(b, "Dockerfile.") {
		return true
	}
	for _, dir := range []string{".github/workflows/", ".circleci/", ".buildkite/"} {
		if strings.HasPrefix(p, dir) || strings.Contains(p, "/"+dir) {
			return true
		}
	}
	return false
}

// riskyRules are the built-in risky command shapes, first match wins.
var riskyRules = []struct {
	rule string
	re   *regexp.Regexp
}{
	{"pipe-to-shell", regexp.MustCompile(`\b(curl|wget|iwr|Invoke-WebRequest)\b[^|]*\|\s*(sudo\s+)?((ba|z|da|k)?sh|python3?|perl|ruby|node|iex)\b`)},
	{"remote-eval", regexp.MustCompile(`\beval\s+"?\$\(\s*(curl|wget)\b`)},
	{"decode-to-shell", regexp.MustCompile(`\bbase64\s+(-d|-D|--decode)\b[^|]*\|\s*(sudo\s+)?(ba|z|da|k)?sh\b`)},
	{"sudo", regexp.MustCompile("(^|[\\s;&|(`])sudo\\s")},
	{"world-writable", regexp.MustCompile(`\bchmod\s+(-[A-Za-z]+\s+)*(0?777|a\+rwx|o\+w)\b`)},
	{"root-delete", regexp.MustCompile(`\brm\s+(-[A-Za-z-]+\s+)+(/|/\*|~|~/|\$HOME|\$\{HOME\})(\s|;|$)`)},
}

type addedLine struct {
	n    int
	text string
}

// addedLines are the lines a patch adds, with their new-side numbers.
func addedLines(patch string) []addedLine {
	var out []addedLine
	newN, in := 0, false
	for _, ln := range strings.Split(patch, "\n") {
		if m := hunkRe.FindStringSubmatch(ln); m != nil {
			newN, _ = strconv.Atoi(m[2])
			in = true
			continue
		}
		if !in || ln == "" {
			continue
		}
		switch ln[0] {
		case '+':
			out = append(out, addedLine{newN, ln[1:]})
			newN++
		case ' ':
			newN++
		}
	}
	return out
}

// ScanPR scans the lines files add. deny, when set, is the policy's shell
// verdict: an added line of an executable file it denies is a risky command.
func ScanPR(files []PRFile, deny func(cmd string) (rule string, denied bool)) SecScan {
	s := SecScan{Files: len(files)}
	add := func(f SecFinding) bool {
		if len(s.Findings) >= MaxSecFindings {
			s.Capped = true
			return false
		}
		s.Findings = append(s.Findings, f)
		return true
	}
	for _, pf := range files {
		// GitHub leaves out the patch of a diff too large to show: a manifest
		// or a file that runs as commands it did not give cannot be read, so
		// it is a finding (on no line), never a silent pass.
		if pf.Patch == "" && pf.Status != "removed" {
			f := SecFinding{Path: pf.Path, Rule: "diff-not-given"}
			switch {
			case isDepManifest(pf.Path):
				f.Class, f.Text = SecDependency, "dependency manifest changed, but its diff was not given (too large): check it by hand"
			case isExecutable(pf.Path):
				f.Class, f.Text = SecRiskyCommand, "a file that runs as commands changed, but its diff was not given (too large): check it by hand"
			default:
				continue
			}
			if !add(f) {
				return s
			}
			continue
		}
		lines := addedLines(pf.Patch)
		if len(lines) == 0 {
			continue
		}
		if isDepManifest(pf.Path) {
			if !add(SecFinding{Class: SecDependency, Path: pf.Path, Line: lines[0].n, Rule: "manifest",
				Text: fmt.Sprintf("dependency manifest changed (%d added line(s)): check every new or changed dependency", len(lines))}) {
				return s
			}
		}
		scanSecrets := !lockFiles[path.Base(pf.Path)]
		exec := isExecutable(pf.Path)
		for _, l := range lines {
			if scanSecrets {
				if rule, ok := memory.CredentialShaped(l.text, nil); ok {
					if !add(SecFinding{Class: SecSecret, Path: pf.Path, Line: l.n, Rule: rule,
						Text: "a credential shape (" + rule + ") is added on this line: remove it and rotate the credential"}) {
						return s
					}
				}
			}
			if !exec {
				continue
			}
			rule := ""
			for _, r := range riskyRules {
				if r.re.MatchString(l.text) {
					rule = r.rule
					break
				}
			}
			if rule == "" && deny != nil {
				if id, denied := deny(strings.TrimSpace(l.text)); denied {
					rule = id
				}
			}
			if rule != "" {
				if !add(SecFinding{Class: SecRiskyCommand, Path: pf.Path, Line: l.n, Rule: rule,
					Text: "risky command (" + rule + ") added in a file that runs as commands"}) {
					return s
				}
			}
		}
	}
	return s
}

// Count is the number of findings of class.
func (s SecScan) Count(class string) int {
	n := 0
	for _, f := range s.Findings {
		if f.Class == class {
			n++
		}
	}
	return n
}

// Summary is the scan's one line for the review body.
func (s SecScan) Summary() string {
	line := fmt.Sprintf("security scan: %d secret, %d dependency, %d risky command finding(s)",
		s.Count(SecSecret), s.Count(SecDependency), s.Count(SecRiskyCommand))
	if s.Capped {
		line += fmt.Sprintf(" (stopped at %d)", MaxSecFindings)
	}
	return line
}

// SecurityComments are the scan's findings as review line comments.
func SecurityComments(s SecScan) []ReviewComment {
	var cs []ReviewComment
	for _, f := range s.Findings {
		if f.Line < 1 {
			continue
		}
		cs = append(cs, ReviewComment{Path: f.Path, Line: f.Line, Side: sideRight,
			Body: "rysh security review, " + strings.ReplaceAll(f.Class, "_", " ") + ": " + f.Text})
	}
	return cs
}
