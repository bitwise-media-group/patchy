// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

// Package fakegithub is an in-memory GitHub REST API good enough to run the
// patchy controllers against: code- and secret-scanning alerts, issues, labels,
// comments, search, the Git Data surface (refs, blobs, trees, commits) the
// API push uses, and one GitHub App with its installation and the
// user-to-server OAuth flow (users.go). It exists so the e2e suite can drive the real binaries
// end to end with no network and no credentials.
package fakegithub

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Issue is the fake's issue record.
type Issue struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	State     string    `json:"state"`
	Labels    []label   `json:"labels"`
	Assignees []user    `json:"assignees"`
	CreatedAt time.Time `json:"created_at"`
	// RepositoryURL lets the client recover owner/name from search results.
	RepositoryURL string `json:"repository_url"`
}

type label struct {
	Name string `json:"name"`
}

type user struct {
	Login string `json:"login"`
}

type comment struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
	User user   `json:"user"`
}

// Server is the fake API.
type Server struct {
	*httptest.Server

	// externalURL is the address clients reach the fake at. It is stamped
	// into the absolute URLs the fake hands out (the tarball redirect).
	externalURL string

	mu            sync.Mutex
	issues        map[int]*Issue
	comments      map[int][]comment
	nextCommentID int64
	dismissed     map[int]string
	// alerts are the seeded code-scanning alerts the list endpoints serve:
	// the pre-existing estate a backfill walks. The get/update endpoints
	// still fabricate alerts on the fly for webhook-driven flows.
	alerts []seededAlert
	// secrets is the secret-scanning surface (secrets.go).
	secrets secretState
	// user is the GitHub App and user-to-server surface (users.go).
	user userState
	// forbidden are the "owner/repo" whose alert listings answer 403, as
	// GitHub does when the credential lacks security_events or Advanced
	// Security is off.
	forbidden map[string]bool
	// failFetches is how many more single-alert fetches answer 502, as
	// GitHub does during an outage.
	failFetches int
	pulls       map[int]*pull
	git         gitData
	next        int
	// Now stamps created_at; tests override it to age issues instantly.
	Now func() time.Time
}

func newState() (*Server, http.Handler) {
	s := &Server{
		issues:    make(map[int]*Issue),
		comments:  make(map[int][]comment),
		dismissed: make(map[int]string),
		forbidden: make(map[string]bool),
		secrets:   secretState{resolved: make(map[int]string)},
		user:      newUserState(),
		pulls:     make(map[int]*pull),
		git:       newGitData(),
		next:      100,
		Now:       time.Now,
	}
	api := http.NewServeMux()
	s.routes(api)
	// go-github appends /api/v3 for a non-api.github.com base URL; the
	// OAuth endpoints live on the web root, as on GitHub Enterprise.
	root := http.NewServeMux()
	root.Handle("/api/v3/", http.StripPrefix("/api/v3", api))
	s.webRoutes(root)
	root.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, fmt.Sprintf("fakegithub: unhandled %s %s", r.Method, r.URL.Path), http.StatusNotFound)
	})
	return s, root
}

// New starts the fake on an ephemeral localhost listener. The returned URL is
// what an Integration/Forge baseURL should point at.
func New() *Server {
	s, handler := newState()
	s.Server = httptest.NewServer(handler)
	s.externalURL = s.URL
	return s
}

// NewStandalone builds the fake without starting a listener. It returns the
// handler for a caller-owned http.Server (the `mise run fakegithub` dev server).
// externalURL is the address clients will reach that server at. The embedded
// httptest.Server stays nil: Close and URL are not available in this mode.
func NewStandalone(externalURL string) (*Server, http.Handler) {
	s, handler := newState()
	s.externalURL = externalURL
	return s, handler
}

// Issues returns a snapshot of every issue, ordered by number.
func (s *Server) Issues() []Issue {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Issue, 0, len(s.issues))
	for _, is := range s.issues {
		out = append(out, *is)
	}
	slices.SortFunc(out, func(a, b Issue) int { return a.Number - b.Number })
	return out
}

// Comments returns an issue's comment bodies.
func (s *Server) Comments(number int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.comments[number]))
	for _, c := range s.comments[number] {
		out = append(out, c.Body)
	}
	return out
}

