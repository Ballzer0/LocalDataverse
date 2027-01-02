package store

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5"
)

const sdkMessageSet = "sdkmessages"
const sdkFilterSet = "sdkmessagefilters"
const sdkMessageTableID = "e11d86aa-6284-4f2d-9000-000000000001"
const sdkFilterTableID = "e11d86aa-6284-4f2d-9000-000000000002"
const sdkUpdateMultipleID = "e11d86aa-6284-4f2d-9000-000000000101"
const sdkUpdateMultipleName = "UpdateMultiple"
const sdkCreateMultipleID = "e11d86aa-6284-4f2d-9000-000000000102"
const sdkCreateMultipleName = "CreateMultiple"

var _ records.SDKDiscoveryReader = (*Store)(nil)

// Validate the fixed migration projection before either advertising or
// executing it. No request-controlled relation or stored message row is
// ever read. These are fixed unsecured system properties, not generic
// routed catalog columns or operator-editable message privileges.
func validateSDKDiscoveryCatalog(ctx context.Context, tx pgx.Tx) error {
	var valid bool
	err := tx.QueryRow(ctx, `WITH expected(id,table_id,logical_name,kind,pk) AS (VALUES
	 ('e11d86aa-6284-4f2d-9000-000000000011'::uuid,$1::uuid,'sdkmessageid','Uniqueidentifier',true),
	 ('e11d86aa-6284-4f2d-9000-000000000012'::uuid,$1::uuid,'name','String',false),
	 ('e11d86aa-6284-4f2d-9000-000000000021'::uuid,$2::uuid,'sdkmessagefilterid','Uniqueidentifier',true),
	 ('e11d86aa-6284-4f2d-9000-000000000022'::uuid,$2::uuid,'name','String',false),
	 ('e11d86aa-6284-4f2d-9000-000000000023'::uuid,$2::uuid,'primaryobjecttypecode','EntityName',false),
	 ('e11d86aa-6284-4f2d-9000-000000000024'::uuid,$2::uuid,'sdkmessageid','Lookup',false))
	 SELECT (SELECT count(*) FROM catalog_tables WHERE id IN ($1,$2))=2
	  AND (SELECT count(*) FROM catalog_attributes WHERE table_id IN ($1,$2))=6
	  AND NOT EXISTS(SELECT 1 FROM expected e LEFT JOIN catalog_attributes a ON a.id=e.id AND a.table_id=e.table_id AND a.logical_name=e.logical_name AND a.attribute_type=e.kind AND a.is_primary_id=e.pk WHERE a.id IS NULL OR a.is_secured OR a.allow_custom_create OR a.allow_custom_update OR a.allow_lookup_property_read OR a.allow_multiselect_read OR a.allow_ownership_property_read)
	  AND NOT EXISTS(SELECT 1 FROM catalog_record_routes WHERE table_id IN ($1,$2))
	  AND (SELECT count(*) FROM catalog_lookup_targets WHERE attribute_id='e11d86aa-6284-4f2d-9000-000000000024')=1
	  AND EXISTS(SELECT 1 FROM catalog_lookup_targets WHERE attribute_id='e11d86aa-6284-4f2d-9000-000000000024' AND target_table_id=$1)
	  AND EXISTS(SELECT 1 FROM catalog_one_to_many_relationships
	    WHERE id='e11d86aa-6284-4f2d-9000-000000000031'
	      AND referencing_attribute_id='e11d86aa-6284-4f2d-9000-000000000024' AND referenced_table_id=$1
	      AND referencing_navigation='sdkmessageid' AND referenced_navigation='sdkmessageid_sdkmessagefilter'
	      AND NOT allow_record_navigation AND NOT allow_reverse_navigation)`, sdkMessageTableID, sdkFilterTableID).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("invalid fixed SDK discovery catalog")
	}
	return nil
}

