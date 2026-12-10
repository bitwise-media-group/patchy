// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package investigation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/forge"
	"github.com/bitwise-media-group/patchy/internal/pause"
)

// FindingPhaseIndex is the field index over status.phase, registered by the
// gate: its Forge watch re-gates only Enhanced findings, and without the
// index that selection is a full informer-store scan per Forge event.
const FindingPhaseIndex = "status.phase"

// FindingPhaseIndexer extracts the index value; findings with no phase yet
// are left out. Exported so fake-client tests register the same recipe.
func FindingPhaseIndexer(obj client.Object) []string {
	f, ok := obj.(*v1alpha1.Finding)
	if !ok || f.Status.Phase == "" {
		return nil
	}
	return []string{string(f.Status.Phase)}
}

// GateReconciler admits Enhanced findings into investigation: gates on the
// accumulation window and minimum age, resolves the Forge, materializes the
// Repository artifact, and creates the Investigation child (the lease).
type GateReconciler struct {
	client.Client
	// Forges resolves the covering Forge (read-only here; tokens are minted
	// by source-controller for the artifact and remediation-controller for
	// pushes).
	Forges *forge.Store
	// Namespace the findings live in.
	Namespace string
	// MinAge a finding must reach before investigation picks it up.
	MinAge time.Duration
	// Concurrency is the number of findings gated in parallel; <=1 means
	// serial. Safe to raise: child names are deterministic per attempt, the
	// create tolerates AlreadyExists, and the phase advance runs under
	// conflict retry, so two racing reconciles converge on one lease.
	Concurrency int
	// Parameters bound the analysis stage (model/turns/budget), from flags.
	Parameters v1alpha1.AgentParameters
	// ShareWindow is how long a Repository keeps admitting findings on its
	// repository and branch: they share its pinned SHA and its download.
	// The tree a finding is investigated on can be this much older than its
	// branch head. Zero means DefaultRepositoryShareWindow.
	ShareWindow time.Duration
	// Now tells time; nil means time.Now.
	Now func() time.Time
	// Log receives diagnostics; nil discards.
	Log *slog.Logger

	// held are the findings waiting for the pipeline to resume.
	held pause.Held
}

// gateWork reports whether the gate has anything to do for fnd: an Enhanced
// finding to admit, or (retrying) a failed investigation a human asked to
// retry.
func gateWork(fnd *v1alpha1.Finding) (retrying, gated bool) {
	retrying = fnd.Status.Phase == v1alpha1.PhaseFailed &&
		v1alpha1.RetryRequested(fnd) && v1alpha1.RetryTarget(fnd) == v1alpha1.PhaseEnhanced
	return retrying, retrying || fnd.Status.Phase == v1alpha1.PhaseEnhanced
}