// Dismissed returns the alert numbers dismissed so far.
func (s *Server) Dismissed() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]int, 0, len(s.dismissed))
	for n := range s.dismissed {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// LabelsOf returns one issue's label names.
func (s *Server) LabelsOf(number int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	is, ok := s.issues[number]
	if !ok {
		return nil
	}
	out := make([]string, len(is.Labels))
	for i, l := range is.Labels {
		out[i] = l.Name
	}
	return out
}

// Age rewinds every issue's created_at by d, so time-gated transitions (the
// accumulation window, the remediation minimum age) fire immediately.
func (s *Server) Age(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, is := range s.issues {
		is.CreatedAt = is.CreatedAt.Add(-d)
	}
}

func (s *Server) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /repos/{owner}/{repo}/code-scanning/alerts/{number}", s.getAlert)
	mux.HandleFunc("PATCH /repos/{owner}/{repo}/code-scanning/alerts/{number}", s.updateAlert)
	mux.HandleFunc("GET /repos/{owner}/{repo}/code-scanning/alerts", s.listRepoAlerts)
	mux.HandleFunc("GET /orgs/{org}/code-scanning/alerts", s.listOrgAlerts)
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues", s.listIssues)
	mux.HandleFunc("POST /repos/{owner}/{repo}/issues", s.createIssue)
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/{number}", s.getIssue)
	mux.HandleFunc("PATCH /repos/{owner}/{repo}/issues/{number}", s.editIssue)
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/{number}/comments", s.listComments)
	mux.HandleFunc("POST /repos/{owner}/{repo}/issues/{number}/comments", s.createComment)
	mux.HandleFunc("PATCH /repos/{owner}/{repo}/issues/comments/{id}", s.editComment)
	mux.HandleFunc("POST /repos/{owner}/{repo}/issues/{number}/labels", s.addLabels)
	mux.HandleFunc("DELETE /repos/{owner}/{repo}/issues/{number}/labels/{name}", s.removeLabel)
	mux.HandleFunc("POST /repos/{owner}/{repo}/issues/{number}/assignees", s.addAssignees)
	mux.HandleFunc("GET /repos/{owner}/{repo}", s.getRepo)
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls", s.listPulls)
	mux.HandleFunc("POST /repos/{owner}/{repo}/pulls", s.createPull)
	mux.HandleFunc("GET /repos/{owner}/{repo}/tarball/{ref...}", s.tarballRedirect)
	mux.HandleFunc("GET /_tarball/{owner}/{repo}/{ref...}", s.tarball)
	mux.HandleFunc("GET /search/issues", s.searchIssues)
	s.gitRoutes(mux)
	s.secretRoutes(mux)
	s.userRoutes(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, fmt.Sprintf("fakegithub: unhandled %s %s", r.Method, r.URL.Path), http.StatusNotFound)
	})
}

// FailAlertFetches makes the next n single-alert fetches answer 502 Bad
// Gateway, so a webhook-driven fetch has to be retried.
func (s *Server) FailAlertFetches(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failFetches = n
}

