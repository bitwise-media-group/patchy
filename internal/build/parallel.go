// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package build

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/bitwise-media-group/patchy/internal/mirror/spec"
)

// forEach runs fn over 0..n-1 with at most parallel calls in flight (0, or
// anything past n: all n at once), starting them in index order. When
// keepGoing is false, a failure stops new calls from starting, but calls
// already running finish: cancelling one mid-publish could leave a pushed,
// unsigned tag. A cancelled ctx also stops new calls. It reports which
// indexes ran.
func forEach(ctx context.Context, n, parallel int, keepGoing bool, fn func(i int) error) []bool {
	if parallel <= 0 || parallel > n {
		parallel = n
	}
	ran := make([]bool, n)
	if n == 0 {
		return ran
	}
	sem := make(chan struct{}, parallel)
	var (
		wg   sync.WaitGroup
		stop atomic.Bool
	)
	for i := range n {
		// Take the slot first, so at parallel 1 the previous call has
		// finished (and reported its failure) before the check below.
		sem <- struct{}{}
		if stop.Load() || ctx.Err() != nil {
			<-sem
			break
		}
		ran[i] = true
		wg.Go(func() {
			defer func() { <-sem }()
			if err := fn(i); err != nil && !keepGoing {
				stop.Store(true)
			}
		})
	}
	wg.Wait()
	return ran
}

// BuildEach builds names with up to opts.Parallel entries at once, each
// through Build (build, scan, publish, sign). Results come back in the
// order names were given, whatever order the builds finish in; a failed
// entry's Result carries its Err. Without opts.KeepGoing, entries that
// never started (because one failed) are left out. failed counts the
// results with an Err.
func (e *Engine) BuildEach(ctx context.Context, names []string, opts Options) (results []Result, failed int) {
	e.warmScanners(ctx, names, opts.Parallel)
	return each(ctx, names, opts, func(name string) (Result, error) {
		res, err := e.Build(ctx, name, opts)
		if res == nil {
			res = &Result{Name: name}
		}
		if err != nil {
			res.Err = err.Error()
		}
		return *res, err
	})
}

// UpdateAllowlists runs UpdateAllowlist over names with up to
// opts.Parallel at once, under the same ordering and stopping rules as
// BuildEach. Of the rest of opts, only the cache overrides apply (a cache
// is imported, never exported).
func (e *Engine) UpdateAllowlists(ctx context.Context, names []string, opts Options) (
	results []AllowlistResult, failed int) {
	e.warmScanners(ctx, names, opts.Parallel)
	return each(ctx, names, opts, func(name string) (AllowlistResult, error) {
		res, err := e.updateAllowlist(ctx, name, opts)
		if res == nil {
			res = &AllowlistResult{Name: name}
		}
		if err != nil {
			res.Err = err.Error()
		}
		return *res, err
	})
}

// each runs run over names through forEach, slotting results by index so
// they keep the order given, and drops the names that never started.
func each[R any](ctx context.Context, names []string, opts Options, run func(name string) (R, error)) (
	results []R, failed int) {
	slots := make([]R, len(names))
	errs := make([]error, len(names))
	ran := forEach(ctx, len(names), opts.Parallel, opts.KeepGoing, func(i int) error {
		slots[i], errs[i] = run(names[i])
		return errs[i]
	})
	results = []R{}
	for i, ok := range ran {
		if !ok {
			continue
		}
		if errs[i] != nil {
			failed++
		}
		results = append(results, slots[i])
	}
	return results, failed
}

// warmScanners updates grype's vulnerability database once before a
// parallel run, so concurrent first scans don't race to download it into
// the same cache directory. It runs only when more than one entry will
// build at once and some selected image is scanned by the real grype. A
// failure is a warning: each scan reports its own error.
func (e *Engine) warmScanners(ctx context.Context, names []string, parallel int) {
	if parallel == 1 || len(names) < 2 || e.archiveScanners != nil ||
		!e.global.Scan.Scanners.GrypeEnabled() || !e.scansAnImage(names) || !e.tools.Look("grype") {
		return
	}
	e.notef("", "scan", "updating the grype vulnerability database before the parallel builds")
	if _, err := e.tools.Run(ctx, "grype", []string{"db", "update"}, nil); err != nil {
		e.warnf("", "scan", "grype db update: %v", err)
	}
}

// scansAnImage reports whether any named image entry has scanning on.
func (e *Engine) scansAnImage(names []string) bool {
	for _, name := range names {
		entry, ok := e.spec.Entry(name)
		if ok && entry.Kind == KindImage && spec.EffectiveScanPolicy(e.global.Scan, entry.Scan).Enabled {
			return true
		}
	}
	return false
}
