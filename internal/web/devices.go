// SPDX-License-Identifier: Apache-2.0

package web

// The device registry behind the web login (design 119 S1).
//
// A correct password no longer opens the session by itself. It creates a
// PENDING device that can do nothing until the owner approves it with the
// device id and the 6-digit code the new browser shows (R-2). The first device
// is approved on the host only (R-1): `##rysh web devices approve <id> <code>`.
// Each approved device has its own token (jti = device id), its own scopes and
// its own revoke, which takes effect on the next request.
//
// The registry sits beside the login in force (DevicesPathFor): a session
// that inherits the project login inherits its devices too, because the same
// signing key signs both sets of tokens. It stores no token and no code: a
// token is checked by its signature plus this row, and a code only as a salted
// SHA-256.
//
// Several daemons can share one login, so every write re-reads the file under
// an exclusive lock file and writes it back whole. A daemon holding a stale
// copy can therefore never write a revoked row back as approved. Reads (one
// per request) come from a copy that is refreshed whenever the file changes.

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
)

// Registry limits (design 119 "Device approval" and "Tokens").
const (
	deviceCodeTTL        = 10 * time.Minute
	deviceMaxPending     = 3
	deviceWrongCodeMax   = 5
	deviceAttemptsMax    = 20 // approval attempts per hour, per registry (R-2)
	deviceAttemptsWindow = time.Hour
	deviceIdleTTL        = 30 * 24 * time.Hour
	deviceAbsoluteTTL    = 90 * 24 * time.Hour
	deviceTouchEvery     = time.Hour
	deviceRevokedKeep    = 90 * 24 * time.Hour
)

// Why a device's token is refused. Pending is a 403 (wait for approval); the
// rest are a 401 (log in again).
var (
	ErrDevicePending = errors.New("this device is waiting for approval")
	ErrDeviceRevoked = errors.New("this device was revoked")
	ErrDeviceUnknown = errors.New("this device is not registered")
	ErrDeviceExpired = errors.New("this device's login expired")
)

// Device is one registry row.
type Device struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	UserAgent string    `json:"user_agent,omitempty"`
	Route     string    `json:"route,omitempty"`
	Source    string    `json:"source,omitempty"`
	Scopes    []string  `json:"scopes,omitempty"`
	Created   time.Time `json:"created"`
	LastSeen  time.Time `json:"last_seen,omitempty"`
	// ApprovedAt is zero while the device is pending.
	ApprovedAt time.Time `json:"approved_at,omitempty"`
	RevokedAt  time.Time `json:"revoked_at,omitempty"`

	// Pending only: the code as salt + SHA-256, its expiry, wrong tries.
	CodeSalt    string    `json:"code_salt,omitempty"`
	CodeHash    string    `json:"code_hash,omitempty"`
	CodeExpires time.Time `json:"code_expires,omitempty"`
	WrongCodes  int       `json:"wrong_codes,omitempty"`
}

// Approved reports whether the owner approved the device (revoked or not).
func (d Device) Approved() bool { return !d.ApprovedAt.IsZero() }

// Revoked reports whether the device was revoked.
func (d Device) Revoked() bool { return !d.RevokedAt.IsZero() }

// Has reports whether the device holds scope. Every approved device can view:
// view is the floor every other scope builds on.
func (d Device) Has(scope string) bool {
	if scope == "view" {
		return d.Approved()
	}
	return containsString(d.Scopes, scope)
}

// Approver says who approves: the host (TUI) or a web device, and the
// policy's max_scope that bounds what an approval may grant.
type Approver struct {
	Host     bool
	Admin    bool // the approving web device holds admin
	MaxScope []string
}

// Pairing is one open host-made pairing code (design 119 S2, "Device
// approval" step 3): ##rysh web pair makes it, and a login that presents it
// with the password gets an approved device at its scopes, because making
// the link on the host is the owner's approval. Ten minutes, single use; the
// file holds only the code's salted SHA-256.
type Pairing struct {
	ID       string    `json:"id"`
	Scopes   []string  `json:"scopes,omitempty"`
	Created  time.Time `json:"created"`
	Expires  time.Time `json:"expires"`
	CodeSalt string    `json:"code_salt,omitempty"`
	CodeHash string    `json:"code_hash,omitempty"`
}

