// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package source

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/artifact"
	"github.com/bitwise-media-group/patchy/internal/forge"
	"github.com/bitwise-media-group/patchy/internal/forgeerr"
	"github.com/bitwise-media-group/patchy/internal/ghclient"
	"github.com/bitwise-media-group/patchy/internal/pause"
)

// DefaultMaxArtifactBytes caps a stored tarball; larger repositories stall
// the Repository instead of exhausting artifact storage.
const DefaultMaxArtifactBytes = int64(1) << 30 // 1 GiB

// RepositoryReconciler produces the SHA-pinned tarball artifact for each
// Repository: resolve the covering Forge, pin the head SHA once, download
// the archive, publish it through the artifact store.
type RepositoryReconciler struct {
	client.Client
	// Forges resolves and authenticates forge access.
	Forges *forge.Store
	// Artifacts stores and serves the tarballs.
	Artifacts *artifact.Store
	// MaxArtifactBytes caps a tarball; zero means DefaultMaxArtifactBytes.
	MaxArtifactBytes int64
	// ClientFor returns the forge API client for a resolution; nil uses the
	// Forges store (tests substitute a fake).
	ClientFor func(ctx context.Context, res *forge.Resolved) (forgeClient, error)
	// ForgeRetry decides how long a failing fetch is retried before the
	// Repository stalls for a human retry.
	ForgeRetry forgeerr.Policy
	// Now tells time; nil means time.Now.
	Now func() time.Time
	// Log receives reconcile diagnostics; nil discards.
	Log *slog.Logger

	// sweep runs withdrawAll once, before the first reconcile.
	sweep sync.Once
	// paused are the Repositories waiting for the pipeline to resume.
	paused pause.Held
}

// clientFor returns the forge API client: ClientFor when set (tests), else
// the Forges store.
func (r *RepositoryReconciler) clientFor(ctx context.Context, res *forge.Resolved) (forgeClient, error) {
	if r.ClientFor != nil {
		return r.ClientFor(ctx, res)
	}
	return r.Forges.Client(ctx, res)
}

