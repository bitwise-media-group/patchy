// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// IntegrationProvider identifies the external system an Integration talks to.
// +kubebuilder:validation:Enum=github;google-cloud;wiz;aws;azure;generic
type IntegrationProvider string

// Integration providers.
const (
	IntegrationProviderGitHub      IntegrationProvider = "github"
	IntegrationProviderGoogleCloud IntegrationProvider = "google-cloud"
	IntegrationProviderWiz         IntegrationProvider = "wiz"
	IntegrationProviderAWS         IntegrationProvider = "aws"
	IntegrationProviderAzure       IntegrationProvider = "azure"
	IntegrationProviderGeneric     IntegrationProvider = "generic"
)

// GitHubIssues configures the tracking projection: findings are projected as
// GitHub issues, and the human signals on those issues (/approve comments,
// issue close/reopen, pull-request merge) flow back into Finding state.
type GitHubIssues struct {
	// Enabled turns the issues capability on.
	Enabled bool `json:"enabled"`
	// ApproveComment is the comment command that approves a held remediation.
	// +optional
	// +kubebuilder:default="/approve"
	ApproveComment string `json:"approveComment,omitempty"`
	// FallbackRepository ("owner/repo") receives the tracking issues of
	// findings that have no repository of their own, such as cloud findings
	// whose resource carries no ownership labels. Without it those findings
	// are visible only through kubectl and the status page. They still cannot
	// be remediated, because the issue is only for humans and has no work
	// tree.
	// +optional
	FallbackRepository string `json:"fallbackRepository,omitempty"`
}

// GitHubCodeScanningAlerts configures scanner ingestion from GitHub code
// scanning (GHAS/CodeQL) webhooks, including alert dismissal on an "ignore"
// verdict.
type GitHubCodeScanningAlerts struct {
	// Enabled turns the code-scanning capability on.
	Enabled bool `json:"enabled"`
}

// GitHubSecretScanningAlerts configures ingestion from GitHub secret
// scanning webhooks: leaked credentials, investigated for whether they are
// live, with alert resolution on a confident "ignore" verdict. A cleanup pull
// request is only ever opened after human approval, because the real fix
// (rotating the credential) is something patchy cannot do.
type GitHubSecretScanningAlerts struct {
	// Enabled turns the secret-scanning capability on.
	Enabled bool `json:"enabled"`
}

// GitHubRedelivery configures the failed-delivery sweep: on every
// reconcile interval the controller lists the App webhook's recent
// deliveries and asks GitHub to redeliver those that never got a 2xx. These
// are deliveries missed while the receiver was down or its queue was full.
// GitHub does not retry failed deliveries on its own; without the sweep
// they sit in the 30-day delivery log until redelivered by hand.
type GitHubRedelivery struct {
	// Enabled turns the sweep on. It requires App credentials: the delivery
	// log is App-scoped, so a PAT integration cannot sweep.
	Enabled bool `json:"enabled"`
	// Lookback bounds how far back each sweep scans the delivery log.
	// GitHub retains deliveries for 30 days.
	// +optional
	// +kubebuilder:default="24h"
	Lookback metav1.Duration `json:"lookback,omitempty"`
}

// GitHubIntegration is the github provider block: one GitHub App covering
// any combination of the capabilities.
type GitHubIntegration struct {
	// BaseURL points at a GitHub Enterprise Server host; empty means
	// github.com.
	// +optional
	BaseURL string `json:"baseURL,omitempty"`
	// Proxy routes this integration's GitHub traffic through an HTTP/HTTPS
	// forward proxy, overriding the process proxy environment for this
	// integration.
	// +optional
	Proxy *ProxyConfig `json:"proxy,omitempty"`
	// Issues enables the tracking projection.
	// +optional
	Issues *GitHubIssues `json:"issues,omitempty"`
	// CodeScanningAlerts enables scanner ingestion.
	// +optional
	CodeScanningAlerts *GitHubCodeScanningAlerts `json:"codeScanningAlerts,omitempty"`
	// SecretScanningAlerts enables secret-scanning ingestion.
	// +optional
	SecretScanningAlerts *GitHubSecretScanningAlerts `json:"secretScanningAlerts,omitempty"`
	// Redelivery enables the failed-delivery sweep.
	// +optional
	Redelivery *GitHubRedelivery `json:"redelivery,omitempty"`
	// UserAuthorization lets status-page users link their own GitHub
	// identity through this Integration's GitHub App (the user-to-server
	// OAuth flow), so the page can list the repositories they maintain and
	// scope the maintainer grants to them. Present means on. Only a GitHub
	// App credential supports it; the credential Secret must also carry the
	// App's OAuth client secret under "clientSecret".
	// +optional
	UserAuthorization *GitHubUserAuthorization `json:"userAuthorization,omitempty"`
}

