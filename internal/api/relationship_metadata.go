package api

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
)

const (
	oneToManySet = "OneToManyRelationships"
	manyToOneSet = "ManyToOneRelationships"
)

var schemaNameFilter = regexp.MustCompile("^SchemaName +eq +'([A-Za-z][A-Za-z0-9_]{0,127})'$")

func relationshipProperties(r catalog.Relationship) map[string]any {
	return map[string]any{
		"MetadataId": r.ID, "SchemaName": r.SchemaName,
		"ReferencedEntity": r.ReferencedEntity, "ReferencedAttribute": r.ReferencedAttribute,
		"ReferencingEntity": r.ReferencingEntity, "ReferencingAttribute": r.ReferencingAttribute,
		"ReferencedEntityNavigationPropertyName":  r.ReferencedNavigation,
		"ReferencingEntityNavigationPropertyName": r.ReferencingNavigation,
	}
}

// Match only the two contained relationship collections; other metadata
// routes, such as Attributes, continue through their existing dispatch.
func relationshipSegment(segment string) (string, catalog.RelationshipDirection) {
	switch {
	case segment == oneToManySet || strings.HasPrefix(segment, oneToManySet+"("):
		return oneToManySet, catalog.OneToMany
	case segment == manyToOneSet || strings.HasPrefix(segment, manyToOneSet+"("):
		return manyToOneSet, catalog.ManyToOne
	default:
		return "", 0
	}
}

func (s *server) serveRelationshipMetadata(w http.ResponseWriter, r *http.Request, tableKey, segment, name string, direction catalog.RelationshipDirection) {
	id, ok := metadataKey(segment, name)
	if !ok || (id != "" && !guid.MatchString(id)) {
		problem(w, 400, "Invalid relationship metadata ID.")
		return
	}
	scope := relationshipCollection
	if id != "" {
		scope = keyedRelationship
	}
	if len(r.URL.RawQuery) > 8192 {
		problem(w, 400, "Invalid relationship metadata query.")
		return
	}
	query, ok := parseMetadataQuery(r.URL.RawQuery, scope, "")
	if !ok {
		problem(w, 400, "Unsupported or invalid relationship metadata query.")
		return
	}
	reader, ok := s.catalog.(catalog.RelationshipReader)
	if !ok {
		problem(w, 501, "Relationship catalog unavailable.")
		return
	}
	tables, err := s.catalog.Tables(r.Context(), tableKey)
	if err != nil {
		operationProblem(w, err)
		return
	}
	if len(tables) == 0 {
		problem(w, 404, "Metadata resource not found.")
		return
	}
	tableID := tables[0].ID
	defs, err := reader.Relationships(r.Context(), tableID, direction, id, query.schemaName)
	if err != nil {
		operationProblem(w, err)
		return
	}
	out := make([]map[string]any, 0, len(defs))
	for _, def := range defs {
		out = append(out, metadataProjection(relationshipProperties(def), query.selected))
	}
	replyMetadata(w, "$metadata#"+entityDefinitionsSet+"("+tableID+")/"+name, id != "", out)
}
