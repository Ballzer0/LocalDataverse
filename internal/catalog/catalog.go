// Package catalog defines the read-only schema discovery boundary.
package catalog

import "context"

type Table struct {
	ID            string
	LogicalName   string
	SchemaName    string
	EntitySetName string
	PrimaryID     string
	PrimaryName   string
	Ownership     string
}

type Attribute struct {
	ID          string
	LogicalName string
	SchemaName  string
	Type        string
	PrimaryID   bool
	Secured     bool
}

type Reader interface {
	// An empty key lists definitions. A nonempty key is an ID or logical name.
	Tables(ctx context.Context, key string) ([]Table, error)
	Attributes(ctx context.Context, tableID, key string) ([]Attribute, error)
}
