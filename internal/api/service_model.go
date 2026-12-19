package api

import _ "embed"

// The CSDL describes only operations and types this implementation serves.
// Metadata discovery may describe additional migration-defined tables, but
// those tables are not yet advertised as routable record sets.
//
//go:embed service_metadata.xml
var metadata string

const entityDefinitionsSet = "EntityDefinitions"
const globalChoicesSet = "GlobalOptionSetDefinitions"

func serviceEntries() []map[string]string {
	return []map[string]string{
		{"name": entity, "kind": "EntitySet", "url": entity},
		{"name": entityDefinitionsSet, "kind": "EntitySet", "url": entityDefinitionsSet},
		{"name": globalChoicesSet, "kind": "EntitySet", "url": globalChoicesSet},
	}
}