type deviceFile struct {
	Version  int         `json:"version"`
	Devices  []Device    `json:"devices"`
	Attempts []time.Time `json:"approval_attempts,omitempty"`
	Pairings []Pairing   `json:"pairings,omitempty"`
}

// Devices is one registry. Safe for concurrent use.
type Devices struct {
	path string // "" keeps the registry in memory (tests, no login file)
	now  func() time.Time

	mu    sync.Mutex
	cache deviceFile
	seen  os.FileInfo // the file the cache was read from
}

// DevicesPathFor is the registry beside a login file: "<x>auth.json" gives
// "<x>devices.json" (web-auth.json -> web-devices.json, web/<s>-auth.json ->
// web/<s>-devices.json).
func DevicesPathFor(credsPath string) string {
	if credsPath == "" {
		return ""
	}
	dir, base := filepath.Split(credsPath)
	return filepath.Join(dir, strings.TrimSuffix(base, "auth.json")+"devices.json")
}

// OpenDevices returns the registry at path ("" for one kept in memory). The
// file is read on first use, not here.
func OpenDevices(path string) *Devices {
	return &Devices{path: path, now: time.Now}
}

// Path is the registry file ("" when in memory).
func (d *Devices) Path() string { return d.path }

// Pending creates a pending device and returns it with its one-time code.
func (d *Devices) Pending(name, userAgent, route, source string) (Device, string, error) {
	code, err := deviceCode()
	if err != nil {
		return Device{}, "", err
	}
	salt, err := randomHex(16)
	if err != nil {
		return Device{}, "", err
	}
	var out Device
	err = d.update(func(f *deviceFile, now time.Time) error {
		n := 0
		for _, dev := range f.Devices {
			if !dev.Approved() && !dev.Revoked() {
				n++
			}
		}
		if n >= deviceMaxPending {
			return fmt.Errorf("%d devices are already waiting for approval — approve them or wait for their codes to expire (10 min)", deviceMaxPending)
		}
		id, err := newDeviceID(f)
		if err != nil {
			return err
		}
		out = Device{
			ID: id, Name: name, UserAgent: userAgent, Route: route, Source: source,
			Created: now, CodeSalt: salt, CodeHash: codeHash(salt, code), CodeExpires: now.Add(deviceCodeTTL),
		}
		f.Devices = append(f.Devices, out)
		return nil
	})
	if err != nil {
		return Device{}, "", err
	}
	return out, code, nil
}

// Grant adds a device approved at once (a login while policy turns approval
// off, and tests).
func (d *Devices) Grant(name, userAgent, route, source string, scopes []string) (Device, error) {
	var out Device
	err := d.update(func(f *deviceFile, now time.Time) error {
		id, err := newDeviceID(f)
		if err != nil {
			return err
		}
		out = Device{
			ID: id, Name: name, UserAgent: userAgent, Route: route, Source: source,
			Scopes: defaultScopes(scopes), Created: now, LastSeen: now, ApprovedAt: now,
		}
		f.Devices = append(f.Devices, out)
		return nil
	})
	return out, err
}

