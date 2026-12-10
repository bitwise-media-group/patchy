// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package heldresult

import (
	"crypto/rand"
	"encoding/base64"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/envelope"
	"github.com/bitwise-media-group/patchy/internal/kube"
	"github.com/bitwise-media-group/patchy/internal/runarchive"
)

var owner = metav1.TypeMeta{APIVersion: v1alpha1.GroupVersion.String(), Kind: "Investigation"}

func run() *v1alpha1.Investigation {
	return &v1alpha1.Investigation{Name: "fnd-inv-1", Namespace: "patchy", UID: "u1"}
}

func TestPutGetRoundTrip(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(kube.Scheme()).Build()
	res := Result{
		Events: []envelope.Event{{Type: envelope.TypeInvestigation, Repo: "acme/shop",
			Investigation: &envelope.Investigation{Recommendation: "remediate"}}},
		Record: &runarchive.Record{FailDetail: ""},
	}
	ok, err := Put(t.Context(), c, run(), owner, map[string]string{"k": "v"}, res)
	if err != nil || !ok {
		t.Fatalf("Put = %v, %v; want kept", ok, err)
	}
	// A second Put (a retried pass) keeps the first.
	if ok, err := Put(t.Context(), c, run(), owner, nil, Result{}); err != nil || !ok {
		t.Fatalf("second Put = %v, %v", ok, err)
	}
	got, err := Get(t.Context(), c, "patchy", "fnd-inv-1")
	if err != nil || got == nil {
		t.Fatalf("Get = %v, %v", got, err)
	}
	if len(got.Events) != 1 || got.Events[0].Investigation == nil ||
		got.Events[0].Investigation.Recommendation != "remediate" || got.Record == nil {
		t.Errorf("Get = %+v, want the result put", got)
	}
}

func TestGetMissing(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(kube.Scheme()).Build()
	if got, err := Get(t.Context(), c, "patchy", "nope"); got != nil || err != nil {
		t.Errorf("Get = %v, %v; want nil, nil", got, err)
	}
}

func TestPutTooLarge(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(kube.Scheme()).Build()
	// Random bytes do not compress: well past MaxBytes once gzipped.
	raw := make([]byte, MaxBytes)
	_, _ = rand.Read(raw)
	res := Result{Events: []envelope.Event{{Type: envelope.TypeFatal, Error: base64.StdEncoding.EncodeToString(raw)}}}
	ok, err := Put(t.Context(), c, run(), owner, nil, res)
	if err != nil || ok {
		t.Fatalf("Put = %v, %v; want not kept, no error", ok, err)
	}
	if got, _ := Get(t.Context(), c, "patchy", "fnd-inv-1"); got != nil {
		t.Error("an oversized result was stored")
	}
}
