// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package ghclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-github/v93/github"
)

func TestIdentityAdmit(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 17, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		pace     WritePace
		prior    int // writes admitted at t0 before the one under test
		at       time.Duration
		write    bool
		wantWait time.Duration
		wantErr  string // RateLimitedError reason; "" means admitted
	}{
		{name: "unpaced write goes at once", prior: 5, write: true},
		{name: "read is never paced", pace: DefaultWritePace, prior: 5},
		{name: "first write goes at once", pace: DefaultWritePace, write: true},
		{
			name: "second write waits the interval", pace: DefaultWritePace, prior: 1, write: true,
			wantWait: time.Second,
		},
		{
			name: "queued writes take successive slots", pace: DefaultWritePace, prior: 3, write: true,
			wantWait: 3 * time.Second,
		},
		{
			name: "a slot past the wait cap fails", pace: WritePace{Interval: time.Second}, prior: 61, write: true,
			wantErr: ReasonPaced,
		},
		{
			name: "hourly cap holds the next write", pace: WritePace{PerHour: 3}, prior: 3, write: true,
			wantErr: ReasonPaced,
		},
		{
			name: "hourly cap frees after an hour", pace: WritePace{PerHour: 3}, prior: 3, write: true,
			at: time.Hour + time.Millisecond,
		},
		{
			name: "hourly cap frees within the wait cap", pace: WritePace{PerHour: 3}, prior: 3, write: true,
			at: time.Hour - 10*time.Second, wantWait: 10 * time.Second,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id := &identity{pace: tt.pace}
			for i := range tt.prior {
				if _, err := id.admit(t0, true); err != nil {
					t.Fatalf("prior write %d: %v", i, err)
				}
			}
			wait, err := id.admit(t0.Add(tt.at), tt.write)
			if tt.wantErr != "" {
				var rle *RateLimitedError
				if !errors.As(err, &rle) || rle.Reason != tt.wantErr {
					t.Fatalf("admit() error = %v, want a %s RateLimitedError", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("admit() error = %v", err)
			}
			if wait != tt.wantWait {
				t.Errorf("admit() wait = %v, want %v", wait, tt.wantWait)
			}
		})
	}
}

func TestIdentityBlock(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 17, 0, 0, 0, time.UTC)
	id := &identity{}
	id.block(t0.Add(time.Hour), ReasonSecondary)
	id.block(t0.Add(time.Minute), ReasonPrimary) // an earlier deadline never shortens the block

	for _, write := range []bool{false, true} {
		_, err := id.admit(t0.Add(30*time.Minute), write)
		var rle *RateLimitedError
		if !errors.As(err, &rle) || !rle.Until.Equal(t0.Add(time.Hour)) || rle.Reason != ReasonSecondary {
			t.Errorf("admit(write=%v) during block = %v, want secondary until %v", write, err, t0.Add(time.Hour))
		}
	}
	if _, err := id.admit(t0.Add(time.Hour), true); err != nil {
		t.Errorf("admit() after block = %v, want admitted", err)
	}
}