func (s *Server) getAlert(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	fail := s.failFetches > 0
	if fail {
		s.failFetches--
	}
	s.mu.Unlock()
	if fail {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"message":"Server Error"}`))
		return
	}
	number, _ := strconv.Atoi(r.PathValue("number"))
	// The state has to reflect the dismissal log: reopening an alert reads
	// its state first, and only a dismissed alert is reopened.
	s.mu.Lock()
	_, isDismissed := s.dismissed[number]
	s.mu.Unlock()
	state := "open"
	if isDismissed {
		state = "dismissed"
	}
	writeJSON(w, alertBody(r.PathValue("owner"), r.PathValue("repo"), number, state, false))
}

// seededAlert is one pre-existing code-scanning alert the list endpoints
// serve.
type seededAlert struct {
	owner, repo string
	number      int
}

// SeedAlert records a pre-existing open code-scanning alert, so a backfill
// list walk can find alerts no webhook ever delivered.
func (s *Server) SeedAlert(owner, repo string, number int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.alerts = append(s.alerts, seededAlert{owner: owner, repo: repo, number: number})
}

// alertBody is the JSON shape both the get and list alert endpoints serve.
func alertBody(owner, repo string, number int, state string, embedRepo bool) map[string]any {
	body := map[string]any{
		"number":   number,
		"state":    state,
		"html_url": fmt.Sprintf("https://github.com/%s/%s/security/code-scanning/%d", owner, repo, number),
		"rule": map[string]any{
			"id":                      "js/reflected-xss",
			"name":                    "js/reflected-xss",
			"description":             "Reflected cross-site scripting",
			"help":                    "Escape user input before writing it to the page.",
			"severity":                "error",
			"security_severity_level": "high",
			"tags":                    []string{"security", "external/cwe/cwe-079"},
		},
		"most_recent_instance": map[string]any{
			"commit_sha": "abc123",
			"message":    map[string]any{"text": "user input flows to a sink"},
			"location": map[string]any{
				"path": "src/render.js", "start_line": 42, "end_line": 44,
			},
		},
	}
	if embedRepo {
		body["repository"] = map[string]any{
			"name":  repo,
			"owner": map[string]any{"login": owner},
		}
	}
	return body
}

// listAlerts serves the seeded alerts matching keep, honouring the state
// filter (default open; a dismissed alert leaves the open listing). It
// serves one page: the fake never sets a Link header, so clients stop there.
func (s *Server) listAlerts(w http.ResponseWriter, r *http.Request, keep func(seededAlert) bool, embedRepo bool) {
	wantState := r.URL.Query().Get("state")
	if wantState == "" {
		wantState = "open"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []map[string]any{}
	for _, a := range s.alerts {
		if !keep(a) {
			continue
		}
		state := "open"
		if _, isDismissed := s.dismissed[a.number]; isDismissed {
			state = "dismissed"
		}
		if state != wantState {
			continue
		}
		out = append(out, alertBody(a.owner, a.repo, a.number, state, embedRepo))
	}
	writeJSON(w, out)
}

// ForbidAlerts makes every alert listing of owner/repo answer 403, so the
// credential reads as lacking access to it.
func (s *Server) ForbidAlerts(owner, repo string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forbidden[owner+"/"+repo] = true
}

// alertsForbidden answers 403 for a forbidden repository, reporting whether
// it did.
func (s *Server) alertsForbidden(w http.ResponseWriter, r *http.Request) bool {
	s.mu.Lock()
	denied := s.forbidden[r.PathValue("owner")+"/"+r.PathValue("repo")]
	s.mu.Unlock()
	if !denied {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
	return true
}

func (s *Server) listRepoAlerts(w http.ResponseWriter, r *http.Request) {
	if s.alertsForbidden(w, r) {
		return
	}
	owner, repo := r.PathValue("owner"), r.PathValue("repo")
	s.listAlerts(w, r, func(a seededAlert) bool {
		return a.owner == owner && a.repo == repo
	}, false)
}

func (s *Server) listOrgAlerts(w http.ResponseWriter, r *http.Request) {
	org := r.PathValue("org")
	s.listAlerts(w, r, func(a seededAlert) bool { return a.owner == org }, true)
}

func (s *Server) updateAlert(w http.ResponseWriter, r *http.Request) {
	number, _ := strconv.Atoi(r.PathValue("number"))
	var body struct {
		State           string `json:"state"`
		DismissedReason string `json:"dismissed_reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	s.mu.Lock()
	switch body.State {
	case "dismissed":
		// GitHub rejects dismissing a dismissed alert; patchy has to read
		// the state first rather than rely on the update being idempotent.
		if _, already := s.dismissed[number]; already {
			s.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"message":"Alert is already dismissed."}`))
			return
		}
		s.dismissed[number] = body.DismissedReason
	case "open":
		delete(s.dismissed, number) // the demo reset undoing a dismissal
	}
	s.mu.Unlock()
	writeJSON(w, map[string]any{"number": number, "state": body.State})
}

func (s *Server) listIssues(w http.ResponseWriter, r *http.Request) {
	want := splitLabels(r.URL.Query().Get("labels"))
	s.mu.Lock()
	defer s.mu.Unlock()

	out := []*Issue{}
	for _, is := range s.issues {
		if is.State == "open" && hasLabels(is, want) {
			out = append(out, is)
		}
	}
	slices.SortFunc(out, func(a, b *Issue) int { return a.Number - b.Number })
	writeJSON(w, out)
}

func (s *Server) createIssue(w http.ResponseWriter, r *http.Request) {
	owner, repo := r.PathValue("owner"), r.PathValue("repo")
	var body struct {
		Title  string   `json:"title"`
		Body   string   `json:"body"`
		Labels []string `json:"labels"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	s.next++
	is := &Issue{
		Number: s.next, Title: body.Title, Body: body.Body, State: "open",
		CreatedAt:     s.Now(),
		RepositoryURL: fmt.Sprintf("https://api.github.com/repos/%s/%s", owner, repo),
	}
	for _, l := range body.Labels {
		is.Labels = append(is.Labels, label{Name: l})
	}
	s.issues[is.Number] = is
	s.mu.Unlock()

	w.WriteHeader(http.StatusCreated)
	writeJSON(w, is)
}

func (s *Server) getIssue(w http.ResponseWriter, r *http.Request) {
	number, _ := strconv.Atoi(r.PathValue("number"))
	s.mu.Lock()
	is, ok := s.issues[number]
	s.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, is)
}

