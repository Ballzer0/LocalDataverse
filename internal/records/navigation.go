package records

import (
	"context"
	"errors"

	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var ErrInvalidNavigationQuery = errors.New("invalid record navigation query")

type RelatedRecord struct {
	Collection *RecordPage
	EntitySet  string
	Values     map[string]*string // nil for an authorized null lookup
}

type CustomNavigator interface {
	CustomRelatedRecord(ctx context.Context, p security.Principal, entitySet, id, navigation string, selected map[string]bool, page PageRequest, collectionOnly bool) (RelatedRecord, error)
}

const MaxRecordExpansions = 8

// RecordExpansion represents one single-valued navigation and its projection.
type RecordExpansion struct {
	Name     string
	Selected map[string]bool
}

type ExpandedRecord struct {
	Values  map[string]*string
	Related map[string]map[string]*string // a nil value is an authorized null lookup
}

type CustomExpander interface {
	CustomExpandedRecord(ctx context.Context, p security.Principal, entitySet, id string, selected map[string]bool, expands []RecordExpansion) (ExpandedRecord, error)
}
