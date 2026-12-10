// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package v1alpha1

// Condition types. Every kind carries Ready; the rest are noted per kind.
const (
	// ConditionReady is the summary condition on every kind.
	ConditionReady = "Ready"
	// ConditionStalled marks an object that cannot progress without operator
	// action: an oversized artifact, or a forge operation patchy has stopped
	// retrying (on a Finding or Repository, the reason is the forge error
	// reason, and a human retry on the Finding resumes it).
	ConditionStalled = "Stalled"
	// ConditionAccumulationComplete marks a Finding whose 1-hour accumulation
	// window has closed. Accumulation is a condition rather than a phase
	// because alerts fold in while enhancement runs.
	ConditionAccumulationComplete = "AccumulationComplete"
	// ConditionContextEnhanced marks a Finding whose enhancer chain ran.
	ConditionContextEnhanced = "ContextEnhanced"
	// ConditionInvestigated marks a Finding with a completed investigation;
	// the reason carries the recommendation.
	ConditionInvestigated = "Investigated"
	// ConditionApproved marks a Finding whose spec.approval was accepted.
	ConditionApproved = "Approved"
	// ConditionRetried marks a Finding whose spec.retry was consumed: a
	// human recovered it from Failed. The message carries the requester.
	ConditionRetried = "Retried"
	// ConditionRechecked marks a Finding whose spec.recheck was consumed: a
	// human sent a handed-off finding back to have its repository looked for
	// again. The message carries the requester and any repository they
	// named.
	ConditionRechecked = "Rechecked"
	// ConditionForgeResolved reports whether the Finding's repository resolved
	// to exactly one Forge (False reasons: NoRepository, NoForgeMatch,
	// Ambiguous). Parked findings are re-queued when Forges change.
	ConditionForgeResolved = "ForgeResolved"
	// ConditionComplete marks a finished Investigation/Remediation (reason:
	// the stage outcome), a settled EvaluationUnit (reason: Complete or the
	// unit failure reason), or a settled Evaluation (reason: Complete/Failed).
	ConditionComplete = "Complete"
	// ConditionArchived reports, on an Investigation or Remediation, whether
	// the run reached the long-term archive. Set only when archival is
	// configured (reasons: Archived, ArchiveFailed).
	ConditionArchived = "Archived"
	// ConditionUserAuthorizationReady reports, on a github Integration with
	// spec.github.userAuthorization, whether the "Connect GitHub" link can
	// work: an App credential with its OAuth client secret, and (where the
	// App can be asked) a client ID that matches the App.
	ConditionUserAuthorizationReady = "UserAuthorizationReady"
	// ConditionUnitsCreated marks an Evaluation whose child EvaluationUnits
	// all exist.
	ConditionUnitsCreated = "UnitsCreated"
	// ConditionSuspended reports, on the Pipeline, whether patchy is
	// suspended as a whole (reasons: Suspended, Resumed).
	ConditionSuspended = "Suspended"
	// ConditionResultHeld marks an Investigation or Remediation whose
	// finished run was collected while the pipeline was suspended. Its
	// verdict is kept and applied on resume (reason: PipelineSuspended).
	ConditionResultHeld = "ResultHeld"

	// Per-scope rollup markers. A scope's finalizer is removed only when its
	// condition is True and deletion is underway. The remaining finalizers
	// show which scopes still owe aggregation.
	ConditionRolledUpTotal      = "RolledUpTotal"
	ConditionRolledUpRepository = "RolledUpRepository"
	ConditionRolledUpHarness    = "RolledUpHarness"
	ConditionRolledUpModel      = "RolledUpModel"
)

// Condition reasons.
const (
	// ReasonNoRepository: the finding has no repository (e.g. a cloud
	// finding), so there is nothing to resolve a Forge against.
	ReasonNoRepository = "NoRepository"
	// ReasonNoForgeMatch: no Forge's filters matched the repository.
	ReasonNoForgeMatch = "NoForgeMatch"
	// ReasonAmbiguous: more than one Forge matched with equal specificity.
	// This is an operator configuration error.
	ReasonAmbiguous = "Ambiguous"
	// ReasonRepositoryUnresolved: a cloud finding's repository lookup failed
	// in a way worth retrying, so the enhancer chain is holding the finding
	// at Opened rather than advancing it without a repository. Bounded by the
	// accumulation window; past that the finding advances regardless.
	ReasonRepositoryUnresolved = "RepositoryUnresolved"
	// ReasonPipelineSuspended: the step waits because the namespace's
	// Pipeline is suspended. It is also the Pipeline's Suspended reason and
	// the reason of the Event recorded when it is suspended.
	ReasonPipelineSuspended = "PipelineSuspended"
	// ReasonPipelineResumed: the Pipeline's suspension was lifted (its
	// Suspended reason when False, and the Event recorded on resume).
	ReasonPipelineResumed = "PipelineResumed"
	// ReasonArchived: every object of the run is in the archive.
	ReasonArchived = "Archived"
	// ReasonArchiveFailed: the archive could not be written within the
	// retry window. Fail-open runs carry on with a ConfigMap transcript;
	// required-archive runs fail with outcome archive_failed.
	ReasonArchiveFailed = "ArchiveFailed"
	// ReasonRateLimited is the reason of the event recorded on a Finding or
	// Remediation whose next GitHub request waits for a rate limit (GitHub's,
	// or the controller's own pacing of the requests that create content).
	// status.rateLimit carries the same wait.
	ReasonRateLimited = "RateLimited"
	// ReasonForgeError is the reason of the Warning event recorded when a
	// forge request fails for a reason other than a rate limit: on each
	// failure while patchy retries it, and when it stalls for a human retry.
	// status.forgeError (forgeErrors on a Finding) carries the same failure.
	ReasonForgeError = "ForgeError"
)
