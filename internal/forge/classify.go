// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package forge

import (
	"github.com/bitwise-media-group/patchy/internal/forgeerr"
	"github.com/bitwise-media-group/patchy/internal/ghclient"
)

// Classify maps an error from a forge request onto a forge-neutral
// failure (see forgeerr). Controllers call this rather than a forge
// client's own classifier, so a second forge kind only adds a case here.
// Rate limits are not failures: check ghclient.LimitOf first.
func Classify(err error) forgeerr.Failure {
	return ghclient.Classify(err)
}
