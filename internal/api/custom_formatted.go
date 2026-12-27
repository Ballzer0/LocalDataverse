package api

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
)

const (
	formattedTerm            = "OData.Community.Display.V1.FormattedValue"
	associatedNavigationTerm = "Microsoft.Dynamics.CRM.associatednavigationproperty"
	lookupLogicalNameTerm    = "Microsoft.Dynamics.CRM.lookuplogicalname"
)

var supportedAnnotationTerms = [...]string{formattedTerm, associatedNavigationTerm, lookupLogicalNameTerm}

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

// Evaluate each supported term independently. More specific patterns
// override broader ones, and exclusions win ties. A malformed or repeated
// preference cannot enable any annotation.
func requestedAnnotationOptions(headers []string) records.AnnotationOptions {
	best := [...]int{-1, -1, -1}
	var included [len(supportedAnnotationTerms)]bool
	found := false
	for _, header := range headers {
		parts, ok := splitPreferences(header)
		if !ok {
			return records.AnnotationOptions{}
		}
		for _, part := range parts {
			name, raw, valid := strings.Cut(part, "=")
			if !strings.EqualFold(strings.TrimSpace(name), "odata.include-annotations") {
				continue
			}
			if found || !valid {
				return records.AnnotationOptions{}
			}
			found = true
			raw = strings.TrimSpace(raw)
			if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
				return records.AnnotationOptions{}
			}
			for _, pattern := range strings.Split(raw[1:len(raw)-1], ",") {
				pattern = strings.TrimSpace(pattern)
				positive := !strings.HasPrefix(pattern, "-")
				pattern = strings.TrimPrefix(pattern, "-")
				if !annotationPattern.MatchString(pattern) {
					return records.AnnotationOptions{}
				}
				for i, term := range supportedAnnotationTerms {
					score := -1
					switch {
					case pattern == "*":
						score = 0
					case pattern == term:
						score = len(term)
					case strings.HasSuffix(pattern, ".*") && strings.HasPrefix(term, strings.TrimSuffix(pattern, "*")):
						score = len(pattern) - 1
					}
					if score >= 0 && (score > best[i] || score == best[i] && !positive) {
						best[i], included[i] = score, positive
					}
				}
			}
		}
	}
	return records.AnnotationOptions{Formatted: included[0], AssociatedNavigation: included[1], LookupLogicalName: included[2]}
}

func annotationRead(r *http.Request) (*http.Request, records.AnnotationOptions) {
	options := requestedAnnotationOptions(r.Header.Values("Prefer"))
	// Explicitly replace options even when empty; an inner batch request
	// must never inherit a representation preference from another request.
	return r.WithContext(records.WithAnnotations(r.Context(), options)), options
}

func applyAnnotationPreference(w http.ResponseWriter, options records.AnnotationOptions) {
	w.Header().Add("Vary", "Prefer")
	var terms []string
	for i, include := range [...]bool{options.Formatted, options.AssociatedNavigation, options.LookupLogicalName} {
		if include {
			terms = append(terms, supportedAnnotationTerms[i])
		}
	}
	if len(terms) == 0 {
		return
	}
	applied := `odata.include-annotations="` + strings.Join(terms, ",") + `"`
	if prior := w.Header().Get("Preference-Applied"); prior != "" {
		applied = prior + ", " + applied
	}
	w.Header().Set("Preference-Applied", applied)
}