// GitHubUserAuthorization configures the "Connect GitHub" link. The client
// ID is not secret, so it lives in spec, where the status server reads it to
// build the authorize redirect; the client secret stays in the credential
// Secret, which only the integration-controller reads.
type GitHubUserAuthorization struct {
	// ClientID is the GitHub App's OAuth client ID (shown on the App's
	// settings page, e.g. "Iv23li...").
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=100
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9._-]+$`
	ClientID string `json:"clientID"`
}

// GoogleCloudSCCMute configures muting the Security Command Center finding
// when the investigation returns an "ignore" verdict. It is the cloud
// equivalent of dismissing a code-scanning alert.
//
// RESERVED: the field is accepted and validated but not yet honoured. Muting
// needs securitycenter.findings.setMute, a Google Cloud write permission the
// integration-controller does not currently hold. The write-back interface
// (pkg/source.Resolver) is in place, so enabling it needs only one
// implementation.
type GoogleCloudSCCMute struct {
	// Enabled turns the mute-on-ignore write-back on.
	Enabled bool `json:"enabled"`
}

// GoogleCloudSCC configures ingestion of Security Command Center findings.
// SCC has no webhook: a NotificationConfig publishes findings to a Pub/Sub
// topic and a push subscription forwards them to the receiver, which
// authenticates the OIDC token Pub/Sub signs. It does not use an HMAC,
// because a push subscription cannot compute one over the body.
type GoogleCloudSCC struct {
	// Enabled turns the SCC ingestion capability on.
	Enabled bool `json:"enabled"`
	// Audience the push subscription's OIDC token must carry, as configured
	// on the subscription's oidcToken.audience.
	// +kubebuilder:validation:MinLength=1
	Audience string `json:"audience"`
	// ServiceAccount is the email address the push token must be issued for;
	// a token from any other identity is rejected.
	// +kubebuilder:validation:MinLength=1
	ServiceAccount string `json:"serviceAccount"`
	// MinSeverity drops notifications below this severity before they become
	// findings. The notification filter should do most of this work; this is
	// the backstop.
	// +optional
	// +kubebuilder:default=low
	MinSeverity Level `json:"minSeverity,omitempty"`
	// Organization is the numeric Google Cloud organization id, used to
	// compose Console links for findings that carry no externalUri.
	// +optional
	Organization string `json:"organization,omitempty"`
	// Mute configures the ignore-verdict write-back (reserved).
	// +optional
	Mute *GoogleCloudSCCMute `json:"mute,omitempty"`
}

// AssetLabelKeys overrides the resource label (or tag) names a cloud
// enhancer reads a repository identity from. Empty fields keep the defaults
// (scm-repository-org, scm-repository-name, scm-repository-provider,
// scm-repository-url).
type AssetLabelKeys struct {
	// Org label carries the repository owner/organization.
	// +optional
	Org string `json:"org,omitempty"`
	// Name label carries the repository name.
	// +optional
	Name string `json:"name,omitempty"`
	// Provider label carries the forge kind (e.g. github).
	// +optional
	Provider string `json:"provider,omitempty"`
	// URL label carries a full repository URL, overriding the parts.
	// +optional
	URL string `json:"url,omitempty"`
}

// GoogleCloudAssetInventory enables the context enhancer that resolves the
// repository (and attributes) of any finding whose cloud resource lives on
// Google Cloud, whichever source ingested it. It reads the resource's
// ownership labels from Cloud Asset Inventory. It is read-only: the
// context-controller authenticates by workload identity
// (roles/cloudasset.viewer) and holds no Secret.
type GoogleCloudAssetInventory struct {
	// Enabled turns the enhancer capability on.
	Enabled bool `json:"enabled"`
	// Scope bounds the asset search: an organization, folder, or project.
	// +kubebuilder:validation:Pattern=`^(organizations|folders|projects)/.+$`
	Scope string `json:"scope"`
	// RepositoryHost is the forge host repositories named by labels live on;
	// empty means github.com.
	// +optional
	RepositoryHost string `json:"repositoryHost,omitempty"`
	// Labels overrides the resource label names the enhancer reads.
	// +optional
	Labels *AssetLabelKeys `json:"labels,omitempty"`
}

// GoogleCloudIntegration is the google-cloud provider block. It carries no
// credential Secret: inbound findings authenticate themselves with a
// Pub/Sub-signed OIDC token, and the asset-inventory enhancer authenticates
// by workload identity. The two capabilities are independent: an integration
// may enhance findings from another source (e.g. Wiz) without ingesting from
// Security Command Center, or vice versa.
type GoogleCloudIntegration struct {
	// SecurityCommandCenter enables SCC finding ingestion.
	// +optional
	SecurityCommandCenter *GoogleCloudSCC `json:"securityCommandCenter,omitempty"`
	// CloudAssetInventory enables the ownership-label enhancer.
	// +optional
	CloudAssetInventory *GoogleCloudAssetInventory `json:"cloudAssetInventory,omitempty"`
}

// WizIssues configures ingestion of Wiz Issues (cloud misconfigurations and
// toxic combinations) delivered by a Wiz automation-rule webhook. The rule's
// action body must follow the template documented in docs/integrations/wiz.md;
// that template is the payload contract.
type WizIssues struct {
	// Enabled turns the Wiz Issues ingestion capability on.
	Enabled bool `json:"enabled"`
	// MinSeverity drops issues below this severity before they become
	// findings. Wiz INFORMATIONAL ranks below low, so the default floor
	// drops it.
	// +optional
	// +kubebuilder:default=low
	MinSeverity Level `json:"minSeverity,omitempty"`
}

// WizDefend configures ingestion of Wiz Defend threat detections, delivered
// by a Wiz automation-rule webhook using the documented body template.
type WizDefend struct {
	// Enabled turns the Wiz Defend ingestion capability on.
	Enabled bool `json:"enabled"`
	// MinSeverity drops detections below this severity before they become
	// findings.
	// +optional
	// +kubebuilder:default=low
	MinSeverity Level `json:"minSeverity,omitempty"`
}

// WizAPI configures the Wiz GraphQL API client used for write-back: on a
// dismissed finding the originating Wiz issue is rejected with a note. The
// block is optional. Without it Wiz ingestion is one-way, the same as SCC.
// Credentials are the Wiz service-account keys "clientId" + "clientSecret" in
// the integration's credential Secret.
type WizAPI struct {
	// Endpoint is the tenant GraphQL endpoint, e.g.
	// https://api.eu1.app.wiz.io/graphql.
	// +kubebuilder:validation:MinLength=1
	Endpoint string `json:"endpoint"`
	// TokenURL is the OAuth2 client-credentials token endpoint; empty means
	// https://auth.app.wiz.io/oauth/token.
	// +optional
	TokenURL string `json:"tokenURL,omitempty"`
}

// WizIntegration is the wiz provider block. Inbound deliveries carry the
// shared bearer token stored under key "webhookToken" in the credential
// Secret, because a Wiz automation action sends a static header and cannot
// compute an HMAC over the body. Issues and Defend are independent
// capabilities that share the /wiz/webhooks path. The receiver tells them
// apart by payload shape.
type WizIntegration struct {
	// Issues enables Wiz Issues ingestion.
	// +optional
	Issues *WizIssues `json:"issues,omitempty"`
	// Defend enables Wiz Defend threat-detection ingestion.
	// +optional
	Defend *WizDefend `json:"defend,omitempty"`
	// API enables write-back through the Wiz GraphQL API.
	// +optional
	API *WizAPI `json:"api,omitempty"`
}

// AWSConfigAggregator names the AWS Config configuration aggregator the
// resource-tags enhancer queries. An organization aggregator answers for the
// whole estate from one place; the trade is that AWS Config recording must be
// enabled in every member account and region the findings cover.
type AWSConfigAggregator struct {
	// Name of the configuration aggregator.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// Region the aggregator lives in.
	// +kubebuilder:validation:MinLength=1
	Region string `json:"region"`
}

// AWSResourceExplorer names the AWS Resource Explorer view the resource-tags
// enhancer searches. An organization-wide view answers for the whole estate
// without per-account credentials. The view must include the tags property,
// or every lookup would silently come back tagless. The enhancer refuses
// such a view at configuration time.
type AWSResourceExplorer struct {
	// ViewARN is the Resource Explorer view, e.g.
	// arn:aws:resource-explorer-2:eu-west-2:123456789012:view/org-view/<uuid>.
	// The region the view lives in is read from the ARN.
	// +kubebuilder:validation:Pattern=`^arn:[a-z-]+:resource-explorer-2:[a-z0-9-]+:[0-9]{12}:view/.+$`
	ViewARN string `json:"viewARN"`
}

// AWSResourceTags enables the context enhancer that resolves the repository
// (and attributes) of any finding whose cloud resource lives on AWS,
// whichever source ingested it. It reads the resource's tags from an
// organization-level inventory. Exactly one inventory backend must be named.
// It is read-only: the context-controller authenticates by the SDK default
// credential chain (EKS Pod Identity or IRSA on EKS, web-identity
// federation elsewhere) and holds no Secret.
// +kubebuilder:validation:XValidation:rule="has(self.configAggregator) != has(self.resourceExplorer)",message="exactly one of configAggregator or resourceExplorer must be set"
type AWSResourceTags struct {
	// Enabled turns the enhancer capability on.
	Enabled bool `json:"enabled"`
	// ConfigAggregator queries an AWS Config aggregator (SQL over recorded
	// configuration items).
	// +optional
	ConfigAggregator *AWSConfigAggregator `json:"configAggregator,omitempty"`
	// ResourceExplorer searches an AWS Resource Explorer view.
	// +optional
	ResourceExplorer *AWSResourceExplorer `json:"resourceExplorer,omitempty"`
	// RepositoryHost is the forge host repositories named by tags live on;
	// empty means github.com.
	// +optional
	RepositoryHost string `json:"repositoryHost,omitempty"`
	// Tags overrides the resource tag names the enhancer reads.
	// +optional
	Tags *AssetLabelKeys `json:"tags,omitempty"`
}

// AWSIntegration is the aws provider block. It carries no credential Secret:
// the resource-tags enhancer authenticates by the SDK default credential
// chain, so no key material lives in the cluster.
type AWSIntegration struct {
	// ResourceTags enables the tag-inventory enhancer.
	// +optional
	ResourceTags *AWSResourceTags `json:"resourceTags,omitempty"`
}

// AzureResourceTags enables the context enhancer that resolves the repository
// (and attributes) of any finding whose cloud resource lives on Azure,
// whichever source ingested it. It reads the resource's tags from Azure
// Resource Graph. Resource Graph is tenant-wide and always on, so there is no
// backend to choose. One KQL lookup by ARM resource ID answers for every
// subscription the ambient identity can read. It is read-only: the
// context-controller authenticates by the Azure default credential chain
// (Microsoft Entra Workload ID on AKS, workload identity federation
// elsewhere) and holds no Secret.
type AzureResourceTags struct {
	// Enabled turns the enhancer capability on.
	Enabled bool `json:"enabled"`
	// ManagementGroup narrows the query scope to one management group; empty
	// means every subscription the ambient identity can read (the tenant, in
	// practice).
	// +optional
	ManagementGroup string `json:"managementGroup,omitempty"`
	// RepositoryHost is the forge host repositories named by tags live on;
	// empty means github.com.
	// +optional
	RepositoryHost string `json:"repositoryHost,omitempty"`
	// Tags overrides the resource tag names the enhancer reads.
	// +optional
	Tags *AssetLabelKeys `json:"tags,omitempty"`
}

// AzureIntegration is the azure provider block. It carries no credential
// Secret: the resource-tags enhancer authenticates by the Azure default
// credential chain, so no key material lives in the cluster.
type AzureIntegration struct {
	// ResourceTags enables the tag-inventory enhancer.
	// +optional
	ResourceTags *AzureResourceTags `json:"resourceTags,omitempty"`
}

// GenericResolver configures verdict write-back to the external process: on a
// dismissed finding patchy POSTs the verdict and the finding's alerts to the
// URL, signing the body the same way inbound deliveries are signed. The
// process must treat the call as idempotent, because patchy retries on
// failure.
type GenericResolver struct {
	// Enabled turns the write-back on.
	Enabled bool `json:"enabled"`
	// URL patchy POSTs verdicts to.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:Pattern=`^https?://.+$`
	URL string `json:"url"`
	// Timeout bounds each call.
	// +optional
	// +kubebuilder:default="60s"
	Timeout metav1.Duration `json:"timeout,omitempty"`
}