// Reconcile gates one finding.
func (r *GateReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var fnd v1alpha1.Finding
	if err := r.Get(ctx, req.NamespacedName, &fnd); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !fnd.DeletionTimestamp.IsZero() || fnd.Spec.Suspend {
		return ctrl.Result{}, nil
	}
	retrying, gated := gateWork(&fnd)
	if !gated {
		return ctrl.Result{}, nil
	}
	// While the whole pipeline is suspended no finding is admitted; the
	// resume wakes the ones that waited.
	pl, err := pause.Get(ctx, r.Client, fnd.Namespace)
	if err != nil {
		return ctrl.Result{}, err
	}
	if pl.Suspended() {
		r.held.Hold(req.NamespacedName)
		return ctrl.Result{}, nil
	}
	// A failed investigation a human asked to retry recovers to Enhanced
	// (edge Failed→Enhanced); the next reconcile runs the normal gate.
	if retrying {
		return ctrl.Result{}, r.retryRevert(ctx, &fnd)
	}

	// Gates 1 and 2 are waiting stages; an expedited finding skips both.
	if fnd.Spec.Expedite == nil {
		// Gate 1: the accumulation window must be closed.
		if !meta.IsStatusConditionTrue(fnd.Status.Conditions, v1alpha1.ConditionAccumulationComplete) {
			return ctrl.Result{}, nil // the window condition flip re-queues us
		}
		// Gate 2: minimum age, leaving out the time patchy was suspended.
		if first := fnd.Status.FirstObservedAt; first != nil {
			if wait := r.MinAge - pause.Since(pl, first.Time, r.now()); wait > 0 {
				return ctrl.Result{RequeueAfter: wait}, nil
			}
		}
	}

	// Repo-less findings can never be investigated in a workspace; hand off.
	if fnd.Spec.Repository == nil {
		return ctrl.Result{}, r.park(ctx, &fnd, v1alpha1.ReasonNoRepository,
			"finding has no identifiable repository", true)
	}

	res, err := r.Forges.Resolve(ctx, fnd.Namespace, fnd.Spec.Repository.URL)
	switch {
	case errors.Is(err, forge.ErrNoMatch):
		// Recoverable by operator action: stay Enhanced; the Forge watch
		// re-gates parked findings automatically.
		return ctrl.Result{}, r.park(ctx, &fnd, v1alpha1.ReasonNoForgeMatch, err.Error(), false)
	case errors.Is(err, forge.ErrAmbiguous):
		return ctrl.Result{}, r.park(ctx, &fnd, v1alpha1.ReasonAmbiguous, err.Error(), false)
	case err != nil:
		return ctrl.Result{}, err
	}

	repo, wait, err := r.readyRepository(ctx, &fnd)
	if err != nil || repo == nil {
		return wait, err
	}
	return ctrl.Result{}, r.openInvestigation(ctx, &fnd, res, repo.Name)
}

// readyRepository returns the finding's Repository once its artifact is
// ready, or nil (with when to look again, if the Repository watch will not
// say) while it is not.
func (r *GateReconciler) readyRepository(
	ctx context.Context, fnd *v1alpha1.Finding,
) (*v1alpha1.Repository, ctrl.Result, error) {
	repo, err := r.ensureRepository(ctx, fnd)
	if err != nil || repo == nil {
		return nil, ctrl.Result{}, err
	}
	if !repo.DeletionTimestamp.IsZero() {
		// This window's Repository lost its last finding a moment ago and
		// is being deleted; its name frees up once it is gone.
		return nil, ctrl.Result{RequeueAfter: repositoryGoneWait}, nil
	}
	ready, err := r.checkRepository(ctx, fnd, repo)
	if err != nil || !ready {
		return nil, ctrl.Result{}, err
	}
	return repo, ctrl.Result{}, nil
}

// DefaultRepositoryShareWindow is how long a Repository keeps admitting
// findings when GateReconciler.ShareWindow is unset.
const DefaultRepositoryShareWindow = time.Hour

// repositoryGoneWait paces a finding waiting for a deleted Repository's name
// to free up.
const repositoryGoneWait = 5 * time.Second

// ensureRepository returns the Repository the finding's investigation uses,
// creating or joining one as needed. A finding keeps the Repository it
// already belongs to, so every attempt and its remediation see one pinned
// tree. Otherwise it joins the Repository for its repository URL and branch
// in the current share window, creating it if this is the window's first
// finding: findings admitted in one window share one Repository, one pinned
// SHA and one download. Each member is an owner reference, so the Repository
// is garbage-collected with its last finding.
func (r *GateReconciler) ensureRepository(ctx context.Context, fnd *v1alpha1.Finding) (*v1alpha1.Repository, error) {
	if repo, err := r.memberRepository(ctx, fnd); repo != nil || err != nil {
		return repo, err
	}
	name := SharedRepositoryName(fnd.Spec.Repository.URL, fnd.Spec.Repository.DefaultBranch, r.window(), r.now())
	repo := &v1alpha1.Repository{
		Name:            name,
		Namespace:       fnd.Namespace,
		Labels:          map[string]string{v1alpha1.LabelRepoHash: repoHash(fnd.Spec.Repository.URL)},
		OwnerReferences: []metav1.OwnerReference{findingOwner(fnd)},
		Spec: v1alpha1.RepositorySpec{
			URL: fnd.Spec.Repository.URL,
			Ref: v1alpha1.RepositoryRef{Branch: fnd.Spec.Repository.DefaultBranch},
		},
	}
	err := r.Create(ctx, repo)
	switch {
	case err == nil:
		r.log().LogAttrs(ctx, slog.LevelInfo, "repository created",
			slog.String("repository", name), slog.String("finding", fnd.Name))
		return repo, nil
	case !kerrors.IsAlreadyExists(err):
		return nil, fmt.Errorf("create repository %s: %w", name, err)
	}
	return r.join(ctx, fnd, name)
}

