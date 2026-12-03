// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package ghclient

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"
)

// forbidden answers like GitHub refusing a listing the App lacks the
// permission for.
func forbidden(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
}

// skipAll records every repository the walk offers to skip, and skips it.
type skipAll struct{ skipped []string }

func (s *skipAll) onError(repo Repo, _ error) bool {
	s.skipped = append(s.skipped, repo.String())
	return true
}

// One repository's refused listing is skipped and the walk carries on to
// the next; without a hook it still ends the walk.
func TestAppWalkSkipsARefusedRepository(t *testing.T) {
	mux, app := newFakeApp(t)
	mux.HandleFunc("GET /app/installations", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, `[{"id":11,"account":{"login":"acme"},"target_type":"Organization"}]`)
	})
	installationTokens(t, mux, "11")
	mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, `{"repositories":[
			{"name":"locked","owner":{"login":"acme"}},
			{"name":"web","owner":{"login":"acme"}}
		]}`)
	})
	mux.HandleFunc("GET /repos/acme/locked/code-scanning/alerts", forbidden)
	mux.HandleFunc("GET /repos/acme/web/code-scanning/alerts", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, `[{"number":3}]`)
	})

	var skips skipAll
	e := &AppAlertEnumerator{App: app, OnRepoError: skips.onError}
	var got []string
	complete, err := e.Enumerate(context.Background(), []string{"acme/locked", "acme/web"}, func(r Repo, _ *Alert) bool {
		got = append(got, r.String())
		return true
	})
	if err != nil || !complete {
		t.Fatalf("Enumerate() = %v, %v; want a complete walk", complete, err)
	}
	if want := []string{"acme/web"}; !reflect.DeepEqual(got, want) {
		t.Errorf("yielded %v, want %v", got, want)
	}
	if want := []string{"acme/locked"}; !reflect.DeepEqual(skips.skipped, want) {
		t.Errorf("skipped %v, want %v", skips.skipped, want)
	}

	e.OnRepoError = nil
	all := func(Repo, *Alert) bool { return true }
	if _, err := e.Enumerate(context.Background(), []string{"acme/locked", "acme/web"}, all); err == nil {
		t.Error("Enumerate() without a hook = nil error, want the refusal")
	}
}

// A refused org-wide listing skips the owner ("acme/") and the walk moves
// on to the next installation.
func TestAppWalkSkipsARefusedOrganization(t *testing.T) {
	mux, app := newFakeApp(t)
	mux.HandleFunc("GET /app/installations", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, `[
			{"id":11,"account":{"login":"acme"},"target_type":"Organization"},
			{"id":22,"account":{"login":"bob"},"target_type":"User"}
		]`)
	})
	installationTokens(t, mux, "11", "22")
	mux.HandleFunc("GET /orgs/acme/code-scanning/alerts", forbidden)
	mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, `{"repositories":[{"name":"toy","owner":{"login":"bob"}}]}`)
	})
	mux.HandleFunc("GET /repos/bob/toy/code-scanning/alerts", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, `[{"number":7}]`)
	})

	var skips skipAll
	e := &AppAlertEnumerator{App: app, OnRepoError: skips.onError}
	var got []string
	complete, err := e.Enumerate(context.Background(), nil, func(r Repo, _ *Alert) bool {
		got = append(got, r.String())
		return true
	})
	if err != nil || !complete {
		t.Fatalf("Enumerate() = %v, %v; want a complete walk", complete, err)
	}
	if want := []string{"bob/toy"}; !reflect.DeepEqual(got, want) {
		t.Errorf("yielded %v, want %v", got, want)
	}
	if want := []string{"acme/"}; !reflect.DeepEqual(skips.skipped, want) {
		t.Errorf("skipped %v, want %v", skips.skipped, want)
	}
}

// The PAT walk skips the same way; a rate limit is never offered to the
// hook, so the walk ends and the caller waits it out.
func TestPATWalkSkipsButNeverARateLimit(t *testing.T) {
	mux, c := newFakeClient(t)
	mux.HandleFunc("GET /repos/o/gone/code-scanning/alerts", forbidden)
	mux.HandleFunc("GET /repos/o/r/code-scanning/alerts", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, `[{"number":5}]`)
	})
	mux.HandleFunc("GET /repos/o/limited/code-scanning/alerts", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Ratelimit-Remaining", "0")
		w.Header().Set("X-Ratelimit-Reset", "4102444800")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	})

	var skips skipAll
	e := &PATAlertEnumerator{Client: c, OnRepoError: skips.onError}
	var got []int
	_, err := e.Enumerate(context.Background(), []string{"o/gone", "o/r"}, func(_ Repo, a *Alert) bool {
		got = append(got, a.Number)
		return true
	})
	if err != nil || !reflect.DeepEqual(got, []int{5}) || !reflect.DeepEqual(skips.skipped, []string{"o/gone"}) {
		t.Errorf("Enumerate() = %v, yielded %v, skipped %v; want o/gone skipped and alert 5", err, got, skips.skipped)
	}

	skips.skipped = nil
	_, err = e.Enumerate(context.Background(), []string{"o/limited", "o/r"}, func(Repo, *Alert) bool { return true })
	if _, limited := LimitOf(err, time.Now()); !limited {
		t.Errorf("Enumerate() error = %v, want the rate limit", err)
	}
	if len(skips.skipped) != 0 {
		t.Errorf("skipped %v, want the rate limit never skipped", skips.skipped)
	}
}