func (s *Server) editIssue(w http.ResponseWriter, r *http.Request) {
	number, _ := strconv.Atoi(r.PathValue("number"))
	var body struct {
		Body  *string `json:"body"`
		State *string `json:"state"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	is, ok := s.issues[number]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if body.Body != nil {
		is.Body = *body.Body
	}
	if body.State != nil {
		is.State = *body.State
	}
	writeJSON(w, is)
}

func (s *Server) listComments(w http.ResponseWriter, r *http.Request) {
	number, _ := strconv.Atoi(r.PathValue("number"))
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.comments[number]
	if out == nil {
		out = []comment{}
	}
	writeJSON(w, out)
}

func (s *Server) createComment(w http.ResponseWriter, r *http.Request) {
	number, _ := strconv.Atoi(r.PathValue("number"))
	var body struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	s.nextCommentID++
	c := comment{ID: s.nextCommentID, Body: body.Body, User: user{Login: "patchy[bot]"}}
	s.comments[number] = append(s.comments[number], c)
	s.mu.Unlock()

	w.WriteHeader(http.StatusCreated)
	writeJSON(w, c)
}

func (s *Server) editComment(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var body struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for number, cs := range s.comments {
		for i, c := range cs {
			if c.ID == id {
				s.comments[number][i].Body = body.Body
				writeJSON(w, s.comments[number][i])
				return
			}
		}
	}
	http.NotFound(w, r)
}

func (s *Server) addLabels(w http.ResponseWriter, r *http.Request) {
	number, _ := strconv.Atoi(r.PathValue("number"))
	names, err := decodeLabels(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	is, ok := s.issues[number]
	if !ok {
		http.NotFound(w, r)
		return
	}
	for _, name := range names {
		if !slices.ContainsFunc(is.Labels, func(l label) bool { return l.Name == name }) {
			is.Labels = append(is.Labels, label{Name: name})
		}
	}
	writeJSON(w, is.Labels)
}

func (s *Server) removeLabel(w http.ResponseWriter, r *http.Request) {
	number, _ := strconv.Atoi(r.PathValue("number"))
	name := r.PathValue("name")

	s.mu.Lock()
	defer s.mu.Unlock()
	is, ok := s.issues[number]
	if !ok {
		http.NotFound(w, r)
		return
	}
	before := len(is.Labels)
	is.Labels = slices.DeleteFunc(is.Labels, func(l label) bool { return l.Name == name })
	if len(is.Labels) == before {
		// GitHub 404s an absent label; the client treats that as success.
		http.NotFound(w, r)
		return
	}
	writeJSON(w, is.Labels)
}

func (s *Server) addAssignees(w http.ResponseWriter, r *http.Request) {
	number, _ := strconv.Atoi(r.PathValue("number"))
	var body struct {
		Assignees []string `json:"assignees"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	is, ok := s.issues[number]
	if !ok {
		http.NotFound(w, r)
		return
	}
	for _, login := range body.Assignees {
		is.Assignees = append(is.Assignees, user{Login: login})
	}
	writeJSON(w, is)
}

var labelQualifier = regexp.MustCompile(`label:"([^"]+)"`)

func (s *Server) searchIssues(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("q")
	matches := labelQualifier.FindAllStringSubmatch(query, -1)
	want := make([]string, 0, len(matches))
	for _, m := range matches {
		want = append(want, m[1])
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	items := []*Issue{}
	for _, is := range s.issues {
		if is.State == "open" && hasLabels(is, want) {
			items = append(items, is)
		}
	}
	slices.SortFunc(items, func(a, b *Issue) int { return a.Number - b.Number })
	writeJSON(w, map[string]any{"total_count": len(items), "items": items})
}

// decodeLabels accepts both shapes GitHub's API documents for the add-labels
// endpoint: a bare array of names (what go-github sends) and an object with
// a "labels" key.
func decodeLabels(r *http.Request) ([]string, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	var names []string
	if err := json.Unmarshal(raw, &names); err == nil {
		return names, nil
	}
	var wrapped struct {
		Labels []string `json:"labels"`
	}
	if err := json.Unmarshal(raw, &wrapped); err != nil {
		return nil, fmt.Errorf("labels payload is neither an array nor {labels: [...]}: %w", err)
	}
	return wrapped.Labels, nil
}

func hasLabels(is *Issue, want []string) bool {
	for _, w := range want {
		if !slices.ContainsFunc(is.Labels, func(l label) bool { return l.Name == w }) {
			return false
		}
	}
	return true
}

func splitLabels(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
