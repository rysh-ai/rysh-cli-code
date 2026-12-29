// SPDX-License-Identifier: Apache-2.0

// Package limits provides subscription resource limit checking for the rysh daemon.
// When upstream is enabled and an API key is configured, the daemon fetches
// the user's subscription limits from the server and caches them. Before creating
// panes, the WorkspaceActor calls CheckCreate to validate that the creation
// is permitted under the current subscription plan.
//
// When upstream is not enabled (local-only mode), all operations are allowed.
package limits

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// ResourceLimits mirrors the server's UserLimits response.
type ResourceLimits struct {
	PlanID        string `json:"plan_id"`
	PlanName      string `json:"plan_name"`
	MaxWorkspaces int    `json:"max_workspaces"`
	MaxSessions   int    `json:"max_sessions"`
	MaxPanes      int    `json:"max_panes"`
	// UpgradeURL is where the server wants a user who just hit a limit to go.
	// It may be relative to the server (the default) or absolute; resolve it
	// with resolveUpgradeURL before showing it. Empty means the deployment
	// configured none, and nothing is shown — a self-hosted rysh must never
	// advertise somebody else's billing page.
	UpgradeURL string `json:"upgrade_url,omitempty"`
	// Entitlements is the key's workspace plan, when the server's
	// entitlements layer is on and the product is rysh; nil otherwise.
	Entitlements *Entitlements `json:"entitlements,omitempty"`
}

// Entitlements is the plan as it applies to the key's workspace.
type Entitlements struct {
	Product string            `json:"product"`
	Plan    string            `json:"plan"`
	Items   []EntitlementItem `json:"items"`
}

// EntitlementItem is one key of the plan (server entitlements.ViewItem):
// Value -1 unlimited, 0 not included; Enforced means the server refuses it,
// not only logs it (the rollout enforces keys one at a time).
type EntitlementItem struct {
	Key      string `json:"key"`
	Value    int64  `json:"value"`
	Enforced bool   `json:"enforced"`
}

// PRReview is the plan key for a rysh review posted on a pull request.
const PRReview = "pr_review"

// ErrPlanRequired is a CheckCap refusal: the plan does not include the key.
var ErrPlanRequired = errors.New("not on your plan")

// planRequiredError is the refusal the user reads: the feature, the plan and
// where to upgrade. errors.Is(err, ErrPlanRequired) holds.
type planRequiredError struct{ msg string }

func (e planRequiredError) Error() string        { return e.msg }
func (e planRequiredError) Is(target error) bool { return target == ErrPlanRequired }

func (c *Checker) planRequired(what, plan, upgradeURL string) error {
	on := "your plan"
	if plan = strings.TrimSpace(plan); plan != "" {
		on = "your " + plan + " plan"
	}
	return planRequiredError{fmt.Sprintf("%s is not on %s%s", what, on, c.upgradeHint(upgradeURL))}
}

// CheckCap asks whether the plan includes the cap key before a feature the
// server never sees (a pull request review posts to GitHub with the user's
// token). It reads the entitlement items the server puts on GET
// /api/resource/limits: one GET when nothing is cached, then the session's
// cache (refreshed like the pane limits). It refuses when the plan lacks the
// key and the server enforces it, or when the server answers 402. A key in
// shadow is logged and passes, as on the server; so do an included or
// unknown key and a server whose entitlements layer is off. It fails open
// only when the server cannot answer (unreachable, 5xx), with a log line.
// No server configured or local-only mode: nothing to ask, it passes.
func (c *Checker) CheckCap(key, what string) error {
	if !c.Enabled() || localonly.Check("limits") != nil {
		return nil
	}
	c.mu.RLock()
	l := c.cached
	c.mu.RUnlock()
	if l != nil {
		c.refreshIfStale()
	} else {
		fetched, err := c.doFetchLimits()
		var st *fetchStatusError
		switch {
		case err == nil:
			c.mu.Lock()
			c.cached = fetched
			c.lastFetch = time.Now()
			c.mu.Unlock()
			l = fetched
		case errors.Is(err, errLimitsUnauthorized):
			c.dropIfUnauthorized(err)
			return fmt.Errorf("%s: the server does not accept this sign-in; sign in again", what)
		case errors.As(err, &st) && st.code == http.StatusPaymentRequired:
			var body struct {
				UpgradeURL string `json:"upgrade_url"`
			}
			_ = json.Unmarshal(st.body, &body)
			return c.planRequired(what, "", body.UpgradeURL)
		case errors.As(err, &st) && st.code < 500:
			return fmt.Errorf("%s: the plan check was refused: %v", what, err)
		default:
			slog.Warn("plan check: the server could not answer; allowed", "key", key, "err", err)
			return nil
		}
	}
	if l.Entitlements == nil {
		return nil
	}
	for _, it := range l.Entitlements.Items {
		if it.Key != key {
			continue
		}
		if it.Value != 0 {
			return nil
		}
		if !it.Enforced {
			slog.Info("plan check (shadow): not on the plan, allowed", "key", key, "plan", l.Entitlements.Plan)
			return nil
		}
		plan := l.PlanName
		if plan == "" {
			plan = l.Entitlements.Plan
		}
		return c.planRequired(what, plan, l.UpgradeURL)
	}
	return nil
}

