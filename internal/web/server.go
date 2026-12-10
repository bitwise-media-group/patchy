// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package web

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/action"
	"github.com/bitwise-media-group/patchy/internal/archive"
	"github.com/bitwise-media-group/patchy/internal/problem"
	"github.com/bitwise-media-group/patchy/internal/web/auth"
	"github.com/bitwise-media-group/patchy/internal/web/authz"
	"github.com/bitwise-media-group/patchy/internal/web/ghlink"
)

// maxBodyBytes caps POST bodies. Only the backfills take a payload (at most
// 50 short repository entries), so anything near this size is noise.
const maxBodyBytes = 1 << 20

// Granter resolves what an identity may do; internal/web/authz provides the
// SubjectAccessReview implementation and the mode-none bypass.
type Granter interface {
	Grants(ctx context.Context, id auth.Identity) (authz.Grants, error)
}

// Server is the status-server backend: the findings projection, the metrics
// summary and repository rollup query, the actions, the SSE change signal,
// and the embedded SPA. Every data route needs an authorised identity.
type Server struct {
	client    client.Client
	namespace string
	auth      auth.Authenticator
	granter   Granter
	log       *slog.Logger
	broker    *broker
	now       func() time.Time
	// reader is an uncached client for transcript ConfigMaps. Caching them
	// would pull every ConfigMap in the namespace into an informer for objects
	// read once when a human opens a finding, the same reasoning that keeps
	// Secrets out of the manager's cache.
	reader client.Reader
	// tails multiplexes live transcript follows; nil when the server has no
	// reach into the agents namespace, which degrades live streaming to the
	// persisted transcript alone.
	tails *tailHub
	// archive presigns archived run objects for the browser; nil when the
	// server has no archive access.
	archive    archive.Store
	presignTTL time.Duration
	// debounce overrides the watch coalescing window (tests).
	debounce time.Duration
	// findings mirrors the cached findings for the findings queries; it
	// fills once StartWatch runs.
	findings *findingStore
	// access asks the integration-controller whether a repository's alerts
	// are readable; nil when unconfigured.
	access accessChecker
	// ghUsers and links are the optional GitHub link: the
	// integration-controller's user endpoints and the link cookies. Both
	// nil when the feature is off.
	ghUsers githubUsers
	links   *ghlink.Linker
	// maintained caches each linked user's maintained repositories.
	maintained maintainedCache
	// cooldown is the one-repository backfill cooldown.
	cooldown time.Duration
}

// NewServer builds the backend over the manager's cached client. log may be
// nil.
func NewServer(c client.Client, namespace string, a auth.Authenticator, g Granter, log *slog.Logger) *Server {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Server{
		client:    c,
		namespace: namespace,
		auth:      a,
		granter:   g,
		log:       log,
		broker:    newBroker(),
		now:       time.Now,
		reader:    c,
		findings:  newFindingStore(),
	}
}

// WithTranscripts wires the uncached reader for persisted transcripts and the
// tailer for live ones. Without it the server still serves everything else;
// transcripts come back empty.
func (s *Server) WithTranscripts(reader client.Reader, tailer Tailer) *Server {
	if reader != nil {
		s.reader = reader
	}
	if tailer != nil {
		s.tails = newTailHub(tailer, s.log)
	}
	return s
}

// Handler builds the HTTP surface: the split public/authenticated API, the
// SSE stream, the sign-in routes (when the auth mode has any), and the
// embedded SPA with client-side-routing fallback.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/findings", s.handleFindings)
	mux.HandleFunc("GET /api/findings/suggest", s.handleSuggest)
	mux.HandleFunc("GET /api/findings/{name}", s.handleFinding)
	mux.HandleFunc("GET /api/rollups", s.handleRollups)
	mux.HandleFunc("GET /api/rollups/repositories", s.handleRepositories)
	mux.HandleFunc("POST /api/findings/{name}/actions/{verb}", s.handleAction)
	mux.HandleFunc("POST /api/admin/{verb}", s.handleAdmin)
	mux.HandleFunc("GET /api/config", s.handleConfig)
	mux.HandleFunc("GET /api/pipeline", s.handlePipeline)
	mux.HandleFunc("POST /api/pipeline/{verb}", s.handlePipelineAction)
	mux.HandleFunc("POST /api/integrations/{name}/actions/backfill", s.handleBackfill)
	mux.HandleFunc("GET /api/repositories", s.handleTrackedRepositories)
	mux.HandleFunc("GET /api/repositories/access", s.handleRepositoryAccess)
	mux.HandleFunc("POST /api/repositories/backfill", s.handleRepositoryBackfill)
	mux.HandleFunc("GET /api/backfill-requests", s.handleBackfillRequests)
	mux.HandleFunc("POST /api/backfill-requests/{name}/{verdict}", s.handleBackfillDecision)
	mux.HandleFunc("GET /api/github/repositories", s.handleGitHubRepositories)
	mux.HandleFunc("GET /api/findings/{name}/runs/{kind}/{attempt}/transcript", s.handleTranscript)
	mux.HandleFunc("GET /api/findings/{name}/runs/{kind}/{attempt}/archive/{object}", s.handleArchive)
	mux.HandleFunc("GET /events", s.handleEvents)
	s.auth.Register(mux)
	if s.githubEnabled() {
		s.links.Register(mux)
	}
	mux.Handle("/", s.staticHandler())
	return s.middleware(mux)
}

