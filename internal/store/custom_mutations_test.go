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
	bulk := &records.RecordUpdateMultiple{EntitySet: "fixtures", Targets: make([]records.BulkScalarTarget, records.MaxMutationUnits)}
	bulkCreate := &records.RecordCreateMultiple{EntitySet: "fixtures", Targets: make([]records.BulkScalarTarget, records.MaxMutationUnits)}
	bulkUpsert := &records.RecordUpsertMultiple{EntitySet: "fixtures", Targets: make([]records.BulkScalarTarget, records.MaxMutationUnits)}
	for _, tc := range []struct {
		changes []records.CustomMutation
		index   int
	}{
		{nil, -1},
		{make([]records.CustomMutation, 1001), -1},
		{[]records.CustomMutation{{}}, 0},
		{[]records.CustomMutation{{Patch: patch, Delete: del}}, 0},
		{[]records.CustomMutation{{UpdateMultiple: bulk, Patch: patch}}, 0},
		{[]records.CustomMutation{{UpdateMultiple: &records.RecordUpdateMultiple{EntitySet: "fixtures"}}}, 0},
		{[]records.CustomMutation{{UpdateMultiple: bulk}, {Patch: patch}}, 1},
		{[]records.CustomMutation{{CreateMultiple: bulkCreate, UpdateMultiple: bulk}}, 0},
		{[]records.CustomMutation{{CreateMultiple: &records.RecordCreateMultiple{EntitySet: "fixtures"}}}, 0},
		{[]records.CustomMutation{{CreateMultiple: bulkCreate}, {Patch: patch}}, 1},
		{[]records.CustomMutation{{UpsertMultiple: bulkUpsert, Patch: patch}}, 0},
		{[]records.CustomMutation{{UpsertMultiple: bulkUpsert}, {Patch: patch}}, 1},
		{[]records.CustomMutation{{UpsertMultiple: &records.RecordUpsertMultiple{EntitySet: "fixtures"}}}, 0},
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

func TestPriorCreateTargetValidationAndRetryIsolation(t *testing.T) {
	s := &Store{}
	create := records.CustomMutation{Create: &records.RecordCreate{Source: records.RecordReference{EntitySet: "parents"}}}
	target := &records.RecordReference{EntitySet: "parents", PriorCreate: 1}
	bind := records.CustomMutation{Create: &records.RecordCreate{Source: records.RecordReference{EntitySet: "children"}, Changes: records.RecordUpdate{References: map[string]*records.RecordReference{"parent": target}}}}
	if !validPriorCreateReferences([]records.CustomMutation{create, bind}, 1) {
		t.Fatal("valid prior create rejected")
	}
	for _, tc := range []records.RecordReference{
		{EntitySet: "parents", PriorCreate: 2},
		{EntitySet: "other", PriorCreate: 1},
		{EntitySet: "parents", PriorCreate: 1, ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"},
		{EntitySet: "parents", PriorCreate: -1},
	} {
		bad := bind
		c := *bad.Create
		c.Changes.References = map[string]*records.RecordReference{"parent": &tc}
		bad.Create = &c
		if results, index, err := s.ApplyCustomMutations(context.Background(), security.Principal{}, []records.CustomMutation{create, bad}); results != nil || index != 1 || !errors.Is(err, records.ErrInvalidUpdate) {
			t.Fatalf("invalid dependency accepted: %v %d %v", tc, index, err)
		}
	}
	// The exact same immutable plan resolves different generated keys on
	// retries. A plain record reference never accepts the deferred marker.
	if validReferenceIdentity(*target) {
		t.Fatal("unresolved reference accepted outside changeset")
	}
	for _, id := range []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"} {
		resolved, err := resolvePriorCreateReferences(bind, []records.MutationResult{{RecordID: id}})
		if err != nil || resolved.Create.Changes.References["parent"].ID != id || resolved.Create.Changes.References["parent"].PriorCreate != 0 ||
			target.ID != "" || target.PriorCreate != 1 {
			t.Fatalf("mutation plan was changed: %+v %v", resolved, err)
		}
	}
}

func TestPriorCreateSourceValidationAndRetryIsolation(t *testing.T) {
	s := &Store{}
	create := records.CustomMutation{Create: &records.RecordCreate{Source: records.RecordReference{EntitySet: "parents"}}}
	deferred := records.RecordReference{EntitySet: "parents", PriorCreate: 1}
	patch := records.CustomMutation{Patch: &records.RecordPatch{Source: deferred}}
	if !validPriorCreateReferences([]records.CustomMutation{create, patch}, 1) {
		t.Fatal("valid source dependency rejected")
	}
	for _, ref := range []records.RecordReference{
		{EntitySet: "parents", PriorCreate: 2},
		{EntitySet: "other", PriorCreate: 1},
		{EntitySet: "parents", PriorCreate: 1, ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"},
	} {
		bad := records.CustomMutation{Patch: &records.RecordPatch{Source: ref}}
		if results, index, err := s.ApplyCustomMutations(context.Background(), security.Principal{}, []records.CustomMutation{create, bad}); results != nil || index != 1 || !errors.Is(err, records.ErrInvalidUpdate) {
			t.Fatalf("invalid prior source: %v %d %v", ref, index, err)
		}
	}
	if results, index, err := s.ApplyCustomMutations(context.Background(), security.Principal{}, []records.CustomMutation{create, {Create: &records.RecordCreate{Source: deferred}}}); results != nil || index != 1 || !errors.Is(err, records.ErrInvalidUpdate) {
		t.Fatal("create with deferred source accepted")
	}
	for _, id := range []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"} {
		resolved, err := resolvePriorCreateReferences(patch, []records.MutationResult{{RecordID: id}})
		if err != nil || resolved.Patch.Source.ID != id || resolved.Patch.Source.PriorCreate != 0 || patch.Patch.Source.PriorCreate != 1 || patch.Patch.Source.ID != "" {
			t.Fatalf("source plan mutated: %+v %v", resolved, err)
		}
	}
}

// A prefetched column set cannot cross a route or operation boundary,
// even if the caller would otherwise have permission on both routes.
func TestWriteColumnFactsDoNotCrossRoutesOrOperations(t *testing.T) {
	facts := &writeColumnFacts{route: customRoute{tableID: "a", relation: "r", primary: "id"}, operation: "write", columns: map[string]writableColumn{}}
	for _, tc := range []struct {
		route customRoute
		op    string
	}{
		{customRoute{tableID: "b", relation: "r", primary: "id"}, "write"},
		{facts.route, "create"},
	} {
		if fields, err := customWriteFieldsWithColumns(context.Background(), nil, security.Principal{Admin: true}, tc.route, "fixtures", tc.op, nil, facts); fields != nil || !errors.Is(err, records.ErrInvalidUpdate) {
			t.Fatalf("facts escaped binding: %v %v", fields, err)
		}
	}
}
