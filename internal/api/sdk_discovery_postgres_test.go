package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testSDKDiscoveryHTTP(t *testing.T, ctx context.Context, db *pgxpool.Pool, request func(string, string, string, string, int, http.Header, ...string) (http.Header, string), base, role, table, logical, set string) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	query := func(message, name string) string {
		values := url.Values{"$select": {"sdkmessagefilterid"}, "$filter": {"sdkmessageid/name eq @message and primaryobjecttypecode eq @table"}, "@message": {"'" + message + "'"}, "@table": {"'" + name + "'"}}
		return base + sdkFilterSet + "?" + values.Encode()
	}
	exact := query("UpdateMultiple", logical)
	state := func(path, who string, status int) []map[string]any {
		t.Helper()
		_, raw := request("GET", path, who, "", status, nil)
		if status != 200 {
			return nil
		}
		var body struct {
			Context string           `json:"@odata.context"`
			Value   []map[string]any `json:"value"`
		}
		if err := json.Unmarshal([]byte(raw), &body); err != nil || body.Value == nil || !strings.HasPrefix(body.Context, "$metadata#"+sdkFilterSet) {
			t.Fatalf("SDK filter response %s %v", raw, err)
		}
		return body.Value
	}
	empty := func(path, who string) {
		t.Helper()
		if rows := state(path, who, 200); len(rows) != 0 {
			t.Fatalf("unsupported capability %+v", rows)
		}
	}
	one := func(path, who string) string {
		t.Helper()
		rows := state(path, who, 200)
		if len(rows) != 1 {
			t.Fatalf("expected one SDK filter %+v", rows)
		}
		id, ok := rows[0]["sdkmessagefilterid"].(string)
		if !ok || !guid.MatchString(id) {
			t.Fatalf("invalid SDK filter identity %+v", rows)
		}
		return id
	}
	empty(exact, "admin")
	request("GET", exact, "reader", "", 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,'sdkmessagefilters','read','global'),($1,'sdkmessages','read','basic')`, role)
	defer func() {
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity IN ('sdkmessages','sdkmessagefilters')`, role)
		exec(`UPDATE catalog_tables SET logical_name=$2 WHERE id=$1`, table, logical)
		exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND is_primary_id`, table)
		exec(`UPDATE catalog_record_routes SET allow_update_multiple=false WHERE table_id=$1`, table)
	}()
	request("GET", exact, "reader", "", 403, nil)
	exec(`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity='sdkmessages'`, role)
	empty(exact, "reader")
	exec(`UPDATE catalog_record_routes SET allow_update_multiple=true WHERE table_id=$1`, table)
	id := one(exact, "admin")
	if one(exact, "reader") != id {
		t.Fatal("capability differs by caller's target write grants")
	}
	// Exact documented select must not expose other fields or synthetic
	// data versions, only the stable local filter identifier.
	if rows := state(exact, "reader", 200); len(rows[0]) != 1 {
		t.Fatalf("projection leaked extra fields %+v", rows)
	}
	for _, path := range []string{
		query("CreateMultiple", logical), query("UpdateMultiple", set), query("UpdateMultiple", "bulk_logical_collection"), query("UpdateMultiple", "account"),
	} {
		empty(path, "reader")
	}
	if want := one(exact, "reader"); want != id {
		t.Fatal("SDK filter identity changed")
	}
	// Literal predicates in the opposite order and the documented
	// table-only query with expansion identify the same capability.
	inline := base + sdkFilterSet + "?" + url.Values{"$filter": {"primaryobjecttypecode eq '" + logical + "' and sdkmessageid/name eq 'UpdateMultiple'"}, "$select": {"sdkmessagefilterid"}}.Encode()
	if one(inline, "reader") != id {
		t.Fatal("inline capability differs")
	}
	expanded := base + sdkFilterSet + "?" + url.Values{"$filter": {"primaryobjecttypecode eq @table"}, "@table": {"'" + logical + "'"}, "$select": {"primaryobjecttypecode"}, "$expand": {"sdkmessageid($select=name)"}}.Encode()
	rows := state(expanded, "reader", 200)
	if len(rows) != 1 || rows[0]["sdkmessagefilterid"] != id || rows[0]["primaryobjecttypecode"] != logical {
		t.Fatalf("expanded SDK filter %+v", rows)
	}
	msg, ok := rows[0]["sdkmessageid"].(map[string]any)
	if !ok || msg["name"] != "UpdateMultiple" {
		t.Fatalf("message expansion %+v", rows)
	}
	messageID, ok := msg["sdkmessageid"].(string)
	if !ok || !guid.MatchString(messageID) {
		t.Fatalf("message identity %+v", msg)
	}
	keyed := base + sdkFilterSet + "(" + id + ")"
	_, raw := request("GET", keyed+"?$select=sdkmessagefilterid", "reader", "", 200, nil)
	if !strings.Contains(raw, id) || strings.Contains(raw, "primaryobjecttypecode") {
		t.Fatalf("keyed filter %s", raw)
	}
	request("GET", keyed, "reader", "", 501, http.Header{"If-None-Match": {`W/"aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"`}})
	request("GET", keyed, "reader", "", 200, http.Header{"If-None-Match": {"null"}})
	_, raw = request("GET", keyed+"/sdkmessageid?$select=name", "reader", "", 200, nil)
	if !strings.Contains(raw, messageID) || !strings.Contains(raw, "UpdateMultiple") {
		t.Fatalf("direct SDK navigation %s", raw)
	}
	_, raw = request("GET", base+sdkMessageSet+"("+messageID+")?$select=name", "reader", "", 200, nil)
	if !strings.Contains(raw, messageID) || !strings.Contains(raw, "UpdateMultiple") {
		t.Fatalf("keyed SDK message %s", raw)
	}
	_, raw = request("GET", base+sdkMessageSet+"?$filter=name%20eq%20%27UpdateMultiple%27&$select=name&$count=true", "reader", "", 200, nil)
	if !strings.Contains(raw, `"@odata.count":1`) || !strings.Contains(raw, messageID) {
		t.Fatalf("SDK message collection %s", raw)
	}
	_, raw = request("GET", exact+"&$top=0&$count=true", "reader", "", 200, nil)
	if !strings.Contains(raw, `"@odata.count":1`) || !strings.Contains(raw, `"value":[]`) {
		t.Fatalf("SDK count/top %s", raw)
	}
	// Invalid or unconsumed aliases/predicates must not broaden a read.
	for _, bad := range []string{
		exact + "&@message='UpdateMultiple'", exact + "&@unused='text'", exact + "&$orderby=name", exact + "&$expand=ownerid", exact + "&$top=1001",
		base + sdkFilterSet + "?" + url.Values{"$filter": {"sdkmessageid/name eq @message and primaryobjecttypecode eq @table"}, "@message": {"'UpdateMultiple'"}}.Encode(),
		base + sdkFilterSet + "?" + url.Values{"$filter": {"sdkmessageid/name eq @message"}, "@message": {"'UpdateMultiple' or name eq 'secret'"}}.Encode(),
		base + sdkFilterSet + "?" + url.Values{"$filter": {"sdkmessageid/name eq 'UpdateMultiple' or primaryobjecttypecode eq '" + logical + "'"}}.Encode(),
		base + sdkFilterSet + "?" + url.Values{"$filter": {"sdkmessageid/name ne 'UpdateMultiple'"}}.Encode(),
		base + sdkFilterSet + "?$select=versionnumber",
	} {
		request("GET", bad, "reader", "", 400, nil)
	}
	// Fixed system sets are read-only, even to locally assigned admin.
	for _, method := range []string{"POST", "PATCH", "DELETE"} {
		request(method, keyed, "admin", map[string]string{"POST": `{}`, "PATCH": `{}`}[method], 405, nil)
	}
	if _, err := db.Exec(ctx, `INSERT INTO catalog_record_routes(table_id,relation_name) SELECT id,'rogue_sdk' FROM catalog_tables WHERE entity_set_name='sdkmessagefilters'`); err == nil {
		t.Fatal("SDK filter registered as native route")
	}
	_, raw = request("GET", base+"$metadata", "reader", "", 200, nil)
	for _, part := range []string{`EntitySet Name="sdkmessagefilters" EntityType="Microsoft.Dynamics.CRM.sdkmessagefilter"`, `EntitySet Name="sdkmessages" EntityType="Microsoft.Dynamics.CRM.sdkmessage"`, `NavigationPropertyBinding Path="sdkmessageid" Target="sdkmessages"`} {
		if !strings.Contains(raw, part) {
			t.Fatalf("SDK CSDL missing %s", part)
		}
	}
	_, raw = request("GET", base+"EntityDefinitions(LogicalName='sdkmessagefilter')/Attributes(LogicalName='primaryobjecttypecode')?$select=AttributeType", "reader", "", 200, nil)
	if !strings.Contains(raw, `"AttributeType":"EntityName"`) {
		t.Fatalf("SDK attribute metadata %s", raw)
	}
	media, wire := batchBody(t, "GET "+exact+" HTTP/1.1\r\n\r\n")
	h, raw := request("POST", base+"$batch", "reader", wire, 200, http.Header{"Content-Type": {media}})
	parts := readBatchResults(t, 200, h, strings.NewReader(raw))
	if len(parts) != 1 || parts[0].status != 200 || !strings.Contains(parts[0].body, id) {
		t.Fatalf("SDK batch read %+v", parts)
	}
	// Disabling or physically invalidating a route removes capability
	// before data access; re-enabling preserves the synthetic GUID.
	exec(`UPDATE catalog_record_routes SET allow_update_multiple=false WHERE table_id=$1`, table)
	empty(exact, "reader")
	request("GET", keyed, "reader", "", 404, nil)
	exec(`UPDATE catalog_record_routes SET allow_update_multiple=true WHERE table_id=$1`, table)
	if one(exact, "reader") != id {
		t.Fatal("reenabled filter identity changed")
	}
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE table_id=$1 AND is_primary_id`, table)
	empty(exact, "admin")
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND is_primary_id`, table)
	exec(`UPDATE catalog_tables SET logical_name='bulk_renamed_fixture' WHERE id=$1`, table)
	empty(exact, "reader")
	if one(query("UpdateMultiple", "bulk_renamed_fixture"), "reader") != id {
		t.Fatal("logical rename changed filter identity")
	}
	exec(`UPDATE catalog_tables SET logical_name=$2 WHERE id=$1`, table, logical)
	// Tampered fixed system metadata cannot turn this projection into
	// an unsecured field bypass or produce inconsistent CSDL.
	exec(`UPDATE catalog_attributes SET is_secured=true WHERE table_id=(SELECT id FROM catalog_tables WHERE entity_set_name='sdkmessages') AND logical_name='name'`)
	request("GET", exact, "reader", "", 500, nil)
	request("GET", base+"$metadata", "admin", "", 500, nil)
	exec(`UPDATE catalog_attributes SET is_secured=false WHERE table_id=(SELECT id FROM catalog_tables WHERE entity_set_name='sdkmessages') AND logical_name='name'`)
	if one(exact, "reader") != id {
		t.Fatal("SDK capability changed after metadata repair")
	}
	exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='sdkmessagefilters'`, role)
	request("GET", exact, "reader", "", 403, nil)
}