// middleware applies the security envelope to every response: conservative
// browser headers, no caching on the data surface, a body cap, and a
// same-origin check on mutations (defense in depth on top of SameSite=Lax
// cookies).
func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/events" {
			h.Set("Cache-Control", "no-store")
		}
		if r.Method == http.MethodPost {
			if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
				http.Error(w, "cross-origin request rejected", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		}
		next.ServeHTTP(w, r)
	})
}

// authorize resolves the caller and enforces the view gate every finding-data
// endpoint shares, writing the failure response itself. ok is false when the
// request has already been answered.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request) (viewer, bool) {
	return s.gate(w, r, func(g authz.Grants) bool { return g.View }, "view findings")
}

// authorizeMetrics is the metrics read gate: native get on findingrollups.
// Like findings, metrics need an identity whenever authentication is
// configured. Only auth mode none (authentication disabled) opens them, and
// with no auth config nothing is served.
func (s *Server) authorizeMetrics(w http.ResponseWriter, r *http.Request) (viewer, bool) {
	return s.gate(w, r, func(g authz.Grants) bool { return g.Metrics }, "view metrics")
}

// gate identifies the caller (401 when nobody is), resolves their grants,
// and admits them when allowed holds (403 naming what they may not do).
func (s *Server) gate(
	w http.ResponseWriter, r *http.Request, allowed func(authz.Grants) bool, what string,
) (viewer, bool) {
	id, err := s.auth.Identify(w, r)
	if err != nil {
		s.log.LogAttrs(r.Context(), slog.LevelError, "identify failed", slog.Any("error", err))
		http.Error(w, "authentication failed", http.StatusInternalServerError)
		return viewer{}, false
	}
	if id == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return viewer{}, false
	}
	grants, err := s.granter.Grants(r.Context(), *id)
	if err != nil {
		s.log.LogAttrs(r.Context(), slog.LevelError, "grants failed", slog.Any("error", err))
		http.Error(w, "authorization failed", http.StatusInternalServerError)
		return viewer{}, false
	}
	if !allowed(grants) {
		http.Error(w, fmt.Sprintf("Permission denied. User %q may not %s in namespace %q.",
			id.Display(), what, s.namespace), http.StatusForbidden)
		return viewer{}, false
	}
	return viewer{id: *id, grants: grants}, true
}

// viewer is an authorised caller.
type viewer struct {
	id     auth.Identity
	grants authz.Grants
}

// newUser is the top bar's view of an authorised caller.
func newUser(v viewer) *User {
	return &User{
		Name: v.id.Display(), LoggedIn: v.id.Session, AdminActions: v.grants.Admin,
		ConfigView: v.grants.Config, IntegrationActions: v.grants.Integration,
		MaintainedActions: v.grants.Maintained, PipelineActions: v.grants.Pipeline,
	}
}

// userWithLinks is newUser plus the caller's GitHub links, and the live
// links themselves for the maintainer paths.
func (s *Server) userWithLinks(r *http.Request, v viewer) (*User, []linked) {
	u := newUser(v)
	if slices.Contains(u.AdminActions, authz.VerbReset) {
		u.Reset = s.resetProblems(r.Context())
	}
	if !s.githubEnabled() {
		return u, nil
	}
	live, view := s.userLinks(r, v.id)
	u.GitHub = view
	return u, live
}

// scopedFindingVerbs are the base verbs (approve, expedite) the caller may
// use only on maintained repositories: held through the scoped grant and not
// namespace-wide.
func scopedFindingVerbs(g authz.Grants) []string {
	var out []string
	for _, m := range authz.MaintainedVerbs {
		if m.Resource == action.ResourceFindings && g.AllowsMaintained(m.Base) && !g.Allows(m.Base) {
			out = append(out, m.Base)
		}
	}
	return out
}

// verbsFor builds the per-finding verb resolver for a caller: the
// namespace grants for every finding, plus the scoped verbs on findings
// whose repository is in the caller's cached maintained set.
func (s *Server) verbsFor(ctx context.Context, v viewer, live []linked) func(*v1alpha1.Finding) []string {
	base := v.grants.Verbs
	scoped := scopedFindingVerbs(v.grants)
	if len(scoped) == 0 || len(live) == 0 {
		return func(*v1alpha1.Finding) []string { return base }
	}
	sets := s.maintainedSets(ctx, live)
	return func(f *v1alpha1.Finding) []string { return findingVerbs(f, base, scoped, live, sets) }
}

