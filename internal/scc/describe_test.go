// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package scc

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/bitwise-media-group/patchy/internal/templates"
)

// decode parses sourceProperties the way the notification decoder does, so
// numbers arrive as float64 and nesting as map[string]any / []any.
func decode(t *testing.T, raw string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return m
}

func TestProperties(t *testing.T) {
	tests := []struct {
		name        string
		raw         string
		wantScalars []templates.SCCKV
		wantDetails []templates.SCCDetail
	}{
		{
			name: "scalars stay in the table",
			raw:  `{"ScannerName": "IAM_SCANNER", "ReactivationCount": 0, "Muted": false, "Note": "a|b\nc"}`,
			wantScalars: []templates.SCCKV{
				{Key: "Muted", Value: "false"},
				{Key: "Note", Value: `a\|b c`},
				{Key: "ReactivationCount", Value: "0"},
				{Key: "ScannerName", Value: "IAM_SCANNER"},
			},
		},
		{
			// The shape of cli_remediation and ResourcePath: one line each,
			// whatever the key is called.
			name: "a list of scalars is one item per line",
			raw: `{"anything": [` +
				`"gcloud projects remove-iam-policy-binding p --member=user:a@example.com", "x|y", 3, null, ""]}`,
			wantDetails: []templates.SCCDetail{{
				Key: "anything",
				Items: []string{
					"`gcloud projects remove-iam-policy-binding p --member=user:a@example.com`",
					"`x|y`",
					"`3`",
				},
			}},
		},
		{
			// The shape of compliance_standards.
			name: "a nested object is a YAML block",
			raw:  `{"standards": {"cis": [{"ids": ["1.1"], "version": "1.0"}], "pci": [{"ids": ["7.1.2"]}]}}`,
			wantDetails: []templates.SCCDetail{{
				Key:   "standards",
				YAML:  "cis:\n- ids:\n  - \"1.1\"\n  version: \"1.0\"\npci:\n- ids:\n  - 7.1.2",
				Fence: "```",
			}},
		},
		{
			// The shape of OffendingIamRolesList: any object in a list keeps the
			// whole list structured.
			name: "a list holding an object is a YAML block",
			raw:  `{"roles": [{"member": "user:a@example.com", "roles": ["roles/viewer"]}, "loose"]}`,
			wantDetails: []templates.SCCDetail{{
				Key:   "roles",
				YAML:  "- member: user:a@example.com\n  roles:\n  - roles/viewer\n- loose",
				Fence: "```",
			}},
		},
		{
			name: "empty values are dropped",
			raw:  `{"a": "", "b": null, "c": [], "d": {}, "e": [null, ""]}`,
		},
		{
			name: "a backtick in an item is left as text, and the fence outgrows the content",
			raw:  "{\"cmds\": [\"echo `id`\"], \"doc\": {\"k\": \"```\"}}",
			wantDetails: []templates.SCCDetail{
				{Key: "cmds", Items: []string{"echo `id`"}},
				{Key: "doc", YAML: "k: '```'", Fence: "````"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scalars, details := properties(decode(t, tt.raw))
			if !reflect.DeepEqual(scalars, tt.wantScalars) {
				t.Errorf("scalars = %#v, want %#v", scalars, tt.wantScalars)
			}
			if !reflect.DeepEqual(details, tt.wantDetails) {
				t.Errorf("details = %#v, want %#v", details, tt.wantDetails)
			}
		})
	}
}

func TestPropertiesCaps(t *testing.T) {
	t.Run("properties", func(t *testing.T) {
		src := map[string]any{}
		for i := range maxProperties + 5 {
			src[fmt.Sprintf("k%02d", i)] = "v"
		}
		src["k00"] = []any{"listed"} // a detail counts against the cap too
		scalars, details := properties(src)
		if got := len(scalars) + len(details); got != maxProperties {
			t.Errorf("rendered %d properties, want %d", got, maxProperties)
		}
	})
	t.Run("items", func(t *testing.T) {
		list := make([]any, maxItems+3)
		for i := range list {
			list[i] = fmt.Sprintf("item-%d", i)
		}
		_, details := properties(map[string]any{"l": list})
		if len(details) != 1 || len(details[0].Items) != maxItems || details[0].More != 3 {
			t.Fatalf("details = %+v, want %d items and 3 more", details, maxItems)
		}
	})
	t.Run("yaml", func(t *testing.T) {
		obj := map[string]any{}
		for i := range 400 {
			obj[fmt.Sprintf("key-%03d", i)] = strings.Repeat("v", 20)
		}
		_, details := properties(map[string]any{"big": obj})
		y := details[0].YAML
		if len(y) > maxYAML+len("\n# … truncated") || !strings.HasSuffix(y, "\n# … truncated") {
			t.Fatalf("yaml not truncated at a line: %d bytes, tail %q", len(y), y[len(y)-40:])
		}
	})
}
