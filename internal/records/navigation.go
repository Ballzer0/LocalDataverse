package records

import (
	"context"
	"errors"

	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var ErrInvalidNavigationQuery = errors.New("invalid record navigation query")

type RelatedRecord struct {
	// SourceID binds a continuation to the resolved primary identity, not
	// to a potentially reassigned alternate key.
	SourceID   string
	Collection *RecordPage
	EntitySet  string
	// DerivedLogicalName is set only when the declared navigation type
	// differs from the actual, independently authorized target type.
	DerivedLogicalName string
	Record             *Record // nil for an authorized null lookup
}

// A direct member is either a scalar property or a relationship. The
// store chooses its kind using the same snapshot as the authorized read;
// a denied or missing scalar never falls through to relationship access.
type StructuralProperty struct {
	SourceID string
	Value    Scalar
}

type RecordMember struct {
	Property *StructuralProperty
	Related  *RelatedRecord
}

type CustomMemberReader interface {
	CustomRecordMember(ctx context.Context, p security.Principal, source RecordReference, name string, selected map[string]bool, page PageRequest, collectionOnly bool) (RecordMember, error)
}

const MaxRecordExpansions = 8

// RecordExpansion represents one navigation and its query. Top, Filter and Order apply only to collections.
type RecordExpansion struct {
	Name     string
	Selected map[string]bool
	Top      int // -1 requests normal paging; nonnegative values limit the whole expansion.
	Filter   *FilterExpression
	Order    []RecordOrder
}

type ExpandedRecord struct {
	SourceID string // canonical primary identity for continuation URLs
	Record   Record
	Related  map[string]RelatedRecord
}

type CustomExpander interface {
	CustomExpandedRecord(ctx context.Context, p security.Principal, source RecordReference, selected map[string]bool, expands []RecordExpansion, pageSize int) (ExpandedRecord, error)
}

// RecordReference denotes a parsed same-service GUID or alternate-key reference.
// It is a local record identity, never a URL to fetch.
type RecordReference struct {
	EntitySet, ID string
	Alternate     AlternateKey // mutually exclusive with ID
	// PriorCreate is a one-based earlier operation ordinal, only allowed
	// in a changeset source or target until resolved inside the transaction.
	// It is mutually exclusive with ID and Alternate.
	PriorCreate int
}

// CustomReferenceWriter replaces or clears (nil) a single-valued lookup.
type CustomReferenceWriter interface {
	SetCustomReference(ctx context.Context, p security.Principal, source RecordReference, navigation string, target *RecordReference) error
}

// CustomCollectionReferenceWriter mutates the child lookup on an authorized
// reverse collection or private many-to-many edge. Remove only detaches a
// record currently in that collection.
// An empty target EntitySet denotes a key relative to the collection (removal only).
type CustomCollectionReferenceWriter interface {
	ChangeCustomCollectionReference(ctx context.Context, p security.Principal, source RecordReference, navigation string, target RecordReference, remove bool) error
}

// CollectionReferenceChange is a validated association or targeted removal.
// A change set shares one transaction: either every change commits or none do.
type CollectionReferenceChange struct {
	Source     RecordReference
	Navigation string
	Target     RecordReference
	Remove     bool
}

// RecordPatch and RecordDelete are existing-record mutations. A PATCH
// never inserts; all supplied fields and lookup bindings use normal grants.
type RecordPatch struct {
	Source  RecordReference
	Changes RecordUpdate
	Version *string
}
type RecordDelete struct {
	Source  RecordReference
	Version *string
}

// RecordCreate inserts only: a collection POST has no source key,
// while a conditional PATCH supplies exactly one GUID or alternate key.
type RecordCreate struct {
	Source  RecordReference
	Changes RecordUpdate
}

// RecordUpsert chooses insert or update inside the authorized transaction.
// It requires a keyed source and both branches of the ordinary write policy.
type RecordUpsert struct {
	Source  RecordReference
	Changes RecordUpdate
}

// ShareTarget is the address shared by grant/revoke operations. Only exact GUIDs
// and an exact systemusers or teams recipient are accepted.
type ShareTarget struct {
	// Exactly one source form is allowed. TypedSource addresses the
	// action's entity type and primary property, not a guessed plural.
	Source, Recipient        RecordReference
	TypedSource              *TypedRecordTarget
	RecipientPrimaryProperty string
}

// ShareRights is a closed set of modeled explicit rights, not a generic
// Dataverse mask. Valid admits only the modeled rights.
type ShareRights uint8

const (
	ShareRead ShareRights = 1 << iota
	ShareWrite
	ShareDelete
	ShareAssign
	ShareAppend
	ShareAppendTo
)

func (r ShareRights) Valid() bool {
	return r != 0 && r & ^(ShareRead|ShareWrite|ShareDelete|ShareAssign|ShareAppend|ShareAppendTo) == 0
}

// Grantable excludes migration-seeded rights whose HTTP issuance is not implemented.
func (r ShareRights) Grantable() bool {
	return r.Valid() && r&(ShareAppend|ShareAppendTo) == 0
}

type ShareGrant struct {
	ShareTarget
	Rights ShareRights
}

type TypedRecordTarget struct {
	LogicalName, PrimaryProperty, ID string
}

// CustomMutation is a closed union at the transaction boundary. Exactly
// one member must be supplied. No raw request or SQL crosses this port.
type CustomMutation struct {
	Collection     *CollectionReferenceChange
	Patch          *RecordPatch
	UpdateMultiple *RecordUpdateMultiple
	CreateMultiple *RecordCreateMultiple
	UpsertMultiple *RecordUpsertMultiple
	Delete         *RecordDelete
	Create         *RecordCreate
	Upsert         *RecordUpsert
	GrantShare     *ShareGrant
	ModifyShare    *ShareGrant
	RevokeShare    *ShareTarget
}

// Bulk mutations are bounded by raw targets, including duplicates, so they
// cannot multiply the existing transaction or batch work budget.
const MaxMutationUnits = 1000
const MaxBulkFields = 512

type BulkScalarTarget struct {
	LogicalName string
	Fields      map[string]Scalar // named primary for GUID-addressed targets
	Alternate   AlternateKey      // only UpsertMultiple accepts a relative alternate address
}

type RecordUpdateMultiple struct {
	EntitySet string
	Targets   []BulkScalarTarget
}

type RecordCreateMultiple struct {
	EntitySet string
	Targets   []BulkScalarTarget
}

type RecordUpsertMultiple struct {
	EntitySet string
	Targets   []BulkScalarTarget
}

func (m CustomMutation) WorkUnits() int {
	if m.UpsertMultiple != nil {
		return len(m.UpsertMultiple.Targets)
	}
	if m.CreateMultiple != nil {
		return len(m.CreateMultiple.Targets)
	}
	if m.UpdateMultiple != nil {
		return len(m.UpdateMultiple.Targets)
	}
	return 1
}

// MutationResult identifies a singleton record or ordered bulk-created records.
// Other mutations have no result identity. Results are returned only on commit.
type MutationResult struct {
	RecordID  string
	RecordIDs []string
}

type CustomMutationChangesetWriter interface {
	// On failure, index identifies the failed operation (or -1 for a
	// transaction-level failure). No successful prefix may be committed.
	ApplyCustomMutations(ctx context.Context, p security.Principal, changes []CustomMutation) (results []MutationResult, index int, err error)
}
