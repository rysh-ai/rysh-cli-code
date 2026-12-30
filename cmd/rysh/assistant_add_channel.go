// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"
)

// addAssistantChannel puts channel's block from skill (a freshly built
// assistant profile) into the existing profile at path (design 155), in place
// of the one it has when replace is set. The owner's own text stays byte for
// byte: the block goes in as lines, and the result is written only when it
// reads back as the old frontmatter with that one block.
func addAssistantChannel(path, skill, channel string, replace bool) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	merged, err := mergeChannelBlock(string(data), skill, channel, replace)
	if err != nil {
		return fmt.Errorf("cannot write the %s channel to %s: %w (add a contacts.%s block by hand, or pass --overwrite-profile to regenerate the file)", channel, path, err, channel)
	}
	if merged == string(data) {
		return nil
	}
	return replaceFile(path, []byte(merged))
}

// mergeChannelBlock returns content with skill's contacts.<channel> block as
// the first entry of its `contacts:` map, or, with replace, where the block it
// has stands.
func mergeChannelBlock(content, skill, channel string, replace bool) (string, error) {
	fmRaw, _, ok := splitSkillFrontmatter(content)
	if !ok {
		return "", errors.New("it has no frontmatter")
	}
	var old map[string]any
	if err := yaml.Unmarshal([]byte(fmRaw), &old); err != nil {
		return "", fmt.Errorf("its frontmatter does not parse: %w", err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(fmRaw), &doc); err != nil {
		return "", err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return "", errors.New("its frontmatter is not a map")
	}

	newRaw, _, _ := splitSkillFrontmatter(skill)
	var built struct {
		Contacts map[string]any `yaml:"contacts"`
	}
	if err := yaml.Unmarshal([]byte(newRaw), &built); err != nil {
		return "", err
	}
	block, ok := built.Contacts[channel]
	if !ok {
		return "", errors.New("no block was built for it")
	}

	// The content's line 0 is the opening "---", so frontmatter line n (from 1)
	// is lines[n]: the block goes right after the `contacts:` line, or at the
	// end of a frontmatter that has none.
	lines := strings.Split(content, "\n")
	at, indent := len(strings.Split(fmRaw, "\n"))+1, 2
	var insert []string
	key, val := mappingEntry(doc.Content[0], "contacts")
	switch {
	case key == nil:
		insert = []string{"contacts:"}
	case val.Kind == yaml.MappingNode && len(val.Content) > 0 && val.Style&yaml.FlowStyle == 0:
		at, indent = key.Line+1, val.Content[0].Column-1
	case val.Tag == "!!null" && val.Value == "":
		at = key.Line + 1
	default:
		return "", errors.New("its contacts are not a block map")
	}
	var buf strings.Builder
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(map[string]any{channel: block}); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	for _, l := range strings.Split(strings.TrimRight(buf.String(), "\n"), "\n") {
		insert = append(insert, strings.Repeat(" ", indent)+l)
	}
	end := at // lines[at:end] go
	if have, _ := mappingEntry(contactsNode(doc.Content[0]), channel); have != nil {
		if !replace {
			return "", errors.New("it has that channel already")
		}
		at = have.Line
		end = blockEnd(lines, at, indent)
	}
	merged := strings.Join(append(append(append([]string{}, lines[:at]...), insert...), lines[end:]...), "\n")

	// Read back: nothing but the new block may differ.
	contacts, _ := old["contacts"].(map[string]any)
	if contacts == nil {
		contacts = map[string]any{}
	}
	contacts[channel] = block
	old["contacts"] = contacts
	var got map[string]any
	mergedRaw, _, _ := splitSkillFrontmatter(merged)
	if err := yaml.Unmarshal([]byte(mergedRaw), &got); err != nil || !reflect.DeepEqual(got, old) {
		return "", errors.New("its frontmatter has a form the block does not fit")
	}
	return merged, nil
}

// contactsNode is fm's contacts map, or an empty node.
func contactsNode(fm *yaml.Node) *yaml.Node {
	if _, v := mappingEntry(fm, "contacts"); v != nil && v.Kind == yaml.MappingNode {
		return v
	}
	return &yaml.Node{}
}

// blockEnd returns the line after the entry that starts at lines[at] with
// indent spaces before its key. Blank and comment lines that follow the entry
// belong to what comes next.
func blockEnd(lines []string, at, indent int) int {
	end := at + 1
	for i := at + 1; i < len(lines); i++ {
		text := strings.TrimLeft(lines[i], " ")
		if text == "" || text[0] == '#' {
			continue
		}
		if len(lines[i])-len(text) <= indent {
			break
		}
		end = i + 1
	}
	return end
}

// mappingEntry returns the key and value nodes of m's entry named key.
func mappingEntry(m *yaml.Node, key string) (k, v *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i], m.Content[i+1]
		}
	}
	return nil, nil
}

// replaceFile swaps path's content in one step, so a crash never leaves half
// a profile. The file mode stays, and a symlinked profile stays a symlink.
func replaceFile(path string, data []byte) error {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	info, err := os.Stat(real)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(real), ".SKILL-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if cerr := tmp.Chmod(info.Mode().Perm()); err == nil {
		err = cerr
	}
	if err == nil {
		err = tmp.Sync() // on disk before the rename can replace the old profile
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("write skill file: %w", err)
	}
	return os.Rename(tmp.Name(), real)
}
