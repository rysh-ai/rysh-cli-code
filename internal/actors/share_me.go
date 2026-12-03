// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/upstream"
)

// SC-C4 part C: this daemon's own user id on the upstream server, for the
// desktop header's me_user_id (so a viewer finds its own entry in presence).
// Read once per upstream from GET /api/auth/me (the id only), off the
// caller's thread; until it arrives the answer is "".

var (
	fetchMyUserID = upstream.FetchMyUserID
	meRetryAfter  = time.Minute
	meMu          sync.Mutex
	meCache       = map[string]*meEntry{}
)

type meEntry struct {
	id       string
	fetching bool
	failedAt time.Time
}

// myUserID returns the cached id for up, starting a fetch when there is none
// and none is running (a failed one is retried after meRetryAfter).
func myUserID(up config.UpstreamConfig) string {
	key := up.URL + "|" + up.WorkspaceName()
	meMu.Lock()
	defer meMu.Unlock()
	e := meCache[key]
	if e == nil {
		e = &meEntry{}
		meCache[key] = e
	}
	if e.id != "" || e.fetching || (!e.failedAt.IsZero() && time.Since(e.failedAt) < meRetryAfter) {
		return e.id
	}
	e.fetching = true
	go func() {
		var cfg config.Config
		cfg.Upstream = up
		id, err := fetchMyUserID(cfg)
		meMu.Lock()
		defer meMu.Unlock()
		e.fetching = false
		if err != nil || id == "" {
			e.failedAt = time.Now()
			return
		}
		e.id = id
	}()
	return ""
}
