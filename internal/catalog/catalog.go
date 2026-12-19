// Package catalog defines the read-only schema discovery boundary.
package catalog

import "context"

// LocalizedLabel is a versioned translation, keyed by the Dataverse LCID.
type LocalizedLabel struct {
	Label        string
	LanguageCode int
}

type Table struct {
	ID                       string
	LogicalName              string
	SchemaName               string
	EntitySetName            string
	LogicalCollectionName    string
	PrimaryID                string
	PrimaryName              string
	Ownership                string
	DisplayName, Description []LocalizedLabel
}

type ChoiceOption struct {
	Value int32
	Label []LocalizedLabel
}

type LocalChoice struct {
	ID      string
	Name    string
	Options []ChoiceOption
}

type Attribute struct {
	ID                       string
	LogicalName              string
	SchemaName               string
	Type                     string
	PrimaryID                bool
	Secured                  bool
	StringMaxLength          *int32
	LookupTargets            []string
	LocalChoice              *LocalChoice
	DisplayName, Description []LocalizedLabel
}

type Reader interface {
	// An empty key lists definitions. A nonempty key is an ID or logical name.
	Tables(ctx context.Context, key string) ([]Table, error)
	Attributes(ctx context.Context, tableID, key string) ([]Attribute, error)
}