// Approve approves pending device id with its code. It needs the id AND the
// code AND, from the web, an approving device with admin; while no device is
// approved yet only the host approves (R-1). Every call counts against the
// hourly attempt limit, right or wrong (R-2). scopes empty means view.
func (d *Devices) Approve(id, code string, scopes []string, by Approver) (Device, error) {
	scopes = defaultScopes(scopes)
	for _, s := range scopes {
		if s != "view" && !containsString(by.MaxScope, s) {
			return Device{}, fmt.Errorf("scope %q is above the policy's remote.max_scope (%s)", s, strings.Join(by.MaxScope, ", "))
		}
	}
	var out Device
	var refused error
	err := d.update(func(f *deviceFile, now time.Time) error {
		if len(f.Attempts) >= deviceAttemptsMax {
			refused = fmt.Errorf("too many approval attempts in the last hour (%d) — try again later", deviceAttemptsMax)
			return nil
		}
		f.Attempts = append(f.Attempts, now)
		if !by.Host {
			if !anyApproved(f) {
				refused = errors.New("the first device is approved on the host only: ##rysh web devices approve <device-id> <code>")
				return nil
			}
			if !by.Admin {
				refused = errors.New("approving a device needs the admin scope")
				return nil
			}
		}
		i := deviceIndex(f, id)
		if id == "" || i < 0 || f.Devices[i].Approved() || f.Devices[i].Revoked() {
			refused = errors.New("no device with that id is waiting for approval")
			return nil
		}
		dev := &f.Devices[i]
		if !now.Before(dev.CodeExpires) {
			f.Devices = append(f.Devices[:i], f.Devices[i+1:]...)
			refused = errors.New("that code expired — log in again on the new device for a new one")
			return nil
		}
		if subtle.ConstantTimeCompare([]byte(codeHash(dev.CodeSalt, code)), []byte(dev.CodeHash)) != 1 {
			dev.WrongCodes++
			if dev.WrongCodes >= deviceWrongCodeMax {
				f.Devices = append(f.Devices[:i], f.Devices[i+1:]...)
				refused = fmt.Errorf("wrong code %d times — the pending device was dropped", deviceWrongCodeMax)
				return nil
			}
			refused = errors.New("wrong code")
			return nil
		}
		dev.ApprovedAt, dev.LastSeen, dev.Scopes = now, now, scopes
		dev.CodeSalt, dev.CodeHash, dev.CodeExpires, dev.WrongCodes = "", "", time.Time{}, 0
		out = *dev
		return nil
	})
	if err != nil {
		return Device{}, err
	}
	if refused != nil {
		return Device{}, refused
	}
	return out, nil
}

// NewPairing makes a pairing code for scopes (empty means view), each within
// maxScope. At most deviceMaxPending codes are open at once. The code is 16
// random bytes in hex; only its salted hash is kept.
func (d *Devices) NewPairing(scopes, maxScope []string) (Pairing, string, error) {
	scopes = defaultScopes(scopes)
	for _, s := range scopes {
		if !containsString(allRemoteScopes, s) {
			return Pairing{}, "", fmt.Errorf("unknown scope %q (one of %s)", s, strings.Join(allRemoteScopes, ", "))
		}
		if s != "view" && !containsString(maxScope, s) {
			return Pairing{}, "", fmt.Errorf("scope %q is above the policy's remote.max_scope (%s)", s, strings.Join(maxScope, ", "))
		}
	}
	code, err := randomHex(16)
	if err != nil {
		return Pairing{}, "", err
	}
	salt, err := randomHex(16)
	if err != nil {
		return Pairing{}, "", err
	}
	var out Pairing
	err = d.update(func(f *deviceFile, now time.Time) error {
		if len(f.Pairings) >= deviceMaxPending {
			return fmt.Errorf("%d pairing codes are already open — use them or wait for them to expire (10 min)", deviceMaxPending)
		}
		id, err := randomHex(4)
		if err != nil {
			return err
		}
		out = Pairing{ID: "p-" + id, Scopes: scopes, Created: now, Expires: now.Add(deviceCodeTTL), CodeSalt: salt, CodeHash: codeHash(salt, code)}
		f.Pairings = append(f.Pairings, out)
		return nil
	})
	if err != nil {
		return Pairing{}, "", err
	}
	out.CodeSalt, out.CodeHash = "", ""
	return out, code, nil
}

// RedeemPairing uses an open pairing code up and adds an approved device at
// its scopes, narrowed to today's maxScope. Every call counts against the
// hourly approval-attempt limit (R-2). The caller has checked the password.
func (d *Devices) RedeemPairing(code, name, userAgent, route, source string, maxScope []string) (Device, error) {
	var out Device
	var refused error
	err := d.update(func(f *deviceFile, now time.Time) error {
		if len(f.Attempts) >= deviceAttemptsMax {
			refused = fmt.Errorf("too many approval attempts in the last hour (%d) — try again later", deviceAttemptsMax)
			return nil
		}
		f.Attempts = append(f.Attempts, now)
		at := -1
		for i, p := range f.Pairings {
			if subtle.ConstantTimeCompare([]byte(codeHash(p.CodeSalt, code)), []byte(p.CodeHash)) == 1 {
				at = i
			}
		}
		if code == "" || at < 0 {
			refused = errors.New("that pairing code is wrong, used or expired — make a new one on the host: ##rysh web pair")
			return nil
		}
		p := f.Pairings[at]
		f.Pairings = append(f.Pairings[:at], f.Pairings[at+1:]...)
		var scopes []string
		for _, s := range p.Scopes {
			if s == "view" || containsString(maxScope, s) {
				scopes = append(scopes, s)
			}
		}
		id, err := newDeviceID(f)
		if err != nil {
			return err
		}
		out = Device{
			ID: id, Name: name, UserAgent: userAgent, Route: route, Source: source,
			Scopes: defaultScopes(scopes), Created: now, LastSeen: now, ApprovedAt: now,
		}
		f.Devices = append(f.Devices, out)
		return nil
	})
	if err != nil {
		return Device{}, err
	}
	if refused != nil {
		return Device{}, refused
	}
	return out, nil
}