// Reconcile implements the Repository control loop.
func (r *RepositoryReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	r.sweep.Do(func() { r.withdrawAll(ctx) })
	var repo v1alpha1.Repository
	if err := r.Get(ctx, req.NamespacedName, &repo); err != nil {
		if kerrors.IsNotFound(err) {
			// The object is gone; the artifact is local state keyed by name.
			r.Artifacts.Delete(req.String())
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if !repo.DeletionTimestamp.IsZero() {
		r.Artifacts.Delete(req.String())
		return ctrl.Result{}, nil
	}

	owners, needed, err := r.needed(ctx, &repo)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !needed {
		return ctrl.Result{}, r.release(ctx, &repo)
	}

	info, stored, err := r.withdrawLost(ctx, &repo, req.String())
	if kerrors.IsConflict(err) {
		return ctrl.Result{Requeue: true}, nil
	} else if err != nil {
		return ctrl.Result{}, err
	}

	// While the whole pipeline is suspended nothing is fetched from the
	// forge; the resume wakes the Repository. An artifact already stored
	// stays served.
	if suspended, err := pause.Suspended(ctx, r.Client, repo.Namespace); err != nil {
		return ctrl.Result{}, err
	} else if suspended {
		r.paused.Hold(req.NamespacedName)
		return ctrl.Result{}, nil
	}

	if res, held := r.held(ctx, &repo, owners); held {
		return res, nil
	}

	res, err := r.Forges.Resolve(ctx, repo.Namespace, repo.Spec.URL)
	if err != nil {
		return ctrl.Result{}, r.fail(ctx, &repo, forgeFailReason(err), err)
	}

	gh, err := r.clientFor(ctx, res)
	if err != nil {
		return r.forgeFailed(ctx, &repo, "CredentialInvalid", err)
	}

	sha, err := pinSHA(ctx, &repo, gh, res)
	if err != nil {
		return r.forgeFailed(ctx, &repo, "ResolveFailed", err)
	}

	// A copy at the same repository and SHA, fetched for another finding's
	// Repository, is shared rather than downloaded again.
	fetched := false
	if !stored {
		info, stored = r.Artifacts.Adopt(req.String(), artifact.Ref(repo.Spec.URL, sha))
	}
	if !stored {
		fetched = true
		if info, err = r.fetch(ctx, gh, res, sha, artifact.Ref(repo.Spec.URL, sha), req.String()); err != nil {
			if tooBig, ok := errors.AsType[*tooLargeError](err); ok {
				return ctrl.Result{}, r.stall(ctx, &repo, sha, tooBig)
			}
			if dl, ok := errors.AsType[*downloadError](err); ok {
				return r.forgeFailed(ctx, &repo, "FetchFailed", dl.err)
			}
			return ctrl.Result{}, r.fail(ctx, &repo, "FetchFailed", err)
		}
	}

	return r.publish(ctx, &repo, res, sha, info, fetched)
}

// pinSHA returns the Repository's commit: the one already pinned, or the
// branch head, resolved exactly once. Investigation and remediation must see
// the same tree, and it is the eventual push base.
func pinSHA(ctx context.Context, repo *v1alpha1.Repository, gh forgeClient, res *forge.Resolved) (string, error) {
	if sha := repo.Status.ResolvedSHA; sha != "" {
		return sha, nil
	}
	branch := repo.Spec.Ref.Branch
	if branch == "" {
		var err error
		if branch, err = gh.DefaultBranch(ctx, res.Repo); err != nil {
			return "", err
		}
	}
	return gh.HeadSHA(ctx, res.Repo, branch)
}

// withdrawLost returns what the store holds for key. When the status
// advertises an artifact the store does not hold (after a restart it is
// empty while the status still names the old URL as Ready), it withdraws it
// first, so no run launches from a URL that would 404 while the fetch is
// retried or backs off.
func (r *RepositoryReconciler) withdrawLost(
	ctx context.Context, repo *v1alpha1.Repository, key string,
) (*artifact.Info, bool, error) {
	info, stored := r.Artifacts.Get(key)
	if a := repo.Status.Artifact; a != nil && (!stored || a.URL != info.URL || a.Digest != info.Digest) {
		if err := r.markMissing(ctx, repo); err != nil {
			return nil, false, err
		}
	}
	return info, stored, nil
}

// publish records the served artifact on the Repository's status, writing
// only when something changed.
func (r *RepositoryReconciler) publish(
	ctx context.Context, repo *v1alpha1.Repository, res *forge.Resolved, sha string, info *artifact.Info, fetched bool,
) (ctrl.Result, error) {
	before := repo.Status.DeepCopy()
	// The API keeps whole seconds: compare at the precision it stores, or
	// every pass would see a "changed" timestamp and write it again.
	fetchedAt := metav1.NewTime(info.FetchedAt).Rfc3339Copy()
	repo.Status.ResolvedSHA = sha
	repo.Status.Forge = &v1alpha1.LocalObjectReference{Name: res.Forge.Name}
	repo.Status.Artifact = &v1alpha1.Artifact{
		URL:           info.URL,
		Digest:        info.Digest,
		SizeBytes:     info.Size,
		LastFetchedAt: &fetchedAt,
	}
	meta.SetStatusCondition(&repo.Status.Conditions, metav1.Condition{
		Type:               v1alpha1.ConditionReady,
		Status:             metav1.ConditionTrue,
		Reason:             "ArtifactReady",
		ObservedGeneration: repo.Generation,
	})
	meta.RemoveStatusCondition(&repo.Status.Conditions, v1alpha1.ConditionStalled)
	repo.Status.ForgeError = nil
	repo.Status.ObservedGeneration = repo.Generation
	// Every status write is a watch event that reconciles this Repository
	// again, so an unchanged status is not written: writing it anyway (a
	// fresh timestamp each pass) re-queued the object forever and starved
	// the Repositories that did need a fetch.
	if equality.Semantic.DeepEqual(before, &repo.Status) {
		return ctrl.Result{}, nil
	}
	if err := r.Status().Update(ctx, repo); err != nil {
		if kerrors.IsConflict(err) {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, err
	}
	if fetched {
		r.log().LogAttrs(ctx, slog.LevelInfo, "repository artifact ready",
			slog.String("repository", repo.Namespace+"/"+repo.Name),
			slog.String("sha", sha),
			slog.Int64("bytes", info.Size))
	}
	return ctrl.Result{}, nil
}

// activePhases are the Finding phases from which a run can launch without a
// human acting first: the investigation gate (Enhanced, including a retried
// or rechecked finding), a granted investigation (Investigating), the
// remediation scheduler (Queued) and a granted remediation (Remediating).
// Every other phase reaches one of these only through a gate (approval,
// revival, retry), whose phase change re-requests the artifact.
var activePhases = map[v1alpha1.Phase]bool{
	v1alpha1.PhaseEnhanced:      true,
	v1alpha1.PhaseInvestigating: true,
	v1alpha1.PhaseQueued:        true,
	v1alpha1.PhaseRemediating:   true,
}

// needed reports whether the Repository's artifact must be held, and returns
// the Findings that own it. A Repository is shared by every finding admitted
// on its repository and branch in one window, each an owner reference. It
// is held while any owner is in an active phase. A Repository with no
// Finding owner is always held (nothing says it is idle). One whose owners
// are all gone or idle is not: its artifact is dropped, and fetched again
// when one of them returns to an active phase.
func (r *RepositoryReconciler) needed(
	ctx context.Context, repo *v1alpha1.Repository,
) ([]*v1alpha1.Finding, bool, error) {
	var owners []*v1alpha1.Finding
	refs, needed := 0, false
	for _, ref := range repo.OwnerReferences {
		if ref.Kind != "Finding" || ref.APIVersion != v1alpha1.GroupVersion.String() {
			continue
		}
		refs++
		var fnd v1alpha1.Finding
		if err := r.Get(ctx, types.NamespacedName{Namespace: repo.Namespace, Name: ref.Name}, &fnd); err != nil {
			if kerrors.IsNotFound(err) {
				continue // garbage collection drops the reference
			}
			return nil, false, err
		}
		if fnd.UID != ref.UID {
			continue
		}
		owners = append(owners, &fnd)
		needed = needed || activePhases[fnd.Status.Phase]
	}
	return owners, needed || refs == 0, nil
}

// release drops the artifact of a Repository whose finding cannot launch a
// run, and says so on its status: no artifact, Ready=False (Inactive). The
// pinned SHA, and any forge error a human must still see, are kept.
func (r *RepositoryReconciler) release(ctx context.Context, repo *v1alpha1.Repository) error {
	key := repo.Namespace + "/" + repo.Name
	_, stored := r.Artifacts.Get(key)
	r.Artifacts.Delete(key)
	before := repo.Status.DeepCopy()
	repo.Status.Artifact = nil
	meta.SetStatusCondition(&repo.Status.Conditions, metav1.Condition{
		Type:               v1alpha1.ConditionReady,
		Status:             metav1.ConditionFalse,
		Reason:             ReasonInactive,
		Message:            "the finding cannot launch a run; the artifact is fetched again when it can",
		ObservedGeneration: repo.Generation,
	})
	if equality.Semantic.DeepEqual(before, &repo.Status) {
		return nil
	}
	if err := r.Status().Update(ctx, repo); err != nil {
		return client.IgnoreNotFound(err)
	}
	if stored {
		r.log().LogAttrs(ctx, slog.LevelInfo, "repository artifact released",
			slog.String("repository", key))
	}
	return nil
}

// withdrawAll withdraws, in one pass, every artifact a Repository's status
// advertises but the store does not hold. After a restart that is all of
// them: the store is empty, and every status still names its old URL as
// Ready. Reconciling them one by one would leave the last of them looking
// Ready (and launchable) until its turn came, behind every download before
// it. The pass makes no forge calls, so it takes only as long as the status
// writes. It runs on the leader only (it is called from Reconcile), and a
// Repository it fails to write is withdrawn by its own reconcile instead.
func (r *RepositoryReconciler) withdrawAll(ctx context.Context) {
	var repos v1alpha1.RepositoryList
	if err := r.List(ctx, &repos); err != nil {
		r.log().LogAttrs(ctx, slog.LevelWarn, "list repositories to withdraw lost artifacts", slog.Any("error", err))
		return
	}
	withdrawn := 0
	for i := range repos.Items {
		repo := &repos.Items[i]
		if !repo.DeletionTimestamp.IsZero() {
			continue
		}
		advertised := repo.Status.Artifact != nil
		_, _, err := r.withdrawLost(ctx, repo, repo.Namespace+"/"+repo.Name)
		switch {
		case err != nil:
			r.log().LogAttrs(ctx, slog.LevelWarn, "withdraw lost artifact",
				slog.String("repository", repo.Namespace+"/"+repo.Name), slog.Any("error", err))
		case advertised && repo.Status.Artifact == nil:
			withdrawn++
		}
	}
	if withdrawn > 0 {
		r.log().LogAttrs(ctx, slog.LevelInfo, "withdrew artifacts the store no longer holds",
			slog.Int("repositories", withdrawn))
	}
}

// markMissing withdraws an artifact the store no longer holds (a restart
// emptied it): no artifact, Ready=False (ArtifactMissing), until the fetch
// that follows publishes a fresh one.
func (r *RepositoryReconciler) markMissing(ctx context.Context, repo *v1alpha1.Repository) error {
	repo.Status.Artifact = nil
	meta.SetStatusCondition(&repo.Status.Conditions, metav1.Condition{
		Type:               v1alpha1.ConditionReady,
		Status:             metav1.ConditionFalse,
		Reason:             ReasonArtifactMissing,
		Message:            "the artifact store no longer holds this artifact; fetching it again",
		ObservedGeneration: repo.Generation,
	})
	return r.Status().Update(ctx, repo)
}

// Ready condition reasons for a Repository with no artifact to serve.
const (
	// ReasonInactive: the owning finding is in a phase that cannot launch a
	// run, so no artifact is held.
	ReasonInactive = "Inactive"
	// ReasonArtifactMissing: the status named an artifact the store no
	// longer holds (the source-controller restarted); it is being fetched
	// again.
	ReasonArtifactMissing = "ArtifactMissing"
)

// tooLargeError marks a tarball over the cap: a stall, not a retry.
type tooLargeError struct{ max int64 }

func (e *tooLargeError) Error() string {
	return fmt.Sprintf("tarball exceeds the %d-byte artifact cap", e.max)
}

// downloadError marks the forge refusing the tarball, as opposed to the
// artifact store failing to keep it.
type downloadError struct{ err error }

func (e *downloadError) Error() string { return e.err.Error() }
func (e *downloadError) Unwrap() error { return e.err }

// fetch downloads the tarball at sha and stores it for key under ref.
func (r *RepositoryReconciler) fetch(
	ctx context.Context, gh forgeClient, res *forge.Resolved, sha, ref, key string,
) (*artifact.Info, error) {
	rc, err := gh.Tarball(ctx, res.Repo, sha)
	if err != nil {
		return nil, &downloadError{err: err}
	}
	defer func() { _ = rc.Close() }()
	maxBytes := r.MaxArtifactBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxArtifactBytes
	}
	info, err := r.Artifacts.Put(key, ref, rc, maxBytes)
	if errors.Is(err, artifact.ErrTarballTooLarge) {
		r.Artifacts.Delete(key)
		return nil, &tooLargeError{max: maxBytes}
	}
	return info, err
}

// forgeClient is the subset of ghclient.Client the reconciler needs; tests
// substitute a fake via ClientFor.
type forgeClient interface {
	DefaultBranch(ctx context.Context, repo ghclient.Repo) (string, error)
	HeadSHA(ctx context.Context, repo ghclient.Repo, branch string) (string, error)
	Tarball(ctx context.Context, repo ghclient.Repo, ref string) (io.ReadCloser, error)
}

// fail records a not-ready condition for an error that is not the forge's:
// forge resolution (which waits for a Forge or spec change) and the artifact
// store (which backs off on the work queue).
func (r *RepositoryReconciler) fail(ctx context.Context, repo *v1alpha1.Repository, reason string, cause error) error {
	meta.SetStatusCondition(&repo.Status.Conditions, metav1.Condition{
		Type:               v1alpha1.ConditionReady,
		Status:             metav1.ConditionFalse,
		Reason:             reason,
		Message:            cause.Error(),
		ObservedGeneration: repo.Generation,
	})
	repo.Status.ObservedGeneration = repo.Generation
	if err := r.Status().Update(ctx, repo); err != nil && !kerrors.IsConflict(err) {
		return errors.Join(cause, err)
	}
	// Configuration errors wait for a Forge/spec change; everything else
	// backs off and retries.
	if errors.Is(cause, forge.ErrNoMatch) || errors.Is(cause, forge.ErrAmbiguous) {
		r.log().LogAttrs(ctx, slog.LevelWarn, "repository unresolvable",
			slog.String("repository", repo.Name), slog.Any("error", cause))
		return nil
	}
	return cause
}

// forgeFailed handles a forge error while resolving or downloading the
// repository. A rate limit requeues at its deadline and spends nothing.
// Anything else is classified and recorded as status.forgeError, with
// Ready=False (reason: the stage that failed): a temporary failure retries
// with backoff, and a permanent one, or one past the retry window, stalls
// (Stalled=True, reason: the forge error reason) until a human retries the
// owning Finding.
func (r *RepositoryReconciler) forgeFailed(
	ctx context.Context, repo *v1alpha1.Repository, readyReason string, cause error,
) (ctrl.Result, error) {
	now := r.now()
	if after, limited := ghclient.RequeueAfter(cause, now); limited {
		meta.SetStatusCondition(&repo.Status.Conditions, metav1.Condition{
			Type: v1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonRateLimited,
			Message: cause.Error(), ObservedGeneration: repo.Generation,
		})
		if err := r.Status().Update(ctx, repo); err != nil && !kerrors.IsConflict(err) {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: after}, nil
	}
	pl, _ := pause.Get(ctx, r.Client, repo.Namespace) // a failed read counts the window unshifted
	next := r.ForgeRetry.RecordPaused(repo.Status.ForgeError, v1alpha1.ForgeOpFetchRepository,
		forge.Classify(cause), now, pl)
	repo.Status.ForgeError = &next
	meta.SetStatusCondition(&repo.Status.Conditions, metav1.Condition{
		Type: v1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: readyReason,
		Message: next.Message, ObservedGeneration: repo.Generation,
	})
	if next.Stalled() {
		meta.SetStatusCondition(&repo.Status.Conditions, metav1.Condition{
			Type: v1alpha1.ConditionStalled, Status: metav1.ConditionTrue, Reason: next.Reason,
			Message: next.Hint, ObservedGeneration: repo.Generation,
		})
	} else {
		meta.RemoveStatusCondition(&repo.Status.Conditions, v1alpha1.ConditionStalled)
	}
	repo.Status.ObservedGeneration = repo.Generation
	if err := r.Status().Update(ctx, repo); err != nil {
		if kerrors.IsConflict(err) {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, errors.Join(cause, err)
	}
	attrs := make([]slog.Attr, 0, 5)
	attrs = append(attrs,
		slog.String("repository", repo.Namespace+"/"+repo.Name), slog.String("reason", next.Reason),
		slog.Int("attempts", int(next.Attempts)), slog.String("error", cause.Error()))
	if next.Stalled() {
		r.log().LogAttrs(ctx, slog.LevelWarn, "repository fetch stalled; waiting for a retry", attrs...)
		return ctrl.Result{}, nil
	}
	after := next.RetryAt.Sub(now)
	r.log().LogAttrs(ctx, slog.LevelInfo, "repository fetch failed; will retry",
		append(attrs, slog.Duration("retry_after", after))...)
	return ctrl.Result{RequeueAfter: after}, nil
}

// held reports whether the Repository must not call the forge yet: its
// failing fetch is still backing off, or has stalled with no human retry
// since. The retry is the gate's annotation, or the owning finding's own
// spec.retry (which a remediation retry, never passing the gate, relies on).
func (r *RepositoryReconciler) held(
	ctx context.Context, repo *v1alpha1.Repository, owners []*v1alpha1.Finding,
) (ctrl.Result, bool) {
	fe := repo.Status.ForgeError
	switch {
	case fe == nil:
		return ctrl.Result{}, false
	case fe.Stalled() && !retryRequested(repo, fe) && !ownerRetried(owners, fe):
		return ctrl.Result{}, true
	case fe.Stalled():
		r.log().LogAttrs(ctx, slog.LevelInfo, "retrying stalled repository fetch",
			slog.String("repository", repo.Namespace+"/"+repo.Name), slog.String("reason", fe.Reason))
		return ctrl.Result{}, false
	}
	pl, _ := pause.Get(ctx, r.Client, repo.Namespace) // a failed read waits on the unshifted backoff
	if wait, ok := forgeerr.WaitPaused(fe, r.now(), pl); ok {
		return ctrl.Result{RequeueAfter: wait}, true
	}
	return ctrl.Result{}, false
}

// ownerRetried reports whether any owning finding carries a human retry
// made after fe stalled.
func ownerRetried(owners []*v1alpha1.Finding, fe *v1alpha1.ForgeError) bool {
	for _, fnd := range owners {
		if v1alpha1.ForgeRetryRequested(fnd, fe) {
			return true
		}
	}
	return false
}

// retryRequested reports whether the Repository carries a human retry
// (handed on by the investigation gate) made after fe stalled.
func retryRequested(repo *v1alpha1.Repository, fe *v1alpha1.ForgeError) bool {
	v := repo.GetAnnotations()[v1alpha1.AnnotationRetry]
	if v == "" || !fe.Stalled() {
		return false
	}
	at, err := time.Parse(time.RFC3339, v)
	return err == nil && at.After(fe.StalledAt.Time)
}

func (r *RepositoryReconciler) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

// stall records the Stalled condition for an over-cap artifact; only a spec
// change re-queues.
func (r *RepositoryReconciler) stall(ctx context.Context, repo *v1alpha1.Repository, sha string, cause error) error {
	repo.Status.ResolvedSHA = sha
	meta.SetStatusCondition(&repo.Status.Conditions, metav1.Condition{
		Type:               v1alpha1.ConditionStalled,
		Status:             metav1.ConditionTrue,
		Reason:             "ArtifactTooLarge",
		Message:            cause.Error(),
		ObservedGeneration: repo.Generation,
	})
	meta.SetStatusCondition(&repo.Status.Conditions, metav1.Condition{
		Type:               v1alpha1.ConditionReady,
		Status:             metav1.ConditionFalse,
		Reason:             "ArtifactTooLarge",
		ObservedGeneration: repo.Generation,
	})
	repo.Status.ObservedGeneration = repo.Generation
	if err := r.Status().Update(ctx, repo); err != nil && !kerrors.IsConflict(err) {
		return err
	}
	return nil
}

// SetupWithManager wires the reconciler: its own kind; a Forge watch that
// re-queues every Repository in the namespace (a Forge created or re-scoped
// after ingest must resolve previously-unresolvable repositories without
// human action); and a Finding watch that re-queues a finding's Repository
// when its phase or retry changes, so the artifact is fetched as the finding
// becomes able to launch a run and dropped when it no longer is.
func (r *RepositoryReconciler) SetupWithManager(mgr ctrl.Manager) error {
	mapForge := func(ctx context.Context, obj client.Object) []ctrl.Request {
		var repos v1alpha1.RepositoryList
		if err := mgr.GetClient().List(ctx, &repos, client.InNamespace(obj.GetNamespace())); err != nil {
			return nil
		}
		out := make([]ctrl.Request, 0, len(repos.Items))
		for i := range repos.Items {
			out = append(out, ctrl.Request{
				Namespace: repos.Items[i].Namespace,
				Name:      repos.Items[i].Name})
		}
		return out
	}
	if err := mgr.GetFieldIndexer().IndexField(
		context.Background(), &v1alpha1.Repository{}, RepositoryOwnerIndex, RepositoryOwnerIndexer); err != nil {
		return fmt.Errorf("index %s: %w", RepositoryOwnerIndex, err)
	}
	mapFinding := func(ctx context.Context, obj client.Object) []ctrl.Request {
		var repos v1alpha1.RepositoryList
		if err := mgr.GetClient().List(ctx, &repos, client.InNamespace(obj.GetNamespace()),
			client.MatchingFields{RepositoryOwnerIndex: obj.GetName()}); err != nil {
			return nil
		}
		out := make([]ctrl.Request, 0, len(repos.Items))
		for i := range repos.Items {
			out = append(out, ctrl.Request{
				Namespace: repos.Items[i].Namespace,
				Name:      repos.Items[i].Name})
		}
		return out
	}
	// Spec changes only: the Forge reconciler's own status writes (credential
	// validation) would otherwise re-queue every Repository in the namespace
	// on each pass, and resolution reads Forge spec alone.
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Repository{}).
		Watches(&v1alpha1.Forge{}, handler.EnqueueRequestsFromMapFunc(mapForge),
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&v1alpha1.Finding{}, handler.EnqueueRequestsFromMapFunc(mapFinding),
			builder.WithPredicates(FindingChangePredicate())).
		Watches(&v1alpha1.Pipeline{}, r.paused.Resumed(), builder.WithPredicates(pause.Toggled)).
		Named("repository").
		Complete(r)
}

// RepositoryOwnerIndex is the field index over the names of the Findings
// that own a Repository, which a Finding's phase change is mapped through.
const RepositoryOwnerIndex = "metadata.ownerFindings"

// RepositoryOwnerIndexer extracts the index values: the names of the
// Repository's Finding owners. Exported so fake-client tests register the
// same recipe.
func RepositoryOwnerIndexer(obj client.Object) []string {
	var out []string
	for _, ref := range obj.GetOwnerReferences() {
		if ref.Kind == "Finding" {
			out = append(out, ref.Name)
		}
	}
	return out
}

// FindingChangePredicate passes the Finding updates the Repository
// reconciler acts on: a phase change, or a new spec.retry. Creates and
// deletes pass nothing: a new finding has no Repository yet, and a deleted
// one takes its Repository with it (whose own delete event cleans up).
func FindingChangePredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return false },
		DeleteFunc:  func(event.DeleteEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
		UpdateFunc: func(e event.UpdateEvent) bool {
			old, okOld := e.ObjectOld.(*v1alpha1.Finding)
			cur, okNew := e.ObjectNew.(*v1alpha1.Finding)
			if !okOld || !okNew {
				return false
			}
			return old.Status.Phase != cur.Status.Phase ||
				!equality.Semantic.DeepEqual(old.Spec.Retry, cur.Spec.Retry)
		},
	}
}

