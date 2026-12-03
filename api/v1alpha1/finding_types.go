// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// RepositoryType identifies the forge family a repository lives on.
// +kubebuilder:validation:Enum=github
type RepositoryType string

// Repository types.
const (
	RepositoryTypeGitHub RepositoryType = "github"
)

// FindingRepository locates the repository a finding belongs to. It is nil
// until a repository is identified: scanner sources name one at ingest, while
// a cloud finding arrives repo-less and may have one resolved later by a
// context enhancer (from the cloud resource's ownership labels). A finding
// still repo-less when the investigation gate runs can never reach the
// Queued/Remediating phases, because there is no tree to work in.
type FindingRepository struct {
	// Type of forge the repository lives on.
	Type RepositoryType `json:"type"`
	// URL is the normalized https URL of the repository.
	// +kubebuilder:validation:MinLength=1
	URL string `json:"url"`
	// Name is the human form ("owner/repo"), for display.
	// +optional
	Name string `json:"name,omitempty"`
	// DefaultBranch of the repository at ingest time.
	// +optional
	DefaultBranch string `json:"defaultBranch,omitempty"`
}

// CloudProvider identifies the cloud platform a resource lives on.
// +kubebuilder:validation:Enum=google;aws;azure
type CloudProvider string

// Cloud providers.
const (
	// CloudProviderGoogle is Google Cloud.
	CloudProviderGoogle CloudProvider = "google"
	// CloudProviderAWS is Amazon Web Services.
	CloudProviderAWS CloudProvider = "aws"
	// CloudProviderAzure is Microsoft Azure.
	CloudProviderAzure CloudProvider = "azure"
)

// FindingCloudResource identifies the cloud resource a finding was raised
// against, for findings about infrastructure rather than repository code. It
// is what lets a context enhancer resolve a repository the scanner could not
// name: the enhancer looks the resource up with the cloud provider's own API
// and reads the ownership labels off it.
type FindingCloudResource struct {
	// Provider is the cloud platform the resource lives on.
	Provider CloudProvider `json:"provider"`
	// Name is the provider's canonical, unique resource identifier, such as
	// an SCC resourceName (e.g.
	// "//storage.googleapis.com/projects/p/buckets/b"). It is the
	// accumulation scope for cloud findings, in place of the repository URL.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// Type is the provider's resource type, e.g. "google.cloud.storage.Bucket".
	// +optional
	Type string `json:"type,omitempty"`
	// Project is the enclosing project, subscription, or account id.
	// +optional
	Project string `json:"project,omitempty"`
	// Location is the region or zone, when the provider reports one.
	// +optional
	Location string `json:"location,omitempty"`
	// DisplayName is the resource's human-facing name.
	// +optional
	DisplayName string `json:"displayName,omitempty"`
}

// FindingCategory classifies what kind of problem a finding is, where that
// changes how the pipeline treats it. Empty is the default: a code or
// configuration flaw that an automated fix can resolve.
// +kubebuilder:validation:Enum=secret
type FindingCategory string

// Finding categories.
const (
	// FindingCategorySecret is a leaked credential. Its real fix is rotating
	// or revoking the credential, which patchy cannot do, so a remediate
	// verdict always waits for human approval and only ever cleans the
	// literal out of the code; and an "ignore" below the confidence
	// threshold is handed off rather than dismissed.
	FindingCategorySecret FindingCategory = "secret"
)

// DismissReason is the investigation's reason for an "ignore" verdict, in
// the vocabulary the write-back hands the originating tool.
// +kubebuilder:validation:Enum=false_positive;used_in_tests;wont_fix
type DismissReason string

// Dismiss reasons.
const (
	DismissFalsePositive DismissReason = "false_positive"
	DismissUsedInTests   DismissReason = "used_in_tests"
	DismissWontFix       DismissReason = "wont_fix"
)

