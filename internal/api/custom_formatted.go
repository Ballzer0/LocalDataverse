package api

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
)

const formattedTerm = "OData.Community.Display.V1.FormattedValue"

var annotationPattern = regexp.MustCompile(`^(?:\*|[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*(?:\.\*)?)$`)

// A comma inside a quoted preference value separates annotation patterns,
// not HTTP preferences. Reject unterminated quotes; don't misinterpret a
// quoted token as a page-size or annotation preference.
func splitPreferences(header string) ([]string, bool) {
	start := 0
	var parts []string
	quoted, escaped := false, false
	for i := 0; i < len(header); i++ {
		switch {
		case escaped:
			escaped = false
		case quoted && header[i] == '\\':
			escaped = true
		case header[i] == '"':
			quoted = !quoted
		case !quoted && header[i] == ',':
			parts = append(parts, header[start:i])
			start = i + 1
		}
	}
	if quoted || escaped {
		return nil, false
	}
	return append(parts, header[start:]), true
}

// Only the supported display-value term is selected. More specific
// patterns override broader ones, and exclusions win ties. Quoted
// exact names and wildcard patterns are the supported OData grammar.
func includesFormattedValues(headers []string) bool {
	best := -1
	include, found := false, false
	for _, header := range headers {
		parts, ok := splitPreferences(header)
		if !ok {
			return false
		}
		for _, part := range parts {
			name, raw, valid := strings.Cut(part, "=")
			if !strings.EqualFold(strings.TrimSpace(name), "odata.include-annotations") {
				continue
			}
			if found || !valid {
				return false
			}
			found = true
			raw = strings.TrimSpace(raw)
			if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
				return false
			}
			for _, pattern := range strings.Split(raw[1:len(raw)-1], ",") {
				pattern = strings.TrimSpace(pattern)
				positive := !strings.HasPrefix(pattern, "-")
				pattern = strings.TrimPrefix(pattern, "-")
				if !annotationPattern.MatchString(pattern) {
					return false
				}
				score := -1
				switch {
				case pattern == "*":
					score = 0
				case pattern == formattedTerm:
					score = len(formattedTerm)
				case strings.HasSuffix(pattern, ".*") && strings.HasPrefix(formattedTerm, strings.TrimSuffix(pattern, "*")):
					score = len(pattern) - 1
				}
				if score >= 0 && (score > best || score == best && !positive) {
					best, include = score, positive
				}
			}
		}
	}
	return include
}

func formattedRead(r *http.Request) (*http.Request, bool) {
	include := includesFormattedValues(r.Header.Values("Prefer"))
	if include {
		r = r.WithContext(records.WithFormattedValues(r.Context()))
	}
	return r, include
}

func applyFormattedPreference(w http.ResponseWriter, include bool) {
	w.Header().Add("Vary", "Prefer")
	if !include {
		return
	}
	applied := `odata.include-annotations="` + formattedTerm + `"`
	if prior := w.Header().Get("Preference-Applied"); prior != "" {
		applied = prior + ", " + applied
	}
	w.Header().Set("Preference-Applied", applied)
}
