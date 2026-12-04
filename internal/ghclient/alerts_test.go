// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package ghclient

import (
	"context"
	"net/http"
	"reflect"
	"testing"
)

func TestGetAlert(t *testing.T) {
	tests := []struct {
		name string
		body string
		want *Alert
	}{
		{
			name: "full mapping with security severity",
			body: `{
				"number":4,"state":"open","html_url":"https://gh/o/r/security/code-scanning/4",
				"rule":{
					"id":"go/sql-injection","name":"SQL injection","description":"desc","help":"help text",
					"severity":"warning","security_severity_level":"high",
					"tags":["security","external/cwe/cwe-089"]
				},
				"most_recent_instance":{
					"commit_sha":"abc123",
					"message":{"text":"user input flows here"},
					"location":{"path":"db/query.go","start_line":10,"end_line":12}
				}
			}`,
			want: &Alert{
				Number: 4, RuleID: "go/sql-injection", RuleName: "SQL injection",
				RuleDescription: "desc", RuleHelp: "help text",
				Tags:     []string{"security", "external/cwe/cwe-089"},
				Severity: "high", State: "open",
				HTMLURL: "https://gh/o/r/security/code-scanning/4",
				Path:    "db/query.go", StartLine: 10, EndLine: 12,
				Snippet: "user input flows here", MostRecentSHA: "abc123",
			},
		},
		{
			name: "falls back to rule severity",
			body: `{"number":4,"state":"open","rule":{"id":"go/x","severity":"warning"}}`,
			want: &Alert{Number: 4, RuleID: "go/x", Severity: "warning", State: "open"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux, c := newFakeClient(t)
			mux.HandleFunc("GET /repos/o/r/code-scanning/alerts/4",
				func(w http.ResponseWriter, _ *http.Request) { writeJSON(t, w, tt.body) })

			got, err := c.GetAlert(context.Background(), testRepo, 4)
			if err != nil {
				t.Fatalf("GetAlert() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("GetAlert() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// A dismissal reads the alert first and patches only an open one. An alert
// a human already dismissed (or a later scan fixed) stays as it is: GitHub
// answers that patch with "400 Alert is already dismissed.", and the alert
// is already where patchy wants it.
func TestDismissAlert(t *testing.T) {
	tests := []struct {
		name      string
		getStatus int
		state     string
		wantPatch bool
	}{
		{name: "open alert is dismissed", getStatus: http.StatusOK, state: "open", wantPatch: true},
		{name: "human-dismissed alert is kept", getStatus: http.StatusOK, state: "dismissed"},
		{name: "fixed alert is left alone", getStatus: http.StatusOK, state: "fixed"},
		{name: "missing alert is success", getStatus: http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux, c := newFakeClient(t)
			mux.HandleFunc("GET /repos/o/r/code-scanning/alerts/4", func(w http.ResponseWriter, _ *http.Request) {
				if tt.getStatus != http.StatusOK {
					http.Error(w, `{"message":"Not Found"}`, tt.getStatus)
					return
				}
				writeJSON(t, w, `{"number":4,"state":"`+tt.state+`"}`)
			})
			patched := false
			mux.HandleFunc("PATCH /repos/o/r/code-scanning/alerts/4", func(w http.ResponseWriter, r *http.Request) {
				patched = true
				want := map[string]any{
					"state":             "dismissed",
					"dismissed_reason":  "won't fix",
					"dismissed_comment": "accepted risk",
				}
				if body := decodeBody[map[string]any](t, r); !reflect.DeepEqual(body, want) {
					t.Errorf("dismiss request = %v, want %v", body, want)
				}
				writeJSON(t, w, `{"number":4,"state":"dismissed"}`)
			})

			if err := c.DismissAlert(context.Background(), testRepo, 4, "won't fix", "accepted risk"); err != nil {
				t.Errorf("DismissAlert() error = %v, want nil", err)
			}
			if patched != tt.wantPatch {
				t.Errorf("patched = %v, want %v", patched, tt.wantPatch)
			}
		})
	}
}

// A human can dismiss the alert between patchy's read and its update. The
// rejected update is then success once a second read shows the alert
// closed, and still an error while the alert stays open.
func TestDismissAlertRejected(t *testing.T) {
	tests := []struct {
		name       string
		afterState string
		wantErr    bool
	}{
		{name: "closed in the meantime", afterState: "dismissed"},
		{name: "still open", afterState: "open", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux, c := newFakeClient(t)
			reads := 0
			mux.HandleFunc("GET /repos/o/r/code-scanning/alerts/4", func(w http.ResponseWriter, _ *http.Request) {
				reads++
				state := "open"
				if reads > 1 {
					state = tt.afterState
				}
				writeJSON(t, w, `{"number":4,"state":"`+state+`"}`)
			})
			mux.HandleFunc("PATCH /repos/o/r/code-scanning/alerts/4", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				writeJSON(t, w, `{"message":"Alert is already dismissed."}`)
			})

			err := c.DismissAlert(context.Background(), testRepo, 4, "won't fix", "accepted risk")
			if (err != nil) != tt.wantErr {
				t.Errorf("DismissAlert() error = %v, wantErr %v", err, tt.wantErr)
			}
			if reads != 2 {
				t.Errorf("alert read %d times, want 2", reads)
			}
		})
	}
}

// A read that fails for any reason but a 404 is an error, and nothing is
// patched on a guess.
func TestDismissAlertReadError(t *testing.T) {
	mux, c := newFakeClient(t)
	mux.HandleFunc("GET /repos/o/r/code-scanning/alerts/4", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Server Error"}`, http.StatusBadGateway)
	})
	mux.HandleFunc("PATCH /repos/o/r/code-scanning/alerts/4", func(w http.ResponseWriter, _ *http.Request) {
		t.Error("DismissAlert() patched an alert it could not read")
		writeJSON(t, w, `{"number":4,"state":"dismissed"}`)
	})

	if err := c.DismissAlert(context.Background(), testRepo, 4, "won't fix", "accepted risk"); err == nil {
		t.Error("DismissAlert() on a failed read = nil, want error")
	}
}

func TestOpenAlert(t *testing.T) {
	mux, c := newFakeClient(t)
	mux.HandleFunc("GET /repos/o/r/code-scanning/alerts/4",
		func(w http.ResponseWriter, _ *http.Request) { writeJSON(t, w, `{"number":4,"state":"dismissed"}`) })
	patched := false
	mux.HandleFunc("PATCH /repos/o/r/code-scanning/alerts/4", func(w http.ResponseWriter, r *http.Request) {
		patched = true
		if body := decodeBody[map[string]any](t, r); !reflect.DeepEqual(body, map[string]any{"state": "open"}) {
			t.Errorf("open request = %v, want state open only", body)
		}
		writeJSON(t, w, `{"number":4,"state":"open"}`)
	})

	if err := c.OpenAlert(context.Background(), testRepo, 4); err != nil {
		t.Errorf("OpenAlert() error = %v, want nil", err)
	}
	if !patched {
		t.Error("OpenAlert() did not reopen the dismissed alert")
	}
}

// An alert that carries no dismissal is left alone: GitHub rejects the
// transition with an opaque 400, and there is nothing to undo anyway.
func TestOpenAlertSkipsUndismissed(t *testing.T) {
	for _, state := range []string{"open", "fixed"} {
		t.Run(state, func(t *testing.T) {
			mux, c := newFakeClient(t)
			mux.HandleFunc("GET /repos/o/r/code-scanning/alerts/4",
				func(w http.ResponseWriter, _ *http.Request) {
					writeJSON(t, w, `{"number":4,"state":"`+state+`"}`)
				})
			mux.HandleFunc("PATCH /repos/o/r/code-scanning/alerts/4", func(w http.ResponseWriter, _ *http.Request) {
				t.Errorf("OpenAlert() patched a %s alert", state)
				w.WriteHeader(http.StatusBadRequest)
			})

			if err := c.OpenAlert(context.Background(), testRepo, 4); err != nil {
				t.Errorf("OpenAlert() on %s alert = %v, want nil", state, err)
			}
		})
	}
}

// The repository (or the alert with it) can be deleted between the dismissal
// and the reset; a 404 is nothing left to reopen, not a failure.
func TestOpenAlertMissing(t *testing.T) {
	_, c := newFakeClient(t)

	if err := c.OpenAlert(context.Background(), testRepo, 4); err != nil {
		t.Errorf("OpenAlert() on missing alert = %v, want nil", err)
	}
}

func TestOpenAlertOtherError(t *testing.T) {
	mux, c := newFakeClient(t)
	mux.HandleFunc("GET /repos/o/r/code-scanning/alerts/4",
		func(w http.ResponseWriter, _ *http.Request) { writeJSON(t, w, `{"number":4,"state":"dismissed"}`) })
	mux.HandleFunc("PATCH /repos/o/r/code-scanning/alerts/4", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(t, w, `{"message":"There was an issue creating the request. Please try again."}`)
	})

	if err := c.OpenAlert(context.Background(), testRepo, 4); err == nil {
		t.Error("OpenAlert() on a rejected reopen = nil, want error")
	}
}