// Location is one source location an alert points at.
type Location struct {
	// Path of the file, repo-relative.
	Path string `json:"path"`
	// StartLine of the flagged region (1-based).
	// +optional
	StartLine int32 `json:"startLine,omitempty"`
	// EndLine of the flagged region.
	// +optional
	EndLine int32 `json:"endLine,omitempty"`
	// StartColumn of the flagged region (1-based), when the tool reports one.
	// +optional
	StartColumn int32 `json:"startColumn,omitempty"`
	// EndColumn of the flagged region, when the tool reports one.
	// +optional
	EndColumn int32 `json:"endColumn,omitempty"`
	// Snippet is the flagged source excerpt.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	Snippet string `json:"snippet,omitempty"`
}

// Alert is one scanner alert folded into the finding during accumulation.
// IDs are strings: GHAS alert numbers render as decimal, and other scanners
// use opaque identifiers.
type Alert struct {
	// ID of the alert in the source system.
	// +kubebuilder:validation:MinLength=1
	ID string `json:"id"`
	// Source is the source handler that produced this alert, denormalized
	// from the finding at ingest. Accumulation keys on source, so today every
	// alert on a finding shares spec.source and this field is redundant.
	// However, duplicate-of merges fold one finding into another, and the
	// verdict write-back must hand each source only its own alerts. Recording
	// provenance is more reliable than inferring it from the shape of an id.
	// Empty on alerts written before this field existed; readers fall back to
	// spec.source.
	// +optional
	Source string `json:"source,omitempty"`
	// URL of the alert in the source system.
	// +optional
	URL string `json:"url,omitempty"`
	// Locations the alert points at.
	// +optional
	// +kubebuilder:validation:MaxItems=8
	Locations []Location `json:"locations,omitempty"`
}

// RelationshipType classifies an edge between two findings.
// +kubebuilder:validation:Enum=duplicate-of;successor-of;related-to
type RelationshipType string

// Finding relationships.
const (
	// RelationshipDuplicateOf: From was merged into To and deleted.
	RelationshipDuplicateOf RelationshipType = "duplicate-of"
	// RelationshipSuccessorOf: From is the next accumulation generation of To.
	RelationshipSuccessorOf RelationshipType = "successor-of"
	// RelationshipRelatedTo is a free-form association (human- or
	// machine-written).
	RelationshipRelatedTo RelationshipType = "related-to"
)

// RelatedFinding is a directed edge between two findings, stored identically
// on both endpoints (one of from/to is the holder's own name). Names may
// dangle after the other endpoint's TTL deletion, and consumers tolerate
// that.
type RelatedFinding struct {
	// From is the edge's source Finding name.
	From string `json:"from"`
	// To is the edge's target Finding name.
	To string `json:"to"`
	// Relationship classifies the edge.
	Relationship RelationshipType `json:"relationship"`
}

// Approval records a human /approve on the tracking item.
type Approval struct {
	// By is the approving login.
	By string `json:"by"`
	// At is when the approval was received.
	At metav1.Time `json:"at"`
	// Note is optional free text following the approve command.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	Note string `json:"note,omitempty"`
}

// ActionRequest records who requested a human action (retry, expedite) and
// when. Freshness against status timestamps decides whether the request is
// still actionable. The consuming controller never clears spec.
type ActionRequest struct {
	// By is the requesting login.
	By string `json:"by"`
	// At is when the request was received.
	At metav1.Time `json:"at"`
}

// RecheckRequest asks patchy to look for a handed-off finding's repository
// again (human-written). Like ActionRequest, freshness against
// status.completedAt decides whether it is still actionable, and the
// consuming controller never clears spec.
type RecheckRequest struct {
	// By is the requesting login.
	By string `json:"by"`
	// At is when the request was received.
	At metav1.Time `json:"at"`
	// Repository, when set, is the repository a human identified for the
	// finding. context-controller writes it onto spec.repository before
	// re-running the enhancer chain, so it takes precedence over anything an
	// enhancer resolves. The Forge resolution in the investigation gate is
	// what checks that patchy can actually reach it.
	// +optional
	Repository *FindingRepository `json:"repository,omitempty"`
}

