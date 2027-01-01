package records

import (
	"context"

	"github.com/Ballzer0/LocalDataverse/internal/security"
)

// RecordAccessRights reports modeled effective row scope, not an explicit
// share mask, a field grant, or a promise that a particular mutation succeeds.
// These internal bits are intentionally not the Dataverse numeric enum.
type RecordAccessRights uint8

const (
	AccessRead RecordAccessRights = 1 << iota
	AccessWrite
	AccessDelete
	AccessShare
	AccessAssign
)

// PrincipalAccessInspector accepts the exact bound systemuser identity.
// Only the authenticated user's own current role/claim context is supported;
// it must never resolve another user using the requester's group claims.
type PrincipalAccessInspector interface {
	PrincipalAccess(context.Context, security.Principal, string, RecordReference) (RecordAccessRights, error)
}
