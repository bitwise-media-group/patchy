// Copyright 2026 Bitwise Media Group Ltd.
// SPDX-License-Identifier: MIT

package scc

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/bitwise-media-group/patchy/internal/templates"
)

// maxProperties caps how many detector properties are rendered. Some
// detectors emit many, and neither the human nor the agent reading the
// description needs an unbounded table.
const maxProperties = 24

// renderDescription turns the notification into the Finding's markdown
// description. It maps fields rather than dumping the payload: a human and an
// agent both read the description, so the source controls its shape while the
// detector supplies the prose.
func renderDescription(n *notification) (string, error) {
	f := &n.Finding
	view := templates.SCCFinding{
		Name:        f.Name,
		Category:    f.Category,
		Class:       f.FindingClass,
		Severity:    strings.ToLower(f.Severity),
		Description: strings.TrimSpace(f.Description),
		NextSteps:   strings.TrimSpace(f.NextSteps),
		Resource: templates.SCCResource{
			Name:        resourceName(n),
			DisplayName: n.Resource.DisplayName,
			Type:        n.Resource.Type,
			Project:     n.Resource.Project,
			Location:    n.Resource.Location,
			Service:     n.Resource.Service,
		},
		DetectedAt:  f.EventTime,
		ExternalURI: f.ExternalURI,
		Marks:       marks(f.SecurityMarks),
	}
	view.Properties, view.Details = properties(f.SourceProperties)
	if f.Severity == "" || strings.EqualFold(f.Severity, "SEVERITY_UNSPECIFIED") {
		view.Severity = ""
	}
	if v := f.Vulnerability; v != nil && v.CVE != nil {
		view.CVE = strings.ToUpper(v.CVE.ID)
		if v.CVE.Cvssv3 != nil && v.CVE.Cvssv3.BaseScore > 0 {
			view.CVSS = strconv.FormatFloat(v.CVE.Cvssv3.BaseScore, 'f', -1, 64)
		}
	}
	if m := f.MitreAttack; m != nil {
		view.MitreTactic = m.PrimaryTactic
		view.MitreTechniques = m.PrimaryTechniques
	}
	for _, c := range f.Compliances {
		if len(c.IDs) == 0 {
			continue
		}
		view.Compliances = append(view.Compliances, templates.SCCCompliance{
			Standard: c.Standard, Version: c.Version, IDs: c.IDs,
		})
	}
	return templates.RenderSCCDescription(view)
}

// resourceName prefers the finding's own resourceName over the resource
// block's, matching cloudResource.
func resourceName(n *notification) string {
	if n.Finding.ResourceName != "" {
		return n.Finding.ResourceName
	}
	return n.Resource.Name
}

// properties splits sourceProperties into scalar pairs for the table and
// structured details rendered below it, sorted by key, at most maxProperties
// in all. The values are arbitrary JSON, and detectors differ in what they
// emit, so the form follows the value's shape and never its key: a scalar is
// a table row, a list of scalars is one item per line, and anything nested is
// a YAML block. Empty values are dropped.
func properties(src map[string]any) (scalars []templates.SCCKV, details []templates.SCCDetail) {
	n := 0
	for _, k := range slices.Sorted(maps.Keys(src)) {
		if n == maxProperties {
			break
		}
		switch v := src[k].(type) {
		case map[string]any:
			if len(v) == 0 {
				continue
			}
			details = append(details, yamlDetail(k, v))
		case []any:
			d, ok := listDetail(k, v)
			if !ok {
				continue
			}
			details = append(details, d)
		default:
			s := formatValue(v)
			if s == "" {
				continue
			}
			scalars = append(scalars, templates.SCCKV{Key: k, Value: s})
		}
		n++
	}
	return scalars, details
}

// maxItems caps a list property's lines; maxYAML caps a nested property's
// block. A detector listing every member of a large policy must not crowd
// out the rest of the description (which is itself truncated at ingest).
const (
	maxItems = 32
	maxYAML  = 4096
)

// listDetail renders a JSON array. An all-scalar list becomes one code span
// per item; a list holding any object or list keeps its structure as YAML.
// ok is false for a list with nothing to show.
func listDetail(key string, list []any) (templates.SCCDetail, bool) {
	var items []string
	for _, e := range list {
		switch e.(type) {
		case map[string]any, []any:
			return yamlDetail(key, list), true
		}
		if s := scalarText(e); s != "" {
			items = append(items, s)
		}
	}
	if len(items) == 0 {
		return templates.SCCDetail{}, false
	}
	d := templates.SCCDetail{Key: key}
	if len(items) > maxItems {
		d.More = len(items) - maxItems
		items = items[:maxItems]
	}
	for _, it := range items {
		d.Items = append(d.Items, codeSpan(it))
	}
	return d, true
}

// yamlDetail renders a nested value as a YAML block, cut at a line boundary
// past maxYAML. A value that will not marshal falls back to its Go form
// rather than being lost.
func yamlDetail(key string, v any) templates.SCCDetail {
	out, err := yaml.Marshal(v)
	text := strings.TrimRight(string(out), "\n")
	if err != nil {
		text = fmt.Sprintf("%v", v)
	}
	if len(text) > maxYAML {
		cut := strings.LastIndexByte(text[:maxYAML], '\n')
		if cut <= 0 {
			cut = maxYAML
		}
		text = text[:cut] + "\n# … truncated"
	}
	return templates.SCCDetail{Key: key, YAML: text, Fence: fence(text)}
}

// fence returns a code fence longer than any backtick run in text (at least
// three), so the content cannot close its own block.
func fence(text string) string {
	longest, run := 0, 0
	for _, r := range text {
		if r == '`' {
			run++
			longest = max(longest, run)
			continue
		}
		run = 0
	}
	return strings.Repeat("`", max(3, longest+1))
}

// codeSpan wraps one list item in backticks. An item that itself holds a
// backtick is left as text: a code span cannot contain its own delimiter
// without the double-backtick form, which not every renderer supports.
func codeSpan(s string) string {
	if strings.Contains(s, "`") {
		return s
	}
	return "`" + s + "`"
}

// marks flattens the operator's security marks into sorted pairs.
func marks(sm *securityMarks) []templates.SCCKV {
	if sm == nil || len(sm.Marks) == 0 {
		return nil
	}
	out := make([]templates.SCCKV, 0, len(sm.Marks))
	for _, k := range slices.Sorted(maps.Keys(sm.Marks)) {
		out = append(out, templates.SCCKV{Key: k, Value: sm.Marks[k]})
	}
	return out
}

// formatValue renders one scalar JSON value for a markdown table cell,
// escaping pipes so a pipe-bearing value cannot break the table it sits in.
func formatValue(v any) string {
	return strings.ReplaceAll(scalarText(v), "|", `\|`)
}

// scalarText renders one scalar JSON value on a single line: newlines
// collapse to spaces, because both a table cell and a list item end at one.
func scalarText(v any) string {
	var s string
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		s = t
	case float64:
		s = strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		s = strconv.FormatBool(t)
	default:
		s = fmt.Sprintf("%v", t)
	}
	return strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
}
