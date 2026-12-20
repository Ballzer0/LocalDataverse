package api

import (
	"errors"
	"net/http"
	"regexp"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var customNavigationName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,127}$`)

func (s *server) serveCustomNavigation(w http.ResponseWriter, r *http.Request, p security.Principal, set, id, name string) {
	if r.Method != http.MethodGet {
		unsupported(w, http.MethodGet)
		return
	}
	navigator, ok := s.records.(records.CustomNavigator)
	if !ok {
		problem(w, 404, "Resource not found.")
		return
	}
	query, ok := parseCustomReadOptions(r.URL.RawQuery, true)
	if !ok {
		problem(w, 400, "Invalid record navigation query.")
		return
	}
	related, err := navigator.CustomRelatedRecord(r.Context(), p, set, id, name, query.selected)
	switch {
	case errors.Is(err, records.ErrInvalidProjection):
		problem(w, 400, "Invalid record projection.")
	case err != nil:
		operationProblem(w, err)
	case related.Values == nil:
		w.WriteHeader(http.StatusNoContent)
	default:
		contextURL := "$metadata#" + related.EntitySet + "/$entity"
		related.Values["@odata.context"] = &contextURL
		jsonReply(w, 200, related.Values)
	}
}
