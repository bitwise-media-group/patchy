// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package ghclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/bradleyfalzon/ghinstallation/v2"
	"github.com/google/go-github/v93/github"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
)

// apiError builds the error go-github returns for a response.
func apiError(method, path string, status int, message string, details ...github.Error) error {
	u, _ := url.Parse("https://api.example.test" + path)
	return &github.ErrorResponse{
		Response: &http.Response{StatusCode: status, Request: &http.Request{Method: method, URL: u}},
		Message:  message,
		Errors:   details,
	}
}

// mintError is the error ghinstallation returns when minting an
// installation token fails.
func mintError(status int) error {
	return &ghinstallation.HTTPError{
		Message: "received non 2xx response status", Response: &http.Response{StatusCode: status},
	}
}

// rulesetMessage is GitHub's answer to a branch a ruleset forbids creating.
const rulesetMessage = "Repository rule violations found\n\nCannot create ref due to creations being restricted.\n\n"

func TestClassify(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		reason    string
		permanent bool
		message   string
	}{
		{
			name:   "ruleset on branch creation",
			err:    apiError("POST", "/repos/o/r/git/refs", 422, rulesetMessage),
			reason: v1alpha1.ForgeReasonRuleViolation, permanent: true,
			message: "POST /repos/o/r/git/refs: 422 Repository rule violations found " +
				"Cannot create ref due to creations being restricted.",
		},
		{
			name: "rule violation in errors[]",
			err: apiError("POST", "/repos/o/r/git/refs", 422, "Validation Failed",
				github.Error{Message: "Protected branch update failed"}),
			reason: v1alpha1.ForgeReasonRuleViolation, permanent: true,
		},
		{
			name:   "missing permission",
			err:    apiError("POST", "/repos/o/r/pulls", 403, "Resource not accessible by integration"),
			reason: v1alpha1.ForgeReasonForbidden, permanent: true,
		},
		{
			name:   "archived repository",
			err:    apiError("POST", "/repos/o/r/git/blobs", 403, "Repository was archived so is read-only."),
			reason: v1alpha1.ForgeReasonArchived, permanent: true,
		},
		{
			name:   "app not installed",
			err:    fmt.Errorf("tracker client: %w", apiError("GET", "/repos/o/r/installation", 404, "Not Found")),
			reason: v1alpha1.ForgeReasonNotInstalled, permanent: true,
		},
		{
			name:   "repository gone",
			err:    apiError("GET", "/repos/o/r", 404, "Not Found"),
			reason: v1alpha1.ForgeReasonNotFound, permanent: true,
		},
		{
			name:   "issues disabled",
			err:    apiError("POST", "/repos/o/r/issues", 410, "Issues are disabled for this repo"),
			reason: v1alpha1.ForgeReasonGone, permanent: true,
		},
		{
			name:   "bad credential",
			err:    apiError("GET", "/repos/o/r", 401, "Bad credentials"),
			reason: v1alpha1.ForgeReasonUnauthorized, permanent: true,
		},
		{
			name: "invalid request with detail",
			err: apiError("POST", "/repos/o/r/issues", 422, "Validation Failed",
				github.Error{Resource: "Issue", Field: "assignees", Code: "invalid"}),
			reason: v1alpha1.ForgeReasonInvalid, permanent: true,
			message: "POST /repos/o/r/issues: 422 Validation Failed: invalid assignees on Issue",
		},
		{
			name:   "server error",
			err:    apiError("GET", "/repos/o/r", 502, "Server Error"),
			reason: v1alpha1.ForgeReasonUnavailable,
		},
		{
			name:   "token mint against a suspended app",
			err:    mintError(403),
			reason: v1alpha1.ForgeReasonForbidden, permanent: true,
		},
		{
			name:   "token mint for a removed installation",
			err:    mintError(404),
			reason: v1alpha1.ForgeReasonNotInstalled, permanent: true,
		},
		{
			name:   "archive download",
			err:    fmt.Errorf("ghclient: %w", &StatusError{Op: "download archive", StatusCode: 404}),
			reason: v1alpha1.ForgeReasonNotFound, permanent: true,
		},
		{
			name:   "timeout",
			err:    fmt.Errorf("get: %w", context.DeadlineExceeded),
			reason: v1alpha1.ForgeReasonUnavailable,
		},
		{
			name:   "transport",
			err:    errors.New("dial tcp: connection refused"),
			reason: v1alpha1.ForgeReasonUnavailable,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Classify(tt.err)
			if got.Reason != tt.reason || got.Permanent != tt.permanent {
				t.Errorf("Classify() = %s permanent=%v, want %s permanent=%v (%s)",
					got.Reason, got.Permanent, tt.reason, tt.permanent, got.Message)
			}
			if tt.message != "" && got.Message != tt.message {
				t.Errorf("Classify() message = %q, want %q", got.Message, tt.message)
			}
			if strings.Contains(got.Message, "\n") {
				t.Errorf("Classify() message spans lines: %q", got.Message)
			}
		})
	}
}
