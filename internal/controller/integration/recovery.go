// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/forge"
	"github.com/bitwise-media-group/patchy/internal/forgeerr"
	"github.com/bitwise-media-group/patchy/internal/ghclient"
)

// Alert fetch retry defaults. A webhook delivery is accepted (202) before
// its alert is fetched, so GitHub never redelivers one whose fetch fails:
// the receiver retries in the process, briefly, and then hands the
// repository to a recovery backfill.
const (
	// defaultFetchAttempts bounds the tries of one alert fetch: the first
	// and two retries, 30s and 60s apart (forgeerr.Backoff).
	defaultFetchAttempts = 3
	// defaultFetchMaxWait is the longest rate limit a fetch waits out in
	// the process; a longer one goes to recovery at once.
	defaultFetchMaxWait = 2 * time.Minute
)

// FetchRetry bounds the in-process retries of the alert fetch a webhook
// delivery triggers. The zero value is the defaults.
type FetchRetry struct {
	// Attempts bounds the tries of one fetch; <= 0 means 3.
	Attempts int32
	// MaxWait is the longest one wait may be (a rate limit's deadline); <= 0
	// means 2m.
	MaxWait time.Duration
	// Sleep waits for d unless ctx ends; nil means a timer (tests override).
	Sleep func(ctx context.Context, d time.Duration) error
	// Now tells time; nil means time.Now.
	Now func() time.Time
}

func (p FetchRetry) attempts() int32 {
	if p.Attempts <= 0 {
		return defaultFetchAttempts
	}
	return p.Attempts
}

func (p FetchRetry) maxWait() time.Duration {
	if p.MaxWait <= 0 {
		return defaultFetchMaxWait
	}
	return p.MaxWait
}

func (p FetchRetry) now() time.Time {
	if p.Now == nil {
		return time.Now()
	}
	return p.Now()
}

func (p FetchRetry) sleep(ctx context.Context, d time.Duration) error {
	if p.Sleep != nil {
		return p.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// retryAfter says whether attempt's failure is worth another try in the
// process, and after how long: a rate limit whose deadline is close, or a
// temporary failure while attempts remain. A permanent failure is not.
func (p FetchRetry) retryAfter(attempt int32, err error) (time.Duration, bool) {
	if attempt >= p.attempts() {
		return 0, false
	}
	now := p.now()
	if l, ok := ghclient.LimitOf(err, now); ok {
		wait := max(0, l.Until.Sub(now))
		return wait, wait <= p.maxWait()
	}
	if forge.Classify(err).Permanent {
		return 0, false
	}
	return min(forgeerr.Backoff(attempt), p.maxWait()), true
}

// FetchError is an alert fetch the receiver gave up on. It carries the
// forge's classification, and names it as the handler-error count's reason
// (webhook.ReasonError).
type FetchError struct {
	// Operation is v1alpha1.ForgeOpFetchAlert.
	Operation string
	// Failure is the classified last failure; its Reason is empty for a
	// rate limit.
	Failure forgeerr.Failure
	// Limited marks a rate limit too long to wait out in the process.
	Limited bool
	// Attempts is how many tries were made.
	Attempts int32
	// Err is the last failure.
	Err error
}

// Error implements error.
func (e *FetchError) Error() string {
	return fmt.Sprintf("could not %s after %d attempts: %v", e.Operation, e.Attempts, e.Err)
}

// Unwrap returns the last failure.
func (e *FetchError) Unwrap() error { return e.Err }

// Reason implements webhook.ReasonError: the forge reason, or RateLimited.
func (e *FetchError) Reason() string {
	if e.Limited {
		return "RateLimited"
	}
	return e.Failure.Reason
}

// fetcher fetches the alerts one Integration's deliveries name: it retries
// a failing fetch briefly, then reports the repository to recovery.
type fetcher struct {
	integ  *v1alpha1.Integration
	retry  FetchRetry
	giveUp func(ctx context.Context, integ *v1alpha1.Integration, repo ghclient.Repo, err *FetchError)
	// deferred, when it reports true, skips the fetch: the pipeline is
	// suspended, so patchy does not call the forge. The repository is filed
	// for a recovery backfill instead (held until the resume), so the alert
	// is listed then and nothing is lost.
	deferred func(ctx context.Context, integ *v1alpha1.Integration, repo ghclient.Repo) bool
}

// errFetchDeferred reports a fetch skipped because the pipeline is
// suspended; the repository went to recovery.
var errFetchDeferred = errors.New("alert fetch deferred: patchy is suspended")

// fetchAlert runs get, retrying per the policy, and gives up to recovery
// when it keeps failing.
func fetchAlert[T any](
	ctx context.Context, f *fetcher, repo ghclient.Repo, get func(context.Context) (T, error),
) (T, error) {
	var zero T
	if f.deferred != nil && f.deferred(ctx, f.integ, repo) {
		return zero, errFetchDeferred
	}
	for attempt := int32(1); ; attempt++ {
		v, err := get(ctx)
		if err == nil {
			return v, nil
		}
		if ctx.Err() != nil {
			return zero, err
		}
		wait, again := f.retry.retryAfter(attempt, err)
		if !again {
			_, limited := ghclient.LimitOf(err, f.retry.now())
			fe := &FetchError{Operation: v1alpha1.ForgeOpFetchAlert, Limited: limited, Attempts: attempt, Err: err}
			if !limited {
				fe.Failure = forge.Classify(err)
			}
			if f.giveUp != nil {
				f.giveUp(ctx, f.integ, repo, fe)
			}
			return zero, fe
		}
		if err := f.retry.sleep(ctx, wait); err != nil {
			return zero, err
		}
	}
}

// Recovery files a recovery BackfillRequest for the repositories whose
// alerts the receiver could not fetch. Only created and reopened alerts are
// fetched, so every lost alert is an open one, which a backfill lists.
//
// Repositories collect in memory per Integration; Run flushes them every
// Interval as one request per Integration, naming the repositories exactly
// (or by owner past the request's 50 entries). A repository an open request
// already covers is dropped: that walk will list it. One a recovery request
// named within Cooldown is held back until the cooldown lapses, so a
// repository whose alerts keep failing files at most one request per
// cooldown. Nothing is written to the Integration per delivery.
//
// The set is per process: a repository collected but not yet filed is lost
// if the pod dies first (the same exposure as a delivery still in the
// receiver's queue). Every replica files for its own deliveries; a duplicate
// request is harmless, since ingestion is idempotent.
type Recovery struct {
	// Client lists and creates BackfillRequests.
	Client client.Client
	// Namespace the Integrations and requests live in.
	Namespace string
	// Interval paces the flushes; <= 0 means 30s.
	Interval time.Duration
	// Cooldown holds back a repository a recovery request named recently;
	// <= 0 means 10m.
	Cooldown time.Duration
	// Log receives diagnostics; nil discards.
	Log *slog.Logger
	// Now tells time; nil means time.Now (tests override).
	Now func() time.Time

	mu      sync.Mutex
	pending map[string]map[string]ghclient.Repo // integration → lower(owner/name) → repo
}

// Recovery timing defaults.
const (
	defaultRecoveryInterval = 30 * time.Second
	defaultRecoveryCooldown = 10 * time.Minute
	// maxRecoveryEntries is BackfillRequestSpec.Repositories' MaxItems.
	maxRecoveryEntries = 50
)

// Add collects repo for the Integration's next recovery request.
func (r *Recovery) Add(integration string, repo ghclient.Repo) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending == nil {
		r.pending = map[string]map[string]ghclient.Repo{}
	}
	if r.pending[integration] == nil {
		r.pending[integration] = map[string]ghclient.Repo{}
	}
	r.pending[integration][strings.ToLower(repo.String())] = repo
}

// Pending reports how many repositories wait to be filed for integration.
func (r *Recovery) Pending(integration string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.pending[integration])
}

