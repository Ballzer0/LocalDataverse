// Package catalog defines the read-only schema discovery boundary.
package catalog

import (
	"context"
	"github.com/Ballzer0/LocalDataverse/internal/decimal"
	"time"
)

// DefaultUserLanguage is the local organization base language and default user UI language.
const DefaultUserLanguage = 1033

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
	OptimisticConcurrency    bool
	DisplayName, Description []LocalizedLabel
}

type ChoiceOption struct {
	Value int32
	Label []LocalizedLabel
}

type ChoiceSet struct {
	ID       string
	Name     string
	IsGlobal bool
	Options  []ChoiceOption
}

// BooleanOptionSet is the local two-option definition. Unlike a
// Picklist, the values are intrinsic, not configurable integers.
type BooleanOptionSet struct {
	ID, Name              string
	FalseLabel, TrueLabel []LocalizedLabel
}

// RequiredLevel is the Dataverse managed-property metadata shape. A nil
// pointer on Attribute means the migration has not configured the facet.
type RequiredLevel struct {
	Value                      string
	CanBeChanged               bool
	ManagedPropertyLogicalName string
}

// BooleanManagedProperty preserves source solution metadata. It does not
// authorize schema changes through the emulator.
type BooleanManagedProperty struct {
	Value                      bool
	CanBeChanged               bool
	ManagedPropertyLogicalName string
}

type DateTimeBehavior struct{ Value string }

type Attribute struct {
	EntityLogicalName        string
	PrimaryName              bool
	VirtualTypeName          *string
	ID                       string
	LogicalName              string
	SchemaName               string
	Type                     string
	PrimaryID                bool
	Secured                  bool
	RequiredLevel            *RequiredLevel
	StringMaxLength          *int32
	StringFormatName         *string
	DecimalMinValue          *decimal.Value
	DecimalMaxValue          *decimal.Value
	DecimalPrecision         *int32
	DoubleMinValue           *float64
	DoubleMaxValue           *float64
	DoublePrecision          *int32
	MoneyMinValue            *float64
	MoneyMaxValue            *float64
	MoneyPrecision           *int32
	MoneyPrecisionSource     *int32
	MoneyIsBaseCurrency      *bool
	DateTimeBehavior         *DateTimeBehavior
	DateTimeFormat           *string
	DateTimeMinSupported     *time.Time
	DateTimeMaxSupported     *time.Time
	DateTimeCanChange        *BooleanManagedProperty
	BigIntMinValue           *int64
	BigIntMaxValue           *int64
	IntegerMinValue          *int32
	IntegerMaxValue          *int32
	IntegerFormat            *string
	BooleanDefault           *bool
	BooleanOptions           *BooleanOptionSet
	LookupTargets            []string
	LocalChoice              *ChoiceSet
	GlobalChoice             *ChoiceSet
	DisplayName, Description []LocalizedLabel
}

type Reader interface {
	// An empty key lists definitions. A nonempty key is an ID or logical name.
	Tables(ctx context.Context, key string) ([]Table, error)
	Attributes(ctx context.Context, tableID, key string) ([]Attribute, error)
	GlobalChoices(ctx context.Context, key string) ([]ChoiceSet, error)
}
