// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package context

import (
	"errors"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/event"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/pkg/enhance"
	"github.com/bitwise-media-group/patchy/pkg/source"
)

// handedOff is cloudFinding after the investigation gate handed it off for
// want of a repository, an hour before crdClock.
func handedOff(mutate ...func(*v1alpha1.Finding)) *v1alpha1.Finding {
	f := cloudFinding()
	done := metav1.NewTime(crdClock.Add(-time.Hour))
	f.Status.Phase = v1alpha1.PhaseHandedOff
	f.Status.CompletedAt = &done
	f.Status.PhaseTimes = []v1alpha1.PhaseTime{
		{Phase: v1alpha1.PhaseOpened, At: done},
		{Phase: v1alpha1.PhaseEnhanced, At: done},
		{Phase: v1alpha1.PhaseHandedOff, At: done},
	}
	f.Status.Conditions = []metav1.Condition{{
		Type: v1alpha1.ConditionForgeResolved, Status: metav1.ConditionFalse,
		Reason: v1alpha1.ReasonNoRepository, LastTransitionTime: done,
	}}
	for _, m := range mutate {
		m(f)
	}
	return f
}

// withRecheck records a recheck made after the hand-off, naming repo when it
// is non-nil.
func withRecheck(repo *v1alpha1.FindingRepository) func(*v1alpha1.Finding) {
	return func(f *v1alpha1.Finding) {
		f.Spec.Recheck = &v1alpha1.RecheckRequest{
			By: "op@acme.test", At: metav1.NewTime(crdClock.Add(-time.Minute)), Repository: repo,
		}
	}
}

var shop = &v1alpha1.FindingRepository{
	Type: v1alpha1.RepositoryTypeGitHub, URL: "https://github.com/acme/shop", Name: "acme/shop",
}

func TestRecheckFindsRepository(t *testing.T) {
	e := &resolver{id: "gcp", ref: &source.RepositoryRef{Provider: "github", Owner: "acme", Name: "infra"}}
	r, c := newCRDReconciler(t, []enhance.Enhancer{e}, handedOff(withRecheck(nil)))
	run(t, r)

	fnd := getFinding(t, c)
	if fnd.Status.Phase != v1alpha1.PhaseEnhanced {
		t.Fatalf("phase = %s, want Enhanced", fnd.Status.Phase)
	}
	if fnd.Spec.Repository == nil || fnd.Spec.Repository.Name != "acme/infra" {
		t.Errorf("spec.repository = %+v, want acme/infra from the enhancer", fnd.Spec.Repository)
	}
	// Leaving the terminal phase clears completedAt: that is what consumes
	// the recheck and cancels the TTL.
	if fnd.Status.CompletedAt != nil {
		t.Errorf("completedAt = %v, want cleared", fnd.Status.CompletedAt)
	}
	cond := meta.FindStatusCondition(fnd.Status.Conditions, v1alpha1.ConditionRechecked)
	if cond == nil || cond.Status != metav1.ConditionTrue || cond.Message != "op@acme.test" {
		t.Errorf("Rechecked = %+v, want True naming the requester", cond)
	}
	if !meta.IsStatusConditionTrue(fnd.Status.Conditions, v1alpha1.ConditionContextEnhanced) {
		t.Error("ContextEnhanced is not True on a finding whose repository resolved")
	}
}

// The repository a human names wins over anything an enhancer resolves, and
// the enhancers see it, since they key on the repository.
func TestRecheckPinsNamedRepository(t *testing.T) {
	e := &resolver{id: "gcp", ref: &source.RepositoryRef{Provider: "github", Owner: "acme", Name: "infra"}}
	r, c := newCRDReconciler(t, []enhance.Enhancer{e}, handedOff(withRecheck(shop)))
	run(t, r)

	fnd := getFinding(t, c)
	if fnd.Spec.Repository == nil || *fnd.Spec.Repository != *shop {
		t.Errorf("spec.repository = %+v, want the named %+v", fnd.Spec.Repository, shop)
	}
	if e.saw == nil || e.saw.Repo.Owner != "acme" || e.saw.Repo.Name != "shop" {
		t.Errorf("enhancer saw repo %+v, want acme/shop", e.saw)
	}
	cond := meta.FindStatusCondition(fnd.Status.Conditions, v1alpha1.ConditionRechecked)
	if cond == nil || cond.Message != "op@acme.test named acme/shop" {
		t.Errorf("Rechecked = %+v, want the named repository recorded", cond)
	}
	if fnd.Status.Phase != v1alpha1.PhaseEnhanced {
		t.Errorf("phase = %s, want Enhanced", fnd.Status.Phase)
	}
}