// Check returns device id when its token may be used now.
func (d *Devices) Check(id string) (Device, error) {
	f, err := d.read()
	if err != nil {
		return Device{}, err
	}
	i := deviceIndex(&f, id)
	if id == "" || i < 0 {
		return Device{}, ErrDeviceUnknown
	}
	dev := f.Devices[i]
	now := d.now()
	switch {
	case dev.Revoked():
		return dev, ErrDeviceRevoked
	case !dev.Approved():
		if !now.Before(dev.CodeExpires) {
			return dev, ErrDeviceExpired
		}
		return dev, ErrDevicePending
	case now.Sub(dev.Created) >= deviceAbsoluteTTL, now.Sub(dev.LastSeen) >= deviceIdleTTL:
		return dev, ErrDeviceExpired
	}
	return dev, nil
}

// Touch records that device id was used, at most once an hour.
func (d *Devices) Touch(id string) {
	f, err := d.read()
	if err != nil {
		return
	}
	if i := deviceIndex(&f, id); i < 0 || d.now().Sub(f.Devices[i].LastSeen) < deviceTouchEvery {
		return
	}
	_ = d.update(func(f *deviceFile, now time.Time) error {
		if i := deviceIndex(f, id); i >= 0 && f.Devices[i].Approved() && !f.Devices[i].Revoked() {
			f.Devices[i].LastSeen = now
		}
		return nil
	})
}

// Revoke revokes device id (approved or pending).
func (d *Devices) Revoke(id string) (Device, error) {
	var out Device
	missing := false
	err := d.update(func(f *deviceFile, now time.Time) error {
		i := deviceIndex(f, id)
		if id == "" || i < 0 {
			missing = true
			return nil
		}
		if !f.Devices[i].Revoked() {
			f.Devices[i].RevokedAt = now
		}
		out = f.Devices[i]
		return nil
	})
	if err != nil {
		return Device{}, err
	}
	if missing {
		return Device{}, fmt.Errorf("no device %q", id)
	}
	return out, nil
}

// RevokeAll revokes every device not already revoked and reports how many.
// The caller also rotates the signing key (R-4).
func (d *Devices) RevokeAll() (int, error) {
	n := 0
	err := d.update(func(f *deviceFile, now time.Time) error {
		for i := range f.Devices {
			if !f.Devices[i].Revoked() {
				f.Devices[i].RevokedAt = now
				n++
			}
		}
		return nil
	})
	return n, err
}

// List returns the rows, oldest first.
func (d *Devices) List() ([]Device, error) {
	f, err := d.read()
	if err != nil {
		return nil, err
	}
	return f.Devices, nil
}

// read returns a copy of the registry, re-reading the file when it changed.
func (d *Devices) read() (deviceFile, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.path == "" {
		return cloneDeviceFile(d.cache), nil
	}
	fi, err := os.Stat(d.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		d.cache, d.seen = deviceFile{}, nil
		return deviceFile{}, nil
	case err != nil:
		return deviceFile{}, fmt.Errorf("web devices: %w", err)
	}
	if d.seen != nil && os.SameFile(d.seen, fi) && d.seen.ModTime().Equal(fi.ModTime()) && d.seen.Size() == fi.Size() {
		return cloneDeviceFile(d.cache), nil
	}
	f, err := loadDeviceFile(d.path)
	if err != nil {
		return deviceFile{}, err
	}
	d.cache, d.seen = f, fi
	return cloneDeviceFile(f), nil
}

