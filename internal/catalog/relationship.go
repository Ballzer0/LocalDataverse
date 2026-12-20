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

// RelationshipQuery scopes discovery to an entity and a direction if TableID
// is nonempty; the root collection does not impose a table scope.
type RelationshipQuery struct {
	TableID, ID, SchemaName             string
	Direction                           RelationshipDirection
	ReferencedEntity, ReferencingEntity string
}

type RelationshipReader interface {
	Relationships(ctx context.Context, q RelationshipQuery) ([]Relationship, error)
}
