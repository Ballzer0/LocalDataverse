package api

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
)

const optionSetCast = crmTypeNamespace + "OptionSetMetadata"

var choiceNameKey = regexp.MustCompile("^Name='([a-z][a-z0-9_]*)'$")

func (s *server) serveGlobalChoices(w http.ResponseWriter, r *http.Request, path string, userLanguage int) {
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
	query.labels.userLanguage = userLanguage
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
		out = append(out, metadataProjection(choiceProperties(&choice, query.labels, cast != ""), query.selected))
	}
	contextURL := "$metadata#" + globalChoicesSet
	if cast != "" {
		contextURL += "/" + cast
	}
	replyMetadata(w, contextURL, key != "", out)
}

// Both Picklist navigation names expose the configured definition, whether
// local or global. The catalog still stores only one definition and keeps its
// real identity and IsGlobal flag. This is the documented Dataverse read behavior.
func attributeChoice(a catalog.Attribute) *catalog.ChoiceSet {
	if a.LocalChoice != nil {
		return a.LocalChoice
	}
	return a.GlobalChoice
}

func validOptionNavigation(cast, nav string) bool {
	return (cast == picklistAttributeCast && (nav == "OptionSet" || nav == "GlobalOptionSet")) ||
		(cast == booleanAttributeCast && nav == "OptionSet")
}

// The caller has already authenticated, validated the keyed path and parsed
// the projection using the concrete option set type. No record privileges
// are obtained by discovering an option definition.
func (s *server) serveAttributeOptionSet(w http.ResponseWriter, r *http.Request, tableID, key string, query metadataQuery, nav string) {
	attrs, err := s.catalog.Attributes(r.Context(), tableID, key)
	if err != nil {
		operationProblem(w, err)
		return
	}
	if len(attrs) != 1 || !matchesAttributeCast(query.cast, attrs[0].Type) {
		problem(w, 404, "Metadata resource not found.")
		return
	}
	a := attrs[0]
	var row map[string]any
	if query.cast == booleanAttributeCast {
		row = booleanOptionProperties(a.BooleanOptions, query.labels)
	} else {
		row = choiceProperties(attributeChoice(a), query.labels, true)
	}
	if row == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	contextURL := "$metadata#" + entityDefinitionsSet + "(" + tableID + ")/Attributes(" + a.ID + ")/" + query.cast + "/" + nav
	replyMetadata(w, contextURL, true, []map[string]any{metadataProjection(row, query.selected)})
}