// FindingSpec is the finding to triage. integration-controller writes it at
// ingest and during accumulation; humans may set suspend and add related-to
// edges. The one other writer is context-controller, which sets repository
// once when a cloud finding arrived without one, from an enhancer or from a
// human's spec.recheck (see that field).
type FindingSpec struct {
	// IntegrationRef names the Integration that ingested this finding.
	IntegrationRef LocalObjectReference `json:"integrationRef"`
	// TrackingRef names the Integration that projects this finding to its
	// tracking system, denormalized at creation (stable if the ingesting
	// integration later retargets).
	// +optional
	TrackingRef *LocalObjectReference `json:"trackingRef,omitempty"`
	// Source is the source handler ID (e.g. github-code-scanning).
	// +kubebuilder:validation:MinLength=1
	Source string `json:"source"`
	// Category classifies the finding where that changes its routing (a
	// leaked secret). Empty is an ordinary code or configuration flaw.
	// Written at ingest and never again.
	// +optional
	Category FindingCategory `json:"category,omitempty"`
	// Repository the finding belongs to; nil when none has been identified.
	// integration-controller sets it at ingest for sources that name a
	// repository. For a cloud finding it starts nil and context-controller
	// may set it, from an enhancer or from spec.recheck.repository. It is set
	// once and never overwritten, because three things
	// depend on that: the rollup ledger re-derives its scope key at reversal
	// time, the investigation gate's Repository artifact has an immutable
	// spec.url with no update path, and the agent Jobs snapshot the repo in an
	// annotation. A mutable value would desynchronize all three silently.
	// +optional
	Repository *FindingRepository `json:"repository,omitempty"`
	// CloudResource identifies the cloud resource this finding was raised
	// against, for findings about infrastructure rather than repository code.
	// Written at ingest and never again; it is what an enhancer resolves
	// repository from.
	// +optional
	CloudResource *FindingCloudResource `json:"cloudResource,omitempty"`
	// Advisories identify the vulnerability, most authoritative first
	// (GHSA > CVE > CWE); [0] is the accumulation key.
	// +kubebuilder:validation:MinItems=1
	Advisories []string `json:"advisories"`
	// RuleID is the scanner rule that fired.
	// +optional
	RuleID string `json:"ruleID,omitempty"`
	// Title is the human summary line.
	// +optional
	Title string `json:"title,omitempty"`
	// Description is the scanner's full description, truncated at ingest.
	// +optional
	// +kubebuilder:validation:MaxLength=65536
	Description string `json:"description,omitempty"`
	// Severity assigned by the scanner.
	// +optional
	Severity Level `json:"severity,omitempty"`
	// Alerts folded into this finding during accumulation.
	// +optional
	// +kubebuilder:validation:MaxItems=64
	Alerts []Alert `json:"alerts,omitempty"`
	// OverflowAlerts counts alerts dropped past the cap (total observed =
	// len(alerts) + overflowAlerts).
	// +optional
	OverflowAlerts int32 `json:"overflowAlerts,omitempty"`
	// Related is the finding's relationship edges.
	// +optional
	// +kubebuilder:validation:MaxItems=32
	Related []RelatedFinding `json:"related,omitempty"`
	// Suspend pauses pipeline progress for this finding (human-written).
	// +optional
	Suspend bool `json:"suspend,omitempty"`
	// Approval is the recorded human /approve, written by
	// integration-controller from the tracking system's comment webhook.
	// +optional
	Approval *Approval `json:"approval,omitempty"`
	// Retry requests recovery of a Failed finding back to the state it
	// failed from (human-written). Actionable while newer than
	// status.completedAt; the phase-owning controller consumes it by
	// performing the transition.
	// +optional
	Retry *ActionRequest `json:"retry,omitempty"`
	// Expedite marks the finding urgent for its whole lifetime
	// (human-written): the investigation gate skips the accumulation window
	// and minimum age, and both schedulers rank the finding's runs ahead of
	// all non-expedited work.
	// +optional
	Expedite *ActionRequest `json:"expedite,omitempty"`
	// Recheck asks context-controller to look for the repository of a
	// finding handed off because none was identified (human-written): it
	// re-runs the enhancer chain, optionally pinning spec.recheck.repository
	// first, and returns the finding to Enhanced for the investigation gate.
	// Actionable while newer than status.completedAt.
	// +optional
	Recheck *RecheckRequest `json:"recheck,omitempty"`
}

