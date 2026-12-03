// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package web

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/bitwise-media-group/patchy/api/v1alpha1"
	"github.com/bitwise-media-group/patchy/internal/failure"
	"github.com/bitwise-media-group/patchy/internal/report"
	"github.com/bitwise-media-group/patchy/internal/stats"
	"github.com/bitwise-media-group/patchy/internal/version"
)

// Dataset is the payload behind GET /api/rollups: the metrics summary, plus
// the namespace, version and user the top bar renders. The findings list is
// FindingsPage (GET /api/findings). It mirrors ui/src/types.ts.
type Dataset struct {
	GeneratedAt string `json:"generatedAt"`
	Namespace   string `json:"namespace,omitempty"`
	Version     string `json:"version,omitempty"`
	User        *User  `json:"user,omitempty"`
	// Rollups is the metrics summary: the total, every model and harness
	// shard, and the top repositories by findings. Repository shards grow
	// with the estate, so the rest page through GET /api/rollups/repositories.
	Rollups []Rollup `json:"rollups,omitempty"`
	// RepositoryCount is how many repository shards exist in all.
	RepositoryCount int `json:"repositoryCount,omitempty"`
}

// User is the signed-in identity the top bar renders.
type User struct {
	Name     string `json:"name"`
	LoggedIn bool   `json:"loggedIn"`
	// AdminActions are the granted demo-tooling verbs (replay, reset) the
	// user menu renders. Absent means none.
	AdminActions []string `json:"adminActions,omitempty"`
	// ConfigView reports native get on integrations: whether the
	// configuration view is reachable for this user.
	ConfigView bool `json:"configView,omitempty"`
	// IntegrationActions are the granted integration-scoped verbs
	// (backfill, replay, reset) the configuration view's triggers check.
	IntegrationActions []string `json:"integrationActions,omitempty"`
	// MaintainedActions are the granted scoped maintainer verbs
	// (backfill-maintained, approve-maintained, expedite-maintained). The
	// user menu hints "Connect GitHub" when these are held with no link.
	MaintainedActions []string `json:"maintainedActions,omitempty"`
	// GitHub lists the Integrations the user may link a GitHub account
	// through, and whether they have. Absent when linking is off.
	GitHub []GitHubLink `json:"github,omitempty"`
}

// FindingSummary is the trimmed per-finding projection the list payload
// carries: what the findings table, filters, and stat tiles render, and
// nothing whose size is unbounded (description, alert snippets, enrichment
// markdown, run reports). The payload behind GET /api/findings scales with
// page size × row size, so the row stays bounded; everything else moves to
// the per-finding detail route.
type FindingSummary struct {
	Name        string      `json:"name"`
	CreatedAt   string      `json:"createdAt,omitempty"`
	Integration string      `json:"integration,omitempty"`
	Source      string      `json:"source,omitempty"`
	Repository  *Repository `json:"repository,omitempty"`
	// CloudResource is set on a finding raised against infrastructure rather
	// than repository code. It is the row's identity when there is no
	// repository to name.
	CloudResource     *CloudResource        `json:"cloudResource,omitempty"`
	Advisories        []string              `json:"advisories"`
	RuleID            string                `json:"ruleID,omitempty"`
	Title             string                `json:"title,omitempty"`
	Severity          string                `json:"severity,omitempty"`
	Suspend           bool                  `json:"suspend,omitempty"`
	Phase             string                `json:"phase,omitempty"`
	FirstObservedAt   string                `json:"firstObservedAt,omitempty"`
	AccumulateUntil   string                `json:"accumulateUntil,omitempty"`
	Owners            []string              `json:"owners,omitempty"`
	Priority          string                `json:"priority,omitempty"`
	Investigation     *InvestigationSummary `json:"investigation,omitempty"`
	Remediation       *RemediationSummary   `json:"remediation,omitempty"`
	PullRequest       *PullRequest          `json:"pullRequest,omitempty"`
	Attempts          *Attempts             `json:"attempts,omitempty"`
	ActiveRun         *ActiveRun            `json:"activeRun,omitempty"`
	LastFailureReason string                `json:"lastFailureReason,omitempty"`
	// Failure says why a Failed or HandedOff finding stopped, when the
	// pipeline gave up on it (internal/failure).
	Failure     *Failure `json:"failure,omitempty"`
	CompletedAt string   `json:"completedAt,omitempty"`
	// Stalled is set while a forge operation waits for a human retry (the
	// Stalled condition); the detail's forgeErrors say which and why.
	Stalled bool `json:"stalled,omitempty"`
	// UserActions are the verbs the requesting user may invoke; the client
	// intersects them with the state machine. Absent means read-only.
	UserActions []string `json:"userActions,omitempty"`
}

