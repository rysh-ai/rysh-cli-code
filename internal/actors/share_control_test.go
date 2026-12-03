// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"errors"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/upstream"
)

// SC-C4 part C: ##share control <user-id> gives control of my own share;
// ##share control back hands it back to the sharer of a share I mirror (the
// sharer's id comes from presence). --share picks one when there are several.
func TestRunShareControl(t *testing.T) {
	type call struct{ share, to string }
	var posts []call
	post := func(_ config.Config, share, to string) (upstream.ShareControlResult, error) {
		posts = append(posts, call{share, to})
		return upstream.ShareControlResult{ShareID: share, ControllerUserID: to}, nil
	}
	fetch := func(_ config.Config, share string) (upstream.SharePresence, error) {
		return upstream.SharePresence{SharerUserID: "u-sharer-of-" + share}, nil
	}
	own, mirrored := []string{"s-own"}, []string{"s-mirror"}
	for _, c := range []struct {
		name     string
		args     []string
		own, mir []string
		want     call
		wantErr  string
	}{
		{"give on my only share", []string{"u-ada"}, own, mirrored, call{"s-own", "u-ada"}, ""},
		{"back on my only mirror", []string{"back"}, own, mirrored, call{"s-mirror", "u-sharer-of-s-mirror"}, ""},
		{"give with --share", []string{"u-ada", "--share", "s-b"}, []string{"s-a", "s-b"}, nil, call{"s-b", "u-ada"}, ""},
		{"give, two shares, no --share", []string{"u-ada"}, []string{"s-a", "s-b"}, nil, call{}, "--share"},
		{"give, --share not mine", []string{"u-ada", "--share", "s-x"}, own, mirrored, call{}, "not one of your shares"},
		{"back, not mirroring", []string{"back"}, own, nil, call{}, "not mirroring"},
		{"back, --share not mirrored", []string{"back", "--share", "s-own"}, own, mirrored, call{}, "not mirroring"},
		{"give, nothing shared", []string{"u-ada"}, nil, mirrored, call{}, "no share of yours"},
		{"no target", nil, own, mirrored, call{}, "usage"},
	} {
		posts = nil
		line, err := runShareControl(config.Config{}, c.args, c.own, c.mir, post, fetch)
		if c.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) || len(posts) != 0 {
				t.Errorf("%s: line=%q err=%v posts=%v; want an error with %q and nothing sent", c.name, line, err, posts, c.wantErr)
			}
			continue
		}
		if err != nil || len(posts) != 1 || posts[0] != c.want || !strings.Contains(line, c.want.to) {
			t.Errorf("%s: line=%q err=%v posts=%v, want %v", c.name, line, err, posts, c.want)
		}
	}
	// A refusal keeps the server's words.
	refuse := func(config.Config, string, string) (upstream.ShareControlResult, error) {
		return upstream.ShareControlResult{}, &upstream.ShareControlError{Status: 403, Message: "share control: only the sharer gives control"}
	}
	if _, err := runShareControl(config.Config{}, []string{"u-ada"}, own, nil, refuse, fetch); err == nil || !strings.Contains(err.Error(), "only the sharer gives control") {
		t.Errorf("refusal: %v", err)
	}
	// back needs the sharer's id from presence; without it nothing is sent.
	noSharer := func(config.Config, string) (upstream.SharePresence, error) { return upstream.SharePresence{}, nil }
	posts = nil
	if _, err := runShareControl(config.Config{}, []string{"back"}, nil, mirrored, post, noSharer); err == nil || len(posts) != 0 {
		t.Errorf("back without a sharer id: %v %v", err, posts)
	}
	failing := func(config.Config, string) (upstream.SharePresence, error) {
		return upstream.SharePresence{}, errors.New("offline")
	}
	if _, err := runShareControl(config.Config{}, []string{"back"}, nil, mirrored, post, failing); err == nil || !strings.Contains(err.Error(), "offline") {
		t.Errorf("back with presence failing: %v", err)
	}
}