// Team reports whether the workspace is a Team workspace (T1b team
// approvals): product rysh on the team or enterprise plan. No limits read, or
// no entitlements block, is not Team, so approvals stay local.
func (l *ResourceLimits) Team() bool {
	if l == nil || l.Entitlements == nil || l.Entitlements.Product != "rysh" {
		return false
	}
	return l.Entitlements.Plan == "team" || l.Entitlements.Plan == "enterprise"
}

// ResourceUsage describes the current resource counts in the workspace.
type ResourceUsage struct {
	Panes int `json:"panes"`
}

// LimitCheckResult mirrors the server's check-limits response.
type LimitCheckResult struct {
	Allowed  bool   `json:"allowed"`
	Resource string `json:"resource,omitempty"`
	Limit    int    `json:"limit,omitempty"`
	Current  int    `json:"current,omitempty"`
	Error    string `json:"error,omitempty"`
	PlanID   string `json:"plan_id"`
	PlanName string `json:"plan_name"`
	// UpgradeURL — see ResourceLimits.UpgradeURL.
	UpgradeURL string `json:"upgrade_url,omitempty"`
}

// resolveUpgradeURL turns whatever the server sent into something a user can
// actually paste into a browser, or into "" if there is nothing to show.
//
// The server's default is deployment-relative ("/pricing"), so the CLI joins it
// onto the server it is talking to. That is what keeps a self-hoster's terminal
// pointing at their own deployment. An absolute URL is passed through; a
// relative one with no server URL to hang it on yields "" rather than a
// fragment that looks like a link but is not one.
func resolveUpgradeURL(serverURL, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return raw
	}
	base := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	if base == "" {
		return ""
	}
	return base + "/" + strings.TrimLeft(raw, "/")
}

// upgradeHint renders the trailing clause appended to a limit message, or ""
// when there is no URL to offer. Mirrors the server-side helper of the same
// name so both surfaces read identically.
func (c *Checker) upgradeHint(raw string) string {
	if u := resolveUpgradeURL(c.serverURL, raw); u != "" {
		return " — upgrade at " + u
	}
	return ""
}

// Checker validates resource limits against the server's subscription system.
// It caches limits locally and refreshes them periodically.
type Checker struct {
	serverURL string
	apiKey    string
	client    *http.Client

	mu        sync.RWMutex
	cached    *ResourceLimits
	lastFetch time.Time

	// refreshInterval controls how often limits are re-fetched from the server.
	refreshInterval time.Duration
}

// NewChecker creates a Checker that talks to the given server URL with the
// given API key. If serverURL or apiKey is empty, the checker is a no-op
// (all operations are allowed).
func NewChecker(serverURL, apiKey string) *Checker {
	return &Checker{
		serverURL: serverURL,
		apiKey:    apiKey,
		client: &http.Client{
			Timeout: 10 * time.Second,
		},
		refreshInterval: 5 * time.Minute,
	}
}

// Enabled returns true if the checker is configured to enforce limits.
func (c *Checker) Enabled() bool {
	return c.serverURL != "" && c.apiKey != ""
}

// FetchLimits synchronously fetches the user's resource limits from the server.
// This should be called once during daemon startup.
func (c *Checker) FetchLimits() error {
	if !c.Enabled() {
		return nil
	}

	limits, err := c.doFetchLimits()
	if err != nil {
		c.dropIfUnauthorized(err)
		return err
	}

	c.mu.Lock()
	c.cached = limits
	c.lastFetch = time.Now()
	c.mu.Unlock()

	slog.Info("subscription limits loaded",
		"plan", limits.PlanName,
		"max_sessions", limits.MaxSessions,
		"max_panes", limits.MaxPanes,
	)

	return nil
}