// Finding is the full flattened metadata+spec+status projection of one
// Finding, the payload behind GET /api/findings/{name}. It is the summary's
// superset (same JSON keys for the shared fields; the lockstep tests pin
// both), plus the unbounded detail the list drops.
type Finding struct {
	Name        string      `json:"name"`
	CreatedAt   string      `json:"createdAt,omitempty"`
	Integration string      `json:"integration,omitempty"`
	Source      string      `json:"source,omitempty"`
	Repository  *Repository `json:"repository,omitempty"`
	// CloudResource is set on a finding raised against infrastructure rather
	// than repository code. It is what explains a finding with no repository:
	// the resource carried no ownership labels to resolve one from.
	CloudResource *CloudResource `json:"cloudResource,omitempty"`
	Advisories    []string       `json:"advisories"`
	RuleID        string         `json:"ruleID,omitempty"`
	Title         string         `json:"title,omitempty"`
	Description   string         `json:"description,omitempty"`
	Severity      string         `json:"severity,omitempty"`
	Alerts        []Alert        `json:"alerts,omitempty"`
	// OverflowAlerts counts alerts dropped past the accumulation cap.
	OverflowAlerts int32          `json:"overflowAlerts,omitempty"`
	Related        []Related      `json:"related,omitempty"`
	Suspend        bool           `json:"suspend,omitempty"`
	Approval       *Approval      `json:"approval,omitempty"`
	Retry          *ActionRequest `json:"retry,omitempty"`
	Expedite       *ActionRequest `json:"expedite,omitempty"`
	// Recheck is the latest recorded recheck; pending while newer than
	// completedAt.
	Recheck *RecheckRequest `json:"recheck,omitempty"`
	// Recheckable marks a finding handed off because no repository was
	// identified: the one hand-off a recheck applies to. The reason lives in
	// a status condition the wire does not carry, so the server decides.
	Recheckable     bool        `json:"recheckable,omitempty"`
	Phase           string      `json:"phase,omitempty"`
	PhaseTimes      []PhaseTime `json:"phaseTimes,omitempty"`
	FirstObservedAt string      `json:"firstObservedAt,omitempty"`
	AccumulateUntil string      `json:"accumulateUntil,omitempty"`
	Tracking        *Tracking   `json:"tracking,omitempty"`
	// RateLimit is set while the tracking issue or the alert write-back
	// waits for a GitHub rate limit.
	RateLimit     *RateLimit     `json:"rateLimit,omitempty"`
	Owners        []string       `json:"owners,omitempty"`
	Enrichments   []Enrichment   `json:"enrichments,omitempty"`
	Priority      string         `json:"priority,omitempty"`
	Investigation *Investigation `json:"investigation,omitempty"`
	Remediation   *Remediation   `json:"remediation,omitempty"`
	PullRequest   *PullRequest   `json:"pullRequest,omitempty"`
	Attempts      *Attempts      `json:"attempts,omitempty"`
	// TotalUsage sums token and cost accounting across every attempt of
	// both stages, lifted from the Investigation/Remediation children.
	TotalUsage        *Usage     `json:"totalUsage,omitempty"`
	ActiveRun         *ActiveRun `json:"activeRun,omitempty"`
	LastFailureReason string     `json:"lastFailureReason,omitempty"`
	Failure           *Failure   `json:"failure,omitempty"`
	CompletedAt       string     `json:"completedAt,omitempty"`
	Stalled           bool       `json:"stalled,omitempty"`
	// ForgeErrors are the forge operations that keep failing: retrying with
	// backoff, or stalled until a human retry.
	ForgeErrors []ForgeError `json:"forgeErrors,omitempty"`
	// UserActions are the verbs the requesting user may invoke; the client
	// intersects them with the state machine. Absent means read-only.
	UserActions []string `json:"userActions,omitempty"`
}

// Repository locates the finding's repository.
type Repository struct {
	Type          string `json:"type"`
	URL           string `json:"url"`
	Name          string `json:"name,omitempty"`
	DefaultBranch string `json:"defaultBranch,omitempty"`
}

