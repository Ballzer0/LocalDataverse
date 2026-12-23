package api

import (
	"net/http"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
)

type tableExpand struct {
	name  string
	query metadataQuery
}

// Split at top-level commas only. Nested selectors may themselves contain
// commas. The supported nested grammars don't allow parentheses in literals.
func parseTableExpands(value string) ([]tableExpand, bool) {
	if len(value) > 8192 {
		return nil, false
	}
	out := make([]tableExpand, 0, 4)
	seen := map[string]bool{}
	add := func(part string) bool {
		name, inner, nested := strings.Cut(strings.TrimSpace(part), "(")
		var scope metadataScope
		var cast string
		switch name {
		case entityKeysSet:
			scope = entityKeyCollection
		case "Attributes":
			scope = expandedAttributes
		case oneToManySet, manyToOneSet:
			scope, cast = relationshipCollection, oneToManyRelationshipCast
		case manyToManySet:
			scope, cast = relationshipCollection, manyToManyRelationshipCast
		default:
			return false
		}
		if seen[name] {
			return false
		}
		seen[name] = true
		query := metadataQuery{cast: cast}
		if nested {
			inner, ok := strings.CutSuffix(inner, ")")
			if !ok || inner == "" {
				return false
			}
			query, ok = parseMetadataOptions(inner, ";", scope, false, cast)
			if !ok {
				return false
			}
		}
		out = append(out, tableExpand{name: name, query: query})
		return true
	}
	depth, start := 0, 0
	for i, ch := range value {
		switch ch {
		case '(':
			if depth != 0 {
				return nil, false
			}
			depth++
		case ')':
			if depth != 1 {
				return nil, false
			}
			depth--
		case ',':
			if depth == 0 {
				if !add(value[start:i]) {
					return nil, false
				}
				start = i + 1
			}
		}
	}
	if depth != 0 || !add(value[start:]) {
		return nil, false
	}
	return out, true
}

func (s *server) addTableExpansions(w http.ResponseWriter, r *http.Request, row map[string]any, tableID string, query metadataQuery) bool {
	for _, expansion := range query.tableExpands {
		if expansion.name == entityKeysSet {
			continue
		} // prefetched in one query
		nested := expansion.query
		var rows []map[string]any
		var err error
		if expansion.name == "Attributes" {
			nested.language = query.language
			rows, err = s.metadataAttributes(r, tableID, "", nested)
		} else {
			reader, ok := s.catalog.(catalog.RelationshipReader)
			if !ok {
				problem(w, 501, "Relationship catalog unavailable.")
				return false
			}
			_, direction := relationshipSegment(expansion.name)
			rows, err = relationshipRows(r.Context(), reader, catalog.RelationshipQuery{TableID: tableID, Direction: direction}, nested)
		}
		if err != nil {
			operationProblem(w, err)
			return false
		}
		row[expansion.name] = rows
	}
	return true
}
