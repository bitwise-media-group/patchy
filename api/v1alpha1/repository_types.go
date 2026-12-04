// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package v1alpha1

import (
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// RepositoryRef pins what to fetch.
type RepositoryRef struct {
	// Branch to resolve; source-controller resolves it to a SHA exactly once
	// and pins status.resolvedSHA.
	// +optional
	Branch string `json:"branch,omitempty"`
}

// RepositorySpec asks source-controller to produce a SHA-pinned tarball of
// one repository.
type RepositorySpec struct {
	// URL is the normalized https URL of the repository to fetch.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec.url is immutable"
	URL string `json:"url"`
	// Ref selects what to fetch.
	// +optional
	Ref RepositoryRef `json:"ref,omitempty"`
}

// Artifact is the served source tarball: the forge's archive of the working
// tree at the resolved SHA, with no .git directory. The agent Job's init
// container creates a synthetic git base commit over it for the agent's
// commit and changeset flow.
type Artifact struct {
	// URL the artifact is served at (cluster-internal; the path embeds an
	// unguessable random id).
	URL string `json:"url"`
	// Digest is the sha256 of the tarball, verified by the fetching init
	// container.
	Digest string `json:"digest"`
	// SizeBytes of the tarball.
	// +optional
	SizeBytes int64 `json:"sizeBytes,omitempty"`
	// LastFetchedAt is when the tarball was downloaded from the forge.
	// +optional
	LastFetchedAt *metav1.Time `json:"lastFetchedAt,omitempty"`
}

// RepositoryStatus is the repository artifact's observed state.
type RepositoryStatus struct {
	// Conditions of the repository (Ready: artifact available; Stalled:
	// the forge keeps refusing the fetch, or the artifact is over the size
	// cap).
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	// ObservedGeneration is the last spec generation acted on.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// ResolvedSHA is the commit the artifact is pinned to; investigation and
	// remediation both work on this tree, and it is the push base.
	// +optional
	ResolvedSHA string `json:"resolvedSHA,omitempty"`
	// Forge names the Forge whose credentials fetched the repository.
	// +optional
	Forge *LocalObjectReference `json:"forge,omitempty"`
	// Artifact is the served tarball.
	// +optional
	Artifact *Artifact `json:"artifact,omitempty"`
	// ForgeError is set while resolving or downloading the repository keeps
	// failing, and cleared once the artifact is ready. Once it has stalled
	// (Stalled=True), the repository waits for a human retry on its
	// Finding.
	// +optional
	ForgeError *ForgeError `json:"forgeError,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=repo,categories=patchy
// +kubebuilder:printcolumn:name="URL",type=string,JSONPath=`.spec.url`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="SHA",type=string,JSONPath=`.status.resolvedSHA`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Repository is a SHA-pinned source artifact: source-controller downloads
// the repository's tarball archive at the pinned SHA with Forge credentials
// and serves it to agent jobs, which fetch it credential-lessly. Findings on
// one repository and branch admitted in one share window share a Repository,
// each as an owner, so it is garbage-collected with the last of them.
type Repository struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec RepositorySpec `json:"spec"`
	// +optional
	Status RepositoryStatus `json:"status,omitempty"`
}

// ArtifactReady reports whether the Repository's artifact can be fetched: the
// source-controller has published one and says it is Ready. A Repository
// whose status still names an artifact but is not Ready (the store lost it
// in a restart, or its finding no longer needs it) must not be handed to an
// agent Job, whose fetch would fail.
func (r *Repository) ArtifactReady() bool {
	return r.Status.Artifact != nil && meta.IsStatusConditionTrue(r.Status.Conditions, ConditionReady)
}

// ArtifactStalled returns the Repository's Stalled condition when it is
// True: the fetch waits for a human (a forge error past its retry window, or
// an artifact over the size cap). It returns nil otherwise.
func (r *Repository) ArtifactStalled() *metav1.Condition {
	c := meta.FindStatusCondition(r.Status.Conditions, ConditionStalled)
	if c == nil || c.Status != metav1.ConditionTrue {
		return nil
	}
	return c
}

// +kubebuilder:object:root=true

// RepositoryList contains a list of Repository.
type RepositoryList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Repository `json:"items"`
}
