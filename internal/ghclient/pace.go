// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package ghclient

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/go-github/v93/github"
)

// WritePace limits the content-creating requests (POST, PATCH, PUT, DELETE)
// one GitHub identity sends. GitHub's secondary rate limits allow about 80
// such requests a minute and 500 an hour, and ask for them to be sent one at
// a time, at least a second apart. The zero value disables pacing.
type WritePace struct {
	// Interval is the least time between two writes. 0 means no spacing.
	Interval time.Duration
	// PerHour caps the writes in any rolling hour. 0 means no cap.
	PerHour int
}

// Validate rejects negative settings.
func (p WritePace) Validate() error {
	if p.Interval < 0 {
		return fmt.Errorf("github write interval %v is negative", p.Interval)
	}
	if p.PerHour < 0 {
		return fmt.Errorf("github writes per hour %d is negative", p.PerHour)
	}
	return nil
}

// DefaultWritePace stays under GitHub's documented guidance: one write a
// second (60 a minute, against about 80) and 450 an hour (against 500).
var DefaultWritePace = WritePace{Interval: time.Second, PerHour: 450}

// maxPaceWait is the longest a request waits in the process for its write
// slot. A later slot fails the request with a RateLimitedError instead, so a
// reconciler requeues rather than holding a worker for minutes.
const maxPaceWait = maxWait

// RateLimitedError reports that GitHub will not accept a request from this
// identity before Until: GitHub said so (a secondary or primary rate limit
// that the transport could not wait out), or patchy's own write pacing has
// no slot for it sooner. The request never reached GitHub.
type RateLimitedError struct {
	// Until is the earliest time a retry can succeed.
	Until time.Time
	// Reason is "secondary", "primary" or "paced".
	Reason string
}

// Error implements error.
func (e *RateLimitedError) Error() string {
	return fmt.Sprintf("github %s rate limit: retry after %s", e.Reason, e.Until.UTC().Format(time.RFC3339))
}

// Rate-limit reasons.
const (
	ReasonSecondary = "secondary"
	ReasonPrimary   = "primary"
	ReasonPaced     = "paced"
)

// secondaryFallback is how long to wait after a secondary rate limit that
// carried no Retry-After. GitHub's guidance is at least a minute.
const secondaryFallback = time.Minute

// LimitOf reports whether err (anywhere in its chain) is a GitHub rate
// limit and, if so, which kind and the earliest time a retry can succeed. It
// recognises RateLimitedError and go-github's AbuseRateLimitError (a
// secondary limit) and RateLimitError (the primary budget).
func LimitOf(err error, now time.Time) (RateLimitedError, bool) {
	if rle, ok := errors.AsType[*RateLimitedError](err); ok {
		return *rle, true
	}
	if abuse, ok := errors.AsType[*github.AbuseRateLimitError](err); ok {
		if abuse.RetryAfter != nil {
			return RateLimitedError{Until: now.Add(*abuse.RetryAfter), Reason: ReasonSecondary}, true
		}
		return RateLimitedError{Until: now.Add(secondaryFallback), Reason: ReasonSecondary}, true
	}
	if primary, ok := errors.AsType[*github.RateLimitError](err); ok {
		until := primary.Rate.Reset.Time
		if !until.After(now) {
			until = now.Add(secondaryFallback)
		}
		return RateLimitedError{Until: until, Reason: ReasonPrimary}, true
	}
	return RateLimitedError{}, false
}

// RetryAt is LimitOf's deadline alone.
func RetryAt(err error, now time.Time) (time.Time, bool) {
	l, ok := LimitOf(err, now)
	return l.Until, ok
}

// maxJitter bounds the random delay RequeueAfter adds to a deadline.
const maxJitter = 30 * time.Second

// RequeueAfter turns a rate-limit error into the delay a reconciler should
// requeue after: until the limit lifts, plus up to 30 seconds of jitter so
// the objects that were waiting do not all retry at the same moment. ok is
// false for any other error.
func RequeueAfter(err error, now time.Time) (time.Duration, bool) {
	until, ok := RetryAt(err, now)
	if !ok {
		return 0, false
	}
	return max(0, until.Sub(now)) + rand.N(maxJitter), true //nolint:gosec // jitter, not security
}

