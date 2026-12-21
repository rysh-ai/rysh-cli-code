// SPDX-License-Identifier: Apache-2.0

package needsyou

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
)

// W5 (rysh W-G1): "an agent needs you" on the user's phone or laptop browser. A browser that turned on
// notifications in the web UI leaves its push subscription here, on this machine only; per alert the push
// sink asks the rysh server (upstream) to deliver to each one. The server is a stateless relay: it signs with
// its VAPID key and sends fixed text, so the sink sends the event kind and the pane id, nothing else.

// Subscription is a browser PushSubscription: the push service endpoint and the browser's keys.
type Subscription struct {
	Endpoint string    `json:"endpoint"`
	P256DH   string    `json:"p256dh"`
	Auth     string    `json:"auth"`
	Added    time.Time `json:"added,omitempty"`
}

// maxSubscriptions caps the store; the oldest go first.
const maxSubscriptions = 10

// pushHosts are the browsers' push services (rysh-server internal/push DefaultWebPushHosts); "*." = any
// subdomain. The server checks again; this keeps junk out of the file.
var pushHosts = []string{"fcm.googleapis.com", "updates.push.services.mozilla.com", "*.push.apple.com", "*.notify.windows.com"}

// ValidPushEndpoint reports whether u is https on a known push service, with no user info or port.
func ValidPushEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Host == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, h := range pushHosts {
		if suffix, ok := strings.CutPrefix(h, "*."); ok {
			if strings.HasSuffix(host, "."+suffix) && len(host) > len(suffix)+1 {
				return true
			}
		} else if host == h {
			return true
		}
	}
	return false
}

// SubscriptionStore is the JSON file of subscriptions, owner-only (it holds the browsers' push keys).
type SubscriptionStore struct {
	path string
	mu   sync.Mutex
}

// NewSubscriptionStore uses path (normally <rysh dir>/push-subscriptions.json).
func NewSubscriptionStore(path string) *SubscriptionStore { return &SubscriptionStore{path: path} }

// Load returns the stored subscriptions, oldest first; a missing file is an empty store.
func (s *SubscriptionStore) Load() ([]Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

func (s *SubscriptionStore) load() ([]Subscription, error) {
	if s.path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("push: cannot read the subscription file")
	}
	var subs []Subscription
	if err := json.Unmarshal(raw, &subs); err != nil {
		return nil, errors.New("push: the subscription file is not valid JSON")
	}
	return subs, nil
}

func (s *SubscriptionStore) save(subs []Subscription) error {
	if s.path == "" {
		return errors.New("push: no home directory to keep subscriptions in")
	}
	raw, err := json.MarshalIndent(subs, "", "  ")
	if err != nil {
		return err
	}
	if err := privfile.MkdirAllOwnerOnly(filepath.Dir(s.path)); err != nil {
		return err
	}
	if err := privfile.WriteFile(s.path, raw); err != nil {
		return errors.New("push: cannot write the subscription file")
	}
	return nil
}

