package api

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Currency metadata is discoverable without inventing exchange rates,
// enabling numeric record paths, or implicitly granting record privileges.
func testMoneyMetadata(t *testing.T, ctx context.Context, db *pgxpool.Pool,
	request func(string, string, string, string, int, http.Header, ...string) (http.Header, string),
	base, collection, tableID, firstID, role string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`ALTER TABLE record_data.fixture_records ADD COLUMN price numeric(19,4), ADD COLUMN price_base numeric(19,4), ADD COLUMN cost numeric(19,4)`)
	defer func() {
		exec(`DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation='read'`, role)
		exec(`UPDATE catalog_record_routes SET allow_update=false WHERE table_id=$1`, tableID)
		exec(`DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name IN ('price','price_base','cost','currency_unknown')`, tableID)
		exec(`ALTER TABLE record_data.fixture_records DROP COLUMN price,DROP COLUMN price_base,DROP COLUMN cost`)
	}()
	exec(`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_secured,money_min_value,money_max_value,money_precision,money_precision_source,money_is_base_currency)
        VALUES (gen_random_uuid(),$1,'price','Price','Money',true,-922337203685477,922337203685477,4,2,false),
        (gen_random_uuid(),$1,'price_base','Price_Base','Money',true,NULL,NULL,2,0,true),
        (gen_random_uuid(),$1,'cost','Cost','Money',false,0,5000.125,3,1,false),
        (gen_random_uuid(),$1,'currency_unknown','CurrencyUnknown','Money',false,NULL,NULL,NULL,NULL,NULL)`, tableID)
	exec(`UPDATE record_data.fixture_records SET price=100.1250,price_base=200.2500,cost=1.2340 WHERE id=$1`, firstID)
	attrs := base + "EntityDefinitions(" + tableID + ")/Attributes"
	cast := attrs + "/" + moneyAttributeCast
	keyed := attrs + "(LogicalName='price')/" + moneyAttributeCast
	_, raw := request("GET", keyed+"?$select=MinValue,MaxValue,Precision,PrecisionSource,IsBaseCurrency", "reader", "", 200, nil)
	var row struct {
		MetadataId                 string
		MinValue, MaxValue         float64
		Precision, PrecisionSource int
		IsBaseCurrency             bool
	}
	if err := json.Unmarshal([]byte(raw), &row); err != nil || row.MetadataId == "" || row.MinValue != -922337203685477 || row.MaxValue != 922337203685477 || row.Precision != 4 || row.PrecisionSource != 2 || row.IsBaseCurrency {
		t.Fatalf("Money metadata: %s", raw)
	}
	request("GET", attrs+"("+row.MetadataId+")/"+moneyAttributeCast, "reader", "", 200, nil)
	request("GET", attrs+"("+row.MetadataId+")/"+doubleAttributeCast, "reader", "", 404, nil)
	request("GET", keyed, "unknown", "", 403, nil)
	request("GET", keyed, "", "", 401, nil)
	request("PATCH", keyed, "admin", `{"PrecisionSource":1}`, 405, nil)
	request("DELETE", keyed, "admin", "", 405, nil)
	request("GET", attrs+"?$select=PrecisionSource", "reader", "", 400, nil)
	_, raw = request("GET", attrs+"(LogicalName='currency_unknown')/"+moneyAttributeCast, "reader", "", 200, nil)
	for _, field := range []string{"MinValue", "MaxValue", "Precision", "PrecisionSource", "IsBaseCurrency"} {
		if !strings.Contains(raw, `"`+field+`":null`) {
			t.Fatalf("unknown Money facet %s: %s", field, raw)
		}
	}
	for _, tc := range []struct {
		filter string
		want   []string
	}{
		{"PrecisionSource eq 2", []string{"price"}},
		{"PrecisionSource eq 1", []string{"cost"}},
		{"PrecisionSource eq 0", []string{"price_base"}},
		{"IsBaseCurrency eq true", []string{"price_base"}},
		{"IsBaseCurrency eq false", []string{"cost", "price"}},
		{"Precision eq 4", []string{"price"}},
		{"Precision eq 0", nil},
	} {
		_, raw = request("GET", cast+"?$select=LogicalName&$filter="+url.QueryEscape(tc.filter), "reader", "", 200, nil)
		var rows struct {
			Value []struct{ LogicalName string }
		}
		if err := json.Unmarshal([]byte(raw), &rows); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, r := range rows.Value {
			names = append(names, r.LogicalName)
		}
		if !reflect.DeepEqual(names, tc.want) {
			t.Fatalf("Money filter %q: %s", tc.filter, raw)
		}
	}
	for _, bad := range []string{"PrecisionSource eq '2'", "PrecisionSource eq 3", "Precision eq 5", "IsBaseCurrency eq 1"} {
		request("GET", cast+"?$filter="+url.QueryEscape(bad), "reader", "", 400, nil)
	}
	request("GET", attrs+"?$filter="+url.QueryEscape("PrecisionSource eq 2"), "reader", "", 400, nil)
	// Double-valued metadata bounds are numbers even with IEEE754Compatible.
	_, raw = request("GET", keyed+"?$select=MaxValue", "reader", "", 200, http.Header{"Accept": []string{"application/json; IEEE754Compatible=true"}})
	if !strings.Contains(raw, `"MaxValue":922337203685477`) {
		t.Fatalf("Money Double metadata wire type: %s", raw)
	}
	first := collection + "(" + firstID + ")"
	request("GET", first, "reader", "", 403, nil)
	exec(`INSERT INTO role_grants VALUES($1,'fixture_records','read','global')`, role)
	_, raw = request("GET", first, "reader", "", 200, nil)
	var record map[string]any
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"price", "price_base", "cost"} {
		if _, ok := record[name]; ok {
			t.Fatalf("unsupported Money field exposed: %s", raw)
		}
		request("GET", first+"?$select="+name, "admin", "", 400, nil)
	}
	request("GET", collection+"/$count?$filter="+url.QueryEscape("cost gt 0"), "reader", "", 400, nil)
	request("GET", collection+"?$orderby=cost", "reader", "", 400, nil)
	exec(`UPDATE catalog_record_routes SET allow_update=true WHERE table_id=$1`, tableID)
	request("PATCH", first, "admin", `{"cost":1}`, 400, http.Header{"If-Match": []string{"*"}})
	_, raw = request("GET", base+"$metadata", "reader", "", 200, nil)
	var doc struct {
		Types []csdlRecordType `xml:"DataServices>Schema>EntityType"`
	}
	if err := xml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, typ := range doc.Types {
		if typ.Name == "MoneyAttributeMetadata" {
			fields := map[string]string{}
			for _, p := range typ.Properties {
				fields[p.Name] = p.Type
			}
			found = fields["MinValue"] == "Edm.Double" && fields["MaxValue"] == "Edm.Double" &&
				fields["Precision"] == "Edm.Int32" && fields["PrecisionSource"] == "Edm.Int32" && fields["IsBaseCurrency"] == "Edm.Boolean"
		}
		if typ.Name == "testcatalogroute" {
			for _, p := range typ.Properties {
				if p.Name == "cost" || p.Name == "price" || p.Name == "price_base" {
					t.Fatal("CSDL advertises unsupported Money record")
				}
			}
		}
	}
	if !found {
		t.Fatal("Money metadata CSDL missing")
	}
	for _, sql := range []string{
		`UPDATE catalog_attributes SET money_precision=5 WHERE table_id=$1 AND logical_name='price'`,
		`UPDATE catalog_attributes SET money_precision_source=-1 WHERE table_id=$1 AND logical_name='price'`,
		`UPDATE catalog_attributes SET money_precision_source=3 WHERE table_id=$1 AND logical_name='price'`,
		`UPDATE catalog_attributes SET money_min_value=2,money_max_value=1 WHERE table_id=$1 AND logical_name='price'`,
		`UPDATE catalog_attributes SET money_max_value='NaN' WHERE table_id=$1 AND logical_name='price'`,
		`UPDATE catalog_attributes SET money_min_value='-Infinity' WHERE table_id=$1 AND logical_name='price'`,
		`UPDATE catalog_attributes SET money_max_value=922337203685478 WHERE table_id=$1 AND logical_name='price'`,
		`UPDATE catalog_attributes SET money_is_base_currency=false WHERE table_id=$1 AND logical_name='title'`,
		`UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name='price'`,
	} {
		if _, err := db.Exec(ctx, sql, tableID); err == nil {
			t.Fatalf("invalid Money metadata accepted: %s", sql)
		}
	}
	var v string
	if err := db.QueryRow(ctx, `SELECT price::text FROM record_data.fixture_records WHERE id=$1`, firstID).Scan(&v); err != nil || v != "100.1250" {
		t.Fatalf("Money fixture changed: %s %v", v, err)
	}
}