// pacing is the process-wide write pace every identity is created with.
var pacing = struct {
	mu   sync.Mutex
	pace WritePace
}{}

// SetWritePace sets the write pace for every GitHub identity in the process,
// including identities already in use. The controllers that write to GitHub
// call it once at startup; until then writes are not paced, though rate
// limits GitHub reports are still honoured.
func SetWritePace(p WritePace) {
	pacing.mu.Lock()
	pacing.pace = p
	pacing.mu.Unlock()
	identities.mu.Lock()
	defer identities.mu.Unlock()
	for _, id := range identities.m {
		id.mu.Lock()
		id.pace = p
		id.mu.Unlock()
	}
}

// identity is the shared rate-limit state of one GitHub identity: an App
// installation or a token. GitHub applies its limits per identity, so every
// client acting as the same identity in this process shares one.
type identity struct {
	mu      sync.Mutex
	pace    WritePace
	next    time.Time   // the earliest slot Interval allows
	writes  []time.Time // write slots handed out in the last hour, oldest first
	blocked time.Time   // GitHub refuses requests until then
	reason  string      // why blocked
	used    time.Time   // last activity, for pruning
}

// identities is the process-wide registry, keyed by identity.
var identities = struct {
	mu sync.Mutex
	m  map[string]*identity
}{m: make(map[string]*identity)}

// pruneAt is the registry size past which idle token identities are
// dropped. User tokens each add one, so the registry would otherwise only
// grow. Installation identities are never dropped: there is one per
// installation, and the cached installation clients hold theirs.
const pruneAt = 256

// identityFor returns the shared state for key, creating it if needed.
func identityFor(key string, now time.Time) *identity {
	identities.mu.Lock()
	defer identities.mu.Unlock()
	if id, ok := identities.m[key]; ok {
		return id
	}
	if len(identities.m) >= pruneAt {
		for k, id := range identities.m {
			if strings.Contains(k, tokenMarker) && id.idle(now) {
				delete(identities.m, k)
			}
		}
	}
	pacing.mu.Lock()
	id := &identity{pace: pacing.pace, used: now}
	pacing.mu.Unlock()
	identities.m[key] = id
	return id
}

// idle reports whether the identity holds no state worth keeping: unused
// for an hour (so its hourly window is empty) and not blocked.
func (id *identity) idle(now time.Time) bool {
	id.mu.Lock()
	defer id.mu.Unlock()
	return now.Sub(id.used) > time.Hour && !now.Before(id.blocked)
}

// admit decides whether a request may go now. It fails fast while GitHub
// has the identity blocked. A write also takes the next slot the pace
// allows, and admit returns how long to wait for it; a slot further away
// than maxPaceWait is not taken, and the request fails instead.
func (id *identity) admit(now time.Time, write bool) (time.Duration, error) {
	id.mu.Lock()
	defer id.mu.Unlock()
	id.used = now
	if now.Before(id.blocked) {
		return 0, &RateLimitedError{Until: id.blocked, Reason: id.reason}
	}
	if !write {
		return 0, nil
	}
	cutoff := now.Add(-time.Hour)
	drop := 0
	for drop < len(id.writes) && !id.writes[drop].After(cutoff) {
		drop++
	}
	id.writes = id.writes[drop:]

	slot := now
	if id.pace.Interval > 0 && id.next.After(slot) {
		slot = id.next
	}
	if n := id.pace.PerHour; n > 0 && len(id.writes) >= n {
		if free := id.writes[len(id.writes)-n].Add(time.Hour); free.After(slot) {
			slot = free
		}
	}
	wait := slot.Sub(now)
	if wait > maxPaceWait {
		return 0, &RateLimitedError{Until: slot, Reason: ReasonPaced}
	}
	id.next = slot.Add(id.pace.Interval)
	if id.pace.PerHour > 0 {
		id.writes = append(id.writes, slot)
	}
	return wait, nil
}

