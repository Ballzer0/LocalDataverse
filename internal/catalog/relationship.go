package catalog

import "context"

// RelationshipDirection identifies the table-scoped discovery collection.
type RelationshipDirection uint8

const (
	OneToMany RelationshipDirection = iota + 1
	ManyToOne
	ManyToMany
)

type RelationshipKind string

const (
	OneToManyKind  RelationshipKind = "OneToMany"
	ManyToManyKind RelationshipKind = "ManyToMany"
)

// For a one-to-many relationship, side 1 is the referenced (parent) table and
// side 2 the referencing (child) table. For many-to-many, each side's attribute
// names its intersect column. The intersect name is metadata, not a SQL route.
type Relationship struct {
	ID, SchemaName                   string
	Kind                             RelationshipKind
	Entity1, Attribute1, Navigation1 string
	Entity2, Attribute2, Navigation2 string
	IntersectEntity                  string
}

// RelationshipQuery scopes discovery to an entity and a direction if TableID
// is nonempty; root casts constrain Kind rather than imposing a table scope.
type RelationshipQuery struct {
	TableID, ID, SchemaName string
	Direction               RelationshipDirection
	Kind                    RelationshipKind
	Entity1, Entity2        string
}

type RelationshipReader interface {
	Relationships(ctx context.Context, q RelationshipQuery) ([]Relationship, error)
}
