// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package build

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bitwise-media-group/patchy/internal/build/buildx"
	"github.com/bitwise-media-group/patchy/internal/mirror/spec"
)

// gatedBuilder wraps the world's builder: each build announces itself on
// started (with its entry name), then waits for its own release channel
// (or the shared one) before building. It tracks the most builds in
// flight at once.
type gatedBuilder struct {
	inner    *fakeBuilder
	started  chan string
	release  chan struct{}
	each     map[string]chan struct{}
	fail     map[string]bool
	inFlight atomic.Int32
	peak     atomic.Int32
}

func (g *gatedBuilder) Build(ctx context.Context, r buildx.Request) error {
	name := strings.TrimPrefix(r.Dockerfile[strings.LastIndex(r.Dockerfile, "/")+1:], "Dockerfile.")
	n := g.inFlight.Add(1)
	defer g.inFlight.Add(-1)
	for {
		p := g.peak.Load()
		if n <= p || g.peak.CompareAndSwap(p, n) {
			break
		}
	}
	g.started <- name
	if g.fail[name] {
		return fmt.Errorf("build %s failed", name)
	}
	select {
	case <-g.release:
	case <-g.each[name]:
	case <-ctx.Done():
		return ctx.Err()
	}
	return g.inner.Build(ctx, r)
}

// parallelWorld is a world with n image entries (img0..img(n-1)) built
// through a gated builder.
func parallelWorld(t *testing.T, n int) (*world, *gatedBuilder, []string) {
	t.Helper()
	w := newWorld(t)
	w.closedRegistry()
	g := &gatedBuilder{
		inner:   w.builder,
		started: make(chan string, n),
		release: make(chan struct{}),
		each:    map[string]chan struct{}{},
		fail:    map[string]bool{},
	}
	w.spec.Images, w.spec.Manifests = nil, nil
	names := make([]string, n)
	for i := range n {
		names[i] = fmt.Sprintf("img%d", i)
		g.each[names[i]] = make(chan struct{})
		w.spec.Images = append(w.spec.Images, Image{
			Name: names[i], Repository: "patchy/" + names[i], Dockerfile: "Dockerfile." + names[i],
		})
	}
	return w, g, names
}

// engineWith builds the world's engine with b as its builder.
func (w *world) engineWith(b Builder) *Engine {
	w.t.Helper()
	e := w.engine()
	e.builder = b
	return e
}

// receive waits for one started build, failing the test after a while.
func receive(t *testing.T, ch <-chan string) string {
	t.Helper()
	select {
	case name := <-ch:
		return name
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for a build to start")
		return ""
	}
}

// noneStarted asserts no further build starts for a short while.
func noneStarted(t *testing.T, ch <-chan string) {
	t.Helper()
	select {
	case name := <-ch:
		t.Fatalf("%s started past the parallel bound", name)
	case <-time.After(50 * time.Millisecond):
	}
}

func resultNames(results []Result) []string {
	out := make([]string, 0, len(results))
	for _, r := range results {
		out = append(out, r.Name)
	}
	return out
}

// TestBuildEachBound: with --parallel 3 over six entries, three builds are
// in flight together (each blocks until all three have started) and a
// fourth never starts until one finishes.
func TestBuildEachBound(t *testing.T) {
	w, g, names := parallelWorld(t, 6)
	e := w.engineWith(g)
	done := make(chan struct{})
	var results []Result
	var failed int
	go func() {
		defer close(done)
		results, failed = e.BuildEach(context.Background(), names, Options{DryRun: true, Parallel: 3})
	}()
	for range 3 {
		receive(t, g.started)
	}
	noneStarted(t, g.started)
	close(g.release)
	<-done
	if got := g.peak.Load(); got != 3 {
		t.Errorf("peak in flight = %d, want 3", got)
	}
	if failed != 0 || !slices.Equal(resultNames(results), names) {
		t.Errorf("results = %v (failed %d), want %v", resultNames(results), failed, names)
	}
	if w.scanner.scanned != 12 {
		t.Errorf("scanned %d platform images, want 12", w.scanner.scanned)
	}
}

// TestBuildEachAll: parallel 0 starts every entry at once.
func TestBuildEachAll(t *testing.T) {
	w, g, names := parallelWorld(t, 4)
	e := w.engineWith(g)
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.BuildEach(context.Background(), names, Options{DryRun: true, Parallel: 0})
	}()
	for range 4 {
		receive(t, g.started)
	}
	close(g.release)
	<-done
	if got := g.peak.Load(); got != 4 {
		t.Errorf("peak in flight = %d, want 4", got)
	}
}

// TestBuildEachOrder: builds finishing in reverse order still report in
// the order the names were given.
func TestBuildEachOrder(t *testing.T) {
	w, g, names := parallelWorld(t, 4)
	e := w.engineWith(g)
	done := make(chan struct{})
	var results []Result
	go func() {
		defer close(done)
		results, _ = e.BuildEach(context.Background(), names, Options{DryRun: true, Parallel: 0})
	}()
	for range 4 {
		receive(t, g.started)
	}
	for _, name := range slices.Backward(names) {
		close(g.each[name])
	}
	<-done
	if !slices.Equal(resultNames(results), names) {
		t.Errorf("results = %v, want %v", resultNames(results), names)
	}
	for _, r := range results {
		if r.Err != "" || len(r.Records) != 4 {
			t.Errorf("%s = %+v", r.Name, r)
		}
	}
}

