// SPDX-License-Identifier: Apache-2.0

// Package codeowners reads a repository's CODEOWNERS file (APPROVE-ROUTE,
// sprint 0.2.35): who owns the paths an approval request touches, so the
// request goes to them first. The rules are GitHub's: the last matching line
// decides, and a matching line with no owners leaves the path with none.
package codeowners

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// MaxOwners bounds the owners one approval is routed to.
const MaxOwners = 10

// maxFileSize is GitHub's limit; a larger file is not read.
const maxFileSize = 3 << 20

// places are where GitHub looks for the file, in its order.
var places = []string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}

// ownerToken is an owner GitHub accepts: @user, @org/team or an e-mail.
var ownerToken = regexp.MustCompile(`^(@[A-Za-z0-9][A-Za-z0-9-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)?|[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,})$`)

type rule struct {
	re     *regexp.Regexp
	owners []string
}

// File is a parsed CODEOWNERS file.
type File struct {
	rules []rule
}

// Parse reads CODEOWNERS lines. A line whose pattern cannot be read is
// skipped, as GitHub skips it; owner tokens of any other shape are dropped.
func Parse(data []byte) *File {
	f := &File{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), maxFileSize)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		re, err := compile(fields[0])
		if err != nil {
			continue
		}
		var owners []string
		for _, o := range fields[1:] {
			if strings.HasPrefix(o, "#") {
				break
			}
			if ownerToken.MatchString(o) {
				owners = append(owners, o)
			}
		}
		f.rules = append(f.rules, rule{re: re, owners: owners})
	}
	return f
}

// Load reads the first CODEOWNERS file in GitHub's places under root. No file
// is (nil, nil): the repository names no owners.
func Load(root string) (*File, error) {
	for _, rel := range places {
		path := filepath.Join(root, filepath.FromSlash(rel))
		st, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !st.Mode().IsRegular() {
			return nil, fmt.Errorf("codeowners: %s is not a regular file", rel)
		}
		if st.Size() > maxFileSize {
			return nil, fmt.Errorf("codeowners: %s is larger than %d bytes", rel, maxFileSize)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return Parse(data), nil
	}
	return nil, nil
}

// Owners are the owners of path (slash-separated, relative to the repository
// root) by the last matching line; nil when no line matches or it names none.
func (f *File) Owners(path string) []string {
	if f == nil {
		return nil
	}
	path = strings.TrimPrefix(filepath.ToSlash(path), "/")
	for i := len(f.rules) - 1; i >= 0; i-- {
		if f.rules[i].re.MatchString(path) {
			if len(f.rules[i].owners) == 0 {
				return nil
			}
			return append([]string(nil), f.rules[i].owners...)
		}
	}
	return nil
}

// OwnersOf is the owners of every path, in first-seen order, without
// repeats, at most MaxOwners.
func (f *File) OwnersOf(paths []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range paths {
		for _, o := range f.Owners(p) {
			if seen[o] {
				continue
			}
			if len(out) == MaxOwners {
				return out
			}
			seen[o] = true
			out = append(out, o)
		}
	}
	return out
}

// compile turns a CODEOWNERS pattern into a whole-path regexp: a leading
// slash or a slash inside anchors it to the root, otherwise it matches at any
// depth; '*' and '?' stay within one path segment, "**" crosses them; a
// trailing slash means everything under the directory; a pattern whose last
// segment has no wildcard also covers everything under that path ("docs/*"
// does not reach docs/sub/, as on GitHub).
func compile(pattern string) (*regexp.Regexp, error) {
	if strings.ContainsAny(pattern, "[]\\!") {
		return nil, errors.New("codeowners: unsupported pattern syntax")
	}
	dir := strings.HasSuffix(pattern, "/")
	p := strings.TrimSuffix(pattern, "/")
	anchored := strings.HasPrefix(p, "/") || strings.Contains(p, "/")
	p = strings.TrimPrefix(p, "/")
	if p == "" {
		return nil, errors.New("codeowners: empty pattern")
	}
	var b strings.Builder
	b.WriteString("^")
	if !anchored {
		b.WriteString("(?:.*/)?")
	}
	for i := 0; i < len(p); {
		switch {
		case strings.HasPrefix(p[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 3
		case strings.HasPrefix(p[i:], "/**") && i+3 == len(p):
			b.WriteString("(?:/.*)?")
			i += 3
		case strings.HasPrefix(p[i:], "**"):
			b.WriteString(".*")
			i += 2
		case p[i] == '*':
			b.WriteString("[^/]*")
			i++
		case p[i] == '?':
			b.WriteString("[^/]")
			i++
		default:
			b.WriteString(regexp.QuoteMeta(p[i : i+1]))
			i++
		}
	}
	last := p[strings.LastIndex(p, "/")+1:]
	switch {
	case dir:
		b.WriteString("/.+")
	case !strings.ContainsAny(last, "*?"):
		b.WriteString("(?:/.*)?")
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}
