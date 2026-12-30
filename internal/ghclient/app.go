// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package ghclient

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/bradleyfalzon/ghinstallation/v2"
	"github.com/google/go-github/v94/github"
)

// AppConfig configures GitHub App authentication.
type AppConfig struct {
	AppID      int64
	PrivateKey []byte // PEM-encoded RSA private key
	BaseURL    string // default https://api.github.com/ ; tests and GHES override
	ProxyURL   string // forward proxy for all the App's traffic; "" = environment
}

// App mints installation-scoped clients and tokens for a GitHub App.
type App struct {
	atr     *ghinstallation.AppsTransport
	gh      *github.Client // authenticated as the app (JWT)
	baseURL string         // cfg.BaseURL, propagated to installation clients

	mu            sync.Mutex
	installations map[Repo]int64    // repo → installation ID
	clients       map[int64]*Client // installation ID → cached client
	perms         map[int64]grant   // installation ID → contents permission
}

// grant is an installation's contents permission as last read. Unlike the
// installation ID it can change (an owner approves or revokes a permission),
// so it is re-read once it is older than permsTTL.
type grant struct {
	contents string
	at       time.Time
}

// permsTTL bounds how stale a cached installation permission may be.
const permsTTL = 5 * time.Minute

// NewApp builds an App from cfg, parsing and validating the private key.
func NewApp(cfg AppConfig) (*App, error) {
	if cfg.AppID == 0 {
		return nil, errors.New("ghclient: AppConfig.AppID is required")
	}
	proxy, err := parseProxy(cfg.ProxyURL)
	if err != nil {
		return nil, err
	}
	atr, err := ghinstallation.NewAppsTransport(newRetryTransport(proxy), cfg.AppID, cfg.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("ghclient: app transport: %w", err)
	}
	gh, err := newGitHub(atr, cfg.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("ghclient: app client: %w", err)
	}
	// ghinstallation wants the resolved API root without a trailing slash;
	// deriving it from the go-github client keeps the two in lockstep.
	atr.BaseURL = apiRoot(gh)
	return &App{
		atr:           atr,
		gh:            gh,
		baseURL:       cfg.BaseURL,
		installations: make(map[Repo]int64),
		clients:       make(map[int64]*Client),
		perms:         make(map[int64]grant),
	}, nil
}

// Installation returns a Client authenticated as the installation covering
// repo. Both the repo → installation lookup and the per-installation client
// are cached, so repeated calls cost no API requests.
func (a *App) Installation(ctx context.Context, repo Repo) (*Client, error) {
	id, err := a.installationID(ctx, repo)
	if err != nil {
		return nil, err
	}

	return a.clientFor(id)
}

// clientFor returns (building and caching if needed) the client for an
// installation ID.
func (a *App) clientFor(id int64) (*Client, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if c, ok := a.clients[id]; ok {
		return c, nil
	}
	tr := ghinstallation.NewFromAppsTransport(a.atr, id)
	gh, err := newGitHub(newPacedTransport(tr, installationKey(a.atr.BaseURL, id)), a.baseURL)
	if err != nil {
		return nil, fmt.Errorf("ghclient: installation client %d: %w", id, err)
	}
	c := &Client{gh: gh}
	a.clients[id] = c
	return c, nil
}

// Installations returns one client per installation of the App: the fan-out
// for cross-repository sweeps like the reconcile searches.
func (a *App) Installations(ctx context.Context) ([]*Client, error) {
	opts := &github.ListOptions{PerPage: 100}
	var out []*Client
	for {
		page, resp, err := a.gh.Apps.ListInstallations(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("ghclient: list installations: %w", err)
		}
		for _, inst := range page {
			c, err := a.clientFor(inst.GetID())
			if err != nil {
				return nil, err
			}
			out = append(out, c)
		}
		if resp.NextPage == 0 {
			return out, nil
		}
		opts.Page = resp.NextPage
	}
}