// update re-reads the registry under the lock file, prunes it (expired
// pending rows, old revoked rows, attempts older than the hour), applies fn
// and writes it back whole, owner-only.
func (d *Devices) update(fn func(f *deviceFile, now time.Time) error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	if d.path == "" {
		f := cloneDeviceFile(d.cache)
		pruneDeviceFile(&f, now)
		if err := fn(&f, now); err != nil {
			return err
		}
		d.cache = f
		return nil
	}
	if err := privfile.MkdirAllOwnerOnly(filepath.Dir(d.path)); err != nil {
		return fmt.Errorf("web devices: %w", err)
	}
	lk, err := openDevicesLock(d.path + ".lock")
	if err != nil {
		return err
	}
	defer lk.Close()
	if err := lockDevices(lk); err != nil {
		return fmt.Errorf("web devices lock: %w", err)
	}
	defer unlockDevices(lk)

	f, err := loadDeviceFile(d.path)
	if err != nil {
		return err
	}
	pruneDeviceFile(&f, now)
	if err := fn(&f, now); err != nil {
		return err
	}
	f.Version = 1
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := privfile.WriteFile(d.path, append(data, '\n')); err != nil {
		return fmt.Errorf("web devices: %w", err)
	}
	d.cache, d.seen = f, nil
	if fi, err := os.Stat(d.path); err == nil {
		d.seen = fi
	}
	return nil
}

// loadDeviceFile reads the registry; a missing file is an empty one. A
// corrupt file is an error, never an empty registry that a write would then
// replace.
func loadDeviceFile(path string) (deviceFile, error) {
	var f deviceFile
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, fmt.Errorf("web devices: %w", err)
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return deviceFile{}, fmt.Errorf("web devices: parse %s: %w", path, err)
	}
	return f, nil
}

func pruneDeviceFile(f *deviceFile, now time.Time) {
	var keep []Device
	for _, dev := range f.Devices {
		switch {
		case !dev.Approved() && !dev.Revoked() && !now.Before(dev.CodeExpires):
		case dev.Revoked() && now.Sub(dev.RevokedAt) >= deviceRevokedKeep:
		default:
			keep = append(keep, dev)
		}
	}
	f.Devices = keep
	var att []time.Time
	for _, t := range f.Attempts {
		if now.Sub(t) < deviceAttemptsWindow {
			att = append(att, t)
		}
	}
	f.Attempts = att
	var pairs []Pairing
	for _, p := range f.Pairings {
		if now.Before(p.Expires) {
			pairs = append(pairs, p)
		}
	}
	f.Pairings = pairs
}

func cloneDeviceFile(f deviceFile) deviceFile {
	out := deviceFile{Version: f.Version, Attempts: append([]time.Time(nil), f.Attempts...)}
	for _, p := range f.Pairings {
		p.Scopes = append([]string(nil), p.Scopes...)
		out.Pairings = append(out.Pairings, p)
	}
	for _, dev := range f.Devices {
		dev.Scopes = append([]string(nil), dev.Scopes...)
		out.Devices = append(out.Devices, dev)
	}
	return out
}

func anyApproved(f *deviceFile) bool {
	for _, dev := range f.Devices {
		if dev.Approved() && !dev.Revoked() {
			return true
		}
	}
	return false
}

func deviceIndex(f *deviceFile, id string) int {
	for i, dev := range f.Devices {
		if dev.ID == id {
			return i
		}
	}
	return -1
}

func defaultScopes(scopes []string) []string {
	if len(scopes) == 0 {
		return []string{"view"}
	}
	return append([]string(nil), scopes...)
}

// newDeviceID is "d-" and 8 hex digits, short enough to type in the TUI.
func newDeviceID(f *deviceFile) (string, error) {
	for {
		h, err := randomHex(4)
		if err != nil {
			return "", err
		}
		if id := "d-" + h; deviceIndex(f, id) < 0 {
			return id, nil
		}
	}
}

// deviceCode is 6 uniform random digits.
func deviceCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", fmt.Errorf("device code: %w", err)
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

func codeHash(salt, code string) string {
	sum := sha256.Sum256([]byte(salt + ":" + code))
	return hex.EncodeToString(sum[:])
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("random: %w", err)
	}
	return hex.EncodeToString(b), nil
}
