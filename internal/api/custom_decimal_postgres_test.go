package api

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testCustomDecimalRecords(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string),
	base, collection, tableID, firstID, role string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const second = "28596acc-1c8f-441f-b1e6-c902338889a1"
	const third = "28596acc-1c8f-441f-b1e6-c902338889a2"
	const fourth = "28596acc-1c8f-441f-b1e6-c902338889a3"
	const amountKey = "28596acc-1c8f-441f-b1e6-c902338889a5"
	const mixedKey = "28596acc-1c8f-441f-b1e6-c902338889a6"
	const upsert = "28596acc-1c8f-441f-b1e6-c902338889a4"
	path := func(id string) string { return collection + "(" + id + ")" }
	first := path(firstID)
	exec(`ALTER TABLE record_data.fixture_records ADD COLUMN amount numeric(22,10), ADD COLUMN private_amount numeric(4,2), ADD COLUMN whole integer`)
	defer func() {
		exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='private_amount'`, role)
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation IN ('create','write','delete')`, role)
		exec(`UPDATE catalog_record_routes SET allow_create=false,allow_update=false,allow_delete=false WHERE table_id=$1`, tableID)
		exec(`UPDATE catalog_attributes SET allow_custom_create=false,allow_custom_update=false WHERE table_id=$1 AND logical_name='title'`, tableID)
		exec(`DELETE FROM catalog_entity_keys WHERE id IN ($1,$2)`, amountKey, mixedKey)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name IN ('amount','private_amount','whole','bad_decimal')`, tableID)
		exec(`DELETE FROM record_data.fixture_records WHERE title LIKE 'Decimal fixture %' OR id IN ($1,$2,$3,$4)`, second, third, fourth, upsert)
		exec(`ALTER TABLE record_data.fixture_records DROP COLUMN amount,DROP COLUMN private_amount,DROP COLUMN whole,DROP COLUMN IF EXISTS bad_decimal`)
	}()
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_secured)
		VALUES(gen_random_uuid(),$1,'amount','Amount','Decimal',false),
		(gen_random_uuid(),$1,'private_amount','PrivateAmount','Decimal',true),
		(gen_random_uuid(),$1,'whole','Whole','Integer',false)`, tableID)
	exec(`UPDATE record_data.fixture_records SET amount=99999999999.0000000001,private_amount=-9.99,whole=1 WHERE id=$1`, firstID)
	exec(`INSERT INTO record_data.fixture_records(id,title,amount,private_amount) VALUES
		($1,'Decimal fixture larger',99999999999.0000000002,1.25),
		($2,'Decimal fixture negative',-1.25,0),
		($3,'Decimal fixture null',NULL,NULL)`, second, third, fourth)
	read := func(address, token string, want any) {
		t.Helper()
		_, raw := request("GET", address+"?$select=amount,private_amount", token, "", 200, nil)
		var row map[string]any
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&row); err != nil || row["amount"] != want {
			t.Fatalf("exact Decimal: %s", raw)
		}
		if token == "reader" {
			if _, ok := row["private_amount"]; ok {
				t.Fatalf("secured Decimal leaked: %s", raw)
			}
		}
	}
	read(first, "reader", json.Number("99999999999.0000000001"))
	read(path(second), "reader", json.Number("99999999999.0000000002"))
	read(path(third), "reader", json.Number("-1.25"))
	read(path(fourth), "reader", nil)
	h, raw := request("GET", first+"/amount", "reader", "", 200, nil)
	assertJSONProperty(t, h, raw, "$metadata#fixture_records("+firstID+")/amount", json.Number("99999999999.0000000001"))
	stringAccept := http.Header{"Accept": []string{"application/json; IEEE754Compatible=true"}}
	h, raw = request("GET", first+"/amount", "reader", "", 200, stringAccept)
	assertJSONProperty(t, h, raw, "$metadata#fixture_records("+firstID+")/amount", "99999999999.0000000001")
	_, raw = request("GET", first+"/amount/$value", "reader", "", 200, nil)
	if raw != "99999999999.0000000001" {
		t.Fatalf("raw Decimal %q", raw)
	}
	request("GET", first+"/private_amount", "reader", "", 404, nil)
	request("GET", path(fourth)+"/amount", "reader", "", 204, nil)
	for _, tc := range []struct{ filter, count string }{
		{"amount eq 99999999999.0000000001", "1"}, {"amount ne 99999999999.0000000001", "3"},
		{"amount gt 99999999999.0000000001", "1"}, {"amount ge 99999999999.0000000001", "2"},
		{"amount lt 0", "1"}, {"amount eq null", "1"}, {"not (amount gt 0)", "2"},
	} {
		_, raw = request("GET", collection+"/$count?$filter="+url.QueryEscape(tc.filter), "reader", "", 200, nil)
		if raw != tc.count {
			t.Fatalf("Decimal filter %s: %q", tc.filter, raw)
		}
	}
	for _, bad := range []string{"amount eq '1.25'", "amount eq 1e1", "amount gt true", "whole eq 1.0", "whole lt 1.2"} {
		request("GET", collection+"/$count?$filter="+url.QueryEscape(bad), "reader", "", 400, nil)
	}
	request("GET", collection+"/$count?$filter="+url.QueryEscape("amount eq 0 or private_amount gt 1.25"), "reader", "", 403, nil)
	request("GET", collection+"?$select=id&$orderby=private_amount", "reader", "", 403, nil)
	next := collection + "?$select=id&$orderby=amount&$count=true"
	for i, want := range []string{fourth, third, firstID, second} {
		_, raw = request("GET", next, "reader", "", 200, nil, "odata.maxpagesize=1")
		var page struct {
			Value []map[string]any
			Next  string `json:"@odata.nextLink"`
			Count int    `json:"@odata.count"`
		}
		if err := json.Unmarshal([]byte(raw), &page); err != nil || len(page.Value) != 1 || page.Value[0]["id"] != want || len(page.Value[0]) != 1 || page.Count != 4 || (page.Next == "") != (i == 3) {
			t.Fatalf("Decimal ordering: %s", raw)
		}
		next = page.Next
	}
	meta := base + "EntityDefinitions(" + tableID + ")/Attributes"
	typed := meta + "(LogicalName='amount')/" + decimalAttributeCast
	_, raw = request("GET", typed+"?$select=MinValue,MaxValue,Precision", "reader", "", 200, nil)
	if !strings.Contains(raw, `"MinValue":null`) || !strings.Contains(raw, `"Precision":null`) {
		t.Fatalf("unknown Decimal facets: %s", raw)
	}
	exec(`UPDATE catalog_attributes SET decimal_min_value=-99999999999.0000000001,decimal_max_value=99999999999.0000000001,decimal_precision=10 WHERE table_id=$1 AND logical_name='amount'`, tableID)
	exec(`UPDATE catalog_attributes SET decimal_precision=4 WHERE table_id=$1 AND logical_name='private_amount'`, tableID)
	_, raw = request("GET", typed+"?$select=MinValue,MaxValue,Precision", "reader", "", 200, nil)
	var bounds struct {
		MetadataId         string
		MinValue, MaxValue json.Number
		Precision          int
	}
	if err := json.Unmarshal([]byte(raw), &bounds); err != nil || bounds.MetadataId == "" || bounds.MinValue != "-99999999999.0000000001" || bounds.MaxValue != "99999999999.0000000001" || bounds.Precision != 10 {
		t.Fatalf("Decimal facets precision: %s", raw)
	}
	h, raw = request("GET", typed+"?$select=MinValue,MaxValue,Precision", "reader", "", 200, stringAccept)
	if !strings.Contains(h.Get("Content-Type"), "IEEE754Compatible=true") || !strings.Contains(raw, `"MaxValue":"99999999999.0000000001"`) || !strings.Contains(raw, `"Precision":10`) {
		t.Fatalf("Decimal string bounds: %s", raw)
	}
	request("GET", meta+"("+bounds.MetadataId+")/"+decimalAttributeCast, "reader", "", 200, nil)
	request("GET", meta+"("+bounds.MetadataId+")/"+bigIntAttributeCast, "reader", "", 404, nil)
	request("PATCH", typed, "admin", `{"Precision":2}`, 405, nil)
	_, raw = request("GET", base+"$metadata", "reader", "", 200, nil)
	var doc struct {
		Types []csdlRecordType `xml:"DataServices>Schema>EntityType"`
	}
	if err := xml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, typ := range doc.Types {
		if typ.Name == "testcatalogroute" {
			for _, p := range typ.Properties {
				if p.Name == "amount" {
					found = p.Type == "Edm.Decimal" && p.Scale == "variable" && len(p.Annotations) == 1
				}
			}
		}
	}
	if !found {
		t.Fatal("Decimal CSDL missing")
	}
	match := http.Header{"If-Match": []string{"*"}}
	stringMatch := match.Clone()
	stringMatch.Set("Content-Type", "application/json; IEEE754Compatible=true")
	exec(`UPDATE catalog_record_routes SET allow_create=true,allow_update=true WHERE table_id=$1`, tableID)
	request("PATCH", first, "admin", `{"amount":1.25}`, 400, match)
	exec(`UPDATE catalog_attributes SET allow_custom_create=true,allow_custom_update=true WHERE table_id=$1 AND logical_name IN ('amount','private_amount','whole','title')`, tableID)
	request("PATCH", first, "reader", `{"amount":1.25}`, 403, match)
	exec(`INSERT INTO role_grants VALUES($1,'fixture_records','create','global'),($1,'fixture_records','write','global')`, role)
	request("PATCH", first, "reader", `{"amount":1.25,"private_amount":1}`, 403, match)
	read(first, "reader", json.Number("99999999999.0000000001"))
	for _, bad := range []string{`{"amount":99999999999.0000000002}`, `{"amount":-99999999999.0000000002}`, `{"amount":0.00000000001}`, `{"amount":1e1}`, `{"amount":"1.25"}`, `{"amount":true}`, `{"whole":1.0}`, `{"private_amount":1.234}`, `{"private_amount":123.45}`} {
		request("PATCH", first, "admin", bad, 400, match)
	}
	// Scale is checked before SQL can round. A trailing zero is not a
	// change in value and can be discarded without losing precision.
	request("PATCH", first, "admin", `{"private_amount":1.2300}`, 204, match)
	_, raw = request("GET", first+"/private_amount/$value", "admin", "", 200, nil)
	if raw != "1.23" {
		t.Fatalf("canonical Decimal: %q", raw)
	}
	request("PATCH", first, "reader", `{"amount":-99999999999.0000000001}`, 204, match)
	read(first, "reader", json.Number("-99999999999.0000000001"))
	request("PATCH", first, "reader", `{"amount":"0.0000000001","whole":2}`, 204, stringMatch)
	read(first, "reader", json.Number("0.0000000001"))
	request("PATCH", first, "reader", `{"amount":1.25}`, 400, stringMatch)
	request("PUT", first+"/amount", "reader", `{"value":42}`, 204, nil)
	read(first, "reader", json.Number("42"))
	request("DELETE", first+"/amount", "reader", "", 204, nil)
	read(first, "reader", nil)
	request("POST", collection, "reader", `{"title":"Decimal fixture denied","private_amount":1.25}`, 403, nil)
	exec(`INSERT INTO role_field_grants VALUES($1,'fixture_records','private_amount','create'),($1,'fixture_records','private_amount','read'),($1,'fixture_records','private_amount','write')`, role)
	h, _ = request("POST", collection, "reader", `{"title":"Decimal fixture created","amount":"99999999999.0000000001","private_amount":"1.25"}`, 204, http.Header{"Content-Type": []string{"application/json; IEEE754Compatible=true"}})
	_, raw = request("GET", h.Get("OData-EntityId")+"?$select=amount,private_amount", "reader", "", 200, nil)
	if !strings.Contains(raw, `"amount":99999999999.0000000001`) || !strings.Contains(raw, `"private_amount":1.25`) {
		t.Fatalf("Decimal POST: %s", raw)
	}
	request("PATCH", path(upsert), "reader", `{"title":"Decimal fixture upsert","amount":-1.25}`, 204, nil)
	request("PATCH", path(upsert), "reader", `{"amount":0.0000000001}`, 204, nil)
	_, raw = request("GET", path(upsert)+"/amount/$value", "reader", "", 200, nil)
	if raw != "0.0000000001" {
		t.Fatalf("upsert precision: %q", raw)
	}
	// Exact Decimal identities, including adjacent high precision values
	// and a mixed String/Decimal address. Never coerce a quoted text key.
	exec(`ALTER TABLE record_data.fixture_records ADD CONSTRAINT decimal_key UNIQUE(amount), ADD UNIQUE(title,amount)`)
	exec(`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES ($1,$3,'decimal_key','DecimalKey',2),($2,$3,'decimal_mixed','DecimalMixed',3)`, amountKey, mixedKey, tableID)
	exec(`INSERT INTO catalog_entity_key_attributes SELECT $1,table_id,id,1 FROM catalog_attributes WHERE table_id=$2 AND logical_name='amount'`, amountKey, tableID)
	exec(`INSERT INTO catalog_entity_key_attributes SELECT $1,table_id,id,CASE logical_name WHEN 'title' THEN 1 ELSE 2 END FROM catalog_attributes WHERE table_id=$2 AND logical_name IN ('title','amount')`, mixedKey, tableID)
	key := func(amount string) string { return collection + "(amount=" + amount + ")" }
	// Remove read grants on secured key candidates even for mixed addresses.
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='private_amount'`, role)
	read(key("99999999999.0000000001"), "reader", json.Number("99999999999.0000000001"))
	read(key("99999999999.0000000002"), "reader", json.Number("99999999999.0000000002"))
	read(collection+"(title='Decimal%20fixture%20larger',amount=99999999999.0000000002)", "reader", json.Number("99999999999.0000000002"))
	read(key("-1.2500"), "reader", json.Number("-1.25"))
	request("GET", key("-1.25"), "unknown", "", 403, nil)
	for _, bad := range []string{"'-1.25'", "null", "true", "1e2", "100000000001", "0.00000000001"} {
		request("GET", key(bad), "reader", "", 400, nil)
	}
	request("GET", collection+"(amount=-1.25,private_amount=0)", "reader", "", 403, nil)
	request("GET", key("99999999999.0000000003"), "reader", "", 404, nil)
	create := http.Header{"If-None-Match": []string{"*"}}
	stringCreate := create.Clone()
	stringCreate.Set("Content-Type", "application/json; IEEE754Compatible=true")
	request("PATCH", key("5.000"), "reader", `{"title":"Decimal fixture exact key","amount":5.0000000001}`, 400, create)
	request("PATCH", key("5.000"), "reader", `{"title":"Decimal fixture exact key","amount":"5"}`, 400, create)
	request("PATCH", key("5.000"), "reader", `{"title":"Decimal fixture exact key","amount":"5.00"}`, 204, stringCreate)
	read(key("5"), "reader", json.Number("5"))
	_, raw = request("GET", key("5")+"/amount/$value", "reader", "", 200, nil)
	if raw != "5" {
		t.Fatalf("decimal key raw %q", raw)
	}
	request("PATCH", key("5"), "reader", `{"title":"Decimal fixture duplicate"}`, 412, create)
	request("PATCH", key("5"), "reader", `{"amount":6}`, 400, match)
	request("PATCH", key("5"), "reader", `{"title":"Decimal fixture renamed"}`, 204, match)
	request("PATCH", key("5.00"), "reader", `{"title":"Decimal fixture key upsert","amount":5}`, 204, nil)
	request("PATCH", key("5"), "reader", `{"title":"Decimal fixture bad upsert","amount":5.01}`, 400, nil)
	request("PATCH", key("3000000000"), "reader", `{"title":"Decimal fixture key created"}`, 204, nil)
	read(key("3000000000.000"), "reader", json.Number("3000000000"))
	request("PATCH", key("100000000000"), "admin", `{"title":"Decimal fixture out of bounds"}`, 400, create)
	exec(`UPDATE catalog_record_routes SET allow_delete=true WHERE table_id=$1`, tableID)
	request("DELETE", key("5"), "reader", "", 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,'fixture_records','delete','global')`, role)
	request("DELETE", key("5.0"), "reader", "", 204, nil)
	request("GET", key("5"), "reader", "", 404, nil)
	request("DELETE", collection+"(title='Decimal%20fixture%20key%20created',amount=3000000000)", "reader", "", 204, nil)
	// A catalog declaration alone cannot address a row.
	exec(`ALTER TABLE record_data.fixture_records DROP CONSTRAINT decimal_key`)
	request("GET", key("-1.25"), "admin", "", 500, nil)
	exec(`DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='private_amount'`, role)
	request("GET", first+"/private_amount", "reader", "", 404, nil)
	request("PUT", first+"/private_amount", "reader", `{"value":1.25}`, 403, nil)
	for _, sql := range []string{
		`UPDATE catalog_attributes SET decimal_min_value=10,decimal_max_value=1 WHERE table_id=$1 AND logical_name='amount'`,
		`UPDATE catalog_attributes SET decimal_max_value='NaN' WHERE table_id=$1 AND logical_name='amount'`,
		`UPDATE catalog_attributes SET decimal_precision=11 WHERE table_id=$1 AND logical_name='amount'`,
		`UPDATE catalog_attributes SET decimal_precision=1 WHERE table_id=$1 AND logical_name='whole'`,
	} {
		if _, err := db.Exec(ctx, sql, tableID); err == nil {
			t.Fatalf("bad Decimal facets: %s", sql)
		}
	}
	exec(`UPDATE record_data.fixture_records SET amount='NaN' WHERE id=$1`, firstID)
	request("GET", first+"/amount", "admin", "", 500, nil)
	exec(`UPDATE record_data.fixture_records SET amount=NULL WHERE id=$1`, firstID)
	exec(`ALTER TABLE record_data.fixture_records ADD COLUMN bad_decimal double precision`)
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,allow_custom_update) VALUES(gen_random_uuid(),$1,'bad_decimal','BadDecimal','Decimal',true)`, tableID)
	request("GET", first, "admin", "", 500, nil)
	request("PATCH", first, "admin", `{"bad_decimal":1.25}`, 500, match)
}