// GenericSource configures the inbound findings webhook: the external process
// POSTs patchy's documented findings payload (docs/integrations/generic.md)
// to /generic/<integration-name>/webhooks, HMAC-signing each body with the
// shared secret. It is meant for sources that are not event-driven, such as
// a process that queries a warehouse store on its own schedule and pushes
// whatever it found.
type GenericSource struct {
	// Enabled turns the inbound receiver on for this integration.
	Enabled bool `json:"enabled"`
	// MinSeverity drops findings below this severity at ingestion.
	// +optional
	// +kubebuilder:default=low
	MinSeverity Level `json:"minSeverity,omitempty"`
	// Resolver enables verdict write-back to the external process.
	// +optional
	Resolver *GenericResolver `json:"resolver,omitempty"`
}

// GenericEnhancer configures the external context enhancer: during
// enhancement patchy POSTs each finding's issue view to the URL and the
// response body is the enrichment (empty or 204 contributes nothing). The
// call is synchronous and signed like every other generic exchange.
type GenericEnhancer struct {
	// Enabled turns the enhancer capability on.
	Enabled bool `json:"enabled"`
	// URL patchy POSTs enhancement requests to.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:Pattern=`^https?://.+$`
	URL string `json:"url"`
	// Timeout bounds each call.
	// +optional
	// +kubebuilder:default="60s"
	Timeout metav1.Duration `json:"timeout,omitempty"`
}

