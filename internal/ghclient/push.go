// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package ghclient

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/go-github/v93/github"
)

// CommitFile is one file created or modified by a BranchPush.
type CommitFile struct {
	Path string
	// Mode is the git file mode: "100644", "100755", or "120000".
	Mode string
	// Content is the raw blob; for a symlink ("120000"), the link target.
	Content []byte
}

// BranchPush describes one commit to create on top of BaseSHA and the
// branch to point at it.
type BranchPush struct {
	Branch  string
	BaseSHA string
	Message string
	Files   []CommitFile
	Deletes []string
	// Commit is the commit an earlier attempt already created for this
	// change. When it is still on the forge the push only points the branch
	// at it, uploading nothing; otherwise the commit is created again.
	Commit string
}

// PushError is a push that created its commit but could not point the
// branch at it. Commit lets the caller reuse the commit on its next
// attempt instead of uploading the content again.
type PushError struct {
	// Commit is the created commit's SHA.
	Commit string
	// Err is the ref failure.
	Err error
}

// Error implements error.
func (e *PushError) Error() string { return e.Err.Error() }

// Unwrap returns the ref failure.
func (e *PushError) Unwrap() error { return e.Err }

// PushBranch creates one commit on top of req.BaseSHA carrying req's file
// changes and points refs/heads/<Branch> at it, force-updating an existing
// branch so a retried event re-applies cleanly. It is the git-less push:
// blob → tree → commit → ref through the Git Data API. It returns the
// pushed commit's SHA.
//
// When the ref cannot be pointed (a ruleset forbids creating the branch,
// say) the error is a *PushError carrying the commit, and the forge's own
// error is kept intact for classification.
func (c *Client) PushBranch(ctx context.Context, repo Repo, req BranchPush) (string, error) {
	sha := req.Commit
	if sha != "" {
		if _, _, err := c.gh.Git.GetCommit(ctx, repo.Owner, repo.Name, sha); err != nil {
			if !IsNotFound(err) && !isUnprocessable(err) {
				return "", &PushError{Commit: sha, Err: fmt.Errorf("ghclient: look up commit %s in %s: %w", sha, repo, err)}
			}
			sha = "" // gone from the forge: create it again
		}
	}
	if sha == "" {
		var err error
		if sha, err = c.createCommit(ctx, repo, req); err != nil {
			return "", err
		}
	}
	if err := c.pointBranch(ctx, repo, req.Branch, sha); err != nil {
		return "", &PushError{Commit: sha, Err: fmt.Errorf("ghclient: point %s at %s in %s: %w", req.Branch, sha, repo, err)}
	}
	return sha, nil
}

// createCommit uploads req's blobs and tree and creates the commit,
// returning its SHA.
func (c *Client) createCommit(ctx context.Context, repo Repo, req BranchPush) (string, error) {
	entries := make([]*github.TreeEntry, 0, len(req.Files)+len(req.Deletes))
	for _, f := range req.Files {
		// Blobs go up base64-encoded, so binary content is safe.
		blob, _, err := c.gh.Git.CreateBlob(ctx, repo.Owner, repo.Name, github.Blob{
			Content:  base64.StdEncoding.EncodeToString(f.Content),
			Encoding: new("base64"),
		})
		if err != nil {
			return "", fmt.Errorf("ghclient: create blob %s in %s: %w", f.Path, repo, err)
		}
		entries = append(entries, &github.TreeEntry{
			Path: new(f.Path), Mode: new(f.Mode), Type: new("blob"), SHA: blob.SHA,
		})
	}
	for _, path := range req.Deletes {
		// SHA and Content both nil serialize as "sha": null, a deletion.
		entries = append(entries, &github.TreeEntry{Path: new(path), Mode: new("100644")})
	}

	tree, _, err := c.gh.Git.CreateTree(ctx, repo.Owner, repo.Name, req.BaseSHA, entries)
	if err != nil {
		return "", fmt.Errorf("ghclient: create tree in %s: %w", repo, err)
	}
	// Author/committer are omitted: GitHub fills them from the token identity
	// (the App installation → patchy[bot]).
	commit, _, err := c.gh.Git.CreateCommit(ctx, repo.Owner, repo.Name, github.Commit{
		Message: new(req.Message),
		Tree:    &github.Tree{SHA: tree.SHA},
		Parents: []*github.Commit{{SHA: new(req.BaseSHA)}},
	}, nil)
	if err != nil {
		return "", fmt.Errorf("ghclient: create commit in %s: %w", repo, err)
	}
	return commit.GetSHA(), nil
}

// pointBranch creates refs/heads/<branch> at sha, or force-moves it when it
// already exists (a retried push). Only GitHub's "Reference already exists"
// means that: any other rejection, a ruleset forbidding the branch above
// all, is returned as it is, so its reason is not lost behind the update's
// "Reference does not exist".
func (c *Client) pointBranch(ctx context.Context, repo Repo, branch, sha string) error {
	_, _, err := c.gh.Git.CreateRef(ctx, repo.Owner, repo.Name, github.CreateRef{
		Ref: "refs/heads/" + branch,
		SHA: sha,
	})
	if err == nil || !refExists(err) {
		return err
	}
	_, _, err = c.gh.Git.UpdateRef(ctx, repo.Owner, repo.Name, "heads/"+branch,
		github.UpdateRef{SHA: sha, Force: new(true)})
	return err
}

// refExists reports whether a create-ref error says the ref is already
// there.
func refExists(err error) bool {
	ger, ok := errors.AsType[*github.ErrorResponse](err)
	return ok && ger.Response != nil && ger.Response.StatusCode == http.StatusUnprocessableEntity &&
		strings.Contains(strings.ToLower(ger.Message), "reference already exists")
}

// isUnprocessable reports a 422: GitHub's answer to a SHA it does not know.
func isUnprocessable(err error) bool {
	ger, ok := errors.AsType[*github.ErrorResponse](err)
	return ok && ger.Response != nil && ger.Response.StatusCode == http.StatusUnprocessableEntity
}
