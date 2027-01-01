package store

import (
	"context"
	"errors"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/jackc/pgx/v5/pgconn"
)

// This runs with the real restricted service login and existing tracked
// fixture, after earlier owned mutation cases have restored its policy.
func testGroupTeamRuntime(t *testing.T, ctx context.Context, operator, runtime *Store, bu string) {
	t.Helper()
	const team = "7a0a4321-cb72-42c8-9c03-dbafa4123031"
	const group = "7a0a4321-cb72-42c8-9c03-dbafa4123032"
	const legacy = "7a0a4321-cb72-42c8-9c03-dbafa4123033"
	const legacyRow = "7a0a4321-cb72-42c8-9c03-dbafa4123034"
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := operator.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DELETE FROM principal_roles WHERE principal_id=$1 AND role_id=$2`, lifecycleReaderID, lifecycleRole)
	defer func() {
		exec(`UPDATE catalog_record_routes SET require_registered_teams=false,allow_owned_assign_user=false,allow_owned_assign_team=false WHERE table_id=$1`, lifecycleTableID)
		exec(`DELETE FROM record_data.runtime_lifecycle_rows WHERE id IN ($1,$2)`, lifecycleRowID, legacyRow)
		exec(`DELETE FROM group_roles WHERE group_id IN ($1,$2)`, group, legacy)
		exec(`INSERT INTO principal_roles VALUES($1,$2)`, lifecycleReaderID, lifecycleRole)
		// Explicit disposable fixture teardown under migration authority.
		tx, err := operator.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, `ALTER TABLE group_teams DISABLE TRIGGER ldv_group_team_identity`); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, `DELETE FROM group_teams WHERE id IN ($1,$2)`, team, legacy); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, `ALTER TABLE group_teams ENABLE ALWAYS TRIGGER ldv_group_team_identity`); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}()
	exec(`INSERT INTO group_teams(id,entra_group_id,business_unit,name) VALUES($1,$2,$3,'Runtime mapped')`, team, group, bu)
	exec(`INSERT INTO group_roles VALUES($1,$2,$3,false),($4,$2,$3,false)`, group, lifecycleRole, bu, legacy)
	exec(`INSERT INTO record_data.runtime_lifecycle_rows(id,title,_ldv_owner_team,_ldv_business_unit)
		VALUES($1,'mapped',$2,$3),($4,'legacy',$5,$3)`, lifecycleRowID, team, bu, legacyRow, legacy)
	p, err := runtime.Principal(ctx, lifecycleReaderID, []string{group, group})
	if err != nil || p.Admin || len(p.Teams) != 1 || p.Teams[0] != team || len(p.Grants) != 1 || p.Grants[0].Team != team || p.Grants[0].DirectBasic {
		t.Fatalf("runtime team resolution %+v %v", p, err)
	}
	if _, err = runtime.CustomRecord(ctx, p, lifecycleSet, lifecycleRowID, nil); err != nil {
		t.Fatal(err)
	}
	// A reserved local ID is not a signed group membership.
	collision, err := runtime.Principal(ctx, lifecycleReaderID, []string{team})
	if err != nil || len(collision.Teams) != 0 || security.HasPrivilege(collision, lifecycleSet, "read") {
		t.Fatalf("local-ID claim inherited membership %+v %v", collision, err)
	}
	legacyPrincipal, err := runtime.Principal(ctx, lifecycleReaderID, []string{legacy})
	if err != nil || len(legacyPrincipal.Teams) != 1 || legacyPrincipal.Teams[0] != legacy {
		t.Fatalf("legacy group %+v %v", legacyPrincipal, err)
	}
	if _, err = runtime.CustomRecord(ctx, legacyPrincipal, lifecycleSet, legacyRow, nil); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE catalog_record_routes SET require_registered_teams=true WHERE table_id=$1`, lifecycleTableID)
	if _, err = runtime.CustomRecord(ctx, legacyPrincipal, lifecycleSet, legacyRow, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("unregistered strict owner %v", err)
	}
	// Same-ID conversion preserves the existing legitimate owner and
	// assigned group role, unlike a distinct-ID collision.
	exec(`INSERT INTO group_teams(id,entra_group_id,business_unit,name) VALUES($1,$1,$2,'Legacy conversion')`, legacy, bu)
	legacyPrincipal, err = runtime.Principal(ctx, lifecycleReaderID, []string{legacy})
	if err != nil || !security.HasPrivilege(legacyPrincipal, lifecycleSet, "read") {
		t.Fatalf("same-ID conversion %+v %v", legacyPrincipal, err)
	}
	if _, err = runtime.CustomRecord(ctx, legacyPrincipal, lifecycleSet, legacyRow, nil); err != nil {
		t.Fatal(err)
	}
	// The same source projection works under the restricted runtime
	// login; the target directory remains metadata-only.
	const userCatalog = "7a0a4321-cb72-42c8-9c03-dbafa4123035"
	const teamCatalog = "7a0a4321-cb72-42c8-9c03-dbafa4123036"
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name) VALUES
		($1,'systemuser','SystemUser','systemusers','systemuserid','fullname','OrganizationOwned','systemusers'),
		($2,'team','Team','teams','teamid','name','OrganizationOwned','teams')`, userCatalog, teamCatalog)
	defer func() {
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name='ownerid'`, lifecycleTableID)
		exec(`DELETE FROM catalog_tables WHERE id IN ($1,$2)`, userCatalog, teamCatalog)
	}()
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,allow_ownership_property_read)
		VALUES(gen_random_uuid(),$1,'ownerid','OwnerId','Owner',true)`, lifecycleTableID)
	exec(`INSERT INTO catalog_lookup_targets(attribute_id,attribute_type,target_table_id)
		SELECT id,attribute_type,$2::uuid FROM catalog_attributes WHERE table_id=$1 AND logical_name='ownerid'
		UNION ALL SELECT id,attribute_type,$3::uuid FROM catalog_attributes WHERE table_id=$1 AND logical_name='ownerid'`, lifecycleTableID, userCatalog, teamCatalog)
	annCtx := records.WithAnnotations(ctx, records.AnnotationOptions{LookupLogicalName: true, Formatted: true, AssociatedNavigation: true})
	row, err := runtime.CustomRecord(annCtx, p, lifecycleSet, lifecycleRowID, map[string]bool{"_ownerid_value": true})
	if err != nil || row.Values["_ownerid_value"].Value() != team ||
		row.LookupIdentities["_ownerid_value"].LogicalName != "team" || row.LookupIdentities["_ownerid_value"].Navigation != "" || len(row.Formatted) != 0 {
		t.Fatalf("restricted owner projection %+v %v", row, err)
	}
	// The directory has an independent read privilege and the fixed
	// projection works under the actual migration-provisioned login.
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id) VALUES
		(gen_random_uuid(),$1,'teamid','TeamId','Uniqueidentifier',true),
		(gen_random_uuid(),$1,'name','Name','String',false)`, teamCatalog)
	defer exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, teamCatalog)
	exec(`UPDATE catalog_tables SET allow_team_directory_read=true WHERE id=$1`, teamCatalog)
	if _, err = runtime.CustomRecord(ctx, p, "teams", team, nil); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("source owner granted directory read: %v", err)
	}
	exec(`INSERT INTO role_grants VALUES($1,'teams','read','global')`, lifecycleRole)
	labelPrincipal, err := runtime.Principal(ctx, lifecycleReaderID, []string{group})
	if err != nil {
		t.Fatal(err)
	}
	row, err = runtime.CustomRecord(annCtx, labelPrincipal, lifecycleSet, lifecycleRowID, map[string]bool{"_ownerid_value": true})
	if err != nil || row.Formatted["_ownerid_value"] != "Runtime mapped" || row.Values["_ownerid_value"].Value() != team ||
		row.LookupIdentities["_ownerid_value"].LogicalName != "team" || row.LookupIdentities["_ownerid_value"].Navigation != "" {
		t.Fatalf("restricted owner label %+v %v", row, err)
	}
	dirPrincipal, err := runtime.Principal(ctx, lifecycleReaderID, []string{legacy})
	if err != nil {
		t.Fatal(err)
	}
	page, err := runtime.CustomRecords(ctx, dirPrincipal, "teams", nil, records.PageRequest{Top: -1, PageSize: 1, Count: true, Order: []records.RecordOrder{{Field: "name"}}})
	if err != nil || len(page.Rows) != 1 || page.Count == nil || *page.Count != 2 || page.NextAfter == "" || len(page.Rows[0].Values) != 2 {
		t.Fatalf("restricted directory page %+v %v", page, err)
	}
	second, err := runtime.CustomRecords(ctx, dirPrincipal, "teams", nil, records.PageRequest{Top: -1, PageSize: 1, After: page.NextAfter, Count: true, Order: []records.RecordOrder{{Field: "name"}}})
	if err != nil || len(second.Rows) != 1 || second.Rows[0].Values["teamid"].Value() != team || second.NextAfter != "" {
		t.Fatalf("restricted directory continuation %+v %v", second, err)
	}
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='teams'`, lifecycleRole)
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, team)
	p, err = runtime.Principal(ctx, lifecycleReaderID, []string{group})
	if err != nil || len(p.Teams) != 0 || len(p.Grants) != 0 || p.Admin {
		t.Fatalf("inactive mapped team fell back %+v %v", p, err)
	}
	if _, err = runtime.CustomRecord(ctx, p, lifecycleSet, lifecycleRowID, nil); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("inactive team runtime read %v", err)
	}
	// Deactivation revokes the group's grants, but does not erase
	// directory identity for an independently authorized caller.
	exec(`INSERT INTO role_grants VALUES($1,'teams','read','global')`, lifecycleRole)
	defer exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='teams'`, lifecycleRole)
	dirPrincipal, err = runtime.Principal(ctx, lifecycleReaderID, []string{legacy})
	if err != nil {
		t.Fatal(err)
	}
	row, err = runtime.CustomRecord(ctx, dirPrincipal, "teams", team, nil)
	if err != nil || row.Values["name"].Value() != "Runtime mapped" || len(row.Values) != 2 {
		t.Fatalf("retained team directory %+v %v", row, err)
	}
	// The same restricted login sees only independently granted
	// system-user fields. A name is not an authentication credential.
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured) VALUES
		(gen_random_uuid(),$1,'systemuserid','SystemUserId','Uniqueidentifier',true,false),
		(gen_random_uuid(),$1,'fullname','FullName','String',false,true)`, userCatalog)
	defer exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, userCatalog)
	exec(`UPDATE catalog_tables SET allow_user_directory_read=true WHERE id=$1`, userCatalog)
	exec(`UPDATE principals SET directory_fullname='Runtime reader' WHERE id=$1`, lifecycleReaderID)
	defer exec(`UPDATE principals SET directory_fullname=NULL WHERE id=$1`, lifecycleReaderID)
	if _, err = runtime.CustomRecord(ctx, dirPrincipal, "systemusers", lifecycleReaderID, nil); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("team directory grant implied user directory: %v", err)
	}
	exec(`INSERT INTO role_grants VALUES($1,'systemusers','read','global')`, lifecycleRole)
	defer exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='systemusers'`, lifecycleRole)
	dirPrincipal, err = runtime.Principal(ctx, lifecycleReaderID, []string{legacy})
	if err != nil {
		t.Fatal(err)
	}
	row, err = runtime.CustomRecord(ctx, dirPrincipal, "systemusers", lifecycleReaderID, nil)
	if err != nil || len(row.Values) != 1 || row.Values["systemuserid"].Value() != lifecycleReaderID {
		t.Fatalf("restricted directory field grant %+v %v", row, err)
	}
	// Use a genuinely user-owned tracked row and an independently
	// resolved Basic Read grant under the real restricted database login.
	exec(`UPDATE group_roles SET direct_basic=true WHERE group_id=$1 AND role_id=$2`, legacy, lifecycleRole)
	exec(`UPDATE record_data.runtime_lifecycle_rows SET _ldv_owner_id=$1,_ldv_owner_team=NULL WHERE id=$2`, lifecycleReaderID, legacyRow)
	dirPrincipal, err = runtime.Principal(ctx, lifecycleReaderID, []string{legacy})
	if err != nil {
		t.Fatal(err)
	}
	row, err = runtime.CustomRecord(annCtx, dirPrincipal, lifecycleSet, legacyRow, map[string]bool{"_ownerid_value": true})
	if err != nil || row.Values["_ownerid_value"].Value() != lifecycleReaderID || row.LookupIdentities["_ownerid_value"].LogicalName != "systemuser" || len(row.Formatted) != 0 {
		t.Fatalf("restricted secured owner name %+v %v", row, err)
	}
	exec(`INSERT INTO role_field_grants VALUES($1,'systemusers','fullname','read')`, lifecycleRole)
	defer exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='systemusers'`, lifecycleRole)
	dirPrincipal, err = runtime.Principal(ctx, lifecycleReaderID, []string{legacy})
	if err != nil {
		t.Fatal(err)
	}
	row, err = runtime.CustomRecord(ctx, dirPrincipal, "systemusers", lifecycleReaderID, nil)
	if err != nil || len(row.Values) != 2 || row.Values["fullname"].Value() != "Runtime reader" {
		t.Fatalf("restricted user name %+v %v", row, err)
	}
	row, err = runtime.CustomRecord(annCtx, dirPrincipal, lifecycleSet, legacyRow, map[string]bool{"_ownerid_value": true})
	if err != nil || row.Values["_ownerid_value"].Value() != lifecycleReaderID || row.Formatted["_ownerid_value"] != "Runtime reader" ||
		row.LookupIdentities["_ownerid_value"].LogicalName != "systemuser" || row.LookupIdentities["_ownerid_value"].Navigation != "" {
		t.Fatalf("restricted user owner label %+v %v", row, err)
	}
	// Business-unit identity is separately authorized under the same
	// real restricted login and sourced from the tracked record fact.
	const buCatalog = "7a0a4321-cb72-42c8-9c03-dbafa4123037"
	exec(`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name,allow_bu_directory_read)
		VALUES($1,'businessunit','BusinessUnit','businessunits','businessunitid','name','BusinessOwned','businessunits',true)`, buCatalog)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured) VALUES
		(gen_random_uuid(),$1,'businessunitid','BusinessUnitId','Uniqueidentifier',true,false),
		(gen_random_uuid(),$1,'name','Name','String',false,true)`, buCatalog)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,allow_ownership_property_read)
		VALUES(gen_random_uuid(),$1,'owningbusinessunit','OwningBusinessUnit','Lookup',true)`, lifecycleTableID)
	exec(`INSERT INTO catalog_lookup_targets(attribute_id,attribute_type,target_table_id)
		SELECT id,attribute_type,$2::uuid FROM catalog_attributes WHERE table_id=$1 AND logical_name='owningbusinessunit'`, lifecycleTableID, buCatalog)
	exec(`UPDATE business_units SET directory_name='Runtime BU' WHERE id=$1`, bu)
	defer func() {
		exec(`UPDATE business_units SET directory_name=NULL WHERE id=$1`, bu)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='businessunits'`, lifecycleRole)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='businessunits'`, lifecycleRole)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name='owningbusinessunit'`, lifecycleTableID)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1`, buCatalog)
		exec(`DELETE FROM catalog_tables WHERE id=$1`, buCatalog)
	}()
	if _, err = runtime.CustomRecord(ctx, dirPrincipal, "businessunits", bu, nil); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("user/team grants implied BU directory %v", err)
	}
	checkBU := func(name string) {
		t.Helper()
		dirPrincipal, err = runtime.Principal(ctx, lifecycleReaderID, []string{legacy})
		if err != nil {
			t.Fatal(err)
		}
		row, err = runtime.CustomRecord(annCtx, dirPrincipal, lifecycleSet, legacyRow, map[string]bool{"_owningbusinessunit_value": true})
		label, exists := row.Formatted["_owningbusinessunit_value"]
		if err != nil || row.Values["_owningbusinessunit_value"].Value() != bu || row.LookupIdentities["_owningbusinessunit_value"].LogicalName != "businessunit" || label != name || exists != (name != "") {
			t.Fatalf("restricted BU annotation %+v %v", row, err)
		}
	}
	checkBU("")
	exec(`INSERT INTO role_grants VALUES($1,'businessunits','read','global')`, lifecycleRole)
	checkBU("")
	exec(`INSERT INTO role_field_grants VALUES($1,'businessunits','name','read')`, lifecycleRole)
	checkBU("Runtime BU")
	row, err = runtime.CustomRecord(ctx, dirPrincipal, "businessunits", bu, nil)
	if err != nil || len(row.Values) != 2 || row.Values["name"].Value() != "Runtime BU" {
		t.Fatalf("restricted BU directory %+v %v", row, err)
	}
	exec(`UPDATE catalog_attributes SET allow_ownership_navigation_read=true WHERE table_id=$1 AND logical_name='owningbusinessunit'`, lifecycleTableID)
	address := records.RecordReference{EntitySet: lifecycleSet, ID: legacyRow}
	member, err := runtime.CustomRecordMember(annCtx, dirPrincipal, address, "owningbusinessunit", map[string]bool{"name": true}, records.PageRequest{Top: -1, PageSize: 1}, false)
	if err != nil || member.Related == nil || member.Related.Record == nil || member.Related.Record.Values["businessunitid"].Value() != bu || member.Related.Record.Values["name"].Value() != "Runtime BU" {
		t.Fatalf("restricted BU navigation %+v %v", member, err)
	}
	expanded, err := runtime.CustomExpandedRecord(annCtx, dirPrincipal, address, map[string]bool{"_owningbusinessunit_value": true}, []records.RecordExpansion{{Name: "owningbusinessunit", Selected: map[string]bool{"name": true}, Top: -1}}, 1)
	if err != nil || expanded.Related["owningbusinessunit"].Record == nil || expanded.Related["owningbusinessunit"].Record.Values["name"].Value() != "Runtime BU" ||
		expanded.Record.LookupIdentities["_owningbusinessunit_value"].Navigation != "owningbusinessunit" {
		t.Fatalf("restricted expanded ownership %+v %v", expanded, err)
	}
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='businessunits'`, lifecycleRole)
	dirPrincipal, err = runtime.Principal(ctx, lifecycleReaderID, []string{legacy})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.CustomRecordMember(annCtx, dirPrincipal, address, "owningbusinessunit", nil, records.PageRequest{Top: -1, PageSize: 1}, false); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("revoked target navigation %v", err)
	}
	exec(`UPDATE catalog_tables SET allow_principal_directory_key=true WHERE id IN ($1,$2)`, userCatalog, teamCatalog)
	row, err = runtime.CustomRecord(ctx, dirPrincipal, "systemusers", lifecycleReaderID, map[string]bool{"fullname": true})
	if err != nil || row.Values["ownerid"].Value() != lifecycleReaderID || row.Values["fullname"].Value() != "Runtime reader" {
		t.Fatalf("restricted inherited UUID %+v %v", row, err)
	}
	row, err = runtime.CustomRecord(ctx, dirPrincipal, "teams", team, map[string]bool{"ownerid": true})
	if err != nil || row.Values["ownerid"].Value() != team {
		t.Fatalf("restricted inherited team UUID %+v %v", row, err)
	}
	exec(`UPDATE catalog_attributes SET allow_ownership_navigation_read=true WHERE table_id=$1 AND logical_name='ownerid'`, lifecycleTableID)
	member, err = runtime.CustomRecordMember(annCtx, dirPrincipal, address, "ownerid", map[string]bool{"ownerid": true}, records.PageRequest{Top: -1, PageSize: 1}, false)
	if err != nil || member.Related == nil || member.Related.Record == nil || member.Related.DerivedLogicalName != "systemuser" || member.Related.Record.Values["ownerid"].Value() != lifecycleReaderID {
		t.Fatalf("restricted polymorphic owner %+v %v", member, err)
	}
	// Verify assignment under the real restricted login without policy
	// UPDATE permission. Source is user-owned via Direct Basic grant.
	const assignee = "7a0a4321-cb72-42c8-9c03-dbafa4123038"
	exec(`INSERT INTO principals(id,business_unit) VALUES($1,$2)`, assignee, bu)
	defer exec(`DELETE FROM principals WHERE id=$1`, assignee)
	exec(`INSERT INTO principal_roles VALUES($1,$2)`, assignee, lifecycleRole)
	defer exec(`DELETE FROM principal_roles WHERE principal_id=$1`, assignee)
	exec(`UPDATE catalog_record_routes SET allow_owned_update=true,allow_owned_assign_user=true WHERE table_id=$1`, lifecycleTableID)
	exec(`INSERT INTO role_grants VALUES($1,$2,'write','basic'),($1,$2,'assign','basic'),($1,'systemusers','appendto','global')`, lifecycleRole, lifecycleSet)
	dirPrincipal, err = runtime.Principal(ctx, lifecycleReaderID, []string{legacy})
	if err != nil {
		t.Fatal(err)
	}
	// Inspection uses the same assignment checks without taking a write lock
	// or gaining any policy/catalog mutation capability.
	exec(`UPDATE catalog_record_routes SET allow_owned_inspect_principal=true WHERE table_id=$1`, lifecycleTableID)
	targetAccess := records.RecordReference{EntitySet: lifecycleSet, ID: legacyRow}
	checkAssign := func(p security.Principal, want bool) {
		t.Helper()
		rights, err := runtime.PrincipalAccess(ctx, p, p.ID, targetAccess)
		if err != nil || (rights&records.AccessAssign != 0) != want {
			t.Fatalf("restricted assignment inspection %d %v want Assign=%v", rights, err, want)
		}
	}
	checkAssign(dirPrincipal, true)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='systemusers' AND operation='appendto'`, lifecycleRole)
	noAppend, err := runtime.Principal(ctx, lifecycleReaderID, []string{legacy})
	if err != nil {
		t.Fatal(err)
	}
	checkAssign(noAppend, false)
	exec(`INSERT INTO role_grants VALUES($1,'systemusers','appendto','global')`, lifecycleRole)
	exec(`UPDATE catalog_record_routes SET allow_owned_inspect_principal=false WHERE table_id=$1`, lifecycleTableID)
	change := records.RecordUpdate{ConditionalPatch: true, References: map[string]*records.RecordReference{"ownerid": {EntitySet: "systemusers", ID: assignee}}}
	// Two competing assignments start with the same authorized owner.
	// Only one may commit; a retry must re-evaluate the current row.
	start := make(chan struct{})
	outcome := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			outcome <- runtime.UpdateCustomRecord(ctx, dirPrincipal, lifecycleSet, legacyRow, change, nil)
		}()
	}
	close(start)
	success, denied := 0, 0
	for i := 0; i < 2; i++ {
		e := <-outcome
		switch {
		case e == nil:
			success++
		case errors.Is(e, records.ErrNotFound):
			denied++
		default:
			t.Fatalf("restricted assignment %v", e)
		}
	}
	if success != 1 || denied != 1 {
		t.Fatalf("competing assignments success=%d denied=%d", success, denied)
	}

	if _, err = runtime.CustomRecord(ctx, dirPrincipal, lifecycleSet, legacyRow, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("former owner retained scope %v", err)
	}
	recipient, err := runtime.Principal(ctx, assignee, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.CustomRecord(ctx, recipient, lifecycleSet, legacyRow, nil); err != nil {
		t.Fatalf("recipient could not read own row %v", err)
	}
	exec(`UPDATE record_data.runtime_lifecycle_rows SET _ldv_owner_id=$1 WHERE id=$2`, lifecycleReaderID, legacyRow)
	// Assign from the restored user-owned row to the mapped *team*,
	// under the same restricted login. The legacy group's caller must
	// lose access, and only actual signed membership in the target
	// group can gain the team's Basic Read.
	exec(`UPDATE catalog_record_routes SET allow_owned_assign_team=true WHERE table_id=$1`, lifecycleTableID)
	exec(`INSERT INTO role_grants VALUES($1,'teams','appendto','global')`, lifecycleRole)
	dirPrincipal, err = runtime.Principal(ctx, lifecycleReaderID, []string{legacy})
	if err != nil {
		t.Fatal(err)
	}
	teamChange := records.RecordUpdate{ConditionalPatch: true, References: map[string]*records.RecordReference{"ownerid": {EntitySet: "teams", ID: team}}}
	if err = runtime.UpdateCustomRecord(ctx, dirPrincipal, lifecycleSet, legacyRow, teamChange, nil); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("inactive team assignment %v", err)
	}
	exec(`UPDATE group_teams SET active=true WHERE id=$1`, team)
	start = make(chan struct{})
	outcome = make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			outcome <- runtime.UpdateCustomRecord(ctx, dirPrincipal, lifecycleSet, legacyRow, teamChange, nil)
		}()
	}
	close(start)
	success, denied = 0, 0
	for i := 0; i < 2; i++ {
		e := <-outcome
		switch {
		case e == nil:
			success++
		case errors.Is(e, records.ErrNotFound):
			denied++
		default:
			t.Fatalf("restricted team assignment %v", e)
		}
	}
	if success != 1 || denied != 1 {
		t.Fatalf("competing team assignments success=%d denied=%d", success, denied)
	}

	if _, err = runtime.CustomRecord(ctx, dirPrincipal, lifecycleSet, legacyRow, nil); !errors.Is(err, records.ErrNotFound) {
		t.Fatalf("unrelated team retained owner scope %v", err)
	}
	teamMember, err := runtime.Principal(ctx, lifecycleReaderID, []string{group})
	if err != nil {
		t.Fatal(err)
	}
	row, err = runtime.CustomRecord(annCtx, teamMember, lifecycleSet, legacyRow, map[string]bool{"_ownerid_value": true})
	if err != nil || row.Values["_ownerid_value"].Value() != team || row.LookupIdentities["_ownerid_value"].LogicalName != "team" {
		t.Fatalf("mapped member after team assignment %+v %v", row, err)
	}
	collision, err = runtime.Principal(ctx, lifecycleReaderID, []string{team})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.CustomRecord(ctx, collision, lifecycleSet, legacyRow, nil); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("raw local ID gained team owner scope %v", err)
	}
	exec(`UPDATE record_data.runtime_lifecycle_rows SET _ldv_owner_id=$1,_ldv_owner_team=NULL WHERE id=$2`, lifecycleReaderID, legacyRow)
	testOwnedUserReadShare(t, ctx, operator, runtime, bu, legacyRow)
	testOwnedTeamReadShare(t, ctx, operator, runtime, bu, legacyRow, team, group, legacy)
	exec(`UPDATE group_teams SET active=false WHERE id=$1`, team)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='teams' AND operation='appendto'`, lifecycleRole)
	exec(`UPDATE catalog_record_routes SET allow_owned_assign_team=false WHERE table_id=$1`, lifecycleTableID)

	exec(`DELETE FROM role_grants WHERE role_id=$1 AND ((entity=$2 AND operation IN ('write','assign')) OR (entity='systemusers' AND operation='appendto'))`, lifecycleRole, lifecycleSet)
	exec(`UPDATE catalog_record_routes SET allow_owned_assign_user=false,allow_owned_update=false WHERE table_id=$1`, lifecycleTableID)
	exec(`UPDATE catalog_attributes SET allow_ownership_navigation_read=false WHERE table_id=$1 AND logical_name='ownerid'`, lifecycleTableID)
	exec(`UPDATE catalog_tables SET allow_principal_directory_key=false WHERE id IN ($1,$2)`, userCatalog, teamCatalog)
	// The real runtime role reads the registry but cannot change it or
	// disable the identity guard, even before the trigger could fire.
	for _, q := range []string{`UPDATE group_teams SET active=true`, `ALTER TABLE group_teams DISABLE TRIGGER ldv_group_team_identity`, `UPDATE catalog_record_routes SET allow_owned_assign_user=true`, `UPDATE catalog_record_routes SET allow_owned_assign_team=true`, `UPDATE catalog_tables SET allow_principal_directory_key=true`, `UPDATE catalog_tables SET allow_team_directory_read=false`, `UPDATE catalog_tables SET allow_user_directory_read=false`, `UPDATE principals SET directory_fullname='unauthorized'`, `UPDATE catalog_tables SET allow_bu_directory_read=false`, `UPDATE business_units SET directory_name='unauthorized'`, `UPDATE catalog_attributes SET allow_ownership_navigation_read=false`} {
		_, err = runtime.pool.Exec(ctx, q)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Fatalf("registry ACL %s %v", q, err)
		}
	}
	if _, err = runtime.Principal(ctx, lifecycleReaderID, []string{"not-a-guid"}); !errors.Is(err, records.ErrForbidden) {
		t.Fatalf("invalid group input %v", err)
	}
}