// Still no repository: the finding returns to Enhanced anyway, and the gate
// hands it off again. The answer is recorded, and a failed enhancer is called
// out so another recheck is the obvious next step.
func TestRecheckWithoutRepository(t *testing.T) {
	cases := []struct {
		name     string
		enhancer *resolver
		wantNote bool
	}{
		{name: "clean answer", enhancer: &resolver{id: "gcp"}},
		{name: "enhancer failed", enhancer: &resolver{id: "gcp", err: errors.New("unavailable")}, wantNote: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, c := newCRDReconciler(t, []enhance.Enhancer{tc.enhancer}, handedOff(withRecheck(nil)))
			res, err := r.Reconcile(t.Context(), request())
			if err != nil {
				t.Fatalf("Reconcile: %v", err)
			}
			// Unlike first enhancement, a recheck never holds: the human
			// asked for an answer now.
			if res.RequeueAfter != 0 {
				t.Errorf("RequeueAfter = %v, want no hold", res.RequeueAfter)
			}
			fnd := getFinding(t, c)
			if fnd.Status.Phase != v1alpha1.PhaseEnhanced || fnd.Spec.Repository != nil {
				t.Errorf("phase %s repository %+v, want Enhanced with none", fnd.Status.Phase, fnd.Spec.Repository)
			}
			cond := meta.FindStatusCondition(fnd.Status.Conditions, v1alpha1.ConditionContextEnhanced)
			if cond == nil || cond.Reason != v1alpha1.ReasonRepositoryUnresolved {
				t.Fatalf("ContextEnhanced = %+v, want RepositoryUnresolved", cond)
			}
			if got := strings.Contains(cond.Message, "later recheck"); got != tc.wantNote {
				t.Errorf("message %q mentions a later recheck = %v, want %v", cond.Message, got, tc.wantNote)
			}
		})
	}
}

// A recheck interrupted after writing the named repository (the status write
// conflicted) must still finish on the next pass, though the finding is no
// longer Recheckable: otherwise it sits HandedOff with a repository and no
// way forward.
func TestInterruptedRecheckFinishes(t *testing.T) {
	r, c := newCRDReconciler(t, []enhance.Enhancer{&resolver{id: "gcp"}},
		handedOff(withRecheck(shop), func(f *v1alpha1.Finding) { f.Spec.Repository = shop.DeepCopy() }))
	run(t, r)

	fnd := getFinding(t, c)
	if fnd.Status.Phase != v1alpha1.PhaseEnhanced {
		t.Errorf("phase = %s, want Enhanced", fnd.Status.Phase)
	}
	if fnd.Spec.Repository == nil || *fnd.Spec.Repository != *shop {
		t.Errorf("spec.repository = %+v, want it kept", fnd.Spec.Repository)
	}
}

func TestRecheckIgnored(t *testing.T) {
	cases := []struct {
		name    string
		finding *v1alpha1.Finding
	}{
		{name: "no recheck", finding: handedOff()},
		{
			// Made before the latest hand-off, so already consumed.
			name: "stale recheck",
			finding: handedOff(func(f *v1alpha1.Finding) {
				f.Spec.Recheck = &v1alpha1.RecheckRequest{By: "op", At: metav1.NewTime(crdClock.Add(-2 * time.Hour))}
			}),
		},
		{
			// A human closing the tracking issue hands a finding off without
			// the gate's NoRepository verdict.
			name: "handed off for another reason",
			finding: handedOff(withRecheck(nil), func(f *v1alpha1.Finding) {
				f.Status.Conditions = nil
			}),
		},
		{
			name:    "suspended",
			finding: handedOff(withRecheck(nil), func(f *v1alpha1.Finding) { f.Spec.Suspend = true }),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := &resolver{id: "gcp"}
			r, c := newCRDReconciler(t, []enhance.Enhancer{e}, tc.finding)
			run(t, r)
			if fnd := getFinding(t, c); fnd.Status.Phase != v1alpha1.PhaseHandedOff {
				t.Errorf("phase = %s, want HandedOff untouched", fnd.Status.Phase)
			}
			if e.saw != nil {
				t.Error("the enhancer chain ran for a finding with no recheck due")
			}
		})
	}
}

func TestAwaitingEnhancementPredicate(t *testing.T) {
	p := awaitingEnhancement()
	cases := []struct {
		name    string
		finding *v1alpha1.Finding
		want    bool
	}{
		{name: "opened", finding: cloudFinding(), want: true},
		{name: "handed off with a recheck due", finding: handedOff(withRecheck(nil)), want: true},
		{name: "handed off without one", finding: handedOff(), want: false},
		{name: "enhanced", finding: handedOff(withRecheck(nil), func(f *v1alpha1.Finding) {
			f.Status.Phase = v1alpha1.PhaseEnhanced
		}), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := p.Update(event.UpdateEvent{ObjectOld: tc.finding, ObjectNew: tc.finding}); got != tc.want {
				t.Errorf("Update admits = %v, want %v", got, tc.want)
			}
		})
	}
}
