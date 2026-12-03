// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package ghclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bradleyfalzon/ghinstallation/v2"
	"github.com/google/go-github/v93/github"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/forgeerr"
)

// StatusError is a non-2xx response to a request made outside go-github
// (the archive download), so it can be classified like an API error.
type StatusError struct {
	// Op is what was being done.
	Op string
	// StatusCode is the response status.
	StatusCode int
}

// Error implements error.
func (e *StatusError) Error() string {
	return fmt.Sprintf("%s: status %d", e.Op, e.StatusCode)
}

// Classify maps a GitHub error onto a forge-neutral failure: what kind it
// is, whether retrying can fix it by itself, and GitHub's own explanation
// with its detail (errors[], the rule a ruleset violation broke). Rate
// limits are not classified here: callers check LimitOf first, since a
// rate limit is a known wait and not a failure.
//
// Anything not recognisably GitHub's answer (a transport error, a timeout)
// is Unavailable and temporary.
func Classify(err error) forgeerr.Failure {
	if err == nil {
		return forgeerr.Failure{}
	}
	if ger, ok := errors.AsType[*github.ErrorResponse](err); ok && ger.Response != nil {
		return classifyResponse(ger.Response, ger.Message, errorDetail(ger))
	}
	if he, ok := errors.AsType[*ghinstallation.HTTPError](err); ok && he.Response != nil {
		// Minting the installation token failed: the App key is wrong or
		// revoked (401), the installation is suspended (403) or gone (404).
		f := classifyResponse(he.Response, he.Message, "")
		if he.Response.StatusCode == http.StatusNotFound {
			f.Reason = v1alpha1.ForgeReasonNotInstalled
		}
		return f
	}
	if se, ok := errors.AsType[*StatusError](err); ok {
		return classifyStatus(se.StatusCode, "", "", se.Error())
	}
	msg := err.Error()
	if errors.Is(err, context.DeadlineExceeded) {
		msg = "the request to the forge timed out: " + msg
	}
	return forgeerr.Failure{Reason: v1alpha1.ForgeReasonUnavailable, Message: msg}
}

// classifyResponse classifies a GitHub response with its message and
// detail.
func classifyResponse(resp *http.Response, message, detail string) forgeerr.Failure {
	path := ""
	if resp.Request != nil && resp.Request.URL != nil {
		path = resp.Request.URL.Path
	}
	text := fmt.Sprintf("%d %s", resp.StatusCode, oneLine(message))
	if detail != "" {
		text += ": " + detail
	}
	if resp.Request != nil && resp.Request.URL != nil {
		text = resp.Request.Method + " " + path + ": " + text
	}
	return classifyStatus(resp.StatusCode, path, message+" "+detail, text)
}

// classifyStatus is the status-code table. path is the request path (for
// the installation lookup), said is GitHub's message and detail, and text
// is the recorded message.
func classifyStatus(status int, path, said, text string) forgeerr.Failure {
	lower := strings.ToLower(said)
	f := forgeerr.Failure{Message: text, Permanent: true}
	switch {
	case status == http.StatusUnauthorized:
		f.Reason = v1alpha1.ForgeReasonUnauthorized
	case strings.Contains(lower, "archived"):
		f.Reason = v1alpha1.ForgeReasonArchived
	case ruleViolation(lower):
		f.Reason = v1alpha1.ForgeReasonRuleViolation
	case status == http.StatusForbidden:
		f.Reason = v1alpha1.ForgeReasonForbidden
	case status == http.StatusNotFound && strings.HasSuffix(path, "/installation"):
		f.Reason = v1alpha1.ForgeReasonNotInstalled
	case status == http.StatusNotFound:
		f.Reason = v1alpha1.ForgeReasonNotFound
	case status == http.StatusGone:
		f.Reason = v1alpha1.ForgeReasonGone
	case status == http.StatusTooManyRequests, status == http.StatusRequestTimeout, status >= 500:
		// 429 without the headers LimitOf recognises, a timeout, or a
		// server error: worth retrying.
		f.Reason, f.Permanent = v1alpha1.ForgeReasonUnavailable, false
	case status >= 400:
		f.Reason = v1alpha1.ForgeReasonInvalid
	default:
		f.Reason, f.Permanent = v1alpha1.ForgeReasonUnavailable, false
	}
	return f
}

// ruleViolation reports whether GitHub's message says a ruleset or branch
// protection refused the change.
func ruleViolation(lower string) bool {
	return strings.Contains(lower, "repository rule violation") ||
		strings.Contains(lower, "protected branch") ||
		strings.Contains(lower, "branch protection") ||
		strings.Contains(lower, "creations being restricted") ||
		strings.Contains(lower, "cannot create ref due to")
}

// errorDetail renders an ErrorResponse's errors[] for humans: each entry's
// message, or its code, field and resource when it has none.
func errorDetail(ger *github.ErrorResponse) string {
	parts := make([]string, 0, len(ger.Errors))
	for _, e := range ger.Errors {
		switch {
		case e.Message != "":
			parts = append(parts, oneLine(e.Message))
		case e.Code != "":
			parts = append(parts, fmt.Sprintf("%s %s on %s", e.Code, e.Field, e.Resource))
		}
	}
	return strings.Join(parts, "; ")
}

// oneLine collapses GitHub's multi-line messages ("Repository rule
// violations found\n\nCannot create ref ...") onto one line.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
