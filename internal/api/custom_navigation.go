package api

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var customNavigationName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,127}$`)

type customExpansion struct {
	name  string
	query customReadQuery
}

// Split outside parentheses and OData string literals. Doubling a quote
// toggles the quoted state twice, preserving the enclosing literal.
func splitExpansionLevel(value string, separator byte, limit int) ([]string, bool) {
	depth, start := 0, 0
	var parts []string
	quoted := false
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if ch == '\'' {
			quoted = !quoted
		}
		if quoted {
			continue
		}
		switch {
		case ch == '(':
			depth++
		case ch == ')':
			depth--
			if depth < 0 {
				return nil, false
			}
		case depth == 0 && ch == separator:
			if len(parts) == limit-1 {
				return nil, false
			}
			parts = append(parts, value[start:i])
			start = i + 1
		}
	}
	if quoted || depth != 0 {
		return nil, false
	}
	return append(parts, value[start:]), true
}

func parseRecordExpansions(value string) ([]customExpansion, bool) {
	parts, ok := splitExpansionLevel(value, ',', records.MaxRecordExpansions)
	if !ok {
		return nil, false
	}
	out := make([]customExpansion, 0, len(parts))
	seen := map[string]bool{}
	for _, part := range parts {
		name, nested, hasNested := strings.Cut(strings.TrimSpace(part), "(")
		if !customNavigationName.MatchString(name) || seen[name] {
			return nil, false
		}
		seen[name] = true
		query := customReadQuery{top: -1}
		if hasNested {
			nested, ok := strings.CutSuffix(nested, ")")
			if !ok {
				return nil, false
			}
			options, ok := splitExpansionLevel(nested, ';', 4)
			if !ok {
				return nil, false
			}
			values := url.Values{}
			for _, option := range options {
				key, val, found := strings.Cut(strings.TrimSpace(option), "=")
				if !found || values.Has(key) || (key != "$select" && key != "$filter" && key != "$orderby" && key != "$top") {
					return nil, false
				}
				values.Set(key, val)
			}
			query, ok = parseCustomReadOptions(values.Encode(), false)
			if !ok {
				return nil, false
			}
		}
		out = append(out, customExpansion{name: name, query: query})
	}
	return out, true
}

func (s *server) serveCustomMember(w http.ResponseWriter, r *http.Request, p security.Principal, source records.RecordReference, name string, count bool) {
	if r.Method != http.MethodGet {
		unsupported(w, http.MethodGet)
		return
	}
	reader, ok := s.records.(records.CustomMemberReader)
	if !ok {
		problem(w, 404, "Resource not found.")
		return
	}
	var page records.PageRequest
	var query customReadQuery
	var preferred, collectionOnly bool
	scope := source.EntitySet + "(" + source.ID + ")/" + name
	if count {
		page, ok = parseCountRequest(w, r)
		if !ok {
			return
		}
		collectionOnly = true
	} else {
		query, ok = parseCustomReadOptions(r.URL.RawQuery, false)
		if !ok {
			problem(w, 400, "Invalid record navigation query.")
			return
		}
		// First pages can use aliases; next links always address the
		// resolved GUID so a later alias reassignment cannot switch sources.
		if source.Alternate != nil && query.cursor != "" {
			problem(w, 400, "Follow the canonical GUID continuation link.")
			return
		}
		page, preferred, ok = customListRequest(r, query, source.EntitySet, scope)
		if !ok {
			problem(w, 400, "Invalid navigation continuation token or page size.")
			return
		}
		_, onlySelect := parseCustomReadOptions(r.URL.RawQuery, true)
		collectionOnly = !onlySelect || preferred
	}
	r, annotationOptions := annotationRead(r)
	member, err := reader.CustomRecordMember(r.Context(), p, source, name, query.selected, page, collectionOnly)
	if err == nil && member.Property != nil {
		if member.Related != nil || !guid.MatchString(member.Property.SourceID) {
			problem(w, 500, "Invalid record member.")
			return
		}
		if count || r.URL.RawQuery != "" || r.URL.ForceQuery || len(r.Header.Values("Prefer")) > 0 || r.ContentLength != 0 {
			problem(w, 400, "Unsupported property read options.")
			return
		}
		if member.Property.Value.IsNull() {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		jsonReply(w, 200, map[string]any{
			"@odata.context": "$metadata#" + source.EntitySet + "(" + member.Property.SourceID + ")/" + name,
			"value":          member.Property.Value.Value(),
		})
		return
	}
	if err == nil && member.Related == nil {
		problem(w, 500, "Invalid record member.")
		return
	}
	related := member.Related
	switch {
	case errors.Is(err, records.ErrInvalidProjection):
		problem(w, 400, "Invalid record projection.")
	case errors.Is(err, records.ErrInvalidNavigationQuery):
		problem(w, 400, "Invalid record navigation query.")
	case errors.Is(err, records.ErrInvalidFilter):
		problem(w, 400, "Invalid record filter.")
	case errors.Is(err, records.ErrInvalidOrder):
		problem(w, 400, "Invalid record sort order.")
	case errors.Is(err, records.ErrInvalidContinuation):
		problem(w, 400, "Continuation record is no longer available. Restart the query.")
	case err != nil:
		operationProblem(w, err)
	case count:
		if related.Collection == nil {
			problem(w, 400, "The count segment requires collection-valued navigation.")
			return
		}
		writeCustomCount(w, related.Collection.Count)
	case related.Collection != nil:
		if !guid.MatchString(related.SourceID) {
			problem(w, 500, "Invalid record navigation identity.")
			return
		}
		scope = source.EntitySet + "(" + related.SourceID + ")/" + name
		data := customListPayload(w, *related.Collection, related.EntitySet, source.EntitySet, scope, query, page.PageSize, preferred, annotationOptions)
		applyAnnotationPreference(w, annotationOptions)
		jsonReply(w, 200, data)
	case related.Record == nil:
		w.WriteHeader(http.StatusNoContent)
	default:
		contextURL := "$metadata#" + related.EntitySet + "/$entity"
		data := customRecordPayload(*related.Record, annotationOptions)
		data["@odata.context"] = &contextURL
		applyAnnotationPreference(w, annotationOptions)
		jsonReply(w, 200, data)
	}
}