// memberRepository finds the Repository the finding already belongs to: the
// one-per-finding <finding>-src of earlier releases, or a shared one listing
// it as an owner. It returns nil when there is none.
func (r *GateReconciler) memberRepository(ctx context.Context, fnd *v1alpha1.Finding) (*v1alpha1.Repository, error) {
	var legacy v1alpha1.Repository
	err := r.Get(ctx, types.NamespacedName{Namespace: fnd.Namespace, Name: fnd.Name + "-src"}, &legacy)
	switch {
	case err == nil && ownedBy(&legacy, fnd):
		return &legacy, nil
	case err != nil && !kerrors.IsNotFound(err):
		return nil, err
	}
	var repos v1alpha1.RepositoryList
	if err := r.List(ctx, &repos, client.InNamespace(fnd.Namespace),
		client.MatchingLabels{v1alpha1.LabelRepoHash: repoHash(fnd.Spec.Repository.URL)}); err != nil {
		return nil, err
	}
	var newest *v1alpha1.Repository
	for i := range repos.Items {
		repo := &repos.Items[i]
		if !ownedBy(repo, fnd) || repo.Spec.URL != fnd.Spec.Repository.URL ||
			repo.Spec.Ref.Branch != fnd.Spec.Repository.DefaultBranch {
			continue
		}
		if newest == nil || newest.CreationTimestamp.Before(&repo.CreationTimestamp) {
			newest = repo
		}
	}
	return newest, nil
}

// join adds the finding to the named Repository's owners. The patch carries
// the resourceVersion, so two findings joining at once cannot drop each
// other's owner reference: the loser re-reads and tries again.
func (r *GateReconciler) join(ctx context.Context, fnd *v1alpha1.Finding, name string) (*v1alpha1.Repository, error) {
	var repo v1alpha1.Repository
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := r.Get(ctx, types.NamespacedName{Namespace: fnd.Namespace, Name: name}, &repo); err != nil {
			return err
		}
		if ownedBy(&repo, fnd) || !repo.DeletionTimestamp.IsZero() {
			return nil
		}
		patch := client.MergeFromWithOptions(repo.DeepCopy(), client.MergeFromWithOptimisticLock{})
		repo.OwnerReferences = append(repo.OwnerReferences, findingOwner(fnd))
		return r.Patch(ctx, &repo, patch)
	})
	if kerrors.IsNotFound(err) {
		return nil, nil // deleted between the create and the read; the next pass creates it
	}
	if err != nil {
		return nil, fmt.Errorf("join repository %s: %w", name, err)
	}
	return &repo, nil
}

// checkRepository applies the Repository's state to the finding (a stalled
// fetch parks it or is mirrored onto it) and reports whether its artifact is
// ready.
func (r *GateReconciler) checkRepository(
	ctx context.Context, fnd *v1alpha1.Finding, repo *v1alpha1.Repository,
) (bool, error) {
	if c := meta.FindStatusCondition(repo.Status.Conditions, v1alpha1.ConditionStalled); c != nil &&
		c.Status == metav1.ConditionTrue && repo.Status.ForgeError == nil {
		// Oversized artifact: a human must intervene.
		return false, r.park(ctx, fnd, "ArtifactStalled",
			"repository artifact exceeds the size cap", true)
	}
	if err := r.syncRepositoryForgeError(ctx, fnd, repo); err != nil {
		return false, err
	}
	return repo.ArtifactReady(), nil
}

