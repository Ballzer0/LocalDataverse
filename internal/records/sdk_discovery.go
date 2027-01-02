package records

import (
	"context"

	"github.com/Ballzer0/LocalDataverse/internal/security"
)

// A closed read-only capability query, not a generic SQL/message registry.
type SDKDiscoveryQuery struct {
	EntitySet, ID, LogicalName, MessageName string
	Top                                     int // -1: default bounded collection
}

type SDKDiscoveryRow struct {
	ID, Name, LogicalName, MessageID string
}

type SDKDiscoveryReader interface {
	SDKDiscovery(ctx context.Context, p security.Principal, q SDKDiscoveryQuery) ([]SDKDiscoveryRow, int, error)
}
