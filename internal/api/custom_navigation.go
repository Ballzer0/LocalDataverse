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

// Split siblings without splitting commas inside their nested projections.
// This grammar permits only one non-recursive option group per sibling.
func parseRecordExpansions(value string) ([]records.RecordExpansion, bool) {
	var out []records.RecordExpansion
	seen := map[string]bool{}
	add := func(part string) bool {
		if len(out) >= records.MaxRecordExpansions {
			return false
		}
		expand, ok := parseRecordExpansion(part)
		if !ok || seen[expand.Name] {
			return false
		}
		seen[expand.Name] = true
		out = append(out, expand)
		return true
	}
	inOptions, start := false, 0
	for i, c := range value {
		switch c {
		case '(':
			if inOptions {
				return nil, false
			}
			inOptions = true
		case ')':
			if !inOptions {
				return nil, false
			}
			inOptions = false
		case ',':
			if !inOptions {
				if !add(value[start:i]) {
					return nil, false
				}
				start = i + 1
			}
		}
	}
	if inOptions || !add(value[start:]) {
		return nil, false
	}
	return out, true
}

// A sibling may specify a nested $select, not other nested OData options.
func parseRecordExpansion(value string) (records.RecordExpansion, bool) {
	name, nested, hasNested := strings.Cut(strings.TrimSpace(value), "(")
	if !customNavigationName.MatchString(name) {
		return records.RecordExpansion{}, false
	}
	expand := records.RecordExpansion{Name: name}
	if hasNested {
		nested, ok := strings.CutSuffix(nested, ")")
		if !ok {
			return records.RecordExpansion{}, false
		}
		fields, ok := strings.CutPrefix(nested, "$select=")
		if !ok {
			return records.RecordExpansion{}, false
		}
		query, ok := parseCustomReadOptions("$select="+url.QueryEscape(fields), true)
		if !ok {
			return records.RecordExpansion{}, false
		}
		expand.Selected = query.selected
	}
	return expand, true
}

func (s *server) serveCustomNavigation(w http.ResponseWriter, r *http.Request, p security.Principal, set, id, name string, count bool) {
	if r.Method != http.MethodGet {
		unsupported(w, http.MethodGet)
		return
	}
	navigator, ok := s.records.(records.CustomNavigator)
	if !ok {
		problem(w, 404, "Resource not found.")
		return
	}
	var page records.PageRequest
	var query customReadQuery
	var preferred, collectionOnly bool
	scope := set + "(" + id + ")/" + name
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
		page, preferred, ok = customListRequest(r, query, set, scope)
		if !ok {
			problem(w, 400, "Invalid navigation continuation token or page size.")
			return
		}
		_, onlySelect := parseCustomReadOptions(r.URL.RawQuery, true)
		collectionOnly = !onlySelect || preferred
	}
	related, err := navigator.CustomRelatedRecord(r.Context(), p, set, id, name, query.selected, page, collectionOnly)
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
		jsonReply(w, 200, customListPayload(w, *related.Collection, related.EntitySet, set, scope, query, page.PageSize, preferred))
	case related.Values == nil:
		w.WriteHeader(http.StatusNoContent)
	default:
		contextURL := "$metadata#" + related.EntitySet + "/$entity"
		related.Values["@odata.context"] = &contextURL
		jsonReply(w, 200, related.Values)
	}
}
