// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package spec

import (
	"strings"
	"testing"
)

func TestReleaseOf(t *testing.T) {
	tests := []struct {
		tag, prefix, want, wantErr string
	}{
		{"1.2.3", "", "1.2.3", ""},
		{"distroless-v1.40.2", "distroless-", "v1.40.2", ""},
		{"distroless-v1.40.2", "distroless-v", "1.40.2", ""},
		{"distroless-v1.40.2", "", "", "set tagPrefix"},
		{"v1.40.2", "distroless-", "", `does not start with tagPrefix "distroless-"`},
		{"distroless-contrib-v1.40.2", "distroless-", "", "is not a semantic version"},
		{"distroless-", "distroless-", "", "is not a semantic version"},
	}
	for _, tt := range tests {
		got, err := ReleaseOf(tt.tag, tt.prefix)
		if tt.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("ReleaseOf(%q, %q) error = %v, want %q", tt.tag, tt.prefix, err, tt.wantErr)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("ReleaseOf(%q, %q) = %q, %v, want %q", tt.tag, tt.prefix, got, err, tt.want)
		}
	}
}

func TestEntryPinAndPublishTag(t *testing.T) {
	chart := func(strip bool) Entry {
		return Entry{Chart: &ChartManifest{
			Chart:   ChartSpec{Version: "chart-1.2.3", TagPrefix: "chart-"},
			Publish: ChartPublish{StripTagPrefix: strip},
		}}
	}
	artifact := func(strip bool) Entry {
		return Entry{Artifact: &ArtifactManifest{
			Artifact: ArtifactSpec{Version: "chart-1.2.3", TagPrefix: "chart-"},
			Publish:  ArtifactPublish{StripTagPrefix: strip},
		}}
	}
	for name, build := range map[string]func(bool) Entry{"chart": chart, "artifact": artifact} {
		if got := build(false).PublishTag(); got != "chart-1.2.3" {
			t.Errorf("%s publishes as %q, want the upstream tag", name, got)
		}
		if got := build(true).PublishTag(); got != "1.2.3" {
			t.Errorf("stripped %s publishes as %q, want 1.2.3", name, got)
		}
		for _, target := range []string{"1.3.0", "chart-1.3.0"} {
			if got := build(false).Pin(target); got != "chart-1.3.0" {
				t.Errorf("%s Pin(%q) = %q, want chart-1.3.0", name, target, got)
			}
		}
	}
}

func TestTagPrefixRule(t *testing.T) {
	images := Images{TagPrefixes: []TagPrefixRule{
		{Match: "docker.io/envoyproxy/envoy:*", Prefix: "distroless-", Strip: true},
		{Match: "docker.io/**", Prefix: "contrib-"},
	}}
	tests := []struct{ ref, want string }{
		{"docker.io/envoyproxy/envoy:distroless-v1.40.2", "distroless-"},
		{"docker.io/envoyproxy/envoy:contrib-v1.40.2", "contrib-"},
		{"docker.io/envoyproxy/envoy:v1.40.2", ""},
		// A moving tag has no version to isolate.
		{"docker.io/envoyproxy/envoy:distroless-dev", ""},
		{"ghcr.io/other/envoy:distroless-v1.40.2", ""},
	}
	for _, tt := range tests {
		if got := images.TagPrefixRule(tt.ref).Prefix; got != tt.want {
			t.Errorf("TagPrefixRule(%q) = %q, want %q", tt.ref, got, tt.want)
		}
	}
}
