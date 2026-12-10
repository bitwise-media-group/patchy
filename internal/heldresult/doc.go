// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

// Package heldresult keeps a finished agent run's verdict while the
// pipeline is suspended (issue 779). A Job that was running when patchy was
// suspended is allowed to finish, and its result is collected and archived
// as usual, because the Job's TTL would otherwise take its log. Applying
// the verdict (moving the Finding, pushing, opening the pull request) waits
// for the resume. The collected events and archive record are kept in a
// ConfigMap owned by the run, and the run carries the ResultHeld
// condition until they are applied.
package heldresult
