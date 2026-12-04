// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// Label, annotation, and finalizer keys shared by every controller. The truth
// behind hashed label values (repository URLs, accumulation keys) always lives
// in the owning object's spec. Labels exist only for selectors.
const (
	// LabelKeyHash carries the hex-encoded accumulation-key hash on a Finding.
	LabelKeyHash = "patchy.bitwisemedia.uk/key-hash"
	// LabelSource carries the source handler ID (e.g. github-code-scanning).
	LabelSource = "patchy.bitwisemedia.uk/source"
	// LabelIntegration names the Integration that ingested a Finding.
	LabelIntegration = "patchy.bitwisemedia.uk/integration"
	// LabelRepoHash carries the hex-encoded repository-URL hash.
	LabelRepoHash = "patchy.bitwisemedia.uk/repo-hash"
	// LabelSeverity mirrors spec.severity for selectors.
	LabelSeverity = "patchy.bitwisemedia.uk/severity"
	// LabelFinding names the owning Finding on children and agent Jobs.
	LabelFinding = "patchy.bitwisemedia.uk/finding"
	// LabelAttempt carries the attempt ordinal on Investigation/Remediation.
	LabelAttempt = "patchy.bitwisemedia.uk/attempt"
	// LabelOwner names the owning Investigation or Remediation on agent Jobs.
	LabelOwner = "patchy.bitwisemedia.uk/owner"
	// LabelRunKind discriminates agent Jobs ("investigation"/"remediation") so
	// the two job controllers sharing one namespace never touch each other's
	// Jobs.
	LabelRunKind = "patchy.bitwisemedia.uk/kind"
	// LabelHarness names the agent harness a Job's pod runs ("claude"/"codex"),
	// the selector the per-harness egress network policies match on so each
	// runner reaches only its own model API.
	LabelHarness = "patchy.bitwisemedia.uk/harness"
	// LabelScope carries the rollup scope type on FindingRollup objects.
	LabelScope = "patchy.bitwisemedia.uk/scope"
	// LabelEvaluation names the owning Evaluation on EvaluationUnit children
	// and evaluation agent Jobs.
	LabelEvaluation = "patchy.bitwisemedia.uk/evaluation"
	// LabelUnitIndex carries the unit's 0-based index within its Evaluation.
	LabelUnitIndex = "patchy.bitwisemedia.uk/unit-index"

	// AnnotationRepo carries the true "owner/name" on Investigation and
	// Remediation children (label values cannot hold it), so the rollup can
	// attribute spend to the repository even after the Finding is gone.
	AnnotationRepo = "patchy.bitwisemedia.uk/repo"
	// AnnotationRetry on a Repository carries the time (RFC 3339) of the
	// human retry the investigation gate handed on from the owning
	// Finding's spec.retry. A value after the Repository's stalled forge
	// error resumes the fetch. The source-controller never reads Findings,
	// so this is how the retry reaches it.
	AnnotationRetry = "patchy.bitwisemedia.uk/retry"
)

// The forge operations a ForgeError (and a RateLimitHold) names. Each reads
// as the object of "Couldn't …", and each has one writer.
const (
	// ForgeOpFetchRepository: resolving a Repository's head commit and
	// downloading its tarball (source-controller). The investigation gate
	// mirrors it onto the Finding under the same name.
	ForgeOpFetchRepository = "fetch the repository"
	// ForgeOpResolveAlerts: reading back the alerts a tracking issue
	// projects (integration-controller).
	ForgeOpResolveAlerts = "resolve the alerts"
	// ForgeOpOpenIssue: opening the tracking issue (integration-controller).
	ForgeOpOpenIssue = "open the tracking issue"
	// ForgeOpUpdateIssue: updating, commenting on or closing the tracking
	// issue (integration-controller).
	ForgeOpUpdateIssue = "update the tracking issue"
	// ForgeOpPush: pushing the remediation's change (remediation-controller).
	ForgeOpPush = "push the fix"
	// ForgeOpPullRequest: opening the remediation's pull request
	// (remediation-controller).
	ForgeOpPullRequest = "open the pull request"
	// ForgeOpFetchAlert: fetching the full alert a webhook delivery names
	// (integration-controller). It runs after the delivery was accepted, so
	// there is no Finding yet: a fetch that keeps failing files a recovery
	// BackfillRequest for the repository.
	ForgeOpFetchAlert = "fetch the alert"
	// ForgeOpListAlerts: listing a repository's open alerts during a
	// backfill walk (integration-controller, on the BackfillRequest).
	ForgeOpListAlerts = "list the alerts"
	// ForgeOpDeleteIssue: deleting a tracking issue during a demo reset
	// (integration-controller, on the Integration).
	ForgeOpDeleteIssue = "delete the tracking issue"
	// ForgeOpCloseIssue: closing a tracking issue the reset's credential may
	// not delete (integration-controller, on the Integration).
	ForgeOpCloseIssue = "close the tracking issue"
	// ForgeOpReopenAlert: reopening an alert a dismissed finding closed,
	// during a demo reset (integration-controller, on the Integration).
	ForgeOpReopenAlert = "reopen the alert"
)

