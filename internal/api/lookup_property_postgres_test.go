package api

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// A lookup property is a source field's GUID, not a navigation grant.
// The ordinary fixture has different logical and navigation names, and the
// reader has no target table grant when this scenario begins.
func testLookupProperty(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string),
	base, collection, sourceID, nullID, lookupID, targetID, sourceTableID, role string) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	first := collection + "(" + sourceID + ")"
	alias := "_parent_lookup_value"
	path := first + "/" + alias
	exec(`UPDATE catalog_attributes SET allow_lookup_property_read=true WHERE id=$1`, lookupID)
	defer func() {
		exec(`UPDATE catalog_attributes SET allow_lookup_property_read=false WHERE id=$1`, lookupID)
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='parent_lookup' AND operation='read'`, role)
	}()
	_, raw := request("GET", first+"?$select="+alias, "reader", "", 200, nil)
	if strings.Contains(raw, alias) {
		t.Fatalf("secured lookup GUID leaked: %s", raw)
	}
	request("GET", path, "reader", "", 404, nil)
	request("GET", path+"/$value", "reader", "", 404, nil)
	request("GET", collection+"/$count?$filter="+url.QueryEscape(alias+" eq "+targetID), "reader", "", 403, nil)
	h, raw := request("GET", path, "admin", "", 200, nil)
	assertJSONProperty(t, h, raw, "$metadata#fixture_records("+sourceID+")/"+alias, targetID)
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','parent_lookup','read')`, role)
	_, raw = request("GET", first+"?$select="+alias, "reader", "", 200, nil)
	var row map[string]any
	if err := json.Unmarshal([]byte(raw), &row); err != nil || row[alias] != targetID || row["id"] != sourceID || len(row) != 3 {
		t.Fatalf("lookup GUID projection: %s", raw)
	}
	_, raw = request("GET", first, "reader", "", 200, nil)
	if !strings.Contains(raw, `"`+alias+`":"`+targetID+`"`) || strings.Contains(raw, "Protected target data") || strings.Contains(raw, "Navigation target") {
		t.Fatalf("lookup property default projection: %s", raw)
	}
	request("GET", first+"/parentAccount", "reader", "", 403, nil)
	request("GET", base+"navigation_parents("+targetID+")", "reader", "", 403, nil)
	// The same source GUID is readable without granting target data.
	pref := `odata.include-annotations="*"`
	term := alias + "@" + formattedTerm
	readLabel := func(who string, want *string) {
		t.Helper()
		_, body := request("GET", first+"?$select="+alias, who, "", 200, nil, pref)
		var data map[string]any
		if err := json.Unmarshal([]byte(body), &data); err != nil || data[alias] != targetID {
			t.Fatalf("lookup annotation raw GUID: %s", body)
		}
		label, exists := data[term]
		if (want == nil && exists) || (want != nil && (!exists || label != *want)) || strings.Contains(body, "Protected target data") {
			t.Fatalf("lookup display label: %s", body)
		}
	}
	title := "Navigation target"
	readLabel("reader", nil)
	readLabel("admin", &title)
	identityPref := `odata.include-annotations="` + associatedNavigationTerm + "," + lookupLogicalNameTerm + `"`
	logicalTerm := alias + "@" + lookupLogicalNameTerm
	navTerm := alias + "@" + associatedNavigationTerm
	readIdentity := func(who, pref string, logical, nav bool) {
		t.Helper()
		h, raw := request("GET", first+"?$select="+alias, who, "", 200, nil, pref)
		var data map[string]any
		if err := json.Unmarshal([]byte(raw), &data); err != nil || data[alias] != targetID {
			t.Fatalf("lookup metadata projection: %s", raw)
		}
		l, lOK := data[logicalTerm]
		n, nOK := data[navTerm]
		if lOK != logical || nOK != nav || (logical && l != "navigation_parent") || (nav && n != "parentAccount") || data[term] != nil || strings.Contains(raw, "Protected target data") {
			t.Fatalf("lookup identity: %s", raw)
		}
		if logical && nav && h.Get("Preference-Applied") != identityPref {
			t.Fatalf("combined identity preference: %v", h)
		}
	}
	// Schema metadata may accompany the authorized GUID without reading
	// the target row or granting direct target navigation.
	readIdentity("reader", identityPref, true, true)
	readIdentity("reader", `odata.include-annotations="`+lookupLogicalNameTerm+`"`, true, false)
	readIdentity("reader", `odata.include-annotations="Microsoft.Dynamics.CRM.*,-`+lookupLogicalNameTerm+`"`, false, true)
	readIdentity("reader", `odata.include-annotations="*,-Microsoft.Dynamics.CRM.*"`, false, false)
	request("GET", first+"/parentAccount", "reader", "", 403, nil)

	exec(`INSERT INTO role_grants VALUES($1,'navigation_parents','read','global')`, role)
	readLabel("reader", &title)
	// The target's primary name is independently secured. A target table
	// Read grant alone must not authorize the display text.
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE table_id=(SELECT id FROM catalog_tables WHERE entity_set_name='navigation_parents') AND logical_name='title'`)
	readLabel("reader", nil)
	readLabel("admin", &title)
	exec(`INSERT INTO role_field_grants VALUES($1,'navigation_parents','title','read')`, role)
	readLabel("reader", &title)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='navigation_parents' AND field='title'`, role)
	readLabel("reader", nil)
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=(SELECT id FROM catalog_tables WHERE entity_set_name='navigation_parents') AND logical_name='title'`)
	// No fallback to arbitrary text or a UUID when the declared name is
	// absent, non-string, or null; a corrupt physical mapping fails closed
	// only for an authorized requested annotation.
	exec(`UPDATE catalog_tables SET primary_name='' WHERE entity_set_name='navigation_parents'`)
	readLabel("reader", nil)
	exec(`UPDATE catalog_tables SET primary_name='id' WHERE entity_set_name='navigation_parents'`)
	readLabel("reader", nil)
	exec(`UPDATE catalog_tables SET primary_name='title' WHERE entity_set_name='navigation_parents'`)
	exec(`ALTER TABLE record_data.navigation_parents ALTER COLUMN title DROP NOT NULL`)
	exec(`UPDATE record_data.navigation_parents SET title=NULL WHERE id=$1`, targetID)
	readLabel("reader", nil)
	exec(`UPDATE record_data.navigation_parents SET title=$2 WHERE id=$1`, targetID, title)
	exec(`ALTER TABLE record_data.navigation_parents ALTER COLUMN title SET NOT NULL`)
	exec(`ALTER TABLE record_data.navigation_parents ADD COLUMN bad_display integer DEFAULT 42`)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_secured)
		SELECT gen_random_uuid(),id,'bad_display','BadDisplay','String',true FROM catalog_tables WHERE entity_set_name='navigation_parents'`)
	exec(`UPDATE catalog_tables SET primary_name='bad_display' WHERE entity_set_name='navigation_parents'`)
	readLabel("reader", nil)
	request("GET", first+"?$select="+alias, "admin", "", 500, nil, pref)
	// Identity-only annotations do not touch the malformed target name.
	readIdentity("admin", identityPref, true, true)
	request("GET", first+"?$select="+alias, "admin", "", 200, nil)
	exec(`UPDATE catalog_tables SET primary_name='title' WHERE entity_set_name='navigation_parents'`)
	exec(`DELETE FROM catalog_attributes WHERE table_id=(SELECT id FROM catalog_tables WHERE entity_set_name='navigation_parents') AND logical_name='bad_display'`)
	exec(`ALTER TABLE record_data.navigation_parents DROP COLUMN bad_display`)
	readLabel("reader", &title)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='navigation_parents' AND operation='read'`, role)
	readLabel("reader", nil)
	// A source field revocation removes both the GUID and annotation,
	// regardless of independently readable target data.
	exec(`INSERT INTO role_grants VALUES($1,'navigation_parents','read','global')`, role)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='parent_lookup' AND operation='read'`, role)
	_, body := request("GET", first+"?$select="+alias, "reader", "", 200, nil, pref)
	if strings.Contains(body, alias) || strings.Contains(body, title) {
		t.Fatalf("revoked lookup leaked name: %s", body)
	}
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','parent_lookup','read')`, role)
	_, body = request("GET", first+"?$select=title", "reader", "", 200, nil, pref)
	if strings.Contains(body, alias) || strings.Contains(body, title) {
		t.Fatalf("unprojected lookup leaked name: %s", body)
	}
	_, body = request("GET", collection+"("+nullID+")?$select="+alias, "reader", "", 200, nil, pref)
	if strings.Contains(body, term) || strings.Contains(body, logicalTerm) || strings.Contains(body, navTerm) {
		t.Fatalf("null lookup got annotation: %s", body)
	}
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='navigation_parents' AND operation='read'`, role)

	h, raw = request("GET", path, "reader", "", 200, nil)
	assertJSONProperty(t, h, raw, "$metadata#fixture_records("+sourceID+")/"+alias, targetID)
	_, raw = request("GET", path+"/$value", "reader", "", 200, nil)
	if raw != targetID {
		t.Fatalf("lookup raw GUID: %s", raw)
	}
	request("GET", collection+"("+nullID+")/"+alias, "reader", "", 204, nil)
	_, raw = request("GET", collection+"("+nullID+")?$select="+alias, "reader", "", 200, nil)
	if !strings.Contains(raw, `"`+alias+`":null`) {
		t.Fatalf("null lookup: %s", raw)
	}
	var nonnull, nulls int
	if err := db.QueryRow(ctx, `SELECT count(*) FILTER(WHERE parent_lookup=$1),count(*) FILTER(WHERE parent_lookup IS NULL) FROM record_data.fixture_records`, targetID).Scan(&nonnull, &nulls); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		filter string
		count  int
	}{
		{alias + " eq " + targetID, nonnull}, {alias + " eq null", nulls}, {alias + " ne null", nonnull},
		{"not (" + alias + " eq " + targetID + ")", nulls},
	} {
		_, raw = request("GET", collection+"/$count?$filter="+url.QueryEscape(tc.filter), "reader", "", 200, nil)
		if raw != strconv.Itoa(min(tc.count, 5000)) {
			t.Fatalf("lookup count %s: %s", tc.filter, raw)
		}
	}
	request("GET", collection+"/$count?$filter="+url.QueryEscape(alias+" eq '"+targetID+"'"), "reader", "", 400, nil)
	request("GET", collection+"?$orderby="+alias, "reader", "", 400, nil)
	request("GET", collection+"?$orderby=parent_lookup", "reader", "", 400, nil)
	request("GET", first+"?$select=parent_lookup", "admin", "", 400, nil)
	request("GET", first+"?$select=_parentAccount_value", "admin", "", 400, nil)
	request("PATCH", first, "admin", `{"`+alias+`":"`+targetID+`"}`, 400, http.Header{"If-Match": []string{"*"}})
	request("PUT", path, "admin", `{"value":"`+targetID+`"}`, 400, nil)
	request("DELETE", path, "admin", "", 400, nil)
	request("GET", first+"?$expand="+alias, "admin", "", 400, nil)
	_, raw = request("GET", base+"$metadata", "reader", "", 200, nil)
	var doc struct {
		Types []csdlRecordType `xml:"DataServices>Schema>EntityType"`
	}
	if err := xml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	found, ref := false, false
	for _, typ := range doc.Types {
		if typ.Name == "testcatalogroute" {
			for _, p := range typ.Properties {
				if p.Name == alias {
					found = p.Type == "Edm.Guid" && len(p.Annotations) == 1
				}
			}
			for _, n := range typ.Navigation {
				if n.Name == "parentAccount" {
					ref = n.Constraint != nil && n.Constraint.Property == alias && n.Constraint.ReferencedProperty == "id"
				}
			}
		}
	}
	if !found || !ref {
		t.Fatal("lookup CSDL property/constraint missing")
	}
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='parent_lookup' AND operation='read'`, role)
	request("GET", path, "reader", "", 404, nil)
	request("GET", collection+"/$count?$filter="+url.QueryEscape("title eq 'x' or "+alias+" eq "+targetID), "reader", "", 403, nil)
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation='read'`, role)
	request("GET", path, "reader", "", 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,'fixture_records','read','global')`, role)
	// An extra catalog target makes this ordinary property ambiguous.
	exec(`INSERT INTO catalog_lookup_targets VALUES ($1,'Lookup',$2)`, lookupID, sourceTableID)
	request("GET", path, "admin", "", 500, nil)
	_, raw = request("GET", base+"$metadata", "reader", "", 200, nil)
	if strings.Contains(raw, `Name="`+alias+`"`) {
		t.Fatal("ambiguous lookup advertised")
	}
	exec(`DELETE FROM catalog_lookup_targets WHERE attribute_id=$1 AND target_table_id=$2`, lookupID, sourceTableID)
	exec(`ALTER TABLE record_data.fixture_records DROP CONSTRAINT fixture_records_parent_lookup_fkey`)
	request("GET", path, "admin", "", 500, nil)
	exec(`ALTER TABLE record_data.fixture_records ADD FOREIGN KEY(parent_lookup) REFERENCES record_data.navigation_parents(id)`)
	request("GET", path, "admin", "", 200, nil)
	if _, err := db.Exec(ctx, `UPDATE catalog_attributes SET allow_lookup_property_read=true WHERE table_id=$1 AND logical_name='title'`, sourceTableID); err == nil {
		t.Fatal("non-Lookup opt-in accepted")
	}
	exec(`UPDATE catalog_attributes SET allow_lookup_property_read=false WHERE id=$1`, lookupID)
	request("GET", path, "admin", "", 404, nil)
}
