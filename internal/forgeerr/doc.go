// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

// Package forgeerr is the forge-neutral retry policy for forge requests
// that fail. A Failure is a classified forge error (the forge client
// produces it; for GitHub that is ghclient.Classify, reached through
// forge.Classify). Policy turns consecutive failures of one operation into
// the v1alpha1.ForgeError a controller records on its object: when to try
// again, with exponential backoff, and when to stop and wait for a human
// retry. It stops at once for a permanent failure, and when the retry
// window closes for a temporary one. Hint says what an operator should
// change before retrying.
//
// The package is pure: it reads no clock of its own and talks to nothing.
// Rate limits are not its concern. They are known waits that controllers
// hold for (ghclient.LimitOf) without spending attempts.
package forgeerr