// RateLimitHold records that an object's next GitHub request is waiting for
// a rate limit to lift. The controller retries at Until.
type RateLimitHold struct {
	// Until is when the limit lifts and the controller retries.
	Until metav1.Time `json:"until"`
	// Reason is the kind of limit: secondary (GitHub's content-creation
	// limit), primary (the hourly request budget) or paced (the
	// controller's own pacing of the requests that create content).
	// +kubebuilder:validation:Enum=secondary;primary;paced
	Reason string `json:"reason"`
	// Operation is what is waiting, as a verb phrase ("open the tracking
	// issue", "open the pull request").
	// +optional
	Operation string `json:"operation,omitempty"`
}

// Finalizers. The rollup finalizers guarantee no object is deleted before its
// spend is aggregated into every scope (see FindingRollup); the jobs finalizer
// guarantees leftover Jobs/Secrets in the agents namespace are cleaned up.
const (
	FinalizerJobs             = "patchy.bitwisemedia.uk/jobs"
	FinalizerRollupTotal      = "patchy.bitwisemedia.uk/rollup-total"
	FinalizerRollupRepository = "patchy.bitwisemedia.uk/rollup-repository"
	FinalizerRollupHarness    = "patchy.bitwisemedia.uk/rollup-harness"
	FinalizerRollupModel      = "patchy.bitwisemedia.uk/rollup-model"
)