// GenericIntegration is the generic provider block: an external HTTP process
// acting as a finding source, a context enhancer, or both. Unlike every other
// provider, generic is not a namespace singleton. Each generic Integration
// is its own identity: its name is the finding source id, the enhancer
// attribution, and the webhook path segment. So any number may coexist.
type GenericIntegration struct {
	// Source enables the inbound findings webhook.
	// +optional
	Source *GenericSource `json:"source,omitempty"`
	// Enhance enables the outbound context enhancer.
	// +optional
	Enhance *GenericEnhancer `json:"enhance,omitempty"`
}

// IntegrationSpec configures one external system. Only the provider block
// matching spec.provider may be set, and it must be set (CEL-enforced).
// Integrations are strongly typed. The generic provider is the intended
// escape hatch: it is typed around patchy's own HTTP contract instead of a
// vendor's.
// +kubebuilder:validation:XValidation:rule="(self.provider == 'github') == has(self.github) && (self.provider == 'google-cloud') == has(self.googleCloud) && (self.provider == 'wiz') == has(self.wiz) && (self.provider == 'aws') == has(self.aws) && (self.provider == 'azure') == has(self.azure) && (self.provider == 'generic') == has(self.generic)",message="exactly the provider block matching spec.provider must be set"
// +kubebuilder:validation:XValidation:rule="!(self.provider in ['github', 'wiz', 'generic']) || has(self.secretRef)",message="spec.secretRef is required for the github, wiz, and generic providers"
type IntegrationSpec struct {
	// Provider is the external system type.
	Provider IntegrationProvider `json:"provider"`
	// SecretRef names the credential Secret. For github: either key "token"
	// (PAT, dev) or keys "appID" + "privateKey" (GitHub App), plus
	// "webhookSecret" for receiver HMAC validation, plus optional keys
	// "proxyUsername" + "proxyPassword" when spec.github.proxy needs basic
	// auth. For wiz: key "webhookToken" (the shared bearer token deliveries
	// carry), plus keys "clientId" + "clientSecret" when spec.wiz.api enables
	// write-back. For generic: key "webhookSecret", the shared HMAC secret
	// signing both inbound deliveries and patchy's outbound resolver/enhancer
	// calls.
	// Required for github, wiz, and generic, and optional otherwise. A
	// google-cloud integration holds no credential, since Pub/Sub
	// authenticates itself with a signed OIDC token. It stays permitted for
	// every provider so a future capability that does need one (SCC
	// mute-on-ignore) needs no schema change.
	// +optional
	SecretRef *LocalSecretReference `json:"secretRef,omitempty"`
	// Interval between credential revalidations.
	// +optional
	// +kubebuilder:default="10m"
	Interval metav1.Duration `json:"interval,omitempty"`
	// Suspend pauses reconciliation of this integration.
	// +optional
	Suspend bool `json:"suspend,omitempty"`
	// Replay requests one full redelivery of every webhook delivery in the
	// lookback window, including deliveries that already succeeded (the
	// receiver dedups; ingestion is idempotent). Freshness against
	// status.redelivery.replayedAt decides whether the request is still
	// actionable. The controller never clears spec.
	// +optional
	Replay *ActionRequest `json:"replay,omitempty"`
	// Reset requests the demo reset (stamped by the status page): the
	// controller permanently deletes every finding's tracking issue,
	// reopens the dismissed findings' code-scanning alerts, deletes every
	// pipeline resource, and drops the receiver's delivery dedup window so
	// redeliveries of already-handled GUIDs are ingested again. Issue
	// deletion requires admin-level repository permission on the
	// credential. Freshness against status.resetAt decides whether the
	// request is still actionable. The controller never clears spec.
	// +optional
	Reset *ActionRequest `json:"reset,omitempty"`
	// GitHub is the github provider block.
	// +optional
	GitHub *GitHubIntegration `json:"github,omitempty"`
	// GoogleCloud is the google-cloud provider block.
	// +optional
	GoogleCloud *GoogleCloudIntegration `json:"googleCloud,omitempty"`
	// Wiz is the wiz provider block.
	// +optional
	Wiz *WizIntegration `json:"wiz,omitempty"`
	// AWS is the aws provider block.
	// +optional
	AWS *AWSIntegration `json:"aws,omitempty"`
	// Azure is the azure provider block.
	// +optional
	Azure *AzureIntegration `json:"azure,omitempty"`
	// Generic is the generic provider block.
	// +optional
	Generic *GenericIntegration `json:"generic,omitempty"`
}

