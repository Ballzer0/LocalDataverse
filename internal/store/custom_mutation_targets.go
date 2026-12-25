package store

import (
	"maps"

	"github.com/Ballzer0/LocalDataverse/internal/records"
)

// Mutation references to earlier creates are not record IDs until the
// transaction executes them. Preflight validates ordering and type against
// the same typed group, including for callers other than the HTTP parser.
func validPriorCreateReferences(changes []records.CustomMutation, i int) bool {
	m := changes[i]
	valid := func(ref *records.RecordReference) bool {
		if ref == nil || ref.PriorCreate == 0 {
			return true
		}
		if ref.ID != "" || ref.Alternate != nil || ref.PriorCreate < 1 || ref.PriorCreate > i {
			return false
		}
		creator := changes[ref.PriorCreate-1].Create
		return creator != nil && ref.EntitySet == creator.Source.EntitySet
	}
	if m.Collection != nil {
		return valid(&m.Collection.Source) && valid(&m.Collection.Target)
	}
	var updates records.RecordUpdate
	switch {
	case m.Create != nil:
		updates = m.Create.Changes
	case m.Patch != nil:
		if !valid(&m.Patch.Source) {
			return false
		}
		updates = m.Patch.Changes
	case m.Delete != nil:
		return valid(&m.Delete.Source)
	case m.Upsert != nil:
		if !valid(&m.Upsert.Source) {
			return false
		}
		updates = m.Upsert.Changes
	}
	for _, target := range updates.References {
		if !valid(target) {
			return false
		}
	}
	return true
}

// Resolve using only results from this attempt, not from a prior aborted
// transaction. Copy affected maps/operations; retries must preserve the
// original plan. Resolved references take the ordinary authorization path.
func resolvePriorCreateReferences(m records.CustomMutation, prior []records.MutationResult) (records.CustomMutation, error) {
	resolve := func(ref *records.RecordReference) (*records.RecordReference, error) {
		if ref == nil || ref.PriorCreate == 0 {
			return ref, nil
		}
		if ref.PriorCreate < 1 || ref.PriorCreate > len(prior) {
			return nil, records.ErrInvalidUpdate
		}
		id := prior[ref.PriorCreate-1].RecordID
		if !validCustomGUID(id) {
			return nil, records.ErrInvalidUpdate
		}
		return &records.RecordReference{EntitySet: ref.EntitySet, ID: id}, nil
	}
	update := func(changes records.RecordUpdate) (records.RecordUpdate, error) {
		for _, ref := range changes.References {
			if ref != nil && ref.PriorCreate != 0 {
				changes.References = maps.Clone(changes.References)
				for name, original := range changes.References {
					resolved, err := resolve(original)
					if err != nil {
						return records.RecordUpdate{}, err
					}
					changes.References[name] = resolved
				}
				break
			}
		}
		return changes, nil
	}
	var err error
	switch {
	case m.Collection != nil:
		copy := *m.Collection
		source, err := resolve(&copy.Source)
		if err != nil {
			return records.CustomMutation{}, err
		}
		copy.Source = *source
		target, err := resolve(&copy.Target)
		if err != nil {
			return records.CustomMutation{}, err
		}
		copy.Target = *target
		m.Collection = &copy
	case m.Create != nil:
		copy := *m.Create
		copy.Changes, err = update(copy.Changes)
		m.Create = &copy
	case m.Patch != nil:
		copy := *m.Patch
		source, err := resolve(&copy.Source)
		if err != nil {
			return records.CustomMutation{}, err
		}
		copy.Source = *source
		copy.Changes, err = update(copy.Changes)
		if err != nil {
			return records.CustomMutation{}, err
		}
		m.Patch = &copy
	case m.Delete != nil:
		copy := *m.Delete
		source, err := resolve(&copy.Source)
		if err != nil {
			return records.CustomMutation{}, err
		}
		copy.Source = *source
		m.Delete = &copy
	case m.Upsert != nil:
		copy := *m.Upsert
		source, err := resolve(&copy.Source)
		if err != nil {
			return records.CustomMutation{}, err
		}
		copy.Source = *source
		copy.Changes, err = update(copy.Changes)
		if err != nil {
			return records.CustomMutation{}, err
		}
		m.Upsert = &copy
	}
	return m, err
}