// TestBuildEachStopsAfterFailure: without KeepGoing, no entry starts after
// a failure; with it, every entry runs and each failure is reported.
func TestBuildEachStopsAfterFailure(t *testing.T) {
	for _, keepGoing := range []bool{false, true} {
		t.Run(fmt.Sprintf("keepGoing=%v", keepGoing), func(t *testing.T) {
			w, g, names := parallelWorld(t, 4)
			g.fail["img1"] = true
			close(g.release)
			results, failed := w.engineWith(g).BuildEach(context.Background(), names,
				Options{DryRun: true, Parallel: 1, KeepGoing: keepGoing})
			want := []string{"img0", "img1"}
			if keepGoing {
				want = names
			}
			if failed != 1 || !slices.Equal(resultNames(results), want) {
				t.Fatalf("results = %v (failed %d), want %v", resultNames(results), failed, want)
			}
			if !strings.Contains(results[1].Err, "build img1 failed") || results[0].Err != "" {
				t.Errorf("errors = %q, %q", results[0].Err, results[1].Err)
			}
		})
	}
}

// TestBuildEachUnknownEntry still reports the entry by name.
func TestBuildEachUnknownEntry(t *testing.T) {
	w, g, _ := parallelWorld(t, 1)
	close(g.release)
	results, failed := w.engineWith(g).BuildEach(context.Background(), []string{"nope"}, Options{DryRun: true})
	if failed != 1 || len(results) != 1 || results[0].Name != "nope" || results[0].Err == "" {
		t.Errorf("results = %+v (failed %d)", results, failed)
	}
}

// TestUpdateAllowlistsParallel runs the allowlist refresh through the same
// pool: bounded, ordered.
func TestUpdateAllowlistsParallel(t *testing.T) {
	w, g, names := parallelWorld(t, 3)
	yes := true
	for i := range w.spec.Images {
		w.spec.Images[i].Scan.Allowlist.Generate = &yes
	}
	e := w.engineWith(g)
	done := make(chan struct{})
	var results []AllowlistResult
	var failed int
	go func() {
		defer close(done)
		results, failed = e.UpdateAllowlists(context.Background(), names, Options{Parallel: 2})
	}()
	for range 2 {
		receive(t, g.started)
	}
	noneStarted(t, g.started)
	close(g.release)
	<-done
	if g.peak.Load() != 2 || failed != 0 || len(results) != 3 {
		t.Fatalf("peak %d, results %+v (failed %d)", g.peak.Load(), results, failed)
	}
	for i, r := range results {
		if r.Name != names[i] || !r.Generated {
			t.Errorf("results[%d] = %+v", i, r)
		}
	}
}

// TestForEach covers the pool's edges directly.
func TestForEach(t *testing.T) {
	if ran := forEach(context.Background(), 0, 3, false, nil); len(ran) != 0 {
		t.Errorf("empty run = %v", ran)
	}
	var calls atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ran := forEach(ctx, 3, 1, true, func(int) error { calls.Add(1); return nil })
	if calls.Load() != 0 || slices.Contains(ran, true) {
		t.Errorf("cancelled run started %d calls (%v)", calls.Load(), ran)
	}
	// Every call runs exactly once whatever the bound.
	for _, parallel := range []int{0, 1, 2, 5, 50} {
		var mu sync.Mutex
		seen := map[int]int{}
		ran := forEach(context.Background(), 5, parallel, false, func(i int) error {
			mu.Lock()
			defer mu.Unlock()
			seen[i]++
			return nil
		})
		if len(seen) != 5 || slices.Contains(ran, false) {
			t.Errorf("parallel %d: seen %v, ran %v", parallel, seen, ran)
		}
	}
	// A failure at parallel 1 stops the rest.
	ran = forEach(context.Background(), 4, 1, false, func(i int) error {
		if i == 1 {
			return errors.New("boom")
		}
		return nil
	})
	if !slices.Equal(ran, []bool{true, true, false, false}) {
		t.Errorf("stop after failure: ran = %v", ran)
	}
}

// recordingTools records tool runs and claims every binary is present.
type recordingTools struct {
	mu   sync.Mutex
	runs []string
}

func (r *recordingTools) Run(_ context.Context, name string, args, _ []string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runs = append(r.runs, name+" "+strings.Join(args, " "))
	return nil, nil
}

func (*recordingTools) Look(string) bool { return true }

// TestWarmScanners: the grype database is updated once before a parallel
// run that grype scans, and never otherwise.
func TestWarmScanners(t *testing.T) {
	tests := []struct {
		name     string
		parallel int
		names    []string
		grype    bool
		scan     spec.ScanEnabled
		want     bool
	}{
		{name: "parallel grype run", parallel: 2, names: []string{"img0", "img1"}, grype: true, want: true},
		{name: "every entry at once", parallel: 0, names: []string{"img0", "img1"}, grype: true, want: true},
		{name: "serial", parallel: 1, names: []string{"img0", "img1"}, grype: true},
		{name: "one entry", parallel: 4, names: []string{"img0"}, grype: true},
		{name: "grype off", parallel: 2, names: []string{"img0", "img1"}},
		{name: "scanning off", parallel: 2, names: []string{"img0", "img1"}, grype: true, scan: spec.ScanOff},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, _, _ := parallelWorld(t, 2)
			w.global.Scan.Scanners.Grype = &spec.GrypeScanner{Enabled: tt.grype}
			for i := range w.spec.Images {
				w.spec.Images[i].Scan.Enabled = tt.scan
			}
			e := w.engine()
			tools := &recordingTools{}
			e.tools, e.archiveScanners = tools, nil
			e.warmScanners(context.Background(), tt.names, tt.parallel)
			got := slices.Contains(tools.runs, "grype db update")
			if got != tt.want || len(tools.runs) > 1 {
				t.Errorf("runs = %q, want grype db update: %v", tools.runs, tt.want)
			}
		})
	}
}