// InstallationAccount is one account the App is installed on, with a
// client authenticated as that installation.
type InstallationAccount struct {
	// Client is authenticated as the installation.
	Client *Client
	// Account is the org or user login the App is installed on.
	Account string
	// Org reports an organization account; false is a user account, which
	// has no org-wide listings.
	Org bool
}

// InstallationAccounts returns one entry per installation of the App: the
// account-shaped fan-out for cross-estate walks like the alert backfill.
func (a *App) InstallationAccounts(ctx context.Context) ([]InstallationAccount, error) {
	opts := &github.ListOptions{PerPage: 100}
	var out []InstallationAccount
	for {
		page, resp, err := a.gh.Apps.ListInstallations(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("ghclient: list installations: %w", err)
		}
		for _, inst := range page {
			c, err := a.clientFor(inst.GetID())
			if err != nil {
				return nil, err
			}
			out = append(out, InstallationAccount{
				Client:  c,
				Account: inst.GetAccount().GetLogin(),
				Org:     inst.GetTargetType() == "Organization",
			})
		}
		if resp.NextPage == 0 {
			return out, nil
		}
		opts.Page = resp.NextPage
	}
}

// TokenPerms is the permission set for a scoped token; string values are
// "read"/"write" per the GitHub API; empty means not requested.
type TokenPerms struct {
	Contents string
}

// ScopedToken mints a short-lived installation token restricted to the
// single repository and permissions given, returning the token and its
// expiry.
func (a *App) ScopedToken(ctx context.Context, repo Repo, perms TokenPerms) (string, time.Time, error) {
	id, err := a.installationID(ctx, repo)
	if err != nil {
		return "", time.Time{}, err
	}
	body := github.CreateInstallationTokenRequest{Repositories: []string{repo.Name}}
	if perms.Contents != "" {
		body.Permissions = &github.InstallationPermissions{Contents: new(perms.Contents)}
	}
	tok, _, err := a.gh.Apps.CreateInstallationToken(ctx, id, body)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("ghclient: scoped token for %s: %w", repo, err)
	}
	// A client built on this token acts as the installation, so it must
	// share the installation's rate-limit state.
	rememberScoped(tok.GetToken(), installationKey(a.atr.BaseURL, id), tok.GetExpiresAt().Time, time.Now())
	return tok.GetToken(), tok.GetExpiresAt().Time, nil
}

// installationID resolves (and caches) the installation covering repo via
// GET /repos/{owner}/{repo}/installation.
func (a *App) installationID(ctx context.Context, repo Repo) (int64, error) {
	a.mu.Lock()
	id, ok := a.installations[repo]
	a.mu.Unlock()
	if ok {
		return id, nil
	}
	return a.lookupInstallation(ctx, repo)
}

// lookupInstallation asks GitHub for the installation covering repo and
// caches both its ID and its contents permission.
func (a *App) lookupInstallation(ctx context.Context, repo Repo) (int64, error) {
	inst, _, err := a.gh.Apps.GetRepositoryInstallation(ctx, repo.Owner, repo.Name)
	if err != nil {
		return 0, fmt.Errorf("ghclient: resolve installation for %s: %w", repo, err)
	}
	id := inst.GetID()
	a.mu.Lock()
	a.installations[repo] = id
	a.perms[id] = grant{contents: inst.GetPermissions().GetContents(), at: time.Now()}
	a.mu.Unlock()
	return id, nil
}

// InstallationPermissions reports the contents permission ("read", "write",
// or "" for none) of the installation covering repo. It shares the
// installation cache, re-reading the permission when it is older than a few
// minutes. A repository the App is not installed on is a 404 error
// (IsNotFound).
func (a *App) InstallationPermissions(ctx context.Context, repo Repo) (contents string, err error) {
	a.mu.Lock()
	id, ok := a.installations[repo]
	g, fresh := a.perms[id]
	a.mu.Unlock()
	if ok && fresh && time.Since(g.at) < permsTTL {
		return g.contents, nil
	}
	if id, err = a.lookupInstallation(ctx, repo); err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.perms[id].contents, nil
}