// Start flushes every Interval until ctx ends, then once more. It
// implements manager.Runnable, and runs on every replica, since each
// receives its own deliveries.
func (r *Recovery) Start(ctx context.Context) error {
	interval := r.Interval
	if interval <= 0 {
		interval = defaultRecoveryInterval
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			// A last flush on the way out narrows the window in which a
			// collected repository dies with the pod.
			flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			r.Flush(flushCtx)
			cancel()
			return nil
		case <-t.C:
			r.Flush(ctx)
		}
	}
}

// NeedLeaderElection implements manager.LeaderElectionRunnable: every
// replica files for the deliveries it accepted.
func (r *Recovery) NeedLeaderElection() bool { return false }

// Flush files the collected repositories. A repository whose request could
// not be created stays collected for the next flush.
func (r *Recovery) Flush(ctx context.Context) {
	r.mu.Lock()
	batch := r.pending
	r.pending = nil
	r.mu.Unlock()
	if len(batch) == 0 {
		return
	}

	var list v1alpha1.BackfillRequestList
	if err := r.Client.List(ctx, &list, client.InNamespace(r.Namespace)); err != nil {
		r.log().LogAttrs(ctx, slog.LevelWarn, "list backfill requests for recovery", slog.Any("error", err))
		r.requeue(batch)
		return
	}
	now := r.now()
	for _, integration := range slices.Sorted(maps.Keys(batch)) {
		repos := batch[integration]
		var file []ghclient.Repo
		held := map[string]ghclient.Repo{}
		for key, repo := range repos {
			switch coverage(list.Items, integration, repo, now, r.cooldown()) {
			case covered:
			case cooling:
				held[key] = repo
			default:
				file = append(file, repo)
			}
		}
		if len(held) > 0 {
			r.requeue(map[string]map[string]ghclient.Repo{integration: held})
		}
		for _, entries := range recoveryEntries(file) {
			if err := r.file(ctx, integration, entries); err != nil {
				r.log().LogAttrs(ctx, slog.LevelWarn, "file recovery backfill",
					slog.String("integration", integration), slog.Any("error", err))
				r.requeue(map[string]map[string]ghclient.Repo{integration: reposOf(file)})
				break
			}
		}
	}
}

