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

var customKeyedPath = regexp.MustCompile(`^([a-z][a-z0-9_]{0,62})\(([0-9a-fA-F-]+)\)$`)
var customProperty = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

func (s *server) serveCustomRecord(w http.ResponseWriter, r *http.Request, p security.Principal, path string) {
	reader, ok := s.records.(records.CustomReader)
	key := customKeyedPath.FindStringSubmatch(path)
	if !ok || r.Method != http.MethodGet || key == nil || !guid.MatchString(key[2]) {
		problem(w, 404, "Resource not found.")
		return
	}
	selected, ok := parseCustomProjection(r.URL.RawQuery)
	if !ok {
		problem(w, 400, "Unsupported or invalid custom record query.")
		return
	}
	row, err := reader.CustomRecord(r.Context(), p, key[1], strings.ToLower(key[2]), selected)
	if errors.Is(err, records.ErrInvalidProjection) {
		problem(w, 400, "Invalid record projection.")
		return
	}
	if err != nil {
		operationProblem(w, err)
		return
	}
	contextURL := "$metadata#" + key[1] + "/$entity"
	row["@odata.context"] = &contextURL
	jsonReply(w, 200, row)
}

func parseCustomProjection(raw string) (map[string]bool, bool) {
	if raw == "" {
		return nil, true
	}
	if len(raw) > 8192 {
		return nil, false
	}
	values, err := url.ParseQuery(raw)
	if err != nil || len(values) != 1 || len(values["$select"]) != 1 {
		return nil, false
	}
	selected := map[string]bool{}
	for _, name := range strings.Split(values.Get("$select"), ",") {
		name = strings.TrimSpace(name)
		if !customProperty.MatchString(name) || selected[name] {
			return nil, false
		}
		selected[name] = true
	}
	return selected, true
}
