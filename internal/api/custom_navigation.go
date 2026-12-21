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

// Only one navigation is supported, with an optional nested $select. Reuse
// the keyed projection grammar rather than accepting nested OData options.
func parseRecordExpansion(value string) (*records.RecordExpansion, bool) {
	name, nested, hasNested := strings.Cut(strings.TrimSpace(value), "(")
	if !customNavigationName.MatchString(name) {
		return nil, false
	}
	expand := &records.RecordExpansion{Name: name}
	if hasNested {
		nested, ok := strings.CutSuffix(nested, ")")
		if !ok {
			return nil, false
		}
		fields, ok := strings.CutPrefix(nested, "$select=")
		if !ok {
			return nil, false
		}
		query, ok := parseCustomReadOptions("$select="+url.QueryEscape(fields), true)
		if !ok {
			return nil, false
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
