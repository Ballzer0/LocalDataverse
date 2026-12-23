package api

import (
	"context"
	"net/http"
	"regexp"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
)

const (
	relationshipDefinitionsSet = "RelationshipDefinitions"
	oneToManyRelationshipCast  = crmTypeNamespace + "OneToManyRelationshipMetadata"
	manyToManyRelationshipCast = crmTypeNamespace + "ManyToManyRelationshipMetadata"
	oneToManySet               = "OneToManyRelationships"
	manyToOneSet               = "ManyToOneRelationships"
	manyToManySet              = "ManyToManyRelationships"
)

var schemaNameFilter = regexp.MustCompile("^SchemaName +eq +'([A-Za-z][A-Za-z0-9_]{0,127})'$")

var relationshipEntityFilter = regexp.MustCompile("^(ReferencedEntity|ReferencingEntity) +eq +'([a-z][a-z0-9_]{0,127})'$")

var manyRelationshipEntityFilter = regexp.MustCompile("^(Entity1LogicalName|Entity2LogicalName) +eq +'([a-z][a-z0-9_]{0,127})'$")

func relationshipProperties(r catalog.Relationship, cast string) map[string]any {
	out := map[string]any{"MetadataId": r.ID, "SchemaName": r.SchemaName}
	switch cast {
	case oneToManyRelationshipCast:
		out["ReferencedEntity"], out["ReferencedAttribute"] = r.Entity1, r.Attribute1
		out["ReferencingEntity"], out["ReferencingAttribute"] = r.Entity2, r.Attribute2
		out["ReferencedEntityNavigationPropertyName"], out["ReferencingEntityNavigationPropertyName"] = r.Navigation1, r.Navigation2
	case manyToManyRelationshipCast:
		out["Entity1LogicalName"], out["Entity2LogicalName"] = r.Entity1, r.Entity2
		out["Entity1IntersectAttribute"], out["Entity2IntersectAttribute"] = r.Attribute1, r.Attribute2
		out["Entity1NavigationPropertyName"], out["Entity2NavigationPropertyName"] = r.Navigation1, r.Navigation2
		out["IntersectEntityName"] = r.IntersectEntity
	}
	return out
}

func relationshipCast(direction catalog.RelationshipDirection) string {
	if direction == catalog.ManyToMany {
		return manyToManyRelationshipCast
	}
	return oneToManyRelationshipCast
}

func relationshipKind(cast string) catalog.RelationshipKind {
	switch cast {
	case oneToManyRelationshipCast:
		return catalog.OneToManyKind
	case manyToManyRelationshipCast:
		return catalog.ManyToManyKind
	default:
		return ""
	}
}

// Match only contained relationship collections; other metadata routes,
// such as Attributes, continue through their existing dispatch.
func relationshipSegment(segment string) (string, catalog.RelationshipDirection) {
	switch {
	case segment == oneToManySet || strings.HasPrefix(segment, oneToManySet+"("):
		return oneToManySet, catalog.OneToMany
	case segment == manyToOneSet || strings.HasPrefix(segment, manyToOneSet+"("):
		return manyToOneSet, catalog.ManyToOne
	case segment == manyToManySet || strings.HasPrefix(segment, manyToManySet+"("):
		return manyToManySet, catalog.ManyToMany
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
	query, ok := parseMetadataQuery(r.URL.RawQuery, scope, relationshipCast(direction))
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
	s.replyRelationships(w, r, reader, catalog.RelationshipQuery{TableID: tableID, Direction: direction, ID: id},
		query, "$metadata#"+entityDefinitionsSet+"("+tableID+")/"+name)
}

func (s *server) serveRelationshipDefinitions(w http.ResponseWriter, r *http.Request, path string) {
	if r.Method != http.MethodGet {
		unsupported(w, http.MethodGet)
		return
	}
	parts := strings.Split(path, "/")
	id, ok := metadataKey(parts[0], relationshipDefinitionsSet)
	if !ok || (id != "" && !guid.MatchString(id)) {
		problem(w, 400, "Invalid relationship metadata ID.")
		return
	}
	var cast string
	contextURL := "$metadata#" + relationshipDefinitionsSet
	if len(parts) > 1 {
		if len(parts) != 2 || (parts[1] != oneToManyRelationshipCast && parts[1] != manyToManyRelationshipCast) {
			problem(w, 404, "Relationship metadata type not found.")
			return
		}
		cast = parts[1]
		contextURL += "/" + cast
	}
	if len(r.URL.RawQuery) > 8192 {
		problem(w, 400, "Invalid relationship metadata query.")
		return
	}
	scope := relationshipCollection
	if id != "" {
		scope = keyedRelationship
	}
	query, ok := parseMetadataQuery(r.URL.RawQuery, scope, cast)
	if !ok {
		problem(w, 400, "Unsupported or invalid relationship metadata query.")
		return
	}
	reader, ok := s.catalog.(catalog.RelationshipReader)
	if !ok {
		problem(w, 501, "Relationship catalog unavailable.")
		return
	}
	s.replyRelationships(w, r, reader, catalog.RelationshipQuery{ID: id}, query, contextURL)
}

func (s *server) replyRelationships(w http.ResponseWriter, r *http.Request, reader catalog.RelationshipReader,
	q catalog.RelationshipQuery, query metadataQuery, contextURL string) {
	out, err := relationshipRows(r.Context(), reader, q, query)
	if err != nil {
		operationProblem(w, err)
		return
	}
	replyMetadata(w, contextURL, q.ID != "", out)
}

func relationshipRows(ctx context.Context, reader catalog.RelationshipReader, q catalog.RelationshipQuery, query metadataQuery) ([]map[string]any, error) {
	q.SchemaName, q.Entity1, q.Entity2, q.Kind = query.schemaName, query.relationshipEntity1, query.relationshipEntity2, relationshipKind(query.cast)
	defs, err := reader.Relationships(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(defs))
	for _, def := range defs {
		out = append(out, metadataProjection(relationshipProperties(def, query.cast), query.selected))
	}
	return out, nil
}
