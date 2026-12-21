// SPDX-License-Identifier: Apache-2.0

package hosted

// UX-8 (design 150 section 2): the caller's own picked uses, GET /api/me/uses.
// The server answers 404 while RYSH_USES_HOME is off, and 403 session_required
// for an API key (uses are picked by a signed-in person, on the web).

import (
	"context"
	"net/http"
)

// UsesState is the GET shape: the picked uses (chosen false = never picked)
// and the server's derived defaults.
type UsesState struct {
	Chosen  bool     `json:"chosen"`
	Skipped bool     `json:"skipped"`
	Uses    []string `json:"uses"`
	Derived []string `json:"derived"`
}

// MyUses reads the caller's picked uses.
func (c *Client) MyUses(ctx context.Context) (UsesState, error) {
	var st UsesState
	err := c.do(ctx, http.MethodGet, "/api/me/uses", nil, nil, &st)
	return st, err
}
