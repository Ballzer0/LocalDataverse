package store

import (
	"context"
	"errors"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

func TestCustomMutationUnionRejectsMalformedGroupBeforeOpeningTransaction(t *testing.T) {
	s := &Store{} // no pool: validation must precede transaction acquisition
	source := records.RecordReference{EntitySet: "fixtures", ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}
	patch := &records.RecordPatch{Source: source}
	create := &records.RecordCreate{Source: source}
	upsert := &records.RecordUpsert{Source: source}
	del := &records.RecordDelete{Source: source}
	collection := &records.CollectionReferenceChange{Source: source, Target: source, Navigation: "links"}
	for _, tc := range []struct {
		changes []records.CustomMutation
		index   int
	}{
		{nil, -1},
		{make([]records.CustomMutation, 1001), -1},
		{[]records.CustomMutation{{}}, 0},
		{[]records.CustomMutation{{Patch: patch, Delete: del}}, 0},
		{[]records.CustomMutation{{Create: create, Patch: patch}}, 0},
		{[]records.CustomMutation{{Create: create, Upsert: upsert}}, 0},
		{[]records.CustomMutation{{Upsert: &records.RecordUpsert{Source: records.RecordReference{EntitySet: "fixtures"}}}}, 0},
		{[]records.CustomMutation{{Create: &records.RecordCreate{Source: records.RecordReference{EntitySet: "fixtures", ID: "bad"}}}}, 0},
		{[]records.CustomMutation{{Create: &records.RecordCreate{Source: records.RecordReference{EntitySet: "fixtures", Alternate: records.AlternateKey{}}}}}, 0},
		{[]records.CustomMutation{{Collection: collection, Delete: del}}, 0},
		{[]records.CustomMutation{{Patch: patch}, {Delete: &records.RecordDelete{Source: records.RecordReference{EntitySet: "fixtures", ID: "bad"}}}}, 1},
	} {
		results, index, err := s.ApplyCustomMutations(context.Background(), security.Principal{}, tc.changes)
		if results != nil || index != tc.index || !errors.Is(err, records.ErrInvalidUpdate) {
			t.Fatalf("malformed group: index=%d err=%v", index, err)
		}
	}
}