// FindingCacheTransform trims a cached Finding to what the Repository
// reconciler reads: identity, spec.retry and status.phase. The
// source-controller never writes Findings, and a full Finding (alerts,
// enrichments, phase history) would otherwise cost it the same informer
// memory the finding-heavy controllers pay.
func FindingCacheTransform(obj any) (any, error) {
	fnd, ok := obj.(*v1alpha1.Finding)
	if !ok {
		return obj, nil
	}
	return &v1alpha1.Finding{
		TypeMeta:          fnd.TypeMeta,
		Name:              fnd.Name,
		Namespace:         fnd.Namespace,
		UID:               fnd.UID,
		ResourceVersion:   fnd.ResourceVersion,
		Generation:        fnd.Generation,
		CreationTimestamp: fnd.CreationTimestamp,
		DeletionTimestamp: fnd.DeletionTimestamp,
		Labels:            fnd.Labels,
		Spec:              v1alpha1.FindingSpec{Retry: fnd.Spec.Retry},
		Status:            v1alpha1.FindingStatus{Phase: fnd.Status.Phase},
	}, nil
}

func (r *RepositoryReconciler) log() *slog.Logger {
	if r.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return r.Log
}

// forgeFailReason maps resolution errors to condition reasons.
func forgeFailReason(err error) string {
	switch {
	case errors.Is(err, forge.ErrAmbiguous):
		return v1alpha1.ReasonAmbiguous
	case errors.Is(err, forge.ErrNoMatch):
		return v1alpha1.ReasonNoForgeMatch
	default:
		return "ResolveFailed"
	}
}
