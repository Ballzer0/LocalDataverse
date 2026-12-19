package records

import (
	"context"
	"errors"

	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var ErrInvalidProjection = errors.New("invalid record projection")

// CustomReader is the read-only port for explicitly registered custom tables.
// A nil projection requests all supported readable properties. The primary key
// is always included. Fields absent from the result must not be inferred.
type CustomReader interface {
	CustomRecord(ctx context.Context, p security.Principal, entitySet, id string, selected map[string]bool) (map[string]*string, error)
}