// CachedLimits returns the cached limits, or nil if not yet fetched.
func (c *Checker) CachedLimits() *ResourceLimits {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cached
}

// CheckCreate validates whether a resource creation is allowed given the
// current usage plus the resources about to be added. Returns nil if allowed,
// or an error describing which limit was exceeded.
//
// Parameters:
//   - usage: current resource counts in the workspace
//   - addPanes: panes being added
func (c *Checker) CheckCreate(usage ResourceUsage, addPanes int) error {
	if !c.Enabled() {
		return nil
	}
	c.refreshIfStale()
	c.mu.RLock()
	limits := c.cached
	c.mu.RUnlock()
	if limits == nil {
		return nil
	}
	if limits.MaxPanes > 0 && usage.Panes+addPanes > limits.MaxPanes {
		return fmt.Errorf("pane limit reached (%d/%d on %s plan). Upgrade your plan to create more panes%s",
			usage.Panes, limits.MaxPanes, limits.PlanName, c.upgradeHint(limits.UpgradeURL))
	}
	return nil
}

// ServerCheckCreate performs a server-side limit check via HTTP POST.
// This is used for authoritative validation (e.g., before actually spawning actors).
func (c *Checker) ServerCheckCreate(usage ResourceUsage) (*LimitCheckResult, error) {
	if err := localonly.Check("limits"); err != nil {
		return nil, err
	}
	if !c.Enabled() {
		return &LimitCheckResult{Allowed: true}, nil
	}

	body, err := json.Marshal(usage)
	if err != nil {
		return nil, fmt.Errorf("marshal usage: %w", err)
	}

	url := c.serverURL + "/api/resource/check-limits"
	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", c.apiKey)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("check limits request: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	var result LimitCheckResult
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}

	return &result, nil
}

// doFetchLimits makes an HTTP GET request to the server to fetch limits.
func (c *Checker) doFetchLimits() (*ResourceLimits, error) {
	if err := localonly.Check("limits"); err != nil {
		return nil, err
	}
	url := c.serverURL + "/api/resource/limits"
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("X-API-Key", c.apiKey)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch limits: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, errLimitsUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, &fetchStatusError{code: resp.StatusCode, body: body}
	}

	var limits ResourceLimits
	if err := json.NewDecoder(resp.Body).Decode(&limits); err != nil {
		return nil, fmt.Errorf("decode limits: %w", err)
	}

	return &limits, nil
}

// fetchStatusError is a limits fetch answered with a status other than 200
// and 401; its text is the one the fetch always gave.
type fetchStatusError struct {
	code int
	body []byte
}

func (e *fetchStatusError) Error() string {
	return fmt.Sprintf("fetch limits: HTTP %d: %s", e.code, string(e.body))
}

// errLimitsUnauthorized is a limits fetch the server refused with 401: the
// key no longer stands for the plan the cache was fetched with.
var errLimitsUnauthorized = errors.New("fetch limits: HTTP 401: the server does not accept this key")

// dropIfUnauthorized forgets the cached limits after a 401 (PANE-CAP 2,
// 5c3a1839 3185 RC-C3): a refused key must not go on enforcing its old plan.
// Any other failure keeps them, so a server blip never lifts a cap.
func (c *Checker) dropIfUnauthorized(err error) {
	if !errors.Is(err, errLimitsUnauthorized) {
		return
	}
	c.mu.Lock()
	c.cached = nil
	c.lastFetch = time.Now()
	c.mu.Unlock()
}

// refreshIfStale checks if the cached limits are stale and refreshes them
// in the background if needed. This is non-blocking.
func (c *Checker) refreshIfStale() {
	c.mu.RLock()
	stale := time.Since(c.lastFetch) > c.refreshInterval
	c.mu.RUnlock()

	if !stale {
		return
	}

	// Refresh in background to avoid blocking the actor.
	go func() {
		limits, err := c.doFetchLimits()
		if err != nil {
			c.dropIfUnauthorized(err)
			slog.Warn("failed to refresh subscription limits", "err", err)
			return
		}
		c.mu.Lock()
		c.cached = limits
		c.lastFetch = time.Now()
		c.mu.Unlock()
		slog.Debug("subscription limits refreshed", "plan", limits.PlanName)
	}()
}