// PhaseTime records when the finding entered a phase (append-only).
type PhaseTime struct {
	// Phase entered.
	Phase Phase `json:"phase"`
	// At is the entry time.
	At metav1.Time `json:"at"`
}

// TrackingStatus links the finding to its projected tracking item.
type TrackingStatus struct {
	// Integration that owns the projection.
	Integration string `json:"integration"`
	// IssueNumber of the tracking item.
	// +optional
	IssueNumber int64 `json:"issueNumber,omitempty"`
	// URL of the tracking item.
	// +optional
	URL string `json:"url,omitempty"`
	// State of the tracking item (open/closed).
	// +optional
	State string `json:"state,omitempty"`
}

// Enrichment is one enhancer's contribution, written by context-controller
// and projected as a tracking comment by integration-controller.
type Enrichment struct {
	// Enhancer is the enhancer ID.
	Enhancer string `json:"enhancer"`
	// Owners are code-owner logins the enhancer identified, in preference
	// order.
	// +optional
	Owners []string `json:"owners,omitempty"`
	// Attributes are the enhancer's semi-structured facts (system,
	// environment, tier), projected as tracking labels.
	// +optional
	Attributes map[string]string `json:"attributes,omitempty"`
	// Markdown is arbitrary enhancer content, projected as a sticky tracking
	// comment.
	// +optional
	// +kubebuilder:validation:MaxLength=16384
	Markdown string `json:"markdown,omitempty"`
	// AppliedAt is when the enrichment was recorded.
	AppliedAt metav1.Time `json:"appliedAt"`
}

// InvestigationSummary mirrors the latest Investigation child onto the
// Finding so the UI list view needs only a Finding watch. Reports and
// per-dimension summaries live on the child only.
type InvestigationSummary struct {
	// Name of the Investigation child.
	Name string `json:"name"`
	// Attempt ordinal.
	Attempt int32 `json:"attempt"`
	// Outcome of the stage (envelope vocabulary).
	// +optional
	Outcome string `json:"outcome,omitempty"`
	// Recommendation verdict.
	// +optional
	Recommendation Recommendation `json:"recommendation,omitempty"`
	// DismissReason is the investigation's reason for an "ignore", which the
	// write-back hands the originating tool. Empty means false positive.
	// +optional
	DismissReason DismissReason `json:"dismissReason,omitempty"`
	// Confidence decimal string in [0, 1].
	// +optional
	// +kubebuilder:validation:Pattern=`^(0(\.[0-9]{1,4})?|1(\.0{1,4})?)$`
	Confidence string `json:"confidence,omitempty"`
	// Exploitability rating.
	// +optional
	Exploitability Rating `json:"exploitability,omitempty"`
	// Likelihood rating.
	// +optional
	Likelihood Rating `json:"likelihood,omitempty"`
	// Impact rating.
	// +optional
	Impact Rating `json:"impact,omitempty"`
	// AwaitApproval marks an approval hold; HoldReasons says why.
	// +optional
	AwaitApproval bool `json:"awaitApproval,omitempty"`
	// HoldReasons enumerates every reason the hold fired.
	// +optional
	// +listType=set
	HoldReasons []HoldReason `json:"holdReasons,omitempty"`
	// Estimate the investigation made for the remediation, mirrored here so
	// the approving human can see what they are authorizing.
	// +optional
	Estimate *AgentEstimate `json:"estimate,omitempty"`
	// CompletedAt is when the investigation finished.
	// +optional
	CompletedAt *metav1.Time `json:"completedAt,omitempty"`
}

