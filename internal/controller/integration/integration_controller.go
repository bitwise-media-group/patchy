// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"log/slog"
	"time"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/forgeerr"
	"github.com/bitwise-media-group/patchy/internal/ghclient"
	"github.com/bitwise-media-group/patchy/internal/pause"
)

// defaultRevalidate paces credential revalidation when spec.interval is
// unset.
const defaultRevalidate = 10 * time.Minute

// IntegrationReconciler validates Integration credentials and maintains the
// Ready condition and receiver path.
type IntegrationReconciler struct {
	client.Client
	// Creds reads and validates the Integration's secret.
	Creds *Creds
	// Log receives reconcile diagnostics; nil discards.
	Log *slog.Logger
	// Now tells time; nil means time.Now (tests override).
	Now func() time.Time
	// ResetDedup drops the in-process webhook receiver's delivery dedup
	// window (webhook.Server.ResetDedup); nil is a no-op. Called when a
	// reset or replay request is consumed, so the redeliveries either
	// triggers are not swallowed as duplicates.
	ResetDedup func()
	// ClientFor overrides forge-client construction in tests; nil means
	// Creds.Client.
	ClientFor func(ctx context.Context, integ *v1alpha1.Integration, repo ghclient.Repo) (resetClient, error)
	// ForgeRetry bounds how long the demo reset retries a temporary forge
	// failure before it finishes without those objects.
	ForgeRetry forgeerr.Policy
	// Events records a Warning per kind of object a reset left behind; nil
	// records none.
	Events events.EventRecorder

	// held are the Integrations whose provider work waits for a resume.
	held pause.Held
}

// Reconcile implements the Integration control loop.
func (r *IntegrationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var integ v1alpha1.Integration
	if err := r.Get(ctx, req.NamespacedName, &integ); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !integ.DeletionTimestamp.IsZero() || integ.Spec.Suspend {
		return ctrl.Result{}, nil
	}
	pl, err := pause.Get(ctx, r.Client, integ.Namespace)
	if err != nil {
		return ctrl.Result{}, err
	}
	// While the whole pipeline is suspended the credential is still checked
	// (it reads only the Secret), but nothing calls the provider: no App
	// lookup, no demo reset, no delivery sweep. The resume wakes it.
	suspended := pl.Suspended()

	cond := metav1.Condition{
		Type:               v1alpha1.ConditionReady,
		Status:             metav1.ConditionTrue,
		Reason:             "CredentialValid",
		ObservedGeneration: integ.Generation,
	}
	if err := r.Creds.Validate(ctx, &integ); err != nil {
		cond.Status = metav1.ConditionFalse
		cond.Reason = "CredentialInvalid"
		cond.Message = err.Error()
		r.log().LogAttrs(ctx, slog.LevelWarn, "integration credential invalid",
			slog.String("integration", integ.Name), slog.Any("error", err))
	}
	meta.SetStatusCondition(&integ.Status.Conditions, cond)
	integ.Status.WebhookPath = webhookPath(&integ)
	integ.Status.ObservedGeneration = integ.Generation
	var resetAfter time.Duration
	if !suspended {
		resetAfter = r.providerWork(ctx, &integ, cond.Status == metav1.ConditionTrue)
	}
	if err := r.Status().Update(ctx, &integ); err != nil {
		if kerrors.IsConflict(err) {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, err
	}
	if suspended {
		r.held.Hold(req.NamespacedName)
		return ctrl.Result{}, nil
	}
	interval := integ.Spec.Interval.Duration
	if interval <= 0 {
		interval = defaultRevalidate
	}
	if resetAfter > 0 && resetAfter < interval {
		interval = resetAfter
	}
	return ctrl.Result{RequeueAfter: interval}, nil
}

// providerWork is the part of a pass that calls the provider: the App's
// user-authorization check, a pending demo reset, and the delivery sweep (or
// a requested replay). It returns how soon a retrying reset wants the next
// pass. credOK reports a valid credential.
func (r *IntegrationReconciler) providerWork(
	ctx context.Context, integ *v1alpha1.Integration, credOK bool,
) time.Duration {
	r.userAuthorizationCondition(ctx, integ, credOK)
	// The demo reset runs regardless of the Ready condition (the parts
	// needing credentials fail into its own retry) and echoes
	// status.resetAt once it finishes; until then a retried pass keeps the
	// Findings it needs. It paces itself (status.reset.retryAt), so this
	// reconciler's own status writes do not rerun it early.
	var resetAfter time.Duration
	if req := pendingReset(integ); req != nil {
		resetAfter = r.consumeReset(ctx, integ, req)
	}
	if !credOK {
		return resetAfter
	}
	if rep := pendingReplay(integ); rep != nil {
		// The replay's redeliveries reuse their original delivery GUIDs;
		// drop the dedup window first or the receiver discards them all.
		r.dropDedup()
		st, scanned := r.sweepDeliveries(ctx, integ, r.now(), true)
		if scanned {
			st.ReplayedAt = &rep.At
		}
		integ.Status.Redelivery = st
	} else if redeliveryEnabled(integ) {
		st, _ := r.sweepDeliveries(ctx, integ, r.now(), false)
		// The standing sweep must not forget which replay was handled.
		if prev := integ.Status.Redelivery; prev != nil {
			st.ReplayedAt = prev.ReplayedAt
		}
		integ.Status.Redelivery = st
	}
	return resetAfter
}

// SetupWithManager wires the reconciler.
func (r *IntegrationReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Integration{}).
		Watches(&v1alpha1.Pipeline{}, r.held.Resumed(), builder.WithPredicates(pause.Toggled)).
		Named("integration").
		Complete(r)
}

// dropDedup calls ResetDedup when it is set.
func (r *IntegrationReconciler) dropDedup() {
	if r.ResetDedup != nil {
		r.ResetDedup()
	}
}

func (r *IntegrationReconciler) log() *slog.Logger {
	if r.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return r.Log
}

func (r *IntegrationReconciler) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

// userAuthorizationCondition maintains UserAuthorizationReady on a github
// Integration that opts into the "Connect GitHub" link, and removes it from
// one that does not. credentialOK is the Ready verdict: an invalid
// credential cannot back the link either.
func (r *IntegrationReconciler) userAuthorizationCondition(
	ctx context.Context, integ *v1alpha1.Integration, credentialOK bool,
) {
	if integ.Spec.GitHub == nil || integ.Spec.GitHub.UserAuthorization == nil {
		meta.RemoveStatusCondition(&integ.Status.Conditions, v1alpha1.ConditionUserAuthorizationReady)
		return
	}
	cond := metav1.Condition{
		Type:               v1alpha1.ConditionUserAuthorizationReady,
		Status:             metav1.ConditionTrue,
		Reason:             "Configured",
		ObservedGeneration: integ.Generation,
	}
	switch {
	case !credentialOK:
		cond.Status, cond.Reason = metav1.ConditionFalse, "CredentialInvalid"
		cond.Message = "the Integration's credential is not Ready"
	default:
		reason, msg, err := r.Creds.CheckUserAuthorization(ctx, integ)
		if err != nil {
			cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, reason, err.Error()
		} else {
			cond.Reason, cond.Message = reason, msg
		}
	}
	meta.SetStatusCondition(&integ.Status.Conditions, cond)
}