// SharedRepositoryName is the Repository findings on repoURL at branch join
// during the share window holding now: one name per repository, branch and
// window, so concurrent gates agree on it without coordination.
func SharedRepositoryName(repoURL, branch string, window time.Duration, now time.Time) string {
	if window <= 0 {
		window = DefaultRepositoryShareWindow
	}
	window = max(window, time.Second)
	sum := sha256.Sum256([]byte(repoURL + "#" + branch))
	return fmt.Sprintf("src-%s-%d", hex.EncodeToString(sum[:6]), now.Unix()/int64(window/time.Second))
}

// repoHash is the repository-URL hash label, the recipe ingest stamps on
// Findings, so a finding's Repositories are listed by the same value.
func repoHash(repoURL string) string {
	sum := sha256.Sum256([]byte(repoURL))
	return hex.EncodeToString(sum[:5])
}

// findingOwner is the owner reference a finding holds on a shared
// Repository. It is not the controller reference (a shared Repository has
// many owners, none in charge), and it does not block the finding's
// deletion.
func findingOwner(fnd *v1alpha1.Finding) metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion: v1alpha1.GroupVersion.String(),
		Kind:       "Finding",
		Name:       fnd.Name,
		UID:        fnd.UID,
	}
}

// ownedBy reports whether the finding is one of the Repository's owners.
func ownedBy(repo *v1alpha1.Repository, fnd *v1alpha1.Finding) bool {
	for _, ref := range repo.OwnerReferences {
		if ref.Kind == "Finding" && ref.UID == fnd.UID {
			return true
		}
	}
	return false
}

func (r *GateReconciler) window() time.Duration {
	if r.ShareWindow <= 0 {
		return DefaultRepositoryShareWindow
	}
	return r.ShareWindow
}

// syncRepositoryForgeError keeps the Finding's view of its Repository's
// fetch failure in step: the Repository's forge error is mirrored onto
// status.forgeErrors (and Stalled), and cleared once the fetch succeeds. A
// human retry of a stalled fetch is handed on to the Repository as its
// retry annotation, since the source-controller does not read Findings.
func (r *GateReconciler) syncRepositoryForgeError(
	ctx context.Context, fnd *v1alpha1.Finding, repo *v1alpha1.Repository,
) error {
	fe := repo.Status.ForgeError
	if fe.Stalled() && v1alpha1.ForgeRetryRequested(fnd, fe) {
		at := fnd.Spec.Retry.At.UTC().Format(time.RFC3339)
		if repo.GetAnnotations()[v1alpha1.AnnotationRetry] != at {
			patch := client.MergeFrom(repo.DeepCopy())
			if repo.Annotations == nil {
				repo.Annotations = map[string]string{}
			}
			repo.Annotations[v1alpha1.AnnotationRetry] = at
			if err := r.Patch(ctx, repo, patch); err != nil {
				return fmt.Errorf("hand retry to repository %s: %w", repo.Name, err)
			}
			r.log().LogAttrs(ctx, slog.LevelInfo, "stalled repository fetch retried",
				slog.String("finding", fnd.Name), slog.String("by", fnd.Spec.Retry.By))
		}
	}

	have := v1alpha1.ForgeErrorFor(fnd.Status.ForgeErrors, v1alpha1.ForgeOpFetchRepository)
	if sameForgeError(have, fe) {
		return nil
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Finding
		if err := r.Get(ctx, client.ObjectKeyFromObject(fnd), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		if sameForgeError(v1alpha1.ForgeErrorFor(cur.Status.ForgeErrors, v1alpha1.ForgeOpFetchRepository), fe) {
			return nil
		}
		if fe == nil {
			v1alpha1.RemoveForgeError(&cur.Status.ForgeErrors, v1alpha1.ForgeOpFetchRepository)
		} else {
			v1alpha1.SetForgeError(&cur.Status.ForgeErrors, *fe)
		}
		v1alpha1.SyncStalledCondition(&cur)
		return r.Status().Update(ctx, &cur)
	})
}

// sameForgeError reports whether a mirrored forge error already says what
// the source does, so an unchanged mirror is not rewritten (every Finding
// status write requeues it).
func sameForgeError(have, want *v1alpha1.ForgeError) bool {
	if have == nil || want == nil {
		return have == want
	}
	return have.Attempts == want.Attempts && have.Reason == want.Reason &&
		have.Stalled() == want.Stalled() && have.LastFailedAt.Equal(&want.LastFailedAt)
}

