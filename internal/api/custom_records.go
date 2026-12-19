package api

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var customKeyedPath = regexp.MustCompile(`^([a-z][a-z0-9_]{0,62})\(([0-9a-fA-F-]+)\)$`)
var customProperty = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

var customTop = regexp.MustCompile(`^[0-9]+$`)

func (s *server) serveCustomRecord(w http.ResponseWriter, r *http.Request, p security.Principal, path string) {
	reader, ok := s.records.(records.CustomReader)
	if !ok || r.Method != http.MethodGet {
		problem(w, 404, "Resource not found.")
		return
	}
	entitySet, id := path, ""
	if key := customKeyedPath.FindStringSubmatch(path); key != nil && guid.MatchString(key[2]) {
		entitySet, id = key[1], strings.ToLower(key[2])
	} else if !customProperty.MatchString(path) {
		problem(w, 404, "Resource not found.")
		return
	}
	selected, top, ok := parseCustomReadOptions(r.URL.RawQuery, id != "")
	if !ok {
		problem(w, 400, "Unsupported or invalid custom record query.")
		return
	}
	contextURL := "$metadata#" + entitySet
	var payload any
	var err error
	if id == "" {
		var list []map[string]*string
		list, err = reader.CustomRecords(r.Context(), p, entitySet, selected, top)
		payload = map[string]any{"@odata.context": contextURL, "value": list}
	} else {
		var row map[string]*string
		row, err = reader.CustomRecord(r.Context(), p, entitySet, id, selected)
		if err == nil {
			contextURL += "/$entity"
			row["@odata.context"] = &contextURL
		}
		payload = row
	}
	switch {
	case errors.Is(err, records.ErrInvalidProjection):
		problem(w, 400, "Invalid record projection.")
	case errors.Is(err, records.ErrListLimit):
		problem(w, 501, "Collection exceeds the 1000-row limit. Request $top=1000 or less; pagination is not implemented.")
	case err != nil:
		operationProblem(w, err)
	default:
		jsonReply(w, 200, payload)
	}
}

func parseCustomReadOptions(raw string, keyed bool) (map[string]bool, int, bool) {
	if raw == "" {
		return nil, -1, true
	}
	if len(raw) > 8192 {
		return nil, -1, false
	}
	values, err := url.ParseQuery(raw)
	if err != nil || len(values) == 0 {
		return nil, -1, false
	}
	var selected map[string]bool
	top := -1
	for key, entries := range values {
		if len(entries) != 1 {
			return nil, -1, false
		}
		switch key {
		case "$select":
			selected = map[string]bool{}
			for _, name := range strings.Split(entries[0], ",") {
				name = strings.TrimSpace(name)
				if !customProperty.MatchString(name) || selected[name] {
					return nil, -1, false
				}
				selected[name] = true
			}
		case "$top":
			n, err := strconv.Atoi(entries[0])
			if keyed || err != nil || !customTop.MatchString(entries[0]) || n > records.MaxCustomTop {
				return nil, -1, false
			}
			top = n
		default:
			return nil, -1, false
		}
	}
	return selected, top, true
}