// handleFinding serves the full projection of one finding: description,
// alerts, enrichments, the phase log, and the run reports the list payload
// omits to stay small. Same view gate as the list; finding data never leaks
// past it.
func (s *Server) handleFinding(w http.ResponseWriter, r *http.Request) {
	v, ok := s.authorize(w, r)
	if !ok {
		return
	}
	_, live := s.userWithLinks(r, v)
	out, err := s.buildFindingDetailFor(r.Context(), r.PathValue("name"), s.verbsFor(r.Context(), v, live))
	if apierrors.IsNotFound(err) {
		// Completed findings expire on a TTL; the client renders "no longer
		// present" rather than an error.
		http.Error(w, "finding not found", http.StatusNotFound)
		return
	}
	if err != nil {
		s.log.LogAttrs(r.Context(), slog.LevelError, "build finding detail", slog.Any("error", err))
		http.Error(w, "failed to load finding", http.StatusInternalServerError)
		return
	}
	writeJSONGzip(w, r, out)
}

// handleRollups serves the metrics summary: the same dataset shape with no
// findings, and only the top repositories (the rest page through
// /api/rollups/repositories). It carries the user, so the top bar renders
// for someone who may see metrics but not findings.
func (s *Server) handleRollups(w http.ResponseWriter, r *http.Request) {
	v, ok := s.authorizeMetrics(w, r)
	if !ok {
		return
	}
	user, _ := s.userWithLinks(r, v)
	ds, err := s.buildRollupSummary(r.Context(), user)
	if err != nil {
		s.log.LogAttrs(r.Context(), slog.LevelError, "build rollups", slog.Any("error", err))
		http.Error(w, "failed to load rollups", http.StatusInternalServerError)
		return
	}
	writeJSONGzip(w, r, ds)
}

// staticHandler serves the embedded SPA. Unknown paths fall back to the
// shell so the client-side router works; without the bundle (a bare
// `go build`) a stub page points at the tagged build.
func (s *Server) staticHandler() http.Handler {
	assets, ok := uiAssets()
	if !ok {
		return http.HandlerFunc(stubPage)
	}
	files := http.FileServer(http.FS(assets))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clean := strings.TrimPrefix(r.URL.Path, "/")
		if clean == "" {
			clean = "index.html"
		}
		if _, err := fs.Stat(assets, clean); err != nil {
			r.URL.Path = "/"
		}
		files.ServeHTTP(w, r)
	})
}

// stubPage is served when the SPA bundle was not compiled in.
func stubPage(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`<!doctype html><meta charset="utf-8">` +
		`<title>patchy status</title>` +
		`<body style="font-family:system-ui;max-width:40rem;margin:4rem auto;padding:0 1rem">` +
		`<h1>Status page not bundled</h1>` +
		`<p>This build of <code>status-server</code> was compiled without the status page assets. ` +
		`Build with <code>make build</code> (which builds the UI and compiles with ` +
		`<code>-tags withui</code>), or use a release image.</p>`))
}

// writeJSON encodes v compactly as the response body. No indentation:
// pretty-printing roughly doubles the bytes for a payload only machines read.
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

// writeJSONGzip is writeJSON behind content negotiation, for the data
// endpoints whose payloads can run large (JSON this shape compresses ~10×).
// Never used on /events: SSE needs every write flushed unbuffered.
func writeJSONGzip(w http.ResponseWriter, r *http.Request, v any) {
	w.Header().Add("Vary", "Accept-Encoding")
	if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		writeJSON(w, v)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Encoding", "gzip")
	// BestSpeed: the payload is served from memory and re-encoded per
	// request, so cheap-and-fast beats maximal ratio.
	gz, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
	if err != nil {
		writeJSON(w, v)
		return
	}
	_ = json.NewEncoder(gz).Encode(v)
	_ = gz.Close()
}

// resetProblems is what the latest demo reset is retrying or left behind.
// Every active Integration carries the same reset request and runs it in
// turn, so the problems of each that answered the newest request are
// gathered; the ones that ran after the first find nothing left to clean.
// A failure to list is logged and shows nothing: the menu is not the place
// to fail.
func (s *Server) resetProblems(ctx context.Context) []Problem {
	var list v1alpha1.IntegrationList
	if err := s.client.List(ctx, &list, client.InNamespace(s.namespace)); err != nil {
		s.log.LogAttrs(ctx, slog.LevelWarn, "list integrations for reset problems", slog.Any("error", err))
		return nil
	}
	var latest *metav1.Time
	for i := range list.Items {
		if st := list.Items[i].Status.Reset; st != nil && (latest == nil || latest.Before(&st.At)) {
			latest = &st.At
		}
	}
	var out []problem.Problem
	for i := range list.Items {
		if st := list.Items[i].Status.Reset; st != nil && st.At.Equal(latest) {
			for _, p := range problem.OfIntegration(&list.Items[i]) {
				if p.Stage == problem.StageReset {
					out = append(out, p)
				}
			}
		}
	}
	return wireProblemList(out)
}