func appendSDKDiscoveryReadSets(ctx context.Context, tx pgx.Tx, sets []records.ReadSet) ([]records.ReadSet, error) {
	if err := validateSDKDiscoveryCatalog(ctx, tx); err != nil {
		return nil, err
	}
	return append(sets,
		records.ReadSet{MetadataID: sdkMessageTableID, EntitySet: sdkMessageSet, LogicalName: "sdkmessage", PrimaryKey: "sdkmessageid",
			Properties: []records.ReadProperty{{Name: "sdkmessageid", Kind: "Uniqueidentifier", ReadOnly: true}, {Name: "name", Kind: "String", ReadOnly: true}}},
		records.ReadSet{MetadataID: sdkFilterTableID, EntitySet: sdkFilterSet, LogicalName: "sdkmessagefilter", PrimaryKey: "sdkmessagefilterid",
			Properties: []records.ReadProperty{{Name: "sdkmessagefilterid", Kind: "Uniqueidentifier", ReadOnly: true}, {Name: "name", Kind: "String", ReadOnly: true}, {Name: "primaryobjecttypecode", Kind: "String", ReadOnly: true}, {Name: "_sdkmessageid_value", Kind: "LookupValue", ReadOnly: true}},
			Navigation: []records.ReadNavigation{{Name: "sdkmessageid", TargetSet: sdkMessageSet, TargetLogicalName: "sdkmessage", LookupProperty: "_sdkmessageid_value", TargetPrimaryKey: "sdkmessageid"}}}), nil
}

// Stable local UUIDv8 identity derived from immutable catalog ID and the
// fixed SDK message identity. This is not a tenant GUID, version or grant.
// The hash is only an identity namespace, never a security primitive.
func sdkFilterID(tableID, messageID string) string {
	sum := sha256.Sum256([]byte("LocalDataverse/sdkmessagefilter/v1/" + strings.ToLower(tableID) + "/" + messageID))
	id := sum[:16]
	id[6] = (id[6] & 0x0f) | 0x80
	id[8] = (id[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

func (s *Store) SDKDiscovery(ctx context.Context, p security.Principal, q records.SDKDiscoveryQuery) ([]records.SDKDiscoveryRow, int, error) {
	if q.EntitySet != sdkFilterSet && q.EntitySet != sdkMessageSet ||
		(q.ID != "" && !validCustomGUID(q.ID)) || q.Top < -1 || q.Top > records.MaxCustomTop ||
		(q.LogicalName != "" && !recordIdentifier.MatchString(q.LogicalName)) ||
		(q.EntitySet == sdkMessageSet && q.LogicalName != "") || (q.ID != "" && (q.LogicalName != "" || q.MessageName != "" || q.Top != -1)) {
		return nil, 0, records.ErrInvalidUpdate
	}
	// Both are organization-owned system projections. A filter query
	// independently requires access to the related message table too,
	// even when the requested message/table pair is not implemented.
	scope := security.Record{OrganizationOwned: true}
	if !security.Can(p, sdkMessageSet, "read", scope) || (q.EntitySet == sdkFilterSet && !security.Can(p, sdkFilterSet, "read", scope)) {
		return nil, 0, records.ErrForbidden
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	if err = validateSDKDiscoveryCatalog(ctx, tx); err != nil {
		return nil, 0, err
	}
	out := make([]records.SDKDiscoveryRow, 0)
	messages := []struct {
		id, name string
		enabled  func(records.ReadSet) bool
	}{
		{sdkUpdateMultipleID, sdkUpdateMultipleName, func(s records.ReadSet) bool { return s.UpdateMultiple }},
		{sdkCreateMultipleID, sdkCreateMultipleName, func(s records.ReadSet) bool { return s.CreateMultiple }},
	}
	var sets []records.ReadSet
	if q.EntitySet == sdkFilterSet && (q.MessageName == "" || q.MessageName == sdkUpdateMultipleName || q.MessageName == sdkCreateMultipleName) {
		sets, err = nativeReadSets(ctx, tx, q.LogicalName)
		if err != nil {
			return nil, 0, err
		}
	}
	seen := map[string]bool{}
	for _, message := range messages {
		if q.MessageName != "" && q.MessageName != message.name {
			continue
		}
		if q.EntitySet == sdkMessageSet {
			if q.ID == "" || strings.EqualFold(q.ID, message.id) {
				out = append(out, records.SDKDiscoveryRow{ID: message.id, Name: message.name})
			}
			continue
		}
		for _, set := range sets {
			if !message.enabled(set) {
				continue
			}
			id := sdkFilterID(set.MetadataID, message.id)
			if seen[id] {
				return nil, 0, fmt.Errorf("duplicate SDK capability identity")
			}
			seen[id] = true
			if q.ID != "" && !strings.EqualFold(q.ID, id) {
				continue
			}
			out = append(out, records.SDKDiscoveryRow{ID: id, Name: message.name, LogicalName: set.LogicalName, MessageID: message.id})
		}
	}

	count := len(out)
	if q.ID != "" && count == 0 {
		return nil, 0, records.ErrNotFound
	}
	if q.Top >= 0 && q.Top < count {
		out = out[:q.Top]
	} else if q.Top < 0 && count > records.MaxCustomTop {
		return nil, 0, records.ErrListLimit
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	return out, count, nil
}
