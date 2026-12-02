// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package v1alpha1

import "time"

// rateLimitSlack is how far apart two holds' deadlines may be and still
// count as the same wait.
const rateLimitSlack = time.Minute

// SameRateLimitHold reports whether two holds describe the same wait: the
// same kind and operation, with deadlines within a minute of each other.
// Writers compare before writing, because every status write requeues the
// object and the deadline drifts slightly from pass to pass.
func SameRateLimitHold(a, b *RateLimitHold) bool {
	if a == nil || b == nil {
		return a == b
	}
	d := a.Until.Sub(b.Until.Time)
	return a.Reason == b.Reason && a.Operation == b.Operation && d < rateLimitSlack && d > -rateLimitSlack
}