// InstallationSummary counts one GitHub App installation. It holds counts
// and accounts only, never a repository list (the estate is ~15K
// repositories).
type InstallationSummary struct {
	// ID of the installation.
	ID int64 `json:"id"`
	// Account the App is installed on.
	Account string `json:"account"`
	// Repositories the installation covers.
	// +optional
	Repositories int32 `json:"repositories,omitempty"`
}

// RateLimitStatus is an observability snapshot of the provider API quota.
type RateLimitStatus struct {
	// Remaining requests in the current window.
	Remaining int32 `json:"remaining"`
	// ResetAt is when the window resets.
	// +optional
	ResetAt *metav1.Time `json:"resetAt,omitempty"`
}

// RedeliveryStatus reports the last failed-delivery sweep.
type RedeliveryStatus struct {
	// LastSweepAt is when the last sweep ran.
	// +optional
	LastSweepAt *metav1.Time `json:"lastSweepAt,omitempty"`
	// Scanned counts the delivery attempts the last sweep inspected.
	// +optional
	Scanned int32 `json:"scanned,omitempty"`
	// Redelivered counts the redeliveries the last sweep requested.
	// +optional
	Redelivered int32 `json:"redelivered,omitempty"`
	// Truncated marks a sweep that hit the page cap before reaching the
	// lookback horizon; the oldest part of the window went unscanned.
	// +optional
	Truncated bool `json:"truncated,omitempty"`
	// Error carries the last sweep failure; empty when the sweep succeeded.
	// +optional
	Error string `json:"error,omitempty"`
	// ReplayedAt echoes spec.replay.at once that replay has run; a
	// spec.replay newer than this triggers another full replay.
	// +optional
	ReplayedAt *metav1.Time `json:"replayedAt,omitempty"`
}

