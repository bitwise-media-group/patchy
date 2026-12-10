// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package web

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/web/authz"
)

// pipelineRequest drives one pipeline route through the full handler stack.
func pipelineCall(t *testing.T, s *Server, method, path, body string) (int, string) {
	t.Helper()
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	req, err := http.NewRequestWithContext(t.Context(), method, ts.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, strings.TrimSpace(string(out))
}

func pipelineGrants() authz.Grants {
	g := allGrants()
	g.Pipeline = append([]string(nil), authz.PipelineVerbs...)
	return g
}

func getPipeline(t *testing.T, s *Server) *v1alpha1.Pipeline {
	t.Helper()
	var p v1alpha1.Pipeline
	key := types.NamespacedName{Namespace: "patchy", Name: v1alpha1.PipelineName}
	if err := mustClient(s).Get(t.Context(), key, &p); err != nil {
		t.Fatalf("get pipeline: %v", err)
	}
	return &p
}

func TestPipelineSuspendAndResume(t *testing.T) {
	s := testServer(t)
	s.auth, s.granter = stubAuth{id: operator}, stubGranter{grants: pipelineGrants()}

	// No Pipeline yet: running.
	code, body := pipelineCall(t, s, http.MethodGet, "/api/pipeline", "")
	if code != http.StatusOK {
		t.Fatalf("GET = %d (%s)", code, body)
	}
	var st PipelineState
	if err := json.Unmarshal([]byte(body), &st); err != nil || st.Suspended {
		t.Fatalf("state = %+v (%v), want running", st, err)
	}

	// The first suspend creates the switch, stamped with the signed-in user.
	code, body = pipelineCall(t, s, http.MethodPost, "/api/pipeline/suspend", `{"reason":"upgrading"}`)
	if code != http.StatusOK {
		t.Fatalf("suspend = %d (%s)", code, body)
	}
	p := getPipeline(t, s)
	if sp := p.Spec.Suspend; sp == nil || sp.By != "op@acme.test" || sp.Reason != "upgrading" ||
		!sp.At.Time.Equal(testClock) {
		t.Fatalf("spec.suspend = %+v", sp)
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil || !st.Suspended || st.Reason != "upgrading" {
		t.Fatalf("suspend answered %+v (%v)", st, err)
	}

	// Suspending again keeps the first suspension.
	code, _ = pipelineCall(t, s, http.MethodPost, "/api/pipeline/suspend", `{"reason":"again"}`)
	if code != http.StatusOK {
		t.Fatalf("second suspend = %d", code)
	}
	if got := getPipeline(t, s).Spec.Suspend.Reason; got != "upgrading" {
		t.Errorf("reason = %q after a second suspend, want the first kept", got)
	}

	code, body = pipelineCall(t, s, http.MethodPost, "/api/pipeline/resume", "")
	if code != http.StatusOK {
		t.Fatalf("resume = %d (%s)", code, body)
	}
	p = getPipeline(t, s)
	if p.Spec.Suspend != nil || p.Spec.Resumed == nil || p.Spec.Resumed.By != "op@acme.test" {
		t.Errorf("spec after resume = %+v", p.Spec)
	}
}

func TestPipelineActionNeedsTheVerb(t *testing.T) {
	s := testServer(t)
	// allGrants holds suspend on findings, not on pipelines.
	s.auth, s.granter = stubAuth{id: operator}, stubGranter{grants: allGrants()}
	code, body := pipelineCall(t, s, http.MethodPost, "/api/pipeline/suspend", "")
	if code != http.StatusForbidden || !strings.Contains(body, "may not suspend patchy") {
		t.Fatalf("suspend without the grant = %d (%s), want 403", code, body)
	}
	if code, _ := pipelineCall(t, s, http.MethodPost, "/api/pipeline/approve", ""); code != http.StatusNotFound {
		t.Errorf("unknown verb = %d, want 404", code)
	}
}

func TestPipelineReasonTooLong(t *testing.T) {
	s := testServer(t)
	s.auth, s.granter = stubAuth{id: operator}, stubGranter{grants: pipelineGrants()}
	body := `{"reason":"` + strings.Repeat("x", 600) + `"}`
	if code, msg := pipelineCall(t, s, http.MethodPost, "/api/pipeline/suspend", body); code != http.StatusBadRequest {
		t.Fatalf("long reason = %d (%s), want 400", code, msg)
	}
}

func TestPipelineStateNeedsAnIdentity(t *testing.T) {
	s := testServer(t)
	s.auth, s.granter = stubAuth{}, stubGranter{grants: pipelineGrants()}
	if code, _ := pipelineCall(t, s, http.MethodGet, "/api/pipeline", ""); code != http.StatusUnauthorized {
		t.Errorf("GET without an identity = %d, want 401", code)
	}
}
