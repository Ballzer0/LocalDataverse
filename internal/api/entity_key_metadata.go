package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
)

const entityKeysSet = "Keys"

func entityKeyProperties(k catalog.EntityKey, language labelSelection) map[string]any {
	attributes := k.Attributes
	if attributes == nil {
		attributes = []string{}
	}
	return map[string]any{"MetadataId": k.ID, "LogicalName": k.LogicalName, "SchemaName": k.SchemaName,
		"EntityLogicalName": k.EntityLogicalName, "KeyAttributes": attributes, "EntityKeyIndexStatus": k.IndexStatus,
		"DisplayName": labelProperty(k.DisplayName, language)}
}

func entityKeyRows(ctx context.Context, reader catalog.EntityKeyReader, ids []string, key string, query metadataQuery) (map[string][]map[string]any, error) {
	q := catalog.EntityKeyQuery{TableIDs: ids, ID: key, LogicalName: query.logicalName, SchemaName: query.schemaName}
	defs, err := reader.EntityKeys(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]map[string]any, len(ids))
	for _, id := range ids {
		out[id] = make([]map[string]any, 0)
	}
	for _, def := range defs {
		out[def.TableID] = append(out[def.TableID], metadataProjection(entityKeyProperties(def, query.labels), query.selected))
	}
	return out, nil
}

func (s *server) serveEntityKeys(w http.ResponseWriter, r *http.Request, tableKey, segment string, userLanguage int) {
	id, ok := metadataKey(segment, entityKeysSet)
	if !ok || (id != "" && !guid.MatchString(id)) {
		problem(w, 400, "Invalid entity key metadata ID.")
		return
	}
	scope := entityKeyCollection
	if id != "" {
		scope = keyedEntityKey
	}
	query, ok := parseMetadataQuery(r.URL.RawQuery, scope, "")
	if !ok {
		problem(w, 400, "Unsupported or invalid entity key metadata query.")
		return
	}
	query.labels.userLanguage = userLanguage
	reader, ok := s.catalog.(catalog.EntityKeyReader)
	if !ok {
		problem(w, 501, "Entity key catalog unavailable.")
		return
	}
	tables, err := s.catalog.Tables(r.Context(), tableKey)
	if err != nil {
		operationProblem(w, err)
		return
	}
	if len(tables) != 1 {
		problem(w, 404, "Metadata resource not found.")
		return
	}
	tableID := tables[0].ID
	rows, err := entityKeyRows(r.Context(), reader, []string{tableID}, strings.ToLower(id), query)
	if err != nil {
		operationProblem(w, err)
		return
	}
	replyMetadata(w, "$metadata#"+entityDefinitionsSet+"("+tableID+")/"+entityKeysSet, id != "", rows[tableID])
}

// Prefetch all requested Keys expansions in a single catalog query rather
// than querying each table in a schema-wide EntityDefinitions response.
func (s *server) expandedEntityKeys(w http.ResponseWriter, r *http.Request, tables []catalog.Table, query metadataQuery) (map[string][]map[string]any, bool) {
	for _, exp := range query.tableExpands {
		if exp.name != entityKeysSet {
			continue
		}
		reader, ok := s.catalog.(catalog.EntityKeyReader)
		if !ok {
			problem(w, 501, "Entity key catalog unavailable.")
			return nil, false
		}
		ids := make([]string, 0, len(tables))
		for _, t := range tables {
			if query.optimisticConcurrency == nil || t.OptimisticConcurrency == *query.optimisticConcurrency {
				ids = append(ids, t.ID)
			}
		}
		nested := exp.query
		nested.labels = query.labels
		rows, err := entityKeyRows(r.Context(), reader, ids, "", nested)
		if err != nil {
			operationProblem(w, err)
			return nil, false
		}
		return rows, true
	}
	return nil, true
}
