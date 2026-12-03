// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

// Package problem is the one account of what is wrong with a finding, an
// Integration or a backfill request, for every place a person reads it: the
// status page (a finding's note under its header and its findings list, the
// configuration and repositories views) and `patchy describe`.
//
// A finding records what goes wrong in separate places, each with its own
// writer and lifetime. internal/failure derives why a Failed or HandedOff
// finding stopped from its phase log, so it is never stale; status.forgeErrors
// holds the forge requests that keep failing, which their controllers retry
// with backoff or stop until a human retry. Those stay separate in the API,
// because they are different things: history on one side, retry state on the
// other. Of turns both into one list of Problems with the same shape and the
// same wording, so readers do not each re-derive titles, hints and states.
//
// The same shape covers the work that runs where there is no Finding to
// record onto. OfIntegration reports an Integration's redelivery sweep and
// demo reset, and OfBackfill a backfill request's walk. Those record their
// forge failures as v1alpha1.ForgeErrorSummary entries (one per operation
// and reason, with a count and a few sample object names), which become
// skipped problems: patchy gave up on those objects and finished the rest.
//
// Rate-limit holds are not problems: they are pacing patchy chose, and they
// lift by themselves.
package problem
