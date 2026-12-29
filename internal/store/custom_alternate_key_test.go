package store

import (
	"context"
	"errors"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
)

// These guards also reject a previously resolved read address before any
// SQL lock or creation input can be materialized. Passing nil tx makes an
// accidental DB access fail the test rather than relying on fixture grants.
func TestOwnedLookupReadAddressCannotEnterMutationHelpers(t *testing.T) {
	ctx := context.Background()
	key := resolvedAlternateKey{readOnlyLookup: true}
	route := customRoute{}
	if _, err := lockResolvedAlternateRecord(ctx, nil, route, key); !errors.Is(err, records.ErrInvalidAlternateKey) {
		t.Fatalf("exclusive mutation lock: %v", err)
	}
	if _, err := lockResolvedAlternateRecordShared(ctx, nil, route, key); !errors.Is(err, records.ErrInvalidAlternateKey) {
		t.Fatalf("shared mutation lock: %v", err)
	}
	if _, err := alternateCreateInputs(ctx, nil, route, records.RecordUpdate{}, key); !errors.Is(err, records.ErrInvalidAlternateKey) {
		t.Fatalf("create inputs: %v", err)
	}
}
