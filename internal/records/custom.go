package records

import (
	"context"
	"errors"

	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var (
	ErrInvalidProjection   = errors.New("invalid record projection")
	ErrInvalidFilter       = errors.New("invalid record filter")
	ErrInvalidOrder        = errors.New("invalid record sort order")
	ErrInvalidContinuation = errors.New("invalid record continuation")
	ErrInvalidUpdate       = errors.New("invalid record update")
	ErrCreateConflict      = errors.New("record creation conflicts with existing data")
	ErrRecordExists        = errors.New("record already exists")
	ErrVersionMismatch     = errors.New("record version mismatch")
	ErrVersionUnsupported  = errors.New("record version preconditions are unsupported")
)

const MaxCustomTop = 1000
const MaxCustomOrderTerms = 8

// CustomReader is the read-only port for explicitly registered custom tables.
// A nil projection requests all supported readable properties. The primary key
// is always included. Fields absent from the result must not be inferred.
type CustomReader interface {
	CustomRecords(ctx context.Context, p security.Principal, entitySet string, selected map[string]bool, request PageRequest) (RecordPage, error)
	CustomRecord(ctx context.Context, p security.Principal, entitySet, id string, selected map[string]bool) (Record, error)
}

// CustomDeleter deletes one GUID-keyed record on a migration-enabled route.
// A non-nil version requires an exact match inside the write transaction.
type CustomDeleter interface {
	DeleteCustomRecord(context.Context, security.Principal, string, string, *string) error
}

// CustomUpdater updates one existing record, never creating a replacement.
// A non-nil version requires an exact match inside the write transaction.
type CustomUpdater interface {
	UpdateCustomRecord(context.Context, security.Principal, string, string, RecordUpdate, *string) error
}

// RecordUpdate contains structural field values and parsed lookup changes for a mutation.
// A nil reference clears that lookup. The transport never supplies SQL names.
type RecordUpdate struct {
	Fields     map[string]Scalar
	References map[string]*RecordReference
	// StructuralOnly denotes a property-segment write: exactly one
	// structural field, never a navigation or primary ID.
	StructuralOnly bool
	// ConditionalPatch denotes an explicit update-only record PATCH
	// (including a changeset member). Reference/property methods do
	// not set it; operation-specific gates must not inherit them.
	ConditionalPatch bool
}

const MaxReferenceChanges = 8

// CustomCreator inserts one record and returns its persisted GUID.
type CustomCreator interface {
	CreateCustomRecord(context.Context, security.Principal, string, RecordUpdate) (string, error)
}

// CustomConditionalCreator inserts at a caller-specified URL key only
// when absent. An existing key returns ErrRecordExists without modifying it.
type CustomConditionalCreator interface {
	CreateCustomRecordIfAbsent(context.Context, security.Principal, string, string, RecordUpdate) (string, error)
}

// CustomUpserter performs an insert or update at a GUID in one transaction.
type CustomUpserter interface {
	UpsertCustomRecord(context.Context, security.Principal, string, string, RecordUpdate) (string, error)
}

// PageRequest is either an explicit Top (Top >= 0) or keyset paging.
type PageRequest struct {
	Top, PageSize int
	After         string
	Filter        *FilterExpression
	Count         bool
	Order         []RecordOrder
}

// RecordOrder specifies one term of a lexicographic sort.
type RecordOrder struct {
	Field string
	Desc  bool
}

type LiteralKind uint8

const (
	StringLiteral LiteralKind = iota + 1
	GUIDLiteral
	NullLiteral
	BooleanLiteral
	IntegerLiteral
	DecimalLiteral
	DoubleLiteral
	DateLiteral
	DateTimeOffsetLiteral
	doubleInputLiteral // Unconverted JSON exponent numeric token.
	bigIntLiteral      // Scalar tag; filter operands are resolved against the catalog.
	multiSelectLiteral // Typed record representation; not a text filter operand.
)

type ComparisonFilter struct {
	Field, Value string
	Kind         LiteralKind
}

// Record exposes authorized values and an optional opaque row version.
// The transport chooses how to render the version; it is not a property.
type Record struct {
	Values map[string]Scalar
	// Formatted contains display labels only for authorized, projected raw values.
	Formatted map[string]string
	// LookupIdentities describe only authorized non-null projected lookup properties.
	LookupIdentities map[string]LookupIdentity
	Version          string
	// VersionSufficient is false unless the row version can validate the
	// selected representation independently of secured-field grants.
	VersionSufficient bool
}

type RecordPage struct {
	Rows      []Record
	NextAfter string
	Count     *int // count before the page boundary, when requested
}

// ReadModel is the discoverable subset of migration-defined record routes.
// It describes shape only, independent of the calling principal's grants.
type ReadModel interface {
	CustomReadSets(context.Context) ([]ReadSet, error)
}

type ReadSet struct {
	EntitySet, LogicalName, PrimaryKey string
	MetadataID                         string // stable catalog identity; used by derived capability discovery
	InheritedPrincipalKey              bool
	IdentityDirectory                  bool
	Properties                         []ReadProperty
	Navigation                         []ReadNavigation
	Deletable, Updatable, Insertable   bool
	UpdateMultiple                     bool
	CreateMultiple                     bool
}

type ReadProperty struct {
	Name     string
	Kind     string
	ReadOnly bool
}

type ReadNavigation struct {
	// TargetSet is empty only for a navigation whose declared type may
	// resolve to more than one entity set.
	Name, TargetSet, TargetLogicalName string
	Collection                         bool
	LookupProperty, TargetPrimaryKey   string
}