// ResetStatus reports the demo reset spec.reset asked for: its attempts
// while GitHub cleanup fails for a temporary reason, and what it left
// behind once it finished. Objects are never listed one by one: each list
// is a summary per operation and reason.
type ResetStatus struct {
	// At is the spec.reset.at this record answers.
	At metav1.Time `json:"at"`
	// StartedAt is the first attempt; the forge retry window counts from
	// here.
	StartedAt metav1.Time `json:"startedAt"`
	// Attempts counts the cleanup passes tried. A pass held by a rate limit
	// is not counted.
	// +optional
	Attempts int32 `json:"attempts,omitempty"`
	// RetryAt is when the next pass is due, while the reset waits out a
	// temporary failure or a rate limit.
	// +optional
	RetryAt *metav1.Time `json:"retryAt,omitempty"`
	// Retrying summarizes the last pass's temporary failures, which the
	// next pass tries again. The Findings the cleanup reads are kept until
	// none is left or the retry window closes.
	// +optional
	// +kubebuilder:validation:MaxItems=32
	Retrying []ForgeErrorSummary `json:"retrying,omitempty"`
	// RateLimit is set while a pass waits for a GitHub rate limit.
	// +optional
	RateLimit *RateLimitHold `json:"rateLimit,omitempty"`
	// Error is the last pass's failure that was not GitHub's (listing or
	// deleting the pipeline resources); the next pass retries it.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	Error string `json:"error,omitempty"`
	// CompletedAt is when the reset finished: the pipeline resources are
	// deleted and status.resetAt echoes the request.
	// +optional
	CompletedAt *metav1.Time `json:"completedAt,omitempty"`
	// LeftOver summarizes the forge objects the reset could not clean up
	// (tracking issues it could not delete or close, alerts it could not
	// reopen): failures retrying cannot fix, and temporary ones still
	// failing when the retry window closed. The reset finished without
	// them, so they need cleaning up by hand.
	// +optional
	// +kubebuilder:validation:MaxItems=32
	LeftOver []ForgeErrorSummary `json:"leftOver,omitempty"`
}