// file creates one recovery request.
func (r *Recovery) file(ctx context.Context, integration string, entries []string) error {
	bfr := &v1alpha1.BackfillRequest{
		GenerateName: "recovery-", Namespace: r.Namespace,
		Spec: v1alpha1.BackfillRequestSpec{
			IntegrationRef: v1alpha1.LocalObjectReference{Name: integration},
			RequestedBy:    v1alpha1.BackfillRecoveryRequester,
			Repositories:   entries,
			Via:            v1alpha1.BackfillViaRecovery,
		},
	}
	if err := r.Client.Create(ctx, bfr); err != nil {
		return err
	}
	r.log().LogAttrs(ctx, slog.LevelInfo, "filed a recovery backfill for alerts that could not be fetched",
		slog.String("integration", integration), slog.String("request", bfr.Name),
		slog.Int("entries", len(entries)))
	return nil
}

// requeue puts repositories back for the next flush.
func (r *Recovery) requeue(batch map[string]map[string]ghclient.Repo) {
	for integration, repos := range batch {
		for _, repo := range repos {
			r.Add(integration, repo)
		}
	}
}

func (r *Recovery) cooldown() time.Duration {
	if r.Cooldown <= 0 {
		return defaultRecoveryCooldown
	}
	return r.Cooldown
}

func (r *Recovery) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

func (r *Recovery) log() *slog.Logger {
	if r.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return r.Log
}

// recoveryCover is what the existing requests mean for one repository.
type recoveryCover int

const (
	// uncovered: file it.
	uncovered recoveryCover = iota
	// covered: an open request will walk it; drop it.
	covered
	// cooling: a recovery request named it within the cooldown; hold it.
	cooling
)

// coverage decides what to do with repo given the namespace's requests.
func coverage(
	reqs []v1alpha1.BackfillRequest, integration string, repo ghclient.Repo, now time.Time, cooldown time.Duration,
) recoveryCover {
	out := uncovered
	for i := range reqs {
		b := &reqs[i]
		if b.Spec.IntegrationRef.Name != integration || !ghclient.RepoMatches(b.Spec.Repositories, repo) {
			continue
		}
		awaiting := b.Spec.Via == v1alpha1.BackfillViaRequested && b.Spec.Decision == nil
		if !b.Status.Phase.Terminal() && !awaiting {
			return covered
		}
		if b.Spec.Via == v1alpha1.BackfillViaRecovery && now.Sub(b.CreationTimestamp.Time) < cooldown {
			out = cooling
		}
	}
	return out
}

// recoveryEntries turns repositories into request filters: exact names when
// they fit one request, otherwise one "owner/" prefix per owner, split into
// requests of at most 50 entries.
func recoveryEntries(repos []ghclient.Repo) [][]string {
	if len(repos) == 0 {
		return nil
	}
	var entries []string
	if len(repos) <= maxRecoveryEntries {
		for _, repo := range repos {
			entries = append(entries, repo.String())
		}
	} else {
		owners := map[string]bool{}
		for _, repo := range repos {
			owners[strings.ToLower(repo.Owner)] = true
		}
		for owner := range owners {
			entries = append(entries, owner+"/")
		}
	}
	slices.Sort(entries)
	return slices.Collect(slices.Chunk(entries, maxRecoveryEntries))
}

// reposOf keys repositories for the pending set.
func reposOf(repos []ghclient.Repo) map[string]ghclient.Repo {
	out := make(map[string]ghclient.Repo, len(repos))
	for _, repo := range repos {
		out[strings.ToLower(repo.String())] = repo
	}
	return out
}

// giveUpFetch is the receiver's give-up for one alert fetch: log it, record
// a Warning on the Integration (the recorder merges repeats), and collect
// the repository for a recovery backfill.
func (r *Receiver) giveUpFetch(ctx context.Context, integ *v1alpha1.Integration, repo ghclient.Repo, err *FetchError) {
	r.log().LogAttrs(ctx, slog.LevelWarn, "could not fetch a delivered alert; filing it for a recovery backfill",
		slog.String("integration", integ.Name), slog.String("repository", repo.String()),
		slog.String("reason", err.Reason()), slog.Int("attempts", int(err.Attempts)), slog.Any("error", err.Err))
	if r.Events != nil {
		r.Events.Eventf(integ, nil, corev1.EventTypeWarning, v1alpha1.ReasonForgeError, "FetchAlert",
			"could not %s (%s); its repository is filed for a recovery backfill", err.Operation, err.Reason())
	}
	r.Recovery.Add(integ.Name, repo)
}
