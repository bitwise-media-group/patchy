// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package ghclient

import (
	"context"
	"fmt"

	"github.com/google/go-github/v94/github"
)

// GetAlert fetches one code-scanning alert.
func (c *Client) GetAlert(ctx context.Context, repo Repo, number int) (*Alert, error) {
	ga, _, err := c.gh.CodeScanning.GetAlert(ctx, repo.Owner, repo.Name, int64(number))
	if err != nil {
		return nil, fmt.Errorf("ghclient: get alert %s#%d: %w", repo, number, err)
	}
	return alertFromGitHub(ga), nil
}

// Code-scanning alert states. GitHub also has "fixed", which, like
// "dismissed", is closed.
const (
	// alertStateOpen is the only state a dismissal is legal from.
	alertStateOpen = "open"
	// alertStateDismissed is GitHub's state for an alert a triage decision
	// closed. It is the only state a reopen is legal from.
	alertStateDismissed = "dismissed"
)

// DismissAlert dismisses a code-scanning alert. reason must be one of
// GitHub's "false positive", "won't fix", or "used in tests".
//
// It is convergent, like OpenAlert: patchy wants the alert closed, so an
// alert that is already dismissed or fixed, or gone, is success. GitHub
// rejects a dismissal of a closed alert with a 400 ("Alert is already
// dismissed."), which a retry can only repeat, so the state is read first.
// A human's earlier dismissal therefore stands, with its own reason and
// comment; patchy's verdict still reaches the tracking issue. An alert a
// human closes between the read and the update is caught by reading it
// again when the update fails.
func (c *Client) DismissAlert(ctx context.Context, repo Repo, number int, reason, comment string) error {
	if st, err := c.alertState(ctx, repo, number); err != nil || st != alertStateOpen {
		return err
	}
	state := github.UpdateCodeScanningAlertRequest{
		State:            new(alertStateDismissed),
		DismissedReason:  new(reason),
		DismissedComment: new(comment),
	}
	if _, _, err := c.gh.CodeScanning.UpdateAlert(ctx, repo.Owner, repo.Name, int64(number), state); err != nil {
		if IsNotFound(err) {
			return nil
		}
		if st, rerr := c.alertState(ctx, repo, number); rerr == nil && st != alertStateOpen {
			return nil
		}
		return fmt.Errorf("ghclient: dismiss alert %s#%d: %w", repo, number, err)
	}
	return nil
}

// OpenAlert reopens a code-scanning alert (undoes a dismissal). Only a
// dismissed alert can be reopened, so the current state is read first and
// anything else is success: an alert that is already open, fixed, or gone
// with the repository that held it has no dismissal left to undo.
// Reopening is therefore convergent rather than authoritative: the retried
// cleanup of a repository that was deleted or recreated since the dismissal
// still succeeds. GitHub rejects every illegal transition with the same
// opaque 400 ("There was an issue creating the request. Please try again."),
// so the state is read rather than inferred from the error.
func (c *Client) OpenAlert(ctx context.Context, repo Repo, number int) error {
	if st, err := c.alertState(ctx, repo, number); err != nil || st != alertStateDismissed {
		return err
	}
	state := github.UpdateCodeScanningAlertRequest{State: new(alertStateOpen)}
	if _, _, err := c.gh.CodeScanning.UpdateAlert(ctx, repo.Owner, repo.Name, int64(number), state); err != nil {
		if IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("ghclient: open alert %s#%d: %w", repo, number, err)
	}
	return nil
}

// alertState reads a code-scanning alert's state. A missing alert (404) has
// the empty state, not an error: it is neither open nor dismissed, so the
// state changes above have nothing to do.
func (c *Client) alertState(ctx context.Context, repo Repo, number int) (string, error) {
	alert, _, err := c.gh.CodeScanning.GetAlert(ctx, repo.Owner, repo.Name, int64(number))
	if err != nil {
		if IsNotFound(err) {
			return "", nil
		}
		return "", fmt.Errorf("ghclient: get alert %s#%d: %w", repo, number, err)
	}
	return alert.GetState(), nil
}

// alertFromGitHub maps a go-github alert onto patchy's Alert: rule
// metadata and tags, security_severity_level falling back to the rule
// severity, and the most recent instance's commit, message, and location.
func alertFromGitHub(ga *github.Alert) *Alert {
	a := &Alert{
		Number:  ga.GetNumber(),
		State:   ga.GetState(),
		HTMLURL: ga.GetHTMLURL(),
	}
	if rule := ga.GetRule(); rule != nil {
		a.RuleID = rule.GetID()
		a.RuleName = rule.GetName()
		a.RuleDescription = rule.GetDescription()
		a.RuleHelp = rule.GetHelp()
		a.Tags = rule.Tags
		a.Severity = rule.GetSecuritySeverityLevel()
		if a.Severity == "" {
			a.Severity = rule.GetSeverity()
		}
	}
	if inst := ga.GetMostRecentInstance(); inst != nil {
		a.MostRecentSHA = inst.GetCommitSHA()
		a.Snippet = inst.GetMessage().GetText()
		if loc := inst.GetLocation(); loc != nil {
			a.Path = loc.GetPath()
			a.StartLine = loc.GetStartLine()
			a.EndLine = loc.GetEndLine()
		}
	}
	return a
}
