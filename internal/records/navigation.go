package records

import (
	"context"

	"github.com/Ballzer0/LocalDataverse/internal/security"
)

type RelatedRecord struct {
	EntitySet string
	Values    map[string]*string // nil for an authorized null lookup
}

type CustomNavigator interface {
	CustomRelatedRecord(ctx context.Context, p security.Principal, entitySet, id, navigation string, selected map[string]bool) (RelatedRecord, error)
}
