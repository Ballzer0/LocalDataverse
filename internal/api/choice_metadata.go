package api

import (
	"net/http"
	"regexp"
	"strings"
)

const optionSetCast = crmTypeNamespace + "OptionSetMetadata"

var choiceNameKey = regexp.MustCompile("^Name='([a-z][a-z0-9_]*)'$")

func (s *server) serveGlobalChoices(w http.ResponseWriter, r *http.Request, path string) {
	if r.Method != http.MethodGet {
		unsupported(w, http.MethodGet)
		return
	}
	segment, cast, _ := strings.Cut(path, "/")
	if strings.Contains(path, "/") && cast != optionSetCast {
		problem(w, 404, "Metadata type not found.")
		return
	}
	var key string
	if segment != globalChoicesSet {
		if !strings.HasSuffix(segment, ")") {
			problem(w, 400, "Invalid global choice key.")
			return
		}
		value := segment[len(globalChoicesSet)+1 : len(segment)-1]
		switch {
		case guid.MatchString(value):
			key = strings.ToLower(value)
		default:
			match := choiceNameKey.FindStringSubmatch(value)
			if match == nil {
				problem(w, 400, "Invalid global choice key.")
				return
			}
			key = match[1]
		}
	}
	query, ok := parseMetadataQuery(r.URL.RawQuery, globalChoices, cast)
	if !ok {
		problem(w, 400, "Unsupported or invalid metadata query option.")
		return
	}
	if s.catalog == nil {
		problem(w, 501, "Metadata catalog unavailable.")
		return
	}
	choices, err := s.catalog.GlobalChoices(r.Context(), key)
	if err != nil {
		operationProblem(w, err)
		return
	}
	out := make([]map[string]any, 0, len(choices))
	for _, choice := range choices {
		out = append(out, metadataProjection(choiceProperties(&choice, query.language, cast != ""), query.selected))
	}
	contextURL := "$metadata#" + globalChoicesSet
	if cast != "" {
		contextURL += "/" + cast
	}
	replyMetadata(w, contextURL, key != "", out)
}
