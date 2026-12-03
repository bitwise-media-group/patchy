// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

// Package failure explains why a finding stopped: which stage failed (the
// repository gate, the investigation, the remediation or the pull request's
// review), which run and attempt, the outcome code and the message.
//
// The Finding carries the pieces but not the answer. status.lastFailureReason
// is a single "outcome: message" string with several writers, and none of the
// transitions that do not fail clears it, so on its own it can name an earlier
// attempt's failure. Describe reads the phase log to find the edge that ended
// the finding and reports a failure only when that edge was one, so the status
// page and the tracking issue never show a stale reason as the current one.
package failure
