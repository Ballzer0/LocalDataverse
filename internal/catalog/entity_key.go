package catalog

import "context"

// EntityKey describes a migration-owned alternate key, not a record privilege.
type EntityKey struct {
	ID, TableID, EntityLogicalName, LogicalName, SchemaName string
	IndexStatus                                             string
	Attributes                                              []string
	DisplayName                                             []LocalizedLabel
}

type EntityKeyQuery struct {
	TableIDs                    []string
	ID, LogicalName, SchemaName string
}

type EntityKeyReader interface {
	EntityKeys(context.Context, EntityKeyQuery) ([]EntityKey, error)
}