// openInvestigation creates the next Investigation attempt and moves the
// finding to Investigating; the deterministic child name makes the create
// the lease.
func (r *GateReconciler) openInvestigation(
	ctx context.Context, fnd *v1alpha1.Finding, res *forge.Resolved, repoName string,
) error {
	attempt := fnd.Status.Attempts.Investigation + 1
	name := fmt.Sprintf("%s-inv-%d", fnd.Name, attempt)
	inv := &v1alpha1.Investigation{
		Name:      name,
		Namespace: fnd.Namespace,
		Labels: map[string]string{
			v1alpha1.LabelFinding:  fnd.Name,
			v1alpha1.LabelAttempt:  fmt.Sprintf("%d", attempt),
			v1alpha1.LabelSeverity: string(fnd.Spec.Severity),
		},
		Annotations: map[string]string{
			v1alpha1.AnnotationRepo: fnd.Spec.Repository.Name,
		},
		Finalizers: []string{
			v1alpha1.FinalizerJobs,
			v1alpha1.FinalizerRollupTotal,
			v1alpha1.FinalizerRollupRepository,
			v1alpha1.FinalizerRollupHarness,
			v1alpha1.FinalizerRollupModel,
		},
		OwnerReferences: []metav1.OwnerReference{
			*metav1.NewControllerRef(fnd, v1alpha1.GroupVersion.WithKind("Finding")),
		},
		Spec: v1alpha1.InvestigationSpec{
			FindingRef:    v1alpha1.ObjectReference{Name: fnd.Name, UID: fnd.UID},
			Attempt:       attempt,
			RepositoryRef: &v1alpha1.LocalObjectReference{Name: repoName},
			Parameters:    r.Parameters,
		},
	}
	if err := r.Create(ctx, inv); err != nil && !kerrors.IsAlreadyExists(err) {
		return fmt.Errorf("create investigation %s: %w", name, err)
	}

	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Finding
		if err := r.Get(ctx, client.ObjectKeyFromObject(fnd), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		if cur.Status.Phase != v1alpha1.PhaseEnhanced {
			return nil // raced; the lease holder already advanced it
		}
		if err := v1alpha1.SetPhase(&cur, v1alpha1.PhaseInvestigating, r.now()); err != nil {
			return err
		}
		cur.Status.Attempts.Investigation = attempt
		cur.Status.ActiveRun = &v1alpha1.ActiveRun{Kind: v1alpha1.RunKindInvestigation, Name: name}
		cur.Status.Forge = &v1alpha1.LocalObjectReference{Name: res.Forge.Name}
		meta.SetStatusCondition(&cur.Status.Conditions, metav1.Condition{
			Type:               v1alpha1.ConditionForgeResolved,
			Status:             metav1.ConditionTrue,
			Reason:             "Resolved",
			Message:            res.Forge.Name,
			ObservedGeneration: cur.Generation,
		})
		return r.Status().Update(ctx, &cur)
	})
	if err != nil {
		return err
	}
	r.log().LogAttrs(ctx, slog.LevelInfo, "investigation opened",
		slog.String("finding", fnd.Name), slog.String("investigation", name))
	return nil
}

// retryRevert consumes a human retry of a failed investigation: the finding
// recovers to Enhanced and the gate re-admits it on the next reconcile,
// opening the next attempt. Consumption is implicit: the transition clears
// status.completedAt, so RetryRequested turns false without a spec write.
func (r *GateReconciler) retryRevert(ctx context.Context, fnd *v1alpha1.Finding) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Finding
		if err := r.Get(ctx, client.ObjectKeyFromObject(fnd), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		if cur.Status.Phase != v1alpha1.PhaseFailed || !v1alpha1.RetryRequested(&cur) ||
			v1alpha1.RetryTarget(&cur) != v1alpha1.PhaseEnhanced {
			return nil
		}
		if err := v1alpha1.SetPhase(&cur, v1alpha1.PhaseEnhanced, r.now()); err != nil {
			return err
		}
		meta.SetStatusCondition(&cur.Status.Conditions, metav1.Condition{
			Type:               v1alpha1.ConditionRetried,
			Status:             metav1.ConditionTrue,
			Reason:             "RetryRequested",
			Message:            cur.Spec.Retry.By,
			ObservedGeneration: cur.Generation,
		})
		return r.Status().Update(ctx, &cur)
	})
	if err == nil {
		r.log().LogAttrs(ctx, slog.LevelInfo, "failed finding recovered for retry",
			slog.String("finding", fnd.Name), slog.String("to", string(v1alpha1.PhaseEnhanced)))
	}
	return err
}

