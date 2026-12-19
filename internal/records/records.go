// Package records defines the storage-independent contract for record operations.
package records

import (
	"context"
	"errors"

	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var (
	ErrForbidden = errors.New("operation not permitted")
	ErrNotFound  = errors.New("record not found")
	ErrListLimit = errors.New("record scan limit reached")
)

// Account is the authorized result of the current Accounts record slice.
// Ownership and other policy facts are not exposed through this contract.
type Account struct {
	ID, Name string
	Secret   *string
}

// Backend resolves local principals and executes authorized record operations.
// Resolving a principal does not grant record access: each operation must
// enforce table, row, and secured-field privileges before returning data.
type Backend interface {
	Principal(context.Context, string, []string) (security.Principal, error)
	Accounts(context.Context, security.Principal) ([]Account, error)
	Account(context.Context, security.Principal, string) (Account, error)
	CreateAccount(context.Context, security.Principal, string, *string) (Account, error)
	PatchAccount(context.Context, security.Principal, string, *string, **string) error
	DeleteAccount(context.Context, security.Principal, string) error
}