// LocalSecretReference names a Secret in the same namespace as the referring
// object.
type LocalSecretReference struct {
	// Name of the Secret.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// ProxyConfig routes the referencing resource's GitHub traffic through an
// HTTP/HTTPS forward proxy, for example when a GitHub Enterprise Cloud
// organisation only accepts traffic from allowlisted IPs. When set, it
// overrides the process HTTPS_PROXY/HTTP_PROXY/NO_PROXY environment for this
// resource's traffic. When unset, the environment applies.
type ProxyConfig struct {
	// URL of the proxy, e.g. "http://proxy.corp.example:3128". Schemes http
	// and https. Do not embed credentials in the URL. Put them in the
	// credential Secret under "proxyUsername" + "proxyPassword".
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:Pattern=`^https?://[^@\s]+$`
	URL string `json:"url"`
}

// LocalObjectReference names an object of a known kind in the same namespace.
type LocalObjectReference struct {
	// Name of the referent.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

// ObjectReference names an object in the same namespace and pins its UID, so
// a reference never silently rebinds to a recreated namesake (Finding names
// are deterministic and reused across TTL cycles).
type ObjectReference struct {
	// Name of the referent.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// UID of the referent at the time the reference was written.
	// +optional
	UID types.UID `json:"uid,omitempty"`
}

// JobReference locates an agent Job. Jobs live in the agents namespace, not
// the resource's own, so the namespace is explicit.
type JobReference struct {
	// Namespace the Job runs in.
	Namespace string `json:"namespace"`
	// Name of the Job.
	Name string `json:"name"`
	// UID of the Job.
	// +optional
	UID types.UID `json:"uid,omitempty"`
}

// Level grades severity and priority.
// +kubebuilder:validation:Enum=low;medium;high;critical
type Level string

// Severity/priority levels, lowest first.
const (
	LevelLow      Level = "low"
	LevelMedium   Level = "medium"
	LevelHigh     Level = "high"
	LevelCritical Level = "critical"
)

// Rating grades one investigation analysis dimension (exploitability,
// likelihood, impact). RatingNone is an assessed "not applicable / no risk";
// the empty string means the dimension was not assessed.
// +kubebuilder:validation:Enum=none;low;medium;high;critical
type Rating string

// Analysis ratings.
const (
	RatingNone     Rating = "none"
	RatingLow      Rating = "low"
	RatingMedium   Rating = "medium"
	RatingHigh     Rating = "high"
	RatingCritical Rating = "critical"
)

// Recommendation is the investigation verdict.
// +kubebuilder:validation:Enum=remediate;ignore;manual
type Recommendation string

// Investigation verdicts.
const (
	RecommendationRemediate Recommendation = "remediate"
	RecommendationIgnore    Recommendation = "ignore"
	RecommendationManual    Recommendation = "manual"
)

// HoldReason names why a finding stopped in AwaitingApproval instead of
// going straight to Queued. A hold can have several reasons at once, so they
// are reported as a set rather than folded into one flag.
// +kubebuilder:validation:Enum=breakingChangeAvailable;lowConfidence;exceedsAutomatedTurns;exceedsAutomatedTokens;secretRotation
type HoldReason string

// Approval-hold reasons.
const (
	// HoldBreakingChangeAvailable: a better-but-breaking fix exists, so a
	// human should choose between it and the backwards-compatible one.
	HoldBreakingChangeAvailable HoldReason = "breakingChangeAvailable"
	// HoldLowConfidence: the investigation's confidence fell below the
	// configured threshold.
	HoldLowConfidence HoldReason = "lowConfidence"
	// HoldExceedsAutomatedTurns: the fix is predicted to need more turns than
	// patchy will spend unattended, so a human must authorize the larger
	// budget before it runs.
	HoldExceedsAutomatedTurns HoldReason = "exceedsAutomatedTurns"
	// HoldExceedsAutomatedTokens: as above, for output tokens.
	HoldExceedsAutomatedTokens HoldReason = "exceedsAutomatedTokens"
	// HoldSecretRotation: the finding is a leaked secret. A cleanup pull
	// request removes the literal from the code but cannot rotate the
	// credential, so a human must confirm rotation is in hand first.
	HoldSecretRotation HoldReason = "secretRotation"
)

// RunKind discriminates the two agent run kinds.
// +kubebuilder:validation:Enum=investigation;remediation
type RunKind string

// Agent run kinds.
const (
	RunKindInvestigation RunKind = "investigation"
	RunKindRemediation   RunKind = "remediation"
)

// RunPhase is the lifecycle of one agent run (an Investigation or
// Remediation child).
// +kubebuilder:validation:Enum=Pending;Running;Complete;Failed
type RunPhase string

// Agent run phases.
const (
	RunPending  RunPhase = "Pending"
	RunRunning  RunPhase = "Running"
	RunComplete RunPhase = "Complete"
	RunFailed   RunPhase = "Failed"
)

// AgentEstimate is the investigation's prediction of what a remediation will
// need. It is advisory: it never reduces a run's budget. Its only operational
// effect is the approval gate. An estimate above what patchy will spend
// unattended holds the finding in AwaitingApproval, and approving it grants
// the estimate (bounded by the manual budget). Everything else it does is
// reporting: estimate against granted against actual, and the skew averages
// in the rollups.
type AgentEstimate struct {
	// MaxTurns the investigation predicts the remediation will take.
	// +optional
	// +kubebuilder:validation:Minimum=0
	MaxTurns int32 `json:"maxTurns,omitempty"`
	// TokenBudget is the predicted output-token spend.
	// +optional
	// +kubebuilder:validation:Minimum=0
	TokenBudget int64 `json:"tokenBudget,omitempty"`
}

// AgentParameters bound one agent run: which model it uses and how much it
// may spend. MaxTurns/TokenBudget are what the run was granted: the
// automated budget, or the investigation's estimate (bounded by the
// manual budget) when a human approved it. They are never derived downward
// from the estimate: a run always gets at least the automated budget,
// whatever the investigation predicted, including when it predicted nothing.
type AgentParameters struct {
	// Model the harness runs, as a canonical provider-qualified id
	// (e.g. "anthropic/claude-sonnet-5").
	// +optional
	Model string `json:"model,omitempty"`
	// Harness that runs Model, resolved from the model by the remediation
	// spawner (the model's provider decides which agent-runner image and
	// credential the Job uses). Empty until resolution.
	// +optional
	Harness string `json:"harness,omitempty"`
	// MaxTurns granted to the run.
	// +optional
	// +kubebuilder:validation:Minimum=0
	MaxTurns int32 `json:"maxTurns,omitempty"`
	// TokenBudget granted to the run (output tokens; the runner kill switch).
	// +optional
	// +kubebuilder:validation:Minimum=0
	TokenBudget int64 `json:"tokenBudget,omitempty"`
	// Estimate the investigation made for this run, recorded alongside the
	// grant so the two can be compared after the fact.
	// +optional
	Estimate *AgentEstimate `json:"estimate,omitempty"`
}

// UsageSummary is one agent run's token and cost accounting. Zeroes mean the
// harness did not report the figure.
type UsageSummary struct {
	// InputTokens consumed.
	// +optional
	InputTokens int64 `json:"inputTokens,omitempty"`
	// OutputTokens produced.
	// +optional
	OutputTokens int64 `json:"outputTokens,omitempty"`
	// CacheReadTokens read from prompt cache.
	// +optional
	CacheReadTokens int64 `json:"cacheReadTokens,omitempty"`
	// CacheCreationTokens written to prompt cache.
	// +optional
	CacheCreationTokens int64 `json:"cacheCreationTokens,omitempty"`
	// CostUSD is the harness-reported cost as a decimal string (structural
	// schemas forbid floats).
	// +optional
	// +kubebuilder:validation:Pattern=`^[0-9]+(\.[0-9]{1,6})?$`
	CostUSD string `json:"costUSD,omitempty"`
}

// StageResult records how one agent stage ran, mirroring the agent envelope's
// stage block losslessly (sessionID is never truncated).
type StageResult struct {
	// Outcome is the envelope outcome vocabulary (ok, runtime_error, timeout,
	// budget_exceeded, report_missing, report_invalid, commit_failed,
	// changeset_too_large) plus "aborted" for a run killed with no envelope,
	// "archive_failed" for a run whose required archive could not be
	// written, and "prepare_failed" for a run whose agent never started (the
	// Job's prepare step could not fetch the repository artifact, or the
	// Repository stalled before launch).
	Outcome string `json:"outcome"`
	// Harness that executed the stage.
	// +optional
	Harness string `json:"harness,omitempty"`
	// Model the stage ran on.
	// +optional
	Model string `json:"model,omitempty"`
	// SessionID of the harness session.
	// +optional
	SessionID string `json:"sessionID,omitempty"`
	// NumTurns the agent took.
	// +optional
	NumTurns int32 `json:"numTurns,omitempty"`
	// Usage accounting for the stage.
	// +optional
	Usage UsageSummary `json:"usage,omitempty"`
	// StartedAt is when the stage began.
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`
	// FinishedAt is when the stage ended.
	// +optional
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`
	// ElapsedMilliseconds is the stage's wall-clock duration.
	// +optional
	ElapsedMilliseconds int64 `json:"elapsedMilliseconds,omitempty"`
	// Detail explains a non-ok outcome for humans.
	// +optional
	// +kubebuilder:validation:MaxLength=4096
	Detail string `json:"detail,omitempty"`
	// Transcript points at the conversation this stage produced. The turns
	// themselves are far too large for a status subresource, so they live in
	// a ConfigMap owned by this run. This field records where to find them and
	// enough of a summary to render without fetching them.
	// +optional
	Transcript *TranscriptRef `json:"transcript,omitempty"`
	// Archive locates this run's long-term record in the operator's object
	// store, when archival is configured and the upload succeeded.
	// +optional
	Archive *ArchiveRef `json:"archive,omitempty"`
}

// TranscriptRef locates one agent run's captured conversation. Exactly one of
// Name and Object is set.
//
// Without archival the turns live in a ConfigMap owned by the run that
// produced it, which is in turn owned by its Finding: deleting the Finding on
// TTL cascades to both, so a transcript is kept for as long as the finding it
// explains. With archival the full, uncompacted transcript is an object in
// the run's archive (StageResult.Archive) and outlives the finding.
type TranscriptRef struct {
	// Name of the ConfigMap holding the turns, in the run's own namespace.
	// +optional
	Name string `json:"name,omitempty"`
	// Object names the archive object holding the turns (one of
	// ArchiveRef.Objects), when the transcript was archived.
	// +optional
	Object string `json:"object,omitempty"`
	// Turns is how many the transcript holds.
	// +optional
	Turns int32 `json:"turns,omitempty"`
	// Truncated reports that recording bounds cut the conversation short, so
	// readers know the record is partial rather than complete.
	// +optional
	Truncated bool `json:"truncated,omitempty"`
}

// ArchiveProvider names an object-store backend.
// +kubebuilder:validation:Enum=s3;gcs
type ArchiveProvider string

// Archive providers.
const (
	ArchiveProviderS3  ArchiveProvider = "s3"
	ArchiveProviderGCS ArchiveProvider = "gcs"
)

// Archive object names: the files one run's prefix holds.
const (
	// ArchiveObjectTranscript is the full streamed conversation, gzipped JSONL.
	ArchiveObjectTranscript = "transcript.jsonl.gz"
	// ArchiveObjectReport is the full raw report, frontmatter included.
	ArchiveObjectReport = "report.md"
	// ArchiveObjectPatch is the remediation as `git format-patch --binary`.
	ArchiveObjectPatch = "patch.mbox"
	// ArchiveObjectChangeset is the exact changeset patchy pushed, gzipped JSON.
	ArchiveObjectChangeset = "changeset.json.gz"
	// ArchiveObjectManifest describes the run and digests every other
	// object. It is written last, so its presence means the set is complete.
	ArchiveObjectManifest = "manifest.json"
	// ArchiveObjectPush links a remediation's archive to the branch, commit
	// and pull request it produced. Written after the push.
	ArchiveObjectPush = "push.json"
)

// ArchiveRef locates one agent run's immutable record in an S3 or GCS bucket.
// Patchy writes each object once and never deletes one; how long they are
// kept is the bucket's retention policy, not patchy's.
type ArchiveRef struct {
	// Provider is the object store: s3 or gcs.
	Provider ArchiveProvider `json:"provider"`
	// Bucket holding the objects.
	Bucket string `json:"bucket"`
	// Region of an S3 bucket.
	// +optional
	Region string `json:"region,omitempty"`
	// Endpoint overrides the service endpoint (S3-compatible stores).
	// +optional
	Endpoint string `json:"endpoint,omitempty"`
	// Prefix is the run's key prefix; every object key starts with it.
	Prefix string `json:"prefix"`
	// Objects written for the run, the manifest last.
	// +optional
	// +listType=atomic
	Objects []ArchiveObject `json:"objects,omitempty"`
	// ArchivedAt is when the manifest was written.
	ArchivedAt metav1.Time `json:"archivedAt"`
}

// Object finds an archived object by name.
func (a *ArchiveRef) Object(name string) (ArchiveObject, bool) {
	if a == nil {
		return ArchiveObject{}, false
	}
	for _, o := range a.Objects {
		if o.Name == name {
			return o, true
		}
	}
	return ArchiveObject{}, false
}

// ArchiveObject is one archived file.
type ArchiveObject struct {
	// Name of the object within the run (e.g. transcript.jsonl.gz).
	Name string `json:"name"`
	// Key is the full object key in the bucket.
	Key string `json:"key"`
	// SHA256 is the hex digest of the stored bytes.
	SHA256 string `json:"sha256"`
	// Size of the stored bytes.
	Size int64 `json:"size"`
}

// ConfidencePattern validates a confidence decimal string in [0, 1] with up
// to four fractional digits.
const ConfidencePattern = `^(0(\.[0-9]{1,4})?|1(\.0{1,4})?)$`