// block records that GitHub refuses the identity's requests until until.
func (id *identity) block(until time.Time, reason string) {
	id.mu.Lock()
	defer id.mu.Unlock()
	if until.After(id.blocked) {
		id.blocked, id.reason = until, reason
	}
}

// pacedTransport applies an identity's shared limits around a transport:
// it fails requests fast while GitHub has the identity blocked, paces its
// writes, and records any rate limit a response reports.
type pacedTransport struct {
	base http.RoundTripper
	id   *identity
}

// newPacedTransport wraps base with the shared state of the identity key.
func newPacedTransport(base http.RoundTripper, key string) *pacedTransport {
	return &pacedTransport{base: base, id: identityFor(key, time.Now())}
}

// RoundTrip implements http.RoundTripper.
func (t *pacedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	wait, err := t.id.admit(time.Now(), isWrite(req.Method))
	if err != nil {
		closeBody(req)
		return nil, err
	}
	if err := sleep(req.Context(), wait); err != nil {
		closeBody(req)
		return nil, err
	}
	resp, err := t.base.RoundTrip(req)
	if err == nil {
		if until, reason, ok := blockedUntil(resp, time.Now()); ok {
			t.id.block(until, reason)
		}
	}
	return resp, err
}

// isWrite reports whether method creates or changes content.
func isWrite(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete:
		return true
	}
	return false
}

// closeBody honours the RoundTripper contract on a request that is never
// sent: its body must still be closed.
func closeBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

// blockedUntil reads a rate-limit rejection the transport below gave up on:
// the Retry-After deadline (a secondary limit), or the x-ratelimit-reset
// epoch when the primary budget is spent.
func blockedUntil(resp *http.Response, now time.Time) (time.Time, string, bool) {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return time.Time{}, "", false
	}
	if s := resp.Header.Get("Retry-After"); s != "" {
		if secs, err := strconv.Atoi(s); err == nil && secs > 0 {
			return now.Add(time.Duration(secs) * time.Second), ReasonSecondary, true
		}
	}
	if resp.Header.Get("X-Ratelimit-Remaining") == "0" {
		if epoch, err := strconv.ParseInt(resp.Header.Get("X-Ratelimit-Reset"), 10, 64); err == nil {
			if reset := time.Unix(epoch, 0); reset.After(now) {
				return reset, ReasonPrimary, true
			}
		}
	}
	return time.Time{}, "", false
}

// installationKey identifies an App installation on one GitHub host.
func installationKey(apiRoot string, id int64) string {
	return apiRoot + "#installation/" + strconv.FormatInt(id, 10)
}

// tokenKey identifies a token on one GitHub host. A scoped token the App
// minted resolves to its installation, so a push shares the installation's
// limits; any other token is its own identity, keyed by a hash so the
// registry never holds the token itself.
func tokenKey(apiRoot, token string) string {
	sum := sha256.Sum256([]byte(token))
	h := hex.EncodeToString(sum[:16])
	scoped.mu.Lock()
	defer scoped.mu.Unlock()
	if s, ok := scoped.m[h]; ok {
		return s.key
	}
	return apiRoot + tokenMarker + h
}

// tokenMarker separates the host from the hash in a token identity's key.
const tokenMarker = "#token/"

// scoped maps the hash of each scoped token the App minted to its
// installation's identity, until the token expires.
var scoped = struct {
	mu sync.Mutex
	m  map[string]scopedToken
}{m: make(map[string]scopedToken)}

// scopedToken is one minted token's identity and expiry.
type scopedToken struct {
	key     string
	expires time.Time
}

// rememberScoped records that token acts as the installation key until
// expires, dropping entries for tokens that have already expired.
func rememberScoped(token, key string, expires, now time.Time) {
	sum := sha256.Sum256([]byte(token))
	scoped.mu.Lock()
	defer scoped.mu.Unlock()
	for h, s := range scoped.m {
		if !now.Before(s.expires) {
			delete(scoped.m, h)
		}
	}
	scoped.m[hex.EncodeToString(sum[:16])] = scopedToken{key: key, expires: expires}
}