// RemediationSummary mirrors the latest Remediation child onto the Finding.
type RemediationSummary struct {
	// Name of the Remediation child.
	Name string `json:"name"`
	// Attempt ordinal.
	Attempt int32 `json:"attempt"`
	// Outcome of the stage (envelope vocabulary).
	// +optional
	Outcome string `json:"outcome,omitempty"`
	// Success reports whether the agent produced a fix.
	// +optional
	Success bool `json:"success,omitempty"`
	// Branch carrying the fix.
	// +optional
	Branch string `json:"branch,omitempty"`
	// CompletedAt is when the remediation finished.
	// +optional
	CompletedAt *metav1.Time `json:"completedAt,omitempty"`
}

// PullRequestStatus is the lifecycle of the remediation pull request.
// remediation-controller writes number/url at open; integration-controller
// owns state/mergedAt from PR webhooks.
type PullRequestStatus struct {
	// Number of the pull request.
	Number int64 `json:"number"`
	// URL of the pull request.
	// +optional
	URL string `json:"url,omitempty"`
	// State of the pull request.
	// +optional
	// +kubebuilder:validation:Enum=open;merged;closed
	State string `json:"state,omitempty"`
	// MergedAt is when the pull request merged.
	// +optional
	MergedAt *metav1.Time `json:"mergedAt,omitempty"`
}

// AttemptCounts tallies agent runs per stage.
type AttemptCounts struct {
	// Investigation attempts so far.
	// +optional
	Investigation int32 `json:"investigation,omitempty"`
	// Remediation attempts so far.
	// +optional
	Remediation int32 `json:"remediation,omitempty"`
}

// ActiveRun points at the child currently holding the run lease (the lease
// itself is the deterministic child-CR create).
type ActiveRun struct {
	// Kind of the active run.
	Kind RunKind `json:"kind"`
	// Name of the active child.
	Name string `json:"name"`
}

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

