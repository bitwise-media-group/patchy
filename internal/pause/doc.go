// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

// Package pause is how controllers honour the namespace-wide Pipeline switch
// (issue 779). Reader fetches the namespace's Pipeline from the cache (none
// means running). Watch wires a controller to be woken when the suspension
// is set or lifted, so a held step resumes at once rather than on its next
// poll. The paused-time arithmetic lives on the API type
// (v1alpha1.Pipeline.PausedBetween) so the CLI and the status server can use
// it too.
//
// Every caller that holds a step while suspended does so without spending a
// retry, an attempt or a backoff: a hold returns no error and no requeue,
// and the resume wakes it.
package pause
