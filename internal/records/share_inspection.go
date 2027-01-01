package records

import (
	"context"

	"github.com/Ballzer0/LocalDataverse/internal/security"
)

// SharedPrincipal represents an explicit, current-incarnation grant,
// not an effective access decision or proof of a recipient's membership.
type SharedPrincipal struct {
	ID, LogicalName, PrimaryProperty string
	Rights                           ShareRights
}

const MaxSharedPrincipals = 1000

// ShareInspector is an authorized read-only application port. It never
// accepts a caller-supplied scope or returns policy storage details.
type ShareInspector interface {
	SharedPrincipals(context.Context, security.Principal, RecordReference) ([]SharedPrincipal, error)
}