// FindingStatus is the finding's observed state. Field writers are noted per
// field; every field has exactly one writer component.
type FindingStatus struct {
	// Phase of the lifecycle (see transitions.go for edges and writers).
	// +optional
	Phase Phase `json:"phase,omitempty"`
	// PhaseTimes is the append-only phase entry log.
	// +optional
	PhaseTimes []PhaseTime `json:"phaseTimes,omitempty"`
	// Conditions of the finding.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	// ObservedGeneration is the last spec generation acted on.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// FirstObservedAt is when the first alert arrived (integration).
	// +optional
	FirstObservedAt *metav1.Time `json:"firstObservedAt,omitempty"`
	// AccumulateUntil closes the accumulation window (integration).
	// +optional
	AccumulateUntil *metav1.Time `json:"accumulateUntil,omitempty"`
	// Tracking links the projected tracking item (integration).
	// +optional
	Tracking *TrackingStatus `json:"tracking,omitempty"`
	// RateLimit is set while the finding's tracking issue or alert
	// write-back waits for a GitHub rate limit, and cleared once a
	// projection pass gets through (integration).
	// +optional
	RateLimit *RateLimitHold `json:"rateLimit,omitempty"`
	// ForgeErrors records the finding's forge operations that keep failing,
	// one entry per operation, each written by the component that owns the
	// operation: the tracking issue and alert write-back (integration),
	// fetching the repository (investigation, mirrored from the Repository)
	// and pushing the fix or opening its pull request (remediation,
	// mirrored from the Remediation). An entry is removed once its
	// operation succeeds. While any has stalled the finding carries
	// Stalled=True and keeps its phase until a human retry.
	// +optional
	// +listType=map
	// +listMapKey=operation
	// +kubebuilder:validation:MaxItems=8
	ForgeErrors []ForgeError `json:"forgeErrors,omitempty"`
	// Owners are the humans responsible for the finding (context).
	// +optional
	Owners []string `json:"owners,omitempty"`
	// Enrichments are the enhancer contributions (context).
	// +optional
	// +kubebuilder:validation:MaxItems=8
	Enrichments []Enrichment `json:"enrichments,omitempty"`
	// Priority is the scheduling priority derived from investigation results
	// (investigation). The remediation queue sorts on it.
	// +optional
	Priority Level `json:"priority,omitempty"`
	// Investigation summarizes the latest Investigation child (investigation).
	// +optional
	Investigation *InvestigationSummary `json:"investigation,omitempty"`
	// Remediation summarizes the latest Remediation child (remediation).
	// +optional
	Remediation *RemediationSummary `json:"remediation,omitempty"`
	// PullRequest is the remediation PR (remediation opens; integration owns
	// state/mergedAt).
	// +optional
	PullRequest *PullRequestStatus `json:"pullRequest,omitempty"`
	// Attempts tallies agent runs (respective controllers).
	// +optional
	Attempts AttemptCounts `json:"attempts,omitempty"`
	// ActiveRun points at the child currently running (respective
	// controllers).
	// +optional
	ActiveRun *ActiveRun `json:"activeRun,omitempty"`
	// Forge names the resolved Forge, for observability.
	// +optional
	Forge *LocalObjectReference `json:"forge,omitempty"`
	// LastFailureReason explains the most recent failed edge.
	// +optional
	// +kubebuilder:validation:MaxLength=4096
	LastFailureReason string `json:"lastFailureReason,omitempty"`
	// CompletedAt is set on terminal-phase entry and cleared on revival; the
	// TTL contract is completedAt + TTL.
	// +optional
	CompletedAt *metav1.Time `json:"completedAt,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=fnd,categories=patchy
// +kubebuilder:printcolumn:name="Repo",type=string,JSONPath=`.spec.repository.name`
// +kubebuilder:printcolumn:name="Severity",type=string,JSONPath=`.spec.severity`
// +kubebuilder:printcolumn:name="Priority",type=string,JSONPath=`.status.priority`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Verdict",type=string,JSONPath=`.status.investigation.recommendation`
// +kubebuilder:printcolumn:name="Issue",type=string,JSONPath=`.status.tracking.url`,priority=1
// +kubebuilder:printcolumn:name="PR",type=string,JSONPath=`.status.pullRequest.url`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Finding is the authoritative state machine for one security finding. The
// tracking item (e.g. a GitHub issue) is a one-way human-facing projection of
// this resource.
type Finding struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec FindingSpec `json:"spec"`
	// +optional
	Status FindingStatus `json:"status,omitempty"`
}

// AlertsBySource groups the finding's alerts by the source that produced
// them, so the verdict write-back can hand each source only its own. Alerts
// predating Alert.Source fall back to spec.source, which was accurate while
// accumulation was the sole way alerts arrived.
//
// The result is keyed by source id; an alert whose source cannot be
// determined at all is dropped rather than guessed at, since dismissing an
// alert against the wrong tool is worse than not dismissing it.
func (f *Finding) AlertsBySource() map[string][]Alert {
	if len(f.Spec.Alerts) == 0 {
		return nil
	}
	out := make(map[string][]Alert)
	for _, a := range f.Spec.Alerts {
		src := a.Source
		if src == "" {
			src = f.Spec.Source
		}
		if src == "" {
			continue
		}
		out[src] = append(out[src], a)
	}
	return out
}

// +kubebuilder:object:root=true

// FindingList contains a list of Finding.
type FindingList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Finding `json:"items"`
}

// IsSecret reports whether the finding is a leaked credential.
func (f *Finding) IsSecret() bool { return f.Spec.Category == FindingCategorySecret }
