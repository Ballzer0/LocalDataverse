package api

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
)

var logicalKey = regexp.MustCompile("^LogicalName='([a-z][a-z0-9_]*)'$")

func metadataKey(segment, set string) (string, bool) {
	if segment == set {
		return "", true
	}
	if !strings.HasPrefix(segment, set+"(") || !strings.HasSuffix(segment, ")") {
		return "", false
	}
	key := segment[len(set)+1 : len(segment)-1]
	if guid.MatchString(key) {
		return strings.ToLower(key), true
	}
	if match := logicalKey.FindStringSubmatch(key); match != nil {
		return match[1], true
	}
	return "", false
}

type metadataQuery struct {
	selected map[string]bool
	language int
}

func parseMetadataQuery(raw string, sample map[string]any) (metadataQuery, bool) {
	var out metadataQuery
	q, err := url.ParseQuery(raw)
	if err != nil {
		return out, false
	}
	for key, vals := range q {
		if len(vals) != 1 {
			return metadataQuery{}, false
		}
		switch key {
		case "$select":
			out.selected = map[string]bool{}
			for _, k := range strings.Split(vals[0], ",") {
				k = strings.TrimSpace(k)
				if _, exists := sample[k]; !exists || out.selected[k] {
					return metadataQuery{}, false
				}
				out.selected[k] = true
			}
			out.selected["MetadataId"] = true
		case "LabelLanguages":
			n, err := strconv.Atoi(vals[0])
			if err != nil || n < 1000 || n > 99999 || strconv.Itoa(n) != vals[0] {
				return metadataQuery{}, false
			}
			out.language = n
		default:
			return metadataQuery{}, false
		}
	}
	return out, true
}

type metadataLabel struct {
	LocalizedLabels    []catalog.LocalizedLabel
	UserLocalizedLabel *catalog.LocalizedLabel
}

func labelProperty(labels []catalog.LocalizedLabel, language int) metadataLabel {
	// The emulator has no user-language settings yet; use English (US).
	const defaultUserLanguage = 1033
	out := metadataLabel{LocalizedLabels: make([]catalog.LocalizedLabel, 0, len(labels))}
	for _, label := range labels {
		if label.LanguageCode == defaultUserLanguage {
			copy := label
			out.UserLocalizedLabel = &copy
		}
		if language == 0 || label.LanguageCode == language {
			out.LocalizedLabels = append(out.LocalizedLabels, label)
		}
	}
	return out
}

func metadataProjection(row map[string]any, selected map[string]bool) map[string]any {
	if selected != nil {
		for k := range row {
			if !selected[k] {
				delete(row, k)
			}
		}
	}
	return row
}

func tableProperties(t catalog.Table, language int) map[string]any {
	return map[string]any{"MetadataId": t.ID, "LogicalName": t.LogicalName, "SchemaName": t.SchemaName,
		"EntitySetName": t.EntitySetName, "PrimaryIdAttribute": t.PrimaryID, "PrimaryNameAttribute": t.PrimaryName, "OwnershipType": t.Ownership, "LogicalCollectionName": t.LogicalCollectionName,
		"DisplayName": labelProperty(t.DisplayName, language), "Description": labelProperty(t.Description, language)}
}

func attributeProperties(a catalog.Attribute, language int) map[string]any {
	return map[string]any{"MetadataId": a.ID, "LogicalName": a.LogicalName, "SchemaName": a.SchemaName,
		"AttributeType": a.Type, "IsPrimaryId": a.PrimaryID, "IsSecured": a.Secured, "DisplayName": labelProperty(a.DisplayName, language), "Description": labelProperty(a.Description, language)}
}

// Called only after normal bearer authentication and active local provisioning.
func (s *server) serveMetadata(w http.ResponseWriter, r *http.Request, path string) {
	if r.Method != http.MethodGet {
		unsupported(w, http.MethodGet)
		return
	}
	parts := strings.Split(path, "/")
	key, ok := metadataKey(parts[0], entityDefinitionsSet)
	if !ok {
		problem(w, 400, "Invalid entity metadata key.")
		return
	}
	var attrKey string
	properties := tableProperties(catalog.Table{}, 0)
	switch {
	case len(parts) == 1:
	case len(parts) == 2 && key != "":
		attrKey, ok = metadataKey(parts[1], "Attributes")
		if !ok {
			problem(w, 404, "Metadata resource not found.")
			return
		}
		properties = attributeProperties(catalog.Attribute{}, 0)
	default:
		problem(w, 404, "Metadata resource not found.")
		return
	}
	query, ok := parseMetadataQuery(r.URL.RawQuery, properties)
	if !ok {
		problem(w, 400, "Unsupported or invalid metadata query option.")
		return
	}
	if s.catalog == nil {
		problem(w, 501, "Metadata catalog unavailable.")
		return
	}
	tables, err := s.catalog.Tables(r.Context(), key)
	if err != nil {
		storeProblem(w, err)
		return
	}
	if key != "" && len(tables) == 0 {
		problem(w, 404, "Metadata resource not found.")
		return
	}
	contextURL := "$metadata#" + entityDefinitionsSet
	if len(parts) == 1 {
		out := make([]map[string]any, 0, len(tables))
		for _, t := range tables {
			out = append(out, metadataProjection(tableProperties(t, query.language), query.selected))
		}
		replyMetadata(w, contextURL, key != "", out)
		return
	}
	tableID := tables[0].ID
	attrs, err := s.catalog.Attributes(r.Context(), tableID, attrKey)
	if err != nil {
		storeProblem(w, err)
		return
	}
	out := make([]map[string]any, 0, len(attrs))
	for _, a := range attrs {
		out = append(out, metadataProjection(attributeProperties(a, query.language), query.selected))
	}
	replyMetadata(w, contextURL+"("+tableID+")/Attributes", attrKey != "", out)
}

func replyMetadata(w http.ResponseWriter, contextURL string, keyed bool, rows []map[string]any) {
	if !keyed {
		jsonReply(w, 200, map[string]any{"@odata.context": contextURL, "value": rows})
		return
	}
	if len(rows) == 0 {
		problem(w, 404, "Metadata resource not found.")
		return
	}
	rows[0]["@odata.context"] = contextURL + "/$entity"
	jsonReply(w, 200, rows[0])
}
