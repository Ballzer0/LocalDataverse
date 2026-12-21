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