// Add stores sub (replacing one with the same endpoint), keeping the newest maxSubscriptions.
func (s *SubscriptionStore) Add(sub Subscription) error {
	if !ValidPushEndpoint(sub.Endpoint) {
		return errors.New("push: the endpoint is not a browser push service")
	}
	if sub.P256DH == "" || sub.Auth == "" {
		return errors.New("push: the subscription has no keys")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	subs, err := s.load()
	if err != nil {
		return err
	}
	out := subs[:0]
	for _, x := range subs {
		if x.Endpoint != sub.Endpoint {
			out = append(out, x)
		}
	}
	if sub.Added.IsZero() {
		sub.Added = time.Now().UTC()
	}
	out = append(out, sub)
	if len(out) > maxSubscriptions {
		out = out[len(out)-maxSubscriptions:]
	}
	return s.save(out)
}

// Remove forgets the subscription with this endpoint (no error when absent).
func (s *SubscriptionStore) Remove(endpoint string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	subs, err := s.load()
	if err != nil {
		return err
	}
	out := subs[:0]
	for _, x := range subs {
		if x.Endpoint != endpoint {
			out = append(out, x)
		}
	}
	if len(out) == len(subs) {
		return nil
	}
	return s.save(out)
}

// PushConn is the rysh server and the workspace key the sink sends with (the upstream block).
type PushConn struct {
	URL         string
	APIKey      string
	WorkspaceID string
}

// pushTimeout bounds one relay request.
const pushTimeout = 10 * time.Second

// PushSink relays alerts to every stored subscription.
type PushSink struct {
	store  *SubscriptionStore
	conn   PushConn
	client *http.Client
}

// NewPushSink sends through conn to the subscriptions in store.
func NewPushSink(store *SubscriptionStore, conn PushConn) *PushSink {
	return &PushSink{store: store, conn: conn, client: &http.Client{
		Timeout:       pushTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (s *PushSink) Name() string { return "push" }

// Takes reports whether the sink sends event (eventTaker).
func (s *PushSink) Takes(event string) bool { return event != EventHealth }

type pushSendDoc struct {
	Subscription struct {
		Endpoint string `json:"endpoint"`
		Keys     struct {
			P256DH string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
	} `json:"subscription"`
	Kind   string `json:"kind"`
	PaneID string `json:"pane_id"`
}

// Send asks the server to deliver a to each subscription; a gone one is forgotten. No subscription is not
// an error (no browser has turned notifications on yet).
func (s *PushSink) Send(ctx context.Context, a Alert) error {
	_, err := s.sendCounted(ctx, a)
	if silent(err) {
		return nil
	}
	return err
}

// sendCounted is Send plus how many subscriptions took it, were gone or
// failed; no subscription is errNoSubscriptions (nothing posted).
func (s *PushSink) sendCounted(ctx context.Context, a Alert) (*Deliveries, error) {
	// rysh.ai knows the needs_you and done kinds only: a spend alert is not
	// sent as either (SPEND-ALERT; the server part adds a spend kind).
	if a.event() == EventSpend {
		return nil, errQuiet
	}
	subs, err := s.store.Load()
	if err != nil {
		return nil, err
	}
	if len(subs) == 0 {
		return nil, errNoSubscriptions
	}
	kind := "needs_you"
	switch a.event() {
	case EventDone:
		kind = "done"
	case EventDigest:
		kind = "digest" // the server sends a fixed text and refuses a pane
	}
	a = a.forSinks()
	endpoint := strings.TrimRight(s.conn.URL, "/") + "/api/workspaces/" + url.PathEscape(s.conn.WorkspaceID) + "/push/web/send"
	var d Deliveries
	for i, sub := range subs {
		var doc pushSendDoc
		doc.Subscription.Endpoint = sub.Endpoint
		doc.Subscription.Keys.P256DH = sub.P256DH
		doc.Subscription.Keys.Auth = sub.Auth
		doc.Kind = kind
		doc.PaneID = a.PaneID
		outcome, err := s.post(ctx, endpoint, doc)
		if err != nil {
			d.Failed++
			// Never the endpoint or the key in an error: which one, by position.
			err = fmt.Errorf("push: subscription %d: %w", i+1, err)
			if d.Failed == len(subs) {
				return &d, err
			}
			continue
		}
		if outcome == "gone" {
			d.Gone++
			_ = s.store.Remove(sub.Endpoint)
			continue
		}
		d.Sent++
	}
	return &d, nil
}

func (s *PushSink) post(ctx context.Context, endpoint string, doc pushSendDoc) (string, error) {
	if err := localonly.Check("phone-push"); err != nil {
		return "", err
	}
	body, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", errors.New("invalid server URL")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.conn.APIKey)
	resp, err := s.client.Do(req)
	if err != nil {
		return "", errors.New("the rysh server did not answer")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the rysh server answered %d", resp.StatusCode)
	}
	var out struct {
		Outcome string `json:"outcome"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", errors.New("the rysh server's answer was not JSON")
	}
	if out.Outcome == "err" {
		return "", errors.New("the push service refused")
	}
	return out.Outcome, nil
}

// PushStateDir is the user's own state directory for push subscriptions: $HOME/.rysh/push, never a project's
// .rysh, which a cloned repo can ship (cli-core review, the WT-3 class). RYSH_PUSH_STATE_DIR (the user's
// environment, never a project file) names another; inside a test binary it is a temp dir, never the real home.
var PushStateDir = func() string {
	if v := strings.TrimSpace(os.Getenv("RYSH_PUSH_STATE_DIR")); v != "" {
		return v
	}
	if strings.HasSuffix(filepath.Base(os.Args[0]), ".test") {
		return filepath.Join(os.TempDir(), fmt.Sprintf("rysh-test-push-%d", os.Getuid()))
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".rysh", "push")
}

// SubscriptionsPath is this project's subscription file in the user's state: one per rysh dir, named by a hash
// of its absolute path. "" when there is no home (push then has no subscriptions).
func SubscriptionsPath(ryshDir string) string {
	dir := PushStateDir()
	if dir == "" {
		return ""
	}
	abs, err := filepath.Abs(ryshDir)
	if err != nil {
		abs = ryshDir
	}
	sum := sha256.Sum256([]byte(abs))
	return filepath.Join(dir, hex.EncodeToString(sum[:8])+".json")
}

// PushBridge is the web UI's side (internal/web PushBridge): the server's VAPID key, and the local store.
type PushBridge struct {
	store  *SubscriptionStore
	conn   PushConn
	client *http.Client
}

// NewPushBridge serves the web UI's push API from store, with conn for the key.
func NewPushBridge(store *SubscriptionStore, conn PushConn) *PushBridge {
	return &PushBridge{store: store, conn: conn, client: &http.Client{
		Timeout:       pushTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// PublicKey asks the rysh server for its VAPID public key (applicationServerKey).
func (b *PushBridge) PublicKey(ctx context.Context) (string, error) {
	if err := localonly.Check("phone-push"); err != nil {
		return "", err
	}
	u := strings.TrimRight(b.conn.URL, "/") + "/api/workspaces/" + url.PathEscape(b.conn.WorkspaceID) + "/push/web/key"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", errors.New("push: invalid server URL")
	}
	req.Header.Set("Authorization", "Bearer "+b.conn.APIKey)
	resp, err := b.client.Do(req)
	if err != nil {
		return "", errors.New("push: the rysh server did not answer")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("push: the rysh server answered %d (is web push on there?)", resp.StatusCode)
	}
	var out struct {
		PublicKey string `json:"public_key"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.PublicKey == "" {
		return "", errors.New("push: the rysh server sent no key")
	}
	return out.PublicKey, nil
}

// Subscribe keeps a browser's subscription.
func (b *PushBridge) Subscribe(endpoint, p256dh, auth string) error {
	return b.store.Add(Subscription{Endpoint: endpoint, P256DH: p256dh, Auth: auth})
}

// Unsubscribe forgets one.
func (b *PushBridge) Unsubscribe(endpoint string) error { return b.store.Remove(endpoint) }
