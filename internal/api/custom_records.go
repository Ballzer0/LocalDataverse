package api

import (
	"encoding/base64"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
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
	selected, top, cursor, ok := parseCustomReadOptions(r.URL.RawQuery, id != "")
	if !ok {
		problem(w, 400, "Unsupported or invalid custom record query.")
		return
	}
	contextURL := "$metadata#" + entitySet
	var payload any
	var err error
	if id == "" {
		pageSize, preferred, valid := customPagePreference(r.Header.Values("Prefer"))
		if !valid || (top >= 0 && preferred) {
			problem(w, 400, "Invalid custom page size or paging with $top.")
			return
		}
		after := ""
		if cursor != "" {
			var size int
			after, size, valid = parseCustomCursor(cursor, entitySet)
			if !valid || (preferred && size != pageSize) {
				problem(w, 400, "Invalid custom continuation token or page size.")
				return
			}
			pageSize = size
		}
		var page records.RecordPage
		page, err = reader.CustomRecords(r.Context(), p, entitySet, selected, records.PageRequest{Top: top, PageSize: pageSize, After: after})
		list := map[string]any{"@odata.context": contextURL, "value": page.Rows}
		if err == nil {
			if preferred {
				w.Header().Set("Preference-Applied", "odata.maxpagesize="+strconv.Itoa(pageSize))
			}
			if page.NextAfter != "" {
				next := url.Values{"$skiptoken": {encodeCustomCursor(entitySet, page.NextAfter, pageSize)}}
				if selected != nil {
					next.Set("$select", strings.Join(slices.Sorted(maps.Keys(selected)), ","))
				}
				list["@odata.nextLink"] = base + entitySet + "?" + next.Encode()
			}
		}
		payload = list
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
	case err != nil:
		operationProblem(w, err)
	default:
		jsonReply(w, 200, payload)
	}
}

func parseCustomReadOptions(raw string, keyed bool) (map[string]bool, int, string, bool) {
	if raw == "" {
		return nil, -1, "", true
	}
	if len(raw) > 8192 {
		return nil, -1, "", false
	}
	values, err := url.ParseQuery(raw)
	if err != nil || len(values) == 0 {
		return nil, -1, "", false
	}
	var selected map[string]bool
	top, cursor := -1, ""
	for key, entries := range values {
		if len(entries) != 1 {
			return nil, -1, "", false
		}
		switch key {
		case "$select":
			selected = map[string]bool{}
			for _, name := range strings.Split(entries[0], ",") {
				name = strings.TrimSpace(name)
				if !customProperty.MatchString(name) || selected[name] {
					return nil, -1, "", false
				}
				selected[name] = true
			}
		case "$top":
			n, err := strconv.Atoi(entries[0])
			if keyed || err != nil || !customTop.MatchString(entries[0]) || n > records.MaxCustomTop {
				return nil, -1, "", false
			}
			top = n
		case "$skiptoken":
			if keyed || entries[0] == "" || len(entries[0]) > 200 {
				return nil, -1, "", false
			}
			cursor = entries[0]
		default:
			return nil, -1, "", false
		}
	}
	if cursor != "" && top >= 0 {
		return nil, -1, "", false
	}
	return selected, top, cursor, true
}

// A continuation is an untrusted bookmark, never authorization. Each page
// resolves the current principal and applies the same table and field grants.
func encodeCustomCursor(entitySet, id string, size int) string {
	return base64.RawURLEncoding.EncodeToString([]byte("v1." + entitySet + "." + id + "." + strconv.Itoa(size)))
}
func parseCustomCursor(token, entitySet string) (string, int, bool) {
	data, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil {
		return "", 0, false
	}
	parts := strings.Split(string(data), ".")
	if len(parts) != 4 || parts[0] != "v1" || parts[1] != entitySet || !guid.MatchString(parts[2]) {
		return "", 0, false
	}
	size, err := strconv.Atoi(parts[3])
	if err != nil || size < 1 || size > records.MaxCustomTop || encodeCustomCursor(entitySet, parts[2], size) != token {
		return "", 0, false
	}
	return parts[2], size, true
}

func customPagePreference(headers []string) (int, bool, bool) {
	size, found := records.MaxCustomTop, false
	for _, header := range headers {
		for _, pref := range strings.Split(header, ",") {
			name, value, ok := strings.Cut(pref, "=")
			if !strings.EqualFold(strings.TrimSpace(name), "odata.maxpagesize") {
				continue
			}
			value = strings.TrimSpace(value)
			n, err := strconv.Atoi(value)
			if found || !ok || err != nil || n < 1 || !customTop.MatchString(value) {
				return 0, false, false
			}
			size, found = min(n, records.MaxCustomTop), true
		}
	}
	return size, found, true
}