// park records why the finding cannot proceed. Terminal parks (no
// repository, stalled artifact) hand the finding to humans; recoverable
// parks leave it Enhanced for the Forge watch to revive.
func (r *GateReconciler) park(ctx context.Context, fnd *v1alpha1.Finding, reason, message string, handOff bool) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur v1alpha1.Finding
		if err := r.Get(ctx, client.ObjectKeyFromObject(fnd), &cur); err != nil {
			return client.IgnoreNotFound(err)
		}
		meta.SetStatusCondition(&cur.Status.Conditions, metav1.Condition{
			Type:               v1alpha1.ConditionForgeResolved,
			Status:             metav1.ConditionFalse,
			Reason:             reason,
			Message:            message,
			ObservedGeneration: cur.Generation,
		})
		if handOff && cur.Status.Phase == v1alpha1.PhaseEnhanced {
			if err := v1alpha1.SetPhase(&cur, v1alpha1.PhaseHandedOff, r.now()); err != nil {
				return err
			}
			cur.Status.LastFailureReason = message
		}
		return r.Status().Update(ctx, &cur)
	})
}

// SetupWithManager wires the gate: Findings, plus Forge and Repository
// watches that re-queue affected findings (an operator adding a Forge must
// revive parked findings without human action; a Repository turning Ready
// resumes its finding).
//
// The Forge watch is this controller's largest fan-out (one Forge event
// re-queues every Enhanced finding), so it is bounded twice: the phase field
// index turns the selection from a full scan into a lookup, and the
// generation predicate drops the status-only Forge updates (the source
// controller's validation writes) that cannot change resolution. Forge
// resolution reads spec alone, so only spec changes (and create/delete) can
// revive a parked finding.
func (r *GateReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(
		context.Background(), &v1alpha1.Finding{}, FindingPhaseIndex, FindingPhaseIndexer); err != nil {
		return fmt.Errorf("index %s: %w", FindingPhaseIndex, err)
	}
	mapForge := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []ctrl.Request {
		var findings v1alpha1.FindingList
		if err := mgr.GetClient().List(ctx, &findings, client.InNamespace(obj.GetNamespace()),
			client.MatchingFields{FindingPhaseIndex: string(v1alpha1.PhaseEnhanced)}); err != nil {
			return nil
		}
		out := make([]ctrl.Request, 0, len(findings.Items))
		for i := range findings.Items {
			out = append(out, ctrl.Request{
				Namespace: findings.Items[i].Namespace, Name: findings.Items[i].Name})
		}
		return out
	})
	// A Repository's state concerns every finding that owns it.
	mapRepo := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []ctrl.Request {
		var out []ctrl.Request
		for _, ref := range obj.GetOwnerReferences() {
			if ref.Kind == "Finding" {
				out = append(out, ctrl.Request{Namespace: obj.GetNamespace(), Name: ref.Name})
			}
		}
		return out
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Finding{}).
		Watches(&v1alpha1.Forge{}, mapForge,
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&v1alpha1.Repository{}, mapRepo).
		Watches(&v1alpha1.Pipeline{}, r.held.Resumed(), builder.WithPredicates(pause.Toggled)).
		WithOptions(controller.Options{MaxConcurrentReconciles: max(1, r.Concurrency)}).
		Named("investigation-gate").
		Complete(r)
}

func (r *GateReconciler) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

func (r *GateReconciler) log() *slog.Logger {
	if r.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return r.Log
}