func TestRetryAt(t *testing.T) {
	now := time.Date(2026, 12, 2, 17, 0, 0, 0, time.UTC)
	retry := 51 * time.Minute
	tests := []struct {
		name   string
		err    error
		want   time.Time
		wantOK bool
	}{
		{name: "nil", err: nil},
		{name: "unrelated", err: errors.New("boom")},
		{
			name:   "own error, wrapped",
			err:    fmt.Errorf("create tracking issue: %w", &RateLimitedError{Until: now.Add(time.Hour)}),
			want:   now.Add(time.Hour),
			wantOK: true,
		},
		{
			name:   "own error inside a url.Error",
			err:    &url.Error{Op: "Post", URL: "u", Err: &RateLimitedError{Until: now.Add(time.Minute)}},
			want:   now.Add(time.Minute),
			wantOK: true,
		},
		{
			name:   "secondary with Retry-After",
			err:    &github.AbuseRateLimitError{RetryAfter: &retry},
			want:   now.Add(retry),
			wantOK: true,
		},
		{
			name:   "secondary without Retry-After waits a minute",
			err:    &github.AbuseRateLimitError{},
			want:   now.Add(time.Minute),
			wantOK: true,
		},
		{
			name: "primary waits for the reset",
			err: &github.RateLimitError{Rate: github.Rate{
				Reset: github.Timestamp{Time: now.Add(10 * time.Minute)},
			}},
			want:   now.Add(10 * time.Minute),
			wantOK: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := RetryAt(tt.err, now)
			if ok != tt.wantOK || !got.Equal(tt.want) {
				t.Errorf("RetryAt() = %v, %v; want %v, %v", got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestLimitOfReason(t *testing.T) {
	now := time.Now()
	tests := []struct {
		err  error
		want string
	}{
		{&RateLimitedError{Until: now, Reason: ReasonPaced}, ReasonPaced},
		{&github.AbuseRateLimitError{}, ReasonSecondary},
		{&github.RateLimitError{}, ReasonPrimary},
	}
	for _, tt := range tests {
		if got, ok := LimitOf(tt.err, now); !ok || got.Reason != tt.want {
			t.Errorf("LimitOf(%T) = %+v, %v; want reason %s", tt.err, got, ok, tt.want)
		}
	}
}

func TestRequeueAfterJitter(t *testing.T) {
	now := time.Now()
	err := &RateLimitedError{Until: now.Add(time.Hour)}
	for range 50 {
		d, ok := RequeueAfter(err, now)
		if !ok || d < time.Hour || d >= time.Hour+maxJitter {
			t.Fatalf("RequeueAfter() = %v, %v; want within [1h, 1h+%v)", d, ok, maxJitter)
		}
	}
	if _, ok := RequeueAfter(errors.New("boom"), now); ok {
		t.Error("RequeueAfter(unrelated) ok = true, want false")
	}
}

// TestClientHonoursSecondaryLimit drives a real Client: a secondary limit
// longer than the transport will wait blocks the identity, so the next
// request (from a fresh client acting as the same token) fails locally
// without reaching GitHub, with the deadline GitHub gave.
func TestClientHonoursSecondaryLimit(t *testing.T) {
	var hits atomic.Int32
	mux, base := newFake(t)
	mux.HandleFunc("POST /repos/o/r/issues", func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", strconv.Itoa(3100))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"You have exceeded a secondary rate limit","documentation_url":` +
			`"https://docs.github.com/rest/overview/rate-limits-for-the-rest-api#about-secondary-rate-limits"}`))
	})
	repo := Repo{Owner: "o", Name: "r"}
	start := time.Now()

	c, err := NewToken("secondary-token", base)
	if err != nil {
		t.Fatalf("NewToken() error = %v", err)
	}
	_, err = c.Create(context.Background(), repo, IssueRequest{Title: "t"})
	at, ok := RetryAt(err, time.Now())
	if !ok || at.Before(start.Add(3000*time.Second)) {
		t.Fatalf("first Create() error = %v; RetryAt = %v, %v; want about 51m out", err, at, ok)
	}

	again, err := NewToken("secondary-token", base)
	if err != nil {
		t.Fatalf("NewToken() error = %v", err)
	}
	_, err = again.Create(context.Background(), repo, IssueRequest{Title: "t"})
	var rle *RateLimitedError
	if !errors.As(err, &rle) || rle.Reason != ReasonSecondary || rle.Until.Before(start.Add(3000*time.Second)) {
		t.Fatalf("second Create() error = %v, want a local secondary RateLimitedError", err)
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("server hit %d times, want 1 (the block is shared and local)", got)
	}
}

// TestScopedTokenSharesInstallation checks a token the App minted for a
// push resolves to its installation's identity.
func TestScopedTokenSharesInstallation(t *testing.T) {
	now := time.Now()
	key := installationKey("https://ghes.example/api/v3", 42)
	rememberScoped("ghs_scoped", key, now.Add(time.Hour), now)
	if got := tokenKey("https://ghes.example/api/v3", "ghs_scoped"); got != key {
		t.Errorf("tokenKey(scoped) = %q, want %q", got, key)
	}
	if got := tokenKey("https://ghes.example/api/v3", "ghp_other"); got == key {
		t.Errorf("tokenKey(other) = %q, want its own identity", got)
	}
}

// TestPacedTransportSpacesWrites checks writes through one identity leave
// the interval between them while reads pass straight through.
func TestPacedTransportSpacesWrites(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	tr := &pacedTransport{base: http.DefaultTransport, id: &identity{pace: WritePace{Interval: 50 * time.Millisecond}}}
	client := &http.Client{Transport: tr}

	start := time.Now()
	for range 3 {
		resp, err := client.Post(srv.URL, "text/plain", nil)
		if err != nil {
			t.Fatalf("Post() error = %v", err)
		}
		_ = resp.Body.Close()
	}
	if elapsed := time.Since(start); elapsed < 100*time.Millisecond {
		t.Errorf("three writes took %v, want at least two intervals (100ms)", elapsed)
	}
	start = time.Now()
	for range 3 {
		resp, err := client.Get(srv.URL)
		if err != nil {
			t.Fatalf("Get() error = %v", err)
		}
		_ = resp.Body.Close()
	}
	if elapsed := time.Since(start); elapsed > 40*time.Millisecond {
		t.Errorf("three reads took %v, want no pacing", elapsed)
	}
	if got := hits.Load(); got != 6 {
		t.Errorf("server hit %d times, want 6", got)
	}
}
