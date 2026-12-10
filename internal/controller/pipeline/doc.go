// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

// Package pipeline is the single status writer of the namespace's Pipeline
// switch (issue 779). Humans write its spec (spec.suspend, spec.resumed)
// through the status page or the CLI; every controller reads the spec
// directly, so a suspension takes effect without waiting for this
// reconciler. What it adds is the record: the suspension in force
// (status.suspendedSince), the finished pauses every waiting-period clock
// leaves out (status.pauses), the Suspended condition, an Event on each
// suspend and resume, and the patchy.pipeline.suspended gauge. The
// remediation-controller hosts it.
package pipeline