// CloudResource identifies the cloud resource a finding was raised against.
type CloudResource struct {
	Provider    string `json:"provider"`
	Name        string `json:"name"`
	Type        string `json:"type,omitempty"`
	Project     string `json:"project,omitempty"`
	Location    string `json:"location,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
}

// Location is one source location an alert points at.
type Location struct {
	Path      string `json:"path"`
	StartLine int32  `json:"startLine,omitempty"`
	EndLine   int32  `json:"endLine,omitempty"`
	Snippet   string `json:"snippet,omitempty"`
}

// Alert is one scanner alert folded into the finding.
type Alert struct {
	ID        string     `json:"id"`
	URL       string     `json:"url,omitempty"`
	Locations []Location `json:"locations,omitempty"`
}

// Related is one relationship edge, named from this finding's perspective:
// the CRD stores {from, to}, the wire type carries the other endpoint.
type Related struct {
	Name         string `json:"name"`
	Relationship string `json:"relationship"`
}

// Approval is the recorded human approval.
type Approval struct {
	By   string `json:"by"`
	At   string `json:"at"`
	Note string `json:"note,omitempty"`
}

// ActionRequest is a recorded human retry/expedite request.
type ActionRequest struct {
	By string `json:"by"`
	At string `json:"at"`
}

// RecheckRequest is a recorded recheck, and the repository it named, if any
// ("owner/name").
type RecheckRequest struct {
	By         string `json:"by"`
	At         string `json:"at"`
	Repository string `json:"repository,omitempty"`
}

// PhaseTime is one phase-entry log record.
type PhaseTime struct {
	Phase string `json:"phase"`
	At    string `json:"at"`
}

// Tracking links the projected tracking issue.
type Tracking struct {
	IssueNumber int64  `json:"issueNumber,omitempty"`
	URL         string `json:"url,omitempty"`
	State       string `json:"state,omitempty"`
}

// RateLimit is a GitHub write that waits for a rate limit to lift (the api
// RateLimitHold): what waits, the kind of limit, and when it is retried.
type RateLimit struct {
	Until     string `json:"until"`
	Reason    string `json:"reason"`
	Operation string `json:"operation,omitempty"`
}

// ForgeError is a forge operation that keeps failing (the api ForgeError):
// what failed and why, what to fix, and whether patchy still retries it.
type ForgeError struct {
	Operation     string `json:"operation"`
	Reason        string `json:"reason"`
	Message       string `json:"message,omitempty"`
	Hint          string `json:"hint,omitempty"`
	Permanent     bool   `json:"permanent,omitempty"`
	Attempts      int32  `json:"attempts"`
	FirstFailedAt string `json:"firstFailedAt"`
	LastFailedAt  string `json:"lastFailedAt"`
	// RetryAt is when patchy tries again by itself; absent once stalled.
	RetryAt string `json:"retryAt,omitempty"`
	// StalledAt is when patchy stopped retrying; a retry resumes it.
	StalledAt string `json:"stalledAt,omitempty"`
}

// wireForgeErrors converts the finding's forge errors; none stays absent.
func wireForgeErrors(in []v1alpha1.ForgeError) []ForgeError {
	if len(in) == 0 {
		return nil
	}
	out := make([]ForgeError, 0, len(in))
	for _, e := range in {
		out = append(out, ForgeError{
			Operation: e.Operation, Reason: e.Reason, Message: e.Message, Hint: e.Hint,
			Permanent: e.Permanent, Attempts: e.Attempts,
			FirstFailedAt: stamp(e.FirstFailedAt), LastFailedAt: stamp(e.LastFailedAt),
			RetryAt: stampPtr(e.RetryAt), StalledAt: stampPtr(e.StalledAt),
		})
	}
	return out
}

// wireRateLimit converts a rate-limit hold; nil stays absent.
func wireRateLimit(h *v1alpha1.RateLimitHold) *RateLimit {
	if h == nil {
		return nil
	}
	return &RateLimit{Until: stamp(h.Until), Reason: h.Reason, Operation: h.Operation}
}

// Failure is why a finding stopped (failure.Failure): the stage that failed,
// the failed run and its attempt, the outcome code and the message. The
// lastFailureReason string alone can be an earlier attempt's, and does not
// say which stage wrote it.
type Failure struct {
	Stage   string `json:"stage"`
	Run     string `json:"run,omitempty"`
	Attempt int32  `json:"attempt,omitempty"`
	Outcome string `json:"outcome,omitempty"`
	Message string `json:"message,omitempty"`
}

// wireFailure explains a stopped finding; nil while it is in progress or
// when it stopped for a reason that is not a failure.
func wireFailure(f *v1alpha1.Finding) *Failure {
	d := failure.Describe(f)
	if d == nil {
		return nil
	}
	return &Failure{Stage: string(d.Stage), Run: d.Run, Attempt: d.Attempt, Outcome: d.Outcome, Message: d.Message}
}

// Enrichment is one enhancer contribution.
type Enrichment struct {
	Enhancer   string            `json:"enhancer"`
	Owners     []string          `json:"owners,omitempty"`
	Attributes map[string]string `json:"attributes,omitempty"`
	Markdown   string            `json:"markdown,omitempty"`
	AppliedAt  string            `json:"appliedAt,omitempty"`
}

// InvestigationSummary mirrors the Finding's own investigation status: the
// bounded verdict fields the list rows render (recommendation, confidence).
type InvestigationSummary struct {
	Name           string   `json:"name,omitempty"`
	Attempt        int32    `json:"attempt,omitempty"`
	Outcome        string   `json:"outcome,omitempty"`
	Recommendation string   `json:"recommendation,omitempty"`
	Confidence     string   `json:"confidence,omitempty"`
	Exploitability string   `json:"exploitability,omitempty"`
	Likelihood     string   `json:"likelihood,omitempty"`
	Impact         string   `json:"impact,omitempty"`
	AwaitApproval  bool     `json:"awaitApproval,omitempty"`
	HoldReasons    []string `json:"holdReasons,omitempty"`
	// Estimate is what this investigation predicted the remediation would
	// cost; the remediation's Budget reports what it was granted and spent.
	Estimate    *Estimate `json:"estimate,omitempty"`
	CompletedAt string    `json:"completedAt,omitempty"`
}

// Investigation is the summary plus the report markdown and run accounting
// lifted from the Investigation child. Detail route only.
type Investigation struct {
	InvestigationSummary
	Report   string `json:"report,omitempty"`
	Harness  string `json:"harness,omitempty"`
	Model    string `json:"model,omitempty"`
	NumTurns int32  `json:"numTurns,omitempty"`
	Usage    *Usage `json:"usage,omitempty"`
	// SessionID is the agent CLI's own session identifier: a correlation key
	// for operators reading model-provider logs, not a handle anything can be
	// fetched with (the CLI session dies with the pod).
	SessionID string `json:"sessionID,omitempty"`
	// Transcript summarises the captured conversation; the turns themselves
	// come from the transcript endpoint.
	Transcript *TranscriptSummary `json:"transcript,omitempty"`
	// ReportArchived reports that the full, untruncated report is in the run
	// archive (the archive route's "report" object).
	ReportArchived bool `json:"reportArchived,omitempty"`
}

// RemediationSummary mirrors the Finding's own remediation status.
type RemediationSummary struct {
	Name        string `json:"name,omitempty"`
	Attempt     int32  `json:"attempt,omitempty"`
	Outcome     string `json:"outcome,omitempty"`
	Success     bool   `json:"success,omitempty"`
	Branch      string `json:"branch,omitempty"`
	CompletedAt string `json:"completedAt,omitempty"`
}

// Remediation is the summary plus the report markdown and run accounting
// lifted from the Remediation child. Detail route only.
type Remediation struct {
	RemediationSummary
	Report   string  `json:"report,omitempty"`
	Harness  string  `json:"harness,omitempty"`
	Model    string  `json:"model,omitempty"`
	NumTurns int32   `json:"numTurns,omitempty"`
	Budget   *Budget `json:"budget,omitempty"`
	Usage    *Usage  `json:"usage,omitempty"`
	// SessionID is the agent CLI's own session identifier; see Investigation.
	SessionID string `json:"sessionID,omitempty"`
	// Transcript summarises the captured conversation.
	Transcript *TranscriptSummary `json:"transcript,omitempty"`
	// ReportArchived reports that the full, untruncated report is in the run
	// archive (the archive route's "report" object).
	ReportArchived bool `json:"reportArchived,omitempty"`
	// PatchAvailable reports that the change is in the run archive as a
	// `git am`-able patch (the archive route's "patch" object).
	PatchAvailable bool `json:"patchAvailable,omitempty"`
	// RateLimit is set while the push or the pull request waits for a
	// GitHub rate limit.
	RateLimit *RateLimit `json:"rateLimit,omitempty"`
}

// TranscriptSummary tells the client whether a run has a conversation worth
// opening, without shipping it inside the dataset. A finding list carrying
// every run's full transcript would be orders of magnitude larger than the
// page needs.
type TranscriptSummary struct {
	Turns     int32 `json:"turns"`
	Truncated bool  `json:"truncated,omitempty"`
	// Archived reports that the conversation is in the run archive: the
	// transcript stream answers `archived`, and the client plays the turns
	// back from the archive route's "transcript" object.
	Archived bool `json:"archived,omitempty"`
}

// Usage is token and cost accounting: one run's, or the finding's total
// across every attempt of both stages. Cost is integer micro-USD, matching
// the rollup wire type.
type Usage struct {
	InputTokens         int64 `json:"inputTokens,omitempty"`
	OutputTokens        int64 `json:"outputTokens,omitempty"`
	CacheReadTokens     int64 `json:"cacheReadTokens,omitempty"`
	CacheCreationTokens int64 `json:"cacheCreationTokens,omitempty"`
	CostMicroUSD        int64 `json:"costMicroUSD,omitempty"`
}

// Estimate is an investigation's prediction of a remediation's cost.
type Estimate struct {
	MaxTurns    int32 `json:"maxTurns,omitempty"`
	TokenBudget int64 `json:"tokenBudget,omitempty"`
}

// Budget is one remediation run's three-way budget picture: what the
// investigation predicted, what the run was granted, and (via the run's
// NumTurns and Usage.OutputTokens) what it actually spent. The client
// computes the over/under from these; the server ships raw figures.
type Budget struct {
	// Estimated is the investigation's prediction; nil when it made none.
	Estimated *Estimate `json:"estimated,omitempty"`
	// GrantedMaxTurns/GrantedTokenBudget are what the run was allowed.
	GrantedMaxTurns    int32 `json:"grantedMaxTurns,omitempty"`
	GrantedTokenBudget int64 `json:"grantedTokenBudget,omitempty"`
}

// PullRequest is the remediation pull request's lifecycle.
type PullRequest struct {
	Number   int64  `json:"number"`
	URL      string `json:"url,omitempty"`
	State    string `json:"state,omitempty"`
	MergedAt string `json:"mergedAt,omitempty"`
}

// Attempts tallies agent runs per stage.
type Attempts struct {
	Investigation int32 `json:"investigation,omitempty"`
	Remediation   int32 `json:"remediation,omitempty"`
}

// ActiveRun points at the child currently running.
type ActiveRun struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Rollup is one scope's all-time statistics, identified by scope.key ("" is
// the total scope), never by object name.
type Rollup struct {
	Scope          RollupScope              `json:"scope"`
	FirstProcessed string                   `json:"firstProcessed,omitempty"`
	LastProcessed  string                   `json:"lastProcessed,omitempty"`
	Bucket         RollupBucket             `json:"bucket"`
	Monthly        map[string]MonthlyBucket `json:"monthly,omitempty"`
}

// RollupScope identifies one rollup dimension value.
type RollupScope struct {
	Type string `json:"type"`
	Key  string `json:"key,omitempty"`
}

// RollupBucket carries the finding-level counters; harness and model scopes
// carry only stages.
type RollupBucket struct {
	Findings        int64                     `json:"findings,omitempty"`
	Phases          map[string]int64          `json:"phases,omitempty"`
	Recommendations map[string]int64          `json:"recommendations,omitempty"`
	Attempts        int64                     `json:"attempts,omitempty"`
	Stages          map[string]StageAggregate `json:"stages,omitempty"`
}

// StageAggregate is one stage's raw sums; the client computes rates and
// averages.
type StageAggregate struct {
	Runs                int64              `json:"runs,omitempty"`
	Succeeded           int64              `json:"succeeded,omitempty"`
	Outcomes            map[string]int64   `json:"outcomes,omitempty"`
	InputTokens         int64              `json:"inputTokens,omitempty"`
	OutputTokens        int64              `json:"outputTokens,omitempty"`
	CacheReadTokens     int64              `json:"cacheReadTokens,omitempty"`
	CacheCreationTokens int64              `json:"cacheCreationTokens,omitempty"`
	CostMicroUSD        int64              `json:"costMicroUSD,omitempty"`
	ElapsedMilliseconds int64              `json:"elapsedMilliseconds,omitempty"`
	Turns               int64              `json:"turns,omitempty"`
	Estimate            *EstimateAggregate `json:"estimate,omitempty"`
}

// EstimateAggregate is predicted-against-actual cost over the runs that
// carried an estimate. Predicted and actual cover the same runs, so the
// client's skew (actual ÷ predicted - 1) is like-for-like.
type EstimateAggregate struct {
	Runs                  int64 `json:"runs,omitempty"`
	PredictedTurns        int64 `json:"predictedTurns,omitempty"`
	ActualTurns           int64 `json:"actualTurns,omitempty"`
	PredictedOutputTokens int64 `json:"predictedOutputTokens,omitempty"`
	ActualOutputTokens    int64 `json:"actualOutputTokens,omitempty"`
}

// MonthlyBucket is one month of the total scope's trend line.
type MonthlyBucket struct {
	Findings     int64 `json:"findings,omitempty"`
	Runs         int64 `json:"runs,omitempty"`
	CostMicroUSD int64 `json:"costMicroUSD,omitempty"`
}

// buildRollupSummary assembles the metrics summary (GET /api/rollups) from
// the cached client. The findings list is a separate, paged payload
// (FindingsPage, findingquery.go).
func (s *Server) buildRollupSummary(ctx context.Context, user *User) (*Dataset, error) {
	ds := &Dataset{
		GeneratedAt: s.now().UTC().Format(time.RFC3339),
		Namespace:   s.namespace,
		Version:     version.Version,
		User:        user,
	}
	if err := s.addRollupSummary(ctx, ds); err != nil {
		return nil, err
	}
	return ds, nil
}

// addRollupSummary fills the metrics summary: every total, model and
// harness shard (their count is bounded by configuration), the top
// repositories by findings closed, and how many repositories exist. Order
// is stable (by scope type, then key), with the repositories last in
// findings order.
func (s *Server) addRollupSummary(ctx context.Context, ds *Dataset) error {
	items, err := s.listRollups(ctx)
	if err != nil {
		return err
	}
	var fixed []int
	var repos []repoRow
	for i := range items {
		if items[i].Spec.Scope.Type == v1alpha1.ScopeRepository {
			repos = append(repos, newRepoRow(&items[i]))
		} else {
			fixed = append(fixed, i)
		}
	}
	slices.SortFunc(fixed, func(a, b int) int {
		as, bs := &items[a].Spec.Scope, &items[b].Spec.Scope
		if c := cmp.Compare(as.Type, bs.Type); c != 0 {
			return c
		}
		return cmp.Compare(as.Key, bs.Key)
	})
	slices.SortFunc(repos, func(a, b repoRow) int { return compareRows(&a, &b, sortFindings, true) })
	top := repos[:min(len(repos), summaryRepositories)]
	if n := len(fixed) + len(top); n > 0 {
		ds.Rollups = make([]Rollup, 0, n)
	}
	for _, i := range fixed {
		ds.Rollups = append(ds.Rollups, projectRollup(&items[i]))
	}
	for i := range top {
		ds.Rollups = append(ds.Rollups, projectRollup(top[i].fr))
	}
	ds.RepositoryCount = len(repos)
	return nil
}

// buildFindingDetail assembles the full projection of one finding: the whole
// spec+status flattening plus the report markdown and run accounting lifted
// from its Investigation/Remediation children. A NotFound from the cache
// passes through for the handler to map onto 404.
func (s *Server) buildFindingDetail(ctx context.Context, name string, verbs []string) (*Finding, error) {
	return s.buildFindingDetailFor(ctx, name, func(*v1alpha1.Finding) []string { return verbs })
}

// buildFindingDetailFor is buildFindingDetail with the user's verbs resolved
// for the finding itself (the scoped maintainer verbs depend on its
// repository).
func (s *Server) buildFindingDetailFor(
	ctx context.Context, name string, verbsFor func(*v1alpha1.Finding) []string,
) (*Finding, error) {
	var f v1alpha1.Finding
	if err := s.client.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: name}, &f); err != nil {
		return nil, fmt.Errorf("get finding: %w", err)
	}
	out := projectFinding(&f, verbsFor(&f))
	runs := s.loadRunDetails(ctx, name)
	runs.attach(&f, &out)
	return &out, nil
}

// RunFindingIndex is the cache field index the detail projection looks a
// finding's Investigation/Remediation children up by (the finding label), so
// a detail request is an index hit rather than a namespace scan.
const RunFindingIndex = "patchy.web/finding"

// RegisterIndexes installs the child-run index on the manager's cache. Call
// before the manager starts; the fake-client tests install the same extractor
// via WithIndex.
func RegisterIndexes(ctx context.Context, idx client.FieldIndexer) error {
	for _, obj := range []client.Object{&v1alpha1.Investigation{}, &v1alpha1.Remediation{}} {
		if err := idx.IndexField(ctx, obj, RunFindingIndex, RunFindingIndexer); err != nil {
			return fmt.Errorf("index %T by finding: %w", obj, err)
		}
	}
	return nil
}

// RunFindingIndexer extracts the owning finding's name from a child run.
func RunFindingIndexer(obj client.Object) []string {
	if name := obj.GetLabels()[v1alpha1.LabelFinding]; name != "" {
		return []string{name}
	}
	return nil
}

// runDetails indexes one finding's Investigation/Remediation children: the
// summarised (latest) child's report and stage accounting by child name,
// plus the usage total across every attempt of both stages.
type runDetails struct {
	inv    map[string]*v1alpha1.Investigation
	rem    map[string]*v1alpha1.Remediation
	totals map[string]Usage
}

// loadRunDetails lists one finding's children through the RunFindingIndex.
// Errors degrade gracefully: reports and usage are absent but the finding
// still renders (a deployment whose RBAC predates the child read grant, or
// whose cache lacks the index, must not lose the whole page).
func (s *Server) loadRunDetails(ctx context.Context, finding string) runDetails {
	d := runDetails{
		inv:    map[string]*v1alpha1.Investigation{},
		rem:    map[string]*v1alpha1.Remediation{},
		totals: map[string]Usage{},
	}
	sel := client.MatchingFields{RunFindingIndex: finding}
	var invs v1alpha1.InvestigationList
	if err := s.client.List(ctx, &invs, client.InNamespace(s.namespace), sel); err == nil {
		for i := range invs.Items {
			child := &invs.Items[i]
			d.inv[child.Name] = child
			d.addStage(child.Labels[v1alpha1.LabelFinding], child.Status.Stage)
		}
	} else {
		s.log.LogAttrs(ctx, slog.LevelWarn, "list investigations", slog.Any("error", err))
	}
	var rems v1alpha1.RemediationList
	if err := s.client.List(ctx, &rems, client.InNamespace(s.namespace), sel); err == nil {
		for i := range rems.Items {
			child := &rems.Items[i]
			d.rem[child.Name] = child
			d.addStage(child.Labels[v1alpha1.LabelFinding], child.Status.Stage)
		}
	} else {
		s.log.LogAttrs(ctx, slog.LevelWarn, "list remediations", slog.Any("error", err))
	}
	return d
}

// addStage folds one child run's accounting into its finding's total.
func (d *runDetails) addStage(finding string, st *v1alpha1.StageResult) {
	if finding == "" || st == nil {
		return
	}
	u := d.totals[finding]
	if su := stageUsage(st); su != nil {
		u.InputTokens += su.InputTokens
		u.OutputTokens += su.OutputTokens
		u.CacheReadTokens += su.CacheReadTokens
		u.CacheCreationTokens += su.CacheCreationTokens
		u.CostMicroUSD += su.CostMicroUSD
	}
	d.totals[finding] = u
}

// attach lifts the child-only fields (report, harness, model, usage, and
// the cross-attempt total) onto one finding's projection. An absent child
// (expired, deleted) leaves them empty.
func (d *runDetails) attach(f *v1alpha1.Finding, out *Finding) {
	if inv := f.Status.Investigation; inv != nil && out.Investigation != nil {
		if child := d.inv[inv.Name]; child != nil {
			// Status.Report carries the machine frontmatter (the remediation
			// stage re-parses it); the status page is presentation, so
			// project the markdown body only.
			out.Investigation.Report = report.StripFrontmatter(child.Status.Report)
			if st := child.Status.Stage; st != nil {
				out.Investigation.Harness = st.Harness
				out.Investigation.Model = st.Model
				out.Investigation.NumTurns = st.NumTurns
				out.Investigation.Usage = stageUsage(st)
				out.Investigation.SessionID = st.SessionID
				out.Investigation.Transcript = wireTranscript(st.Transcript)
				_, out.Investigation.ReportArchived = st.Archive.Object(v1alpha1.ArchiveObjectReport)
			}
		}
	}
	// A remediation whose run is collected but whose outcome is still to
	// come (the push and the pull request, which a GitHub rate limit can
	// hold for an hour) has no summary on the finding yet. Its child already
	// carries the cost, report and transcript, so show it as the
	// remediation: an in-flight one has no outcome or completion time, and
	// is still the finding's active run.
	if ar := f.Status.ActiveRun; ar != nil && ar.Kind == v1alpha1.RunKindRemediation &&
		(out.Remediation == nil || out.Remediation.Name != ar.Name) {
		if child := d.rem[ar.Name]; child != nil && child.Status.Stage != nil {
			out.Remediation = &Remediation{
				Name: child.Name, Attempt: child.Spec.Attempt}
		}
	}
	if out.Remediation != nil {
		if child := d.rem[out.Remediation.Name]; child != nil {
			out.Remediation.RateLimit = wireRateLimit(child.Status.RateLimit)
			out.Remediation.Report = report.StripFrontmatter(child.Status.Report)
			if st := child.Status.Stage; st != nil {
				out.Remediation.Harness = st.Harness
				out.Remediation.Model = st.Model
				out.Remediation.NumTurns = st.NumTurns
				out.Remediation.Usage = stageUsage(st)
				out.Remediation.SessionID = st.SessionID
				out.Remediation.Transcript = wireTranscript(st.Transcript)
				_, out.Remediation.ReportArchived = st.Archive.Object(v1alpha1.ArchiveObjectReport)
				_, out.Remediation.PatchAvailable = st.Archive.Object(v1alpha1.ArchiveObjectPatch)
			}
			// What the run was predicted to cost against what it was allowed;
			// NumTurns and Usage.OutputTokens above are what it actually spent.
			p := child.Spec.Parameters
			if p.MaxTurns > 0 || p.TokenBudget > 0 || p.Estimate != nil {
				out.Remediation.Budget = &Budget{
					Estimated:          wireEstimate(p.Estimate),
					GrantedMaxTurns:    p.MaxTurns,
					GrantedTokenBudget: p.TokenBudget,
				}
			}
		}
	}
	if u, ok := d.totals[f.Name]; ok && u != (Usage{}) {
		out.TotalUsage = &u
	}
}

// wireTranscript projects a run's transcript reference onto the wire summary.
// The ConfigMap name and archive key stay server-side: the client addresses a transcript by
// finding, kind and attempt, so nothing in the browser depends on the storage
// layout.
func wireTranscript(ref *v1alpha1.TranscriptRef) *TranscriptSummary {
	if ref == nil || ref.Turns == 0 {
		return nil
	}
	return &TranscriptSummary{Turns: ref.Turns, Truncated: ref.Truncated, Archived: ref.Object != ""}
}

// stageUsage converts a stage's usage block onto the wire type, or nil when
// the harness reported nothing. A malformed cost string parses as zero, and
// the tokens still render.
func stageUsage(st *v1alpha1.StageResult) *Usage {
	u := Usage{
		InputTokens:         st.Usage.InputTokens,
		OutputTokens:        st.Usage.OutputTokens,
		CacheReadTokens:     st.Usage.CacheReadTokens,
		CacheCreationTokens: st.Usage.CacheCreationTokens,
	}
	if micro, err := stats.ParseCostMicroUSD(st.Usage.CostUSD); err == nil {
		u.CostMicroUSD = micro
	}
	if u == (Usage{}) {
		return nil
	}
	return &u
}

// wireEstimate converts a cost prediction onto the wire type.
func wireEstimate(e *v1alpha1.AgentEstimate) *Estimate {
	if e == nil {
		return nil
	}
	return &Estimate{MaxTurns: e.MaxTurns, TokenBudget: e.TokenBudget}
}

// holdStrings renders the approval-hold reasons for the client.
func holdStrings(hs []v1alpha1.HoldReason) []string {
	if len(hs) == 0 {
		return nil
	}
	out := make([]string, 0, len(hs))
	for _, h := range hs {
		out = append(out, string(h))
	}
	return out
}

// wireRepository converts the repository reference onto the wire type.
func wireRepository(r *v1alpha1.FindingRepository) *Repository {
	if r == nil {
		return nil
	}
	return &Repository{
		Type:          string(r.Type),
		URL:           r.URL,
		Name:          r.Name,
		DefaultBranch: r.DefaultBranch,
	}
}

// wireCloudResource converts the cloud-resource reference onto the wire type.
func wireCloudResource(cr *v1alpha1.FindingCloudResource) *CloudResource {
	if cr == nil {
		return nil
	}
	return &CloudResource{
		Provider:    string(cr.Provider),
		Name:        cr.Name,
		Type:        cr.Type,
		Project:     cr.Project,
		Location:    cr.Location,
		DisplayName: cr.DisplayName,
	}
}

// wireInvestigationSummary converts the finding's own investigation status.
func wireInvestigationSummary(inv *v1alpha1.InvestigationSummary) *InvestigationSummary {
	if inv == nil {
		return nil
	}
	return &InvestigationSummary{
		Name:           inv.Name,
		Attempt:        inv.Attempt,
		Outcome:        inv.Outcome,
		Recommendation: string(inv.Recommendation),
		Confidence:     inv.Confidence,
		Exploitability: string(inv.Exploitability),
		Likelihood:     string(inv.Likelihood),
		Impact:         string(inv.Impact),
		AwaitApproval:  inv.AwaitApproval,
		HoldReasons:    holdStrings(inv.HoldReasons),
		Estimate:       wireEstimate(inv.Estimate),
		CompletedAt:    stampPtr(inv.CompletedAt),
	}
}

// wireRemediationSummary converts the finding's own remediation status.
func wireRemediationSummary(rem *v1alpha1.RemediationSummary) *RemediationSummary {
	if rem == nil {
		return nil
	}
	return &RemediationSummary{
		Name:        rem.Name,
		Attempt:     rem.Attempt,
		Outcome:     rem.Outcome,
		Success:     rem.Success,
		Branch:      rem.Branch,
		CompletedAt: stampPtr(rem.CompletedAt),
	}
}

// wirePullRequest converts the remediation PR's lifecycle.
func wirePullRequest(pr *v1alpha1.PullRequestStatus) *PullRequest {
	if pr == nil {
		return nil
	}
	return &PullRequest{Number: pr.Number, URL: pr.URL, State: pr.State, MergedAt: stampPtr(pr.MergedAt)}
}

// wireAttempts converts the per-stage attempt tallies; an all-zero count
// stays absent.
func wireAttempts(a v1alpha1.AttemptCounts) *Attempts {
	if a == (v1alpha1.AttemptCounts{}) {
		return nil
	}
	return &Attempts{Investigation: a.Investigation, Remediation: a.Remediation}
}

// wireActiveRun converts the currently-running child pointer.
func wireActiveRun(ar *v1alpha1.ActiveRun) *ActiveRun {
	if ar == nil {
		return nil
	}
	return &ActiveRun{Kind: string(ar.Kind), Name: ar.Name}
}

// projectFindingSummary flattens one Finding CR onto the trimmed list row.
func projectFindingSummary(f *v1alpha1.Finding, verbs []string) FindingSummary {
	spec, st := &f.Spec, &f.Status
	return FindingSummary{
		Name:              f.Name,
		CreatedAt:         stamp(f.CreationTimestamp),
		Integration:       spec.IntegrationRef.Name,
		Source:            spec.Source,
		Repository:        wireRepository(spec.Repository),
		CloudResource:     wireCloudResource(spec.CloudResource),
		Advisories:        spec.Advisories,
		RuleID:            spec.RuleID,
		Title:             spec.Title,
		Severity:          string(spec.Severity),
		Suspend:           spec.Suspend,
		Phase:             string(st.Phase),
		FirstObservedAt:   stampPtr(st.FirstObservedAt),
		AccumulateUntil:   stampPtr(st.AccumulateUntil),
		Owners:            st.Owners,
		Priority:          string(st.Priority),
		Investigation:     wireInvestigationSummary(st.Investigation),
		Remediation:       wireRemediationSummary(st.Remediation),
		PullRequest:       wirePullRequest(st.PullRequest),
		Attempts:          wireAttempts(st.Attempts),
		ActiveRun:         wireActiveRun(st.ActiveRun),
		LastFailureReason: st.LastFailureReason,
		Failure:           wireFailure(f),
		CompletedAt:       stampPtr(st.CompletedAt),
		Stalled:           len(v1alpha1.StalledForgeErrors(f)) > 0,
		UserActions:       verbs,
	}
}

// projectFinding flattens one Finding CR onto the full detail wire type.
func projectFinding(f *v1alpha1.Finding, verbs []string) Finding {
	spec, st := &f.Spec, &f.Status
	out := Finding{
		Name:              f.Name,
		CreatedAt:         stamp(f.CreationTimestamp),
		Integration:       spec.IntegrationRef.Name,
		Source:            spec.Source,
		Repository:        wireRepository(spec.Repository),
		CloudResource:     wireCloudResource(spec.CloudResource),
		Advisories:        spec.Advisories,
		RuleID:            spec.RuleID,
		Title:             spec.Title,
		Description:       spec.Description,
		Severity:          string(spec.Severity),
		OverflowAlerts:    spec.OverflowAlerts,
		Suspend:           spec.Suspend,
		Phase:             string(st.Phase),
		FirstObservedAt:   stampPtr(st.FirstObservedAt),
		AccumulateUntil:   stampPtr(st.AccumulateUntil),
		Owners:            st.Owners,
		Priority:          string(st.Priority),
		PullRequest:       wirePullRequest(st.PullRequest),
		Attempts:          wireAttempts(st.Attempts),
		ActiveRun:         wireActiveRun(st.ActiveRun),
		LastFailureReason: st.LastFailureReason,
		Failure:           wireFailure(f),
		CompletedAt:       stampPtr(st.CompletedAt),
		Stalled:           len(v1alpha1.StalledForgeErrors(f)) > 0,
		UserActions:       verbs,
	}
	for _, a := range spec.Alerts {
		alert := Alert{ID: a.ID, URL: a.URL}
		for _, l := range a.Locations {
			alert.Locations = append(alert.Locations, Location{
				Path: l.Path, StartLine: l.StartLine, EndLine: l.EndLine, Snippet: l.Snippet,
			})
		}
		out.Alerts = append(out.Alerts, alert)
	}
	for _, rel := range spec.Related {
		other := rel.From
		if other == f.Name {
			other = rel.To
		}
		out.Related = append(out.Related, Related{Name: other, Relationship: string(rel.Relationship)})
	}
	if spec.Approval != nil {
		out.Approval = &Approval{By: spec.Approval.By, At: stamp(spec.Approval.At), Note: spec.Approval.Note}
	}
	if spec.Retry != nil {
		out.Retry = &ActionRequest{By: spec.Retry.By, At: stamp(spec.Retry.At)}
	}
	if spec.Expedite != nil {
		out.Expedite = &ActionRequest{By: spec.Expedite.By, At: stamp(spec.Expedite.At)}
	}
	if rc := spec.Recheck; rc != nil {
		out.Recheck = &RecheckRequest{By: rc.By, At: stamp(rc.At)}
		if rc.Repository != nil {
			out.Recheck.Repository = rc.Repository.Name
		}
	}
	out.Recheckable = v1alpha1.Recheckable(f)
	for _, pt := range st.PhaseTimes {
		out.PhaseTimes = append(out.PhaseTimes, PhaseTime{Phase: string(pt.Phase), At: stamp(pt.At)})
	}
	out.RateLimit = wireRateLimit(st.RateLimit)
	out.ForgeErrors = wireForgeErrors(st.ForgeErrors)
	if st.Tracking != nil {
		out.Tracking = &Tracking{
			IssueNumber: st.Tracking.IssueNumber,
			URL:         st.Tracking.URL,
			State:       st.Tracking.State,
		}
	}
	for _, e := range st.Enrichments {
		out.Enrichments = append(out.Enrichments, Enrichment{
			Enhancer: e.Enhancer, Owners: e.Owners, Attributes: e.Attributes,
			Markdown: e.Markdown, AppliedAt: stamp(e.AppliedAt),
		})
	}
	if inv := wireInvestigationSummary(st.Investigation); inv != nil {
		out.Investigation = &Investigation{InvestigationSummary: *inv}
	}
	if rem := wireRemediationSummary(st.Remediation); rem != nil {
		out.Remediation = &Remediation{RemediationSummary: *rem}
	}
	return out
}

// projectRollup flattens one FindingRollup CR onto the wire type. The ledger
// and schema version stay server-side.
func projectRollup(fr *v1alpha1.FindingRollup) Rollup {
	st := &fr.Status
	out := Rollup{
		Scope:          RollupScope{Type: string(fr.Spec.Scope.Type), Key: fr.Spec.Scope.Key},
		FirstProcessed: stampPtr(st.FirstProcessed),
		LastProcessed:  stampPtr(st.LastProcessed),
		Bucket: RollupBucket{
			Findings:        st.Bucket.Findings,
			Phases:          st.Bucket.Phases,
			Recommendations: st.Bucket.Recommendations,
			Attempts:        st.Bucket.Attempts,
		},
	}
	if len(st.Bucket.Stages) > 0 {
		out.Bucket.Stages = make(map[string]StageAggregate, len(st.Bucket.Stages))
		for name, agg := range st.Bucket.Stages {
			wire := StageAggregate{
				Runs:                agg.Runs,
				Succeeded:           agg.Succeeded,
				Outcomes:            agg.Outcomes,
				InputTokens:         agg.InputTokens,
				OutputTokens:        agg.OutputTokens,
				CacheReadTokens:     agg.CacheReadTokens,
				CacheCreationTokens: agg.CacheCreationTokens,
				CostMicroUSD:        agg.CostMicroUSD,
				ElapsedMilliseconds: agg.ElapsedMilliseconds,
				Turns:               agg.Turns,
			}
			if e := agg.Estimate; e != nil {
				wire.Estimate = &EstimateAggregate{
					Runs:                  e.Runs,
					PredictedTurns:        e.PredictedTurns,
					ActualTurns:           e.ActualTurns,
					PredictedOutputTokens: e.PredictedOutputTokens,
					ActualOutputTokens:    e.ActualOutputTokens,
				}
			}
			out.Bucket.Stages[name] = wire
		}
	}
	if len(st.Monthly) > 0 {
		out.Monthly = make(map[string]MonthlyBucket, len(st.Monthly))
		for month, b := range st.Monthly {
			out.Monthly[month] = MonthlyBucket{
				Findings: b.Findings, Runs: b.Runs, CostMicroUSD: b.CostMicroUSD,
			}
		}
	}
	return out
}

// stamp renders a CRD time as RFC3339 UTC; zero times render empty (and are
// omitted by omitempty).
func stamp(t metav1.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// stampPtr renders an optional CRD time.
func stampPtr(t *metav1.Time) string {
	if t == nil {
		return ""
	}
	return stamp(*t)
}
