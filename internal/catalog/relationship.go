package catalog

import "context"

// RelationshipDirection identifies the side from which an entity definition
// discovers the same one-to-many relationship.
type RelationshipDirection uint8

const (
	OneToMany RelationshipDirection = iota + 1
	ManyToOne
)

type Relationship struct {
	ID, SchemaName                              string
	ReferencedEntity, ReferencedAttribute       string
	ReferencingEntity, ReferencingAttribute     string
	ReferencedNavigation, ReferencingNavigation string
}

type RelationshipReader interface {
	Relationships(ctx context.Context, tableID string, direction RelationshipDirection, id, schemaName string) ([]Relationship, error)
}