// IntegrationStatus is the integration's observed state.
type IntegrationStatus struct {
	// Conditions of the integration (Ready: credential valid, system
	// reachable).
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	// ObservedGeneration is the last spec generation acted on.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// WebhookPath is the receiver path deliveries must target
	// (e.g. /github/webhooks).
	// +optional
	WebhookPath string `json:"webhookPath,omitempty"`
	// Installations summarizes the App installations.
	// +optional
	Installations []InstallationSummary `json:"installations,omitempty"`
	// LastEventAt is when the receiver last accepted a delivery.
	// +optional
	LastEventAt *metav1.Time `json:"lastEventAt,omitempty"`
	// RateLimit is the last observed API quota.
	// +optional
	RateLimit *RateLimitStatus `json:"rateLimit,omitempty"`
	// Redelivery reports the last failed-delivery sweep.
	// +optional
	Redelivery *RedeliveryStatus `json:"redelivery,omitempty"`
	// ResetAt echoes spec.reset.at once the reset has finished and the
	// receiver's dedup window has been dropped; a spec.reset newer than
	// this triggers another reset.
	// +optional
	ResetAt *metav1.Time `json:"resetAt,omitempty"`
	// Reset reports the latest demo reset: its attempts, and what it left
	// behind.
	// +optional
	Reset *ResetStatus `json:"reset,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:categories=patchy
// +kubebuilder:printcolumn:name="Provider",type=string,JSONPath=`.spec.provider`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Webhook",type=string,JSONPath=`.status.webhookPath`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Integration configures one external system patchy exchanges finding state
// with: scanners in (code-scanning alerts, Security Command Center, Wiz, or
// any process speaking the generic HTTP contract), context enhancers (Cloud
// Asset Inventory, AWS resource tags, Azure resource tags, generic HTTP),
// tracking out (GitHub issues), and the human signals flowing back.
//
// A generic Integration's name doubles as its finding source id and label
// value, so it must not shadow a built-in source id and must fit a label.
// +kubebuilder:validation:XValidation:rule="self.spec.provider != 'generic' || !has(self.metadata.name) || !(self.metadata.name in ['ghas', 'ghas-secrets', 'gcp-scc', 'wiz-issues', 'wiz-defend'])",message="a generic integration may not use a reserved source id as its name"
// +kubebuilder:validation:XValidation:rule="self.spec.provider != 'generic' || !has(self.metadata.name) || size(self.metadata.name) <= 63",message="a generic integration's name must be at most 63 characters"
type Integration struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec IntegrationSpec `json:"spec"`
	// +optional
	Status IntegrationStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// IntegrationList contains a list of Integration.
type IntegrationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Integration `json:"items"`
}
