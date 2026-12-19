package records

import (
	"context"
	"errors"

	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var ErrInvalidProjection = errors.New("invalid record projection")

const MaxCustomTop = 1000

// CustomReader is the read-only port for explicitly registered custom tables.
// A nil projection requests all supported readable properties. The primary key
// is always included. Fields absent from the result must not be inferred.
type CustomReader interface {
	// CustomRecords uses a primary-key order. A top of -1 requests the
	// complete collection and returns ErrListLimit instead of truncating.
	CustomRecords(ctx context.Context, p security.Principal, entitySet string, selected map[string]bool, top int) ([]map[string]*string, error)
	CustomRecord(ctx context.Context, p security.Principal, entitySet, id string, selected map[string]bool) (map[string]*string, error)
}

// ReadModel is the discoverable subset of migration-defined record routes.
// It describes shape only, independent of the calling principal's grants.
type ReadModel interface {
	CustomReadSets(context.Context) ([]ReadSet, error)
}

type ReadSet struct {
	EntitySet, LogicalName, PrimaryKey string
	Properties                         []ReadProperty
}

type ReadProperty struct {
	Name string
	Kind string
}
