package api

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/store"
)

// This uses a real PostgreSQL database and the actual HTTP/policy path. Only the
// Identity Provider boundary is synthetic; the cryptographic verifier has its own tests.
func TestPostgresHTTPBoundary(t *testing.T) {
	dsn := os.Getenv("LOCALDATAVERSE_STORE_TEST_DSN")
	if dsn == "" {
		t.Skip("disposable PostgreSQL DSN not set")
	}
	ctx := context.Background()
	db, e := store.Open(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(db.Close)
	// Fixtures use their own connection; HTTP code has no raw database handle.
	fixtures, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(fixtures.Close)
	if e = db.Migrate(); e != nil {
		t.Fatal(e)
	}
	const unit = "33333333-3333-4333-8333-333333333333"
	const role = "http-test-reader"
	statements := []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO business_units(id) VALUES ($1)", []any{unit}},
		{"INSERT INTO principals(id,business_unit) VALUES ($1,$3),($2,$3)", []any{adminID, readerID, unit}},
		{"INSERT INTO roles(id) VALUES ($1)", []any{role}},
		{"INSERT INTO principal_roles VALUES ($1,'systemadministrator')", []any{adminID}},
		{"INSERT INTO group_roles(group_id,role_id,business_unit) VALUES ($1,$2,$3)", []any{testGroup, role, unit}},
		{"INSERT INTO role_grants VALUES ($1,'accounts','read','global')", []any{role}},
	}
	t.Cleanup(func() {
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{"DELETE FROM accounts WHERE owner_id=$1", []any{adminID}},
			{"DELETE FROM principal_roles WHERE principal_id=$1", []any{adminID}},
			{"DELETE FROM group_roles WHERE group_id=$1", []any{testGroup}},
			{"DELETE FROM role_grants WHERE role_id=$1", []any{role}},
			{"DELETE FROM roles WHERE id=$1", []any{role}},
			{"DELETE FROM principals WHERE id IN ($1,$2)", []any{adminID, readerID}},
			{"DELETE FROM business_units WHERE id=$1", []any{unit}},
		} {
			if _, e := fixtures.Exec(ctx, q.sql, q.args...); e != nil {
				t.Error(e)
			}
		}
	})
	for _, q := range statements {
		if _, e := fixtures.Exec(ctx, q.sql, q.args...); e != nil {
			t.Fatal(e)
		}
	}
	srv := httptest.NewServer(New(testVerifier{}, db, db))
	defer srv.Close()
	requestWithHeaders := func(method, path, token, body string, want int, headers http.Header, prefer ...string) (http.Header, string) {
		t.Helper()
		req, e := http.NewRequestWithContext(ctx, method, srv.URL+path, strings.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if len(headers.Values("Content-Type")) == 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, values := range headers {
			for _, v := range values {
				req.Header.Add(k, v)
			}
		}
		for _, value := range prefer {
			req.Header.Add("Prefer", value)
		}
		res, e := srv.Client().Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		out := new(strings.Builder)
		if _, e = io.Copy(out, res.Body); e != nil {
			t.Fatal(e)
		}
		if res.StatusCode != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, res.StatusCode, want, out)
		}
		return res.Header, out.String()
	}
	request := func(method, path, token, body string, want int, prefer ...string) (http.Header, string) {
		t.Helper()
		return requestWithHeaders(method, path, token, body, want, nil, prefer...)
	}
	headers, _ := request("POST", apiPath+"accounts", "admin", `{"name":"integration-http","secret":"integration-confidential"}`, 204)
	path := headers.Get("OData-EntityId")
	if !strings.HasPrefix(path, apiPath+"accounts(") {
		t.Fatalf("bad entity location %q", path)
	}
	_, visible := request("GET", path+"?$select=name,secret", "reader", "", 200)
	if !strings.Contains(visible, "integration-http") || strings.Contains(visible, "integration-confidential") {
		t.Fatal("incorrect group or secured field handling")
	}
	request("PATCH", path, "reader", `{"name":"denied"}`, 403)
	request("DELETE", path, "reader", "", 403)
	request("PATCH", path, "admin", `{"name":"changed","secret":null}`, 204)
	_, updated := request("GET", path, "admin", "", 200)
	if !strings.Contains(updated, "changed") || strings.Contains(updated, "integration-confidential") {
		t.Fatal("authorized update not applied")
	}
	meta := apiPath + "EntityDefinitions"
	keyed := meta + "(LogicalName='account')"
	request("GET", meta, "", "", 401)
	request("GET", meta, "unknown", "", 403)
	for _, method := range []string{"POST", "PATCH", "DELETE"} {
		h, _ := request(method, keyed+"/Attributes", "admin", "", 405)
		if h.Get("Allow") != "GET" {
			t.Fatal("metadata discovery must remain read-only")
		}
	}
	_, raw := request("GET", keyed+"?$select=LogicalName", "reader", "", 200)
	var table map[string]any
	if err := json.Unmarshal([]byte(raw), &table); err != nil {
		t.Fatal(err)
	}
	tableID, ok := table["MetadataId"].(string)
	if !ok || table["LogicalName"] != "account" || len(table) != 3 {
		t.Fatalf("unexpected table projection: %s", raw)
	}
	_, discovered := request("GET", meta+"("+tableID+")?$select=EntitySetName", "reader", "", 200)
	var discovery struct{ EntitySetName string }
	if err := json.Unmarshal([]byte(discovered), &discovery); err != nil {
		t.Fatal(err)
	}
	if discovery.EntitySetName == "" || !strings.HasPrefix(path, apiPath+discovery.EntitySetName+"(") {
		t.Fatalf("discovery and record routes disagree: %s, %s", discovered, path)
	}
	recordURL := apiPath + discovery.EntitySetName + strings.TrimPrefix(path, apiPath+discovery.EntitySetName)
	request("GET", recordURL, "reader", "", 200)

	request("GET", keyed+"/Attributes", "reader", "", 200)
	_, raw = request("GET", keyed+"/Attributes(LogicalName='secret')", "reader", "", 200)
	var attr map[string]any
	if err := json.Unmarshal([]byte(raw), &attr); err != nil {
		t.Fatal(err)
	}
	attrID, ok := attr["MetadataId"].(string)
	if !ok || attr["IsSecured"] != true || strings.Contains(raw, "integration-confidential") {
		t.Fatalf("unexpected secured attribute metadata: %s", raw)
	}
	request("GET", keyed+"/Attributes("+attrID+")", "reader", "", 200)
	request("GET", keyed+"/Attributes(LogicalName='missing')", "reader", "", 404)
	request("GET", meta+"(LogicalName='missing')/Attributes", "reader", "", 404)
	request("GET", meta+"?%24expand=Attributes", "reader", "", 400)
	t.Cleanup(func() {
		if _, err := fixtures.Exec(ctx, "DELETE FROM catalog_attributes WHERE table_id IN (SELECT id FROM catalog_tables WHERE logical_name LIKE 'testcatalog%')"); err != nil {
			t.Error(err)
		}
		if _, err := fixtures.Exec(ctx, "DELETE FROM catalog_tables WHERE logical_name LIKE 'testcatalog%'"); err != nil {
			t.Error(err)
		}
	})
	if _, err := fixtures.Exec(ctx, `INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name)
		SELECT gen_random_uuid(), 'testcatalog'||i, 'TestCatalog'||i, 'testcatalogs'||i, 'testid', 'name', 'UserOwned', 'testlogicalcollection'||i
		FROM generate_series(1,120) AS i`); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", meta+"(LogicalName='testcatalog1')?$select=EntitySetName,LogicalCollectionName", "reader", "", 200)
	var custom map[string]any
	if err := json.Unmarshal([]byte(raw), &custom); err != nil {
		t.Fatal(err)
	}
	customID, ok := custom["MetadataId"].(string)
	if !ok || custom["EntitySetName"] != "testcatalogs1" || custom["LogicalCollectionName"] != "testlogicalcollection1" {
		t.Fatalf("incorrect custom metadata: %s", raw)
	}
	request("GET", meta+"("+customID+")", "reader", "", 200)
	testAttributeIdentityMetadata(t, ctx, fixtures, request, base, customID)
	testMultiSelectMetadata(t, ctx, fixtures, request, base)
	testMultiSelectRecordReads(t, ctx, fixtures, requestWithHeaders, base, role)
	testMultiSelectWrite(t, ctx, fixtures, requestWithHeaders, base, role)
	testOwnedCustomReads(t, ctx, fixtures, requestWithHeaders, base, role, unit, srv.URL)
	testUpdateMultipleHTTP(t, ctx, fixtures, requestWithHeaders, base, role)
	_, raw = request("GET", keyed+"/Attributes(LogicalName='name')?$select=DisplayName,Description", "reader", "", 200)
	var labels struct{ DisplayName, Description metadataLabel }
	if err := json.Unmarshal([]byte(raw), &labels); err != nil {
		t.Fatal(err)
	}
	if len(labels.DisplayName.LocalizedLabels) != 2 || len(labels.Description.LocalizedLabels) != 2 ||
		labels.DisplayName.UserLocalizedLabel == nil || labels.DisplayName.UserLocalizedLabel.LanguageCode != 1033 {
		t.Fatalf("incorrect localized labels: %s", raw)
	}
	_, raw = request("GET", keyed+"/Attributes(LogicalName='name')?$select=DisplayName&LabelLanguages=1044", "reader", "", 200)
	labels = struct{ DisplayName, Description metadataLabel }{}
	if err := json.Unmarshal([]byte(raw), &labels); err != nil {
		t.Fatal(err)
	}
	if len(labels.DisplayName.LocalizedLabels) != 1 || labels.DisplayName.LocalizedLabels[0].Label != "Kontonavn" {
		t.Fatalf("incorrect language filter: %s", raw)
	}
	_, raw = request("GET", keyed+"/Attributes(LogicalName='secret')?$select=Description", "reader", "", 200)
	labels = struct{ DisplayName, Description metadataLabel }{}
	if err := json.Unmarshal([]byte(raw), &labels); err != nil {
		t.Fatal(err)
	}
	if labels.Description.LocalizedLabels == nil || len(labels.Description.LocalizedLabels) != 0 || labels.Description.UserLocalizedLabel != nil {
		t.Fatalf("incorrect missing label: %s", raw)
	}
	request("GET", meta+"?LabelLanguages=1044&LabelLanguages=1033", "reader", "", 400)
	request("GET", meta+"?LabelLanguages=wrong", "reader", "", 400)
	eqName := url.QueryEscape("LogicalName eq 'account'")
	_, raw = request("GET", meta+"?$filter="+eqName+"&$select=LogicalName", "reader", "", 200)
	var filtered struct{ Value []map[string]any }
	if err := json.Unmarshal([]byte(raw), &filtered); err != nil {
		t.Fatal(err)
	}
	if len(filtered.Value) != 1 || filtered.Value[0]["MetadataId"] != tableID {
		t.Fatalf("expected one filtered table: %s", raw)
	}
	_, raw = request("GET", meta+"?$filter="+url.QueryEscape("LogicalName eq 'missing'"), "reader", "", 200)
	if !strings.Contains(raw, `"value":[]`) {
		t.Fatalf("expected empty collection: %s", raw)
	}
	attrFilter := "AttributeType eq Microsoft.Dynamics.CRM.AttributeTypeCode'String'"
	expand := url.QueryEscape("Attributes($select=LogicalName,DisplayName;$filter=" + attrFilter + ")")
	// Accept the OData semicolon inside the option whether encoded or literal.
	for _, option := range []string{expand, strings.ReplaceAll(expand, "%3B", ";")} {
		_, raw = request("GET", keyed+"?$select=LogicalName&LabelLanguages=1044&$expand="+option, "reader", "", 200)
		var expanded struct {
			LogicalName string
			MetadataId  string
			Attributes  []struct {
				LogicalName string
				MetadataId  string
				SchemaName  *string
				DisplayName metadataLabel
			}
		}
		if err := json.Unmarshal([]byte(raw), &expanded); err != nil {
			t.Fatal(err)
		}
		if expanded.LogicalName != "account" || expanded.MetadataId != tableID || len(expanded.Attributes) != 2 ||
			expanded.Attributes[0].LogicalName != "name" || expanded.Attributes[0].MetadataId == "" ||
			expanded.Attributes[0].SchemaName != nil || len(expanded.Attributes[0].DisplayName.LocalizedLabels) != 1 ||
			expanded.Attributes[0].DisplayName.LocalizedLabels[0].LanguageCode != 1044 {
			t.Fatalf("unexpected expanded response: %s", raw)
		}
	}
	_, raw = request("GET", keyed+"/Attributes?$select=LogicalName&$filter="+url.QueryEscape(attrFilter), "reader", "", 200)
	if strings.Contains(raw, "accountid") || !strings.Contains(raw, "secret") {
		t.Fatalf("incorrect attribute type filter: %s", raw)
	}
	for _, invalid := range []string{"Attributes($select=LogicalName;$select=SchemaName)", "Attributes($expand=Attributes)", "Attributes()", "Keys()"} {
		request("GET", keyed+"?$expand="+url.QueryEscape(invalid), "reader", "", 400)
	}
	request("GET", keyed+"?$filter="+eqName, "reader", "", 400)
	request("GET", keyed+"?$expand="+expand, "unknown", "", 403)

	// Derived fields are available only through their concrete type path.
	if _, err := fixtures.Exec(ctx, `INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,string_max_length)
		VALUES (gen_random_uuid(),$1,'label','Label','String',120)`, customID); err != nil {
		t.Fatal(err)
	}
	castByName := keyed + "/Attributes(LogicalName='name')/" + stringAttributeCast
	_, raw = request("GET", castByName+"?$select=LogicalName,MaxLength", "reader", "", 200)
	var typed map[string]any
	if err := json.Unmarshal([]byte(raw), &typed); err != nil {
		t.Fatal(err)
	}
	maxLength, present := typed["MaxLength"]
	nameID, ok := typed["MetadataId"].(string)
	if !present || maxLength != nil || !ok || typed["LogicalName"] != "name" ||
		typed["@odata.context"] != "$metadata#EntityDefinitions("+tableID+")/Attributes/"+stringAttributeCast+"/$entity" {
		t.Fatalf("unexpected keyed String cast: %s", raw)
	}
	testRequiredLevelMetadata(t, ctx, fixtures, request, keyed, tableID, nameID)
	testStringFormatMetadata(t, ctx, fixtures, request, keyed, tableID, nameID)
	request("GET", keyed+"/Attributes("+nameID+")/"+stringAttributeCast, "reader", "", 200)
	request("GET", keyed+"/Attributes("+nameID+")/"+guidAttributeCast, "reader", "", 404)
	request("GET", keyed+"/Attributes(LogicalName='accountid')/"+guidAttributeCast, "reader", "", 200)
	request("GET", keyed+"/Attributes/CRM.StringAttributeMetadata", "reader", "", 404)
	request("GET", keyed+"/Attributes?$select=MaxLength", "reader", "", 400)
	request("GET", keyed+"/Attributes/"+guidAttributeCast+"?$select=MaxLength", "reader", "", 400)
	request("GET", castByName, "unknown", "", 403)
	request("PATCH", castByName, "admin", `{"MaxLength":40}`, 405)
	_, raw = request("GET", keyed+"/Attributes/"+stringAttributeCast+"?$select=LogicalName", "reader", "", 200)
	var typedList struct{ Value []map[string]any }
	if err := json.Unmarshal([]byte(raw), &typedList); err != nil {
		t.Fatal(err)
	}
	if len(typedList.Value) != 2 || typedList.Value[0]["LogicalName"] != "name" || typedList.Value[1]["LogicalName"] != "secret" {
		t.Fatalf("unexpected String collection cast: %s", raw)
	}
	_, raw = request("GET", meta+"("+customID+")/Attributes/"+stringAttributeCast+"?$select=MaxLength", "reader", "", 200)
	typedList.Value = nil
	if err := json.Unmarshal([]byte(raw), &typedList); err != nil {
		t.Fatal(err)
	}
	if len(typedList.Value) != 1 || typedList.Value[0]["MaxLength"] != float64(120) {
		t.Fatalf("migration-managed string length was not read: %s", raw)
	}
	_, raw = request("GET", meta+"("+customID+")/Attributes/"+guidAttributeCast, "reader", "", 200)
	if !strings.Contains(raw, `"value":[]`) {
		t.Fatalf("expected empty mismatched collection: %s", raw)
	}

	// Exercise logical target names, polymorphic casts, and read-only behavior.
	if _, err := fixtures.Exec(ctx, `WITH links AS (
		INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type)
		SELECT gen_random_uuid(),$1::uuid,label,label,kind
		FROM (VALUES ('parent','Lookup'),('customer','Customer'),('owner','Owner')) v(label,kind)
		RETURNING id,logical_name,attribute_type
	)
	INSERT INTO catalog_lookup_targets(attribute_id,attribute_type,target_table_id)
	SELECT id,attribute_type,targets.target
	FROM links CROSS JOIN LATERAL (
		SELECT $2::uuid AS target WHERE logical_name IN ('parent','customer')
		UNION ALL SELECT $1::uuid WHERE logical_name='customer'
	) targets`, customID, tableID); err != nil {
		t.Fatal(err)
	}
	customAttrs := meta + "(" + customID + ")/Attributes"
	customerPath := customAttrs + "(LogicalName='customer')/" + lookupAttributeCast
	_, raw = request("GET", customerPath+"?$select=Targets", "reader", "", 200)
	var customer struct {
		MetadataID string `json:"MetadataId"`
		Targets    []string
	}
	if err := json.Unmarshal([]byte(raw), &customer); err != nil {
		t.Fatal(err)
	}
	if customer.MetadataID == "" || strings.Join(customer.Targets, ",") != "account,testcatalog1" {
		t.Fatalf("lookup targets must be catalog logical names: %s", raw)
	}
	request("GET", customAttrs+"("+customer.MetadataID+")/"+lookupAttributeCast, "reader", "", 200)
	request("GET", customAttrs+"(LogicalName='label')/"+lookupAttributeCast, "reader", "", 404)
	request("GET", customAttrs+"?$select=Targets", "reader", "", 400)
	request("GET", customerPath, "unknown", "", 403)
	request("PATCH", customerPath, "admin", `{"Targets":["account"]}`, 405)
	_, raw = request("GET", customAttrs+"/"+lookupAttributeCast+"?$select=LogicalName,Targets", "reader", "", 200)
	var lookups struct {
		Value []struct {
			LogicalName string
			Targets     []string
		}
	}
	if err := json.Unmarshal([]byte(raw), &lookups); err != nil {
		t.Fatal(err)
	}
	if len(lookups.Value) != 3 || lookups.Value[0].LogicalName != "customer" ||
		lookups.Value[1].LogicalName != "owner" || lookups.Value[1].Targets == nil || len(lookups.Value[1].Targets) != 0 ||
		lookups.Value[2].LogicalName != "parent" || strings.Join(lookups.Value[2].Targets, ",") != "account" {
		t.Fatalf("unexpected Lookup collection: %s", raw)
	}
	_, raw = request("GET", customAttrs+"/"+lookupAttributeCast+"?$select=LogicalName&$filter="+
		url.QueryEscape("AttributeType eq Microsoft.Dynamics.CRM.AttributeTypeCode'Customer'"), "reader", "", 200)
	lookups.Value = nil
	if err := json.Unmarshal([]byte(raw), &lookups); err != nil {
		t.Fatal(err)
	}
	if len(lookups.Value) != 1 || lookups.Value[0].LogicalName != "customer" {
		t.Fatalf("Lookup cast and filter must intersect: %s", raw)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO catalog_lookup_targets
		SELECT $1,'Lookup',id FROM catalog_tables WHERE logical_name='testcatalog2'`, customer.MetadataID); err == nil {
		t.Fatal("catalog allowed a lookup target to misstate its source attribute type")
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO catalog_lookup_targets VALUES ($1,'Customer',gen_random_uuid())`, customer.MetadataID); err == nil {
		t.Fatal("catalog allowed a lookup target to reference an unknown table")
	}

	const relationshipID = "28596acc-1c8f-441f-b1e6-c90233888739"
	_, err := fixtures.Exec(ctx, `INSERT INTO catalog_one_to_many_relationships
		SELECT $1,'Account_TestCatalogParent',id,$2,'Account_TestCatalogChildren','parentAccount'
		FROM catalog_attributes WHERE table_id=$3 AND logical_name='parent'`, relationshipID, tableID, customID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := fixtures.Exec(ctx, `DELETE FROM catalog_one_to_many_relationships WHERE id=$1`, relationshipID); err != nil {
			t.Error(err)
		}
	})
	if _, err := fixtures.Exec(ctx, `INSERT INTO catalog_one_to_many_relationships
		SELECT gen_random_uuid(),'Invalid_Target',id,$1,'WrongTarget','parentWrong'
		FROM catalog_attributes WHERE table_id=$1 AND logical_name='parent'`, customID); err == nil {
		t.Fatal("relationship accepted a target not declared for the lookup")
	}
	parentRelationships := meta + "(LogicalName='account')/OneToManyRelationships"
	childRelationships := meta + "(" + customID + ")/ManyToOneRelationships"
	for _, relationshipURL := range []string{parentRelationships, childRelationships} {
		_, raw = request("GET", relationshipURL, "reader", "", 200)
		var result struct{ Value []map[string]string }
		if err := json.Unmarshal([]byte(raw), &result); err != nil || len(result.Value) != 1 {
			t.Fatalf("unexpected relationship listing: %v, %s", err, raw)
		}
		got := result.Value[0]
		if got["MetadataId"] != relationshipID || got["SchemaName"] != "Account_TestCatalogParent" ||
			got["ReferencedEntity"] != "account" || got["ReferencedAttribute"] != "accountid" ||
			got["ReferencingEntity"] != "testcatalog1" || got["ReferencingAttribute"] != "parent" ||
			got["ReferencedEntityNavigationPropertyName"] != "Account_TestCatalogChildren" ||
			got["ReferencingEntityNavigationPropertyName"] != "parentAccount" {
			t.Fatalf("metadata sides disagree: %s", raw)
		}
		_, raw = request("GET", relationshipURL+"("+relationshipID+")?$select=SchemaName", "reader", "", 200)
		if !strings.Contains(raw, relationshipID) || !strings.Contains(raw, "Account_TestCatalogParent") || strings.Contains(raw, "ReferencedEntity") {
			t.Fatalf("keyed relationship projection: %s", raw)
		}
		request("GET", relationshipURL+"?$filter="+url.QueryEscape("SchemaName eq 'Account_TestCatalogParent'"), "reader", "", 200)
		_, raw = request("GET", relationshipURL+"?$filter="+url.QueryEscape("SchemaName eq 'NotPresent'"), "reader", "", 200)
		if !strings.Contains(raw, `"value":[]`) {
			t.Fatalf("schema-name filter ignored: %s", raw)
		}
		request("GET", relationshipURL+"?$select=Unsupported", "reader", "", 400)
		request("GET", relationshipURL+"?$filter="+url.QueryEscape("LogicalName eq 'parent'"), "reader", "", 400)
		request("GET", relationshipURL+"(bad)", "reader", "", 400)
		request("POST", relationshipURL, "admin", `{}`, 405)
	}
	request("GET", meta+"(LogicalName='testcatalog2')/ManyToOneRelationships("+relationshipID+")", "reader", "", 404)
	request("GET", meta+"(LogicalName='missing')/OneToManyRelationships", "reader", "", 404)
	request("GET", parentRelationships, "unknown", "", 403)
	_, raw = request("GET", base+"$metadata", "reader", "", 200)
	for _, want := range []string{`Name="OneToManyRelationships"`, `Name="ManyToOneRelationships"`, `Name="OneToManyRelationshipMetadata"`, `Name="RelationshipDefinitions" EntityType="Microsoft.Dynamics.CRM.RelationshipMetadataBase"`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("CSDL missing %s", want)
		}
	}

	relationshipRoot := base + relationshipDefinitionsSet
	castRoot := relationshipRoot + "/" + oneToManyRelationshipCast
	_, raw = request("GET", base, "reader", "", 200)
	if !strings.Contains(raw, `"name":"RelationshipDefinitions"`) {
		t.Fatalf("service root missing relationships: %s", raw)
	}
	_, raw = request("GET", relationshipRoot+"?$select=SchemaName", "reader", "", 200)
	if !strings.Contains(raw, relationshipID) || strings.Contains(raw, "ReferencedEntity") {
		t.Fatalf("base relationship model leaked derived properties or omitted ID: %s", raw)
	}
	_, raw = request("GET", relationshipRoot+"("+relationshipID+")", "reader", "", 200)
	if !strings.Contains(raw, relationshipID) || strings.Contains(raw, "ReferencedEntity") {
		t.Fatalf("base keyed result: %s", raw)
	}
	_, raw = request("GET", relationshipRoot+"("+relationshipID+")/"+oneToManyRelationshipCast, "reader", "", 200)
	if !strings.Contains(raw, `"ReferencingAttribute":"parent"`) || !strings.Contains(raw, relationshipID) {
		t.Fatalf("cast keyed result disagrees with type: %s", raw)
	}
	for _, filter := range []string{"ReferencedEntity eq 'account'", "ReferencingEntity eq 'testcatalog1'", "SchemaName eq 'Account_TestCatalogParent'"} {
		_, raw = request("GET", castRoot+"?$select=SchemaName&$filter="+url.QueryEscape(filter), "reader", "", 200)
		var result struct{ Value []map[string]string }
		if err := json.Unmarshal([]byte(raw), &result); err != nil || len(result.Value) != 1 ||
			result.Value[0]["MetadataId"] != relationshipID || result.Value[0]["SchemaName"] != "Account_TestCatalogParent" {
			t.Fatalf("root cast disagrees with contained relationship: %s", raw)
		}
	}
	_, raw = request("GET", castRoot+"?$filter="+url.QueryEscape("ReferencedEntity eq 'testcatalog1'"), "reader", "", 200)
	if !strings.Contains(raw, `"value":[]`) {
		t.Fatalf("side-specific filter ignored: %s", raw)
	}
	request("GET", relationshipRoot+"?$filter="+url.QueryEscape("ReferencedEntity eq 'account'"), "reader", "", 400)
	request("GET", relationshipRoot+"?$select=ReferencedEntity", "reader", "", 400)
	request("GET", relationshipRoot+"(LogicalName='account')", "reader", "", 400)
	request("GET", relationshipRoot+"(28596acc-1c8f-441f-b1e6-c90233888738)", "reader", "", 404)
	request("GET", relationshipRoot+"/"+crmTypeNamespace+"ManyToManyRelationshipMetadata", "reader", "", 200)
	request("GET", relationshipRoot, "unknown", "", 403)
	request("DELETE", relationshipRoot+"("+relationshipID+")", "admin", "", 405)
	request("GET", relationshipRoot+"("+relationshipID+")", "reader", "", 200)

	requestExpand := func(path, spec, token string, status int) string {
		t.Helper()
		_, body := request("GET", path+"?$select=LogicalName&$expand="+url.QueryEscape(spec), token, "", status)
		return body
	}
	childMeta := meta + "(" + customID + ")"
	mixed := "Attributes($select=LogicalName,SchemaName;$filter=LogicalName eq 'parent')," +
		"ManyToOneRelationships($select=SchemaName,ReferencedEntity;$filter=ReferencedEntity eq 'account'),OneToManyRelationships"
	raw = requestExpand(childMeta, mixed, "reader", 200)
	var expansion struct {
		MetadataId, LogicalName                                    string
		Attributes, OneToManyRelationships, ManyToOneRelationships []map[string]any
	}
	if err := json.Unmarshal([]byte(raw), &expansion); err != nil || expansion.MetadataId != customID ||
		expansion.LogicalName != "testcatalog1" || len(expansion.Attributes) != 1 ||
		expansion.Attributes[0]["LogicalName"] != "parent" || expansion.Attributes[0]["SchemaName"] != "parent" ||
		len(expansion.ManyToOneRelationships) != 1 || expansion.ManyToOneRelationships[0]["MetadataId"] != relationshipID ||
		expansion.ManyToOneRelationships[0]["ReferencedEntity"] != "account" ||
		expansion.ManyToOneRelationships[0]["SchemaName"] != "Account_TestCatalogParent" ||
		expansion.ManyToOneRelationships[0]["ReferencingEntity"] != nil ||
		expansion.OneToManyRelationships == nil || len(expansion.OneToManyRelationships) != 0 {
		t.Fatalf("mixed expansions or projection disagree with direct discovery: %v, %s", err, raw)
	}
	raw = requestExpand(keyed, "OneToManyRelationships($filter=SchemaName eq 'Account_TestCatalogParent'),ManyToOneRelationships", "reader", 200)
	if !strings.Contains(raw, relationshipID) || !strings.Contains(raw, `"ManyToOneRelationships":[]`) {
		t.Fatalf("parent expansion has wrong direction: %s", raw)
	}
	raw = requestExpand(childMeta, "ManyToOneRelationships($filter=SchemaName eq 'NotPresent')", "reader", 200)
	if !strings.Contains(raw, `"ManyToOneRelationships":[]`) {
		t.Fatalf("nested filter ignored: %s", raw)
	}
	for _, invalid := range []string{
		"OneToManyRelationships,OneToManyRelationships", "Attributes,,ManyToOneRelationships",
		"ManyToManyRelationships()", "ManyToOneRelationships()", "ManyToOneRelationships($select=SchemaName",
		"ManyToOneRelationships($select=SchemaName))", "ManyToOneRelationships($select=NotSupported)",
		"ManyToOneRelationships($expand=Attributes)", "ManyToOneRelationships($filter=LogicalName eq 'parent')",
		"Attributes($select=LogicalName,$select=SchemaName),ManyToOneRelationships",
	} {
		requestExpand(childMeta, invalid, "reader", 400)
	}
	requestExpand(meta, "OneToManyRelationships", "reader", 400)
	requestExpand(childMeta, mixed, "unknown", 403)

	// N:N definitions are migration-owned metadata, not a record-route grant.
	const manyID = "28596acc-1c8f-441f-b1e6-c90233888910"
	const selfID = "28596acc-1c8f-441f-b1e6-c90233888911"
	if _, err := fixtures.Exec(ctx, `INSERT INTO catalog_many_to_many_relationships
		SELECT $1::uuid,'Account_TestCatalogMany', $2::uuid,$3::uuid,'accountid','testid','relatedTestCatalogs','relatedAccounts','account_testcatalog'
		UNION ALL
		SELECT $4::uuid,'SelfTest',id,id,'leftid','rightid','leftContacts','rightContacts','self_test'
		FROM catalog_tables WHERE logical_name='testcatalog3'`, manyID, tableID, customID, selfID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := fixtures.Exec(ctx, `DELETE FROM catalog_many_to_many_relationships WHERE id=ANY($1::uuid[])`, []string{manyID, selfID}); err != nil {
			t.Error(err)
		}
	})
	for _, invalid := range []string{
		`INSERT INTO catalog_many_to_many_relationships VALUES (gen_random_uuid(),'BadEndpoint',gen_random_uuid(),$1,'id1','id2','left','right','bad_endpoint')`,
		`INSERT INTO catalog_many_to_many_relationships VALUES (gen_random_uuid(),'BadSelf',$1,$1,'id1','id2','same','same','bad_self')`,
		`INSERT INTO catalog_many_to_many_relationships VALUES (gen_random_uuid(),'BadIntersect',$1,$1,'same','same','left','right','bad_intersect')`,
	} {
		if _, err := fixtures.Exec(ctx, invalid, customID); err == nil {
			t.Fatalf("invalid N:N definition accepted: %s", invalid)
		}
	}
	manyRoot := relationshipRoot + "/" + manyToManyRelationshipCast
	manyPaths := []string{keyed + "/" + manyToManySet, childMeta + "/" + manyToManySet}
	assertMany := func(got map[string]string) {
		t.Helper()
		for name, want := range map[string]string{"MetadataId": manyID, "SchemaName": "Account_TestCatalogMany", "Entity1LogicalName": "account", "Entity2LogicalName": "testcatalog1", "Entity1IntersectAttribute": "accountid", "Entity2IntersectAttribute": "testid", "Entity1NavigationPropertyName": "relatedTestCatalogs", "Entity2NavigationPropertyName": "relatedAccounts", "IntersectEntityName": "account_testcatalog"} {
			if got[name] != want {
				t.Fatalf("N:N metadata property %s=%q, want %q", name, got[name], want)
			}
		}
		if _, ok := got["ReferencedEntity"]; ok {
			t.Fatal("N:N cast leaked 1:N properties")
		}
	}
	for _, u := range manyPaths {
		_, raw = request("GET", u, "reader", "", 200)
		var listing struct{ Value []map[string]string }
		if err := json.Unmarshal([]byte(raw), &listing); err != nil || len(listing.Value) != 1 {
			t.Fatalf("N:N list %s", raw)
		}
		assertMany(listing.Value[0])
		_, raw = request("GET", u+"("+manyID+")", "reader", "", 200)
		var row map[string]string
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatal(err)
		}
		assertMany(row)
		_, raw = request("GET", u+"?$select=SchemaName&$filter="+url.QueryEscape("Entity2LogicalName eq 'testcatalog1'"), "reader", "", 200)
		if !strings.Contains(raw, manyID) || strings.Contains(raw, "IntersectEntityName") {
			t.Fatalf("N:N projection: %s", raw)
		}
		request("GET", u+"("+relationshipID+")", "reader", "", 404)
		request("GET", u+"?$filter="+url.QueryEscape("ReferencedEntity eq 'account'"), "reader", "", 400)
		request("GET", u+"?$select=ReferencedAttribute", "reader", "", 400)
		for _, method := range []string{"POST", "PATCH", "PUT", "DELETE"} {
			request(method, u+"("+manyID+")", "admin", "{}", 405)
		}
		request("GET", u, "unknown", "", 403)
	}
	_, raw = request("GET", meta+"(LogicalName='testcatalog3')/"+manyToManySet, "reader", "", 200)
	var selfList struct{ Value []map[string]string }
	if err := json.Unmarshal([]byte(raw), &selfList); err != nil || len(selfList.Value) != 1 || selfList.Value[0]["MetadataId"] != selfID || selfList.Value[0]["Entity1NavigationPropertyName"] == selfList.Value[0]["Entity2NavigationPropertyName"] {
		t.Fatalf("self relationship duplicated or malformed: %s", raw)
	}
	request("GET", meta+"(LogicalName='testcatalog2')/"+manyToManySet+"("+manyID+")", "reader", "", 404)
	request("GET", relationshipRoot+"("+manyID+")/"+oneToManyRelationshipCast, "reader", "", 404)
	request("GET", relationshipRoot+"("+relationshipID+")/"+manyToManyRelationshipCast, "reader", "", 404)
	_, raw = request("GET", relationshipRoot+"?$select=SchemaName", "reader", "", 200)
	if !strings.Contains(raw, manyID) || !strings.Contains(raw, relationshipID) || !strings.Contains(raw, selfID) || strings.Contains(raw, "Entity1LogicalName") {
		t.Fatalf("base relationship collection: %s", raw)
	}
	_, raw = request("GET", relationshipRoot+"("+manyID+")", "reader", "", 200)
	if !strings.Contains(raw, manyID) || strings.Contains(raw, "IntersectEntityName") {
		t.Fatalf("base relationship keyed: %s", raw)
	}
	_, raw = request("GET", relationshipRoot+"("+manyID+")/"+manyToManyRelationshipCast, "reader", "", 200)
	var rootMany map[string]string
	if err := json.Unmarshal([]byte(raw), &rootMany); err != nil {
		t.Fatal(err)
	}
	assertMany(rootMany)
	for _, filter := range []string{"SchemaName eq 'Account_TestCatalogMany'", "Entity1LogicalName eq 'account'", "Entity2LogicalName eq 'testcatalog1'"} {
		_, raw = request("GET", manyRoot+"?$filter="+url.QueryEscape(filter), "reader", "", 200)
		var result struct{ Value []map[string]string }
		if err := json.Unmarshal([]byte(raw), &result); err != nil || len(result.Value) != 1 {
			t.Fatalf("N:N root filter ignored: %s", raw)
		}
		assertMany(result.Value[0])
	}
	request("GET", relationshipRoot+"?$filter="+url.QueryEscape("Entity1LogicalName eq 'account'"), "reader", "", 400)
	request("GET", castRoot+"?$select=IntersectEntityName", "reader", "", 400)
	_, raw = request("GET", castRoot, "reader", "", 200)
	if strings.Contains(raw, manyID) || !strings.Contains(raw, relationshipID) {
		t.Fatalf("1:N root cast included N:N: %s", raw)
	}
	raw = requestExpand(childMeta, "ManyToManyRelationships($select=SchemaName,Entity2LogicalName;$filter=Entity1LogicalName eq 'account'),ManyToOneRelationships", "reader", 200)
	if !strings.Contains(raw, manyID) || !strings.Contains(raw, relationshipID) || strings.Contains(raw, "IntersectEntityName") {
		t.Fatalf("N:N expansion mismatch: %s", raw)
	}
	raw = requestExpand(meta+"(LogicalName='testcatalog2')", "ManyToManyRelationships", "reader", 200)
	if !strings.Contains(raw, `"ManyToManyRelationships":[]`) {
		t.Fatalf("missing empty expansion: %s", raw)
	}
	// Metadata-only: no record relation is advertised or available.
	_, raw = request("GET", base+"$metadata", "reader", "", 200)
	if !strings.Contains(raw, `Name="ManyToManyRelationships" Type="Collection(Microsoft.Dynamics.CRM.ManyToManyRelationshipMetadata)"`) ||
		!strings.Contains(raw, `Name="IntersectEntityName" Type="Edm.String"`) || strings.Contains(raw, `Name="relatedTestCatalogs"`) {
		t.Fatalf("invalid N:N CSDL")
	}
	request("GET", base+"testcatalogs1", "reader", "", 404)
	request("GET", base+"account_testcatalog", "admin", "", 404)
	// A cross-kind identity collision is an operator configuration error.
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_many_to_many_relationships SET schema_name='Account_TestCatalogParent' WHERE id=$1`, manyID); err != nil {
		t.Fatal(err)
	}
	request("GET", manyPaths[0], "reader", "", 500)
	request("GET", relationshipRoot+"("+relationshipID+")", "reader", "", 500)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_many_to_many_relationships SET schema_name='Account_TestCatalogMany',id=$2 WHERE id=$1`, manyID, relationshipID); err != nil {
		t.Fatal(err)
	}
	request("GET", relationshipRoot+"("+relationshipID+")/"+manyToManyRelationshipCast, "reader", "", 500)
	request("GET", relationshipRoot+"("+relationshipID+")/"+oneToManyRelationshipCast, "reader", "", 500)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_many_to_many_relationships SET id=$2 WHERE id=$1`, relationshipID, manyID); err != nil {
		t.Fatal(err)
	}
	request("GET", manyPaths[0], "reader", "", 200)

	const choiceID = "28596acc-1c8f-441f-b1e6-c90233888662"
	if _, err := fixtures.Exec(ctx, `WITH attrs AS (
		INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type)
		SELECT gen_random_uuid(),$1::uuid,n,n,'Picklist' FROM (VALUES ('colour'),('unconfigured')) v(n)
		RETURNING id,logical_name
	), choice AS (
		INSERT INTO catalog_choices(id,attribute_id,name)
		SELECT $2::uuid,id,'test_colours' FROM attrs WHERE logical_name='colour'
		RETURNING id
	)
	INSERT INTO catalog_choice_options(choice_id,value,position,label)
	SELECT id,value,position,label FROM choice CROSS JOIN (VALUES
		(10,1,'[{"Label":"Blue","LanguageCode":1033}]'::jsonb),
		(40,0,'[{"Label":"Red","LanguageCode":1033},{"Label":"Rød","LanguageCode":1044}]'::jsonb)
	) AS options(value,position,label)`, customID, choiceID); err != nil {
		t.Fatal(err)
	}
	picklist := customAttrs + "(LogicalName='colour')/" + picklistAttributeCast
	_, raw = request("GET", picklist+"?$select=LogicalName&$expand=OptionSet&LabelLanguages=1044", "reader", "", 200)
	var pick struct {
		ID        string `json:"MetadataId"`
		OptionSet struct {
			ID                  string `json:"MetadataId"`
			Name, OptionSetType string
			IsGlobal            *bool
			Options             []struct {
				Value int
				Label metadataLabel
			}
		}
	}
	if err := json.Unmarshal([]byte(raw), &pick); err != nil {
		t.Fatal(err)
	}
	choice := pick.OptionSet
	if pick.ID == "" || choice.ID != choiceID || choice.Name != "test_colours" || choice.OptionSetType != "Picklist" ||
		choice.IsGlobal == nil || *choice.IsGlobal || len(choice.Options) != 2 || choice.Options[0].Value != 40 || choice.Options[1].Value != 10 ||
		len(choice.Options[0].Label.LocalizedLabels) != 1 || choice.Options[0].Label.LocalizedLabels[0].Label != "Rød" ||
		choice.Options[0].Label.UserLocalizedLabel == nil || choice.Options[0].Label.UserLocalizedLabel.Label != "Red" ||
		choice.Options[1].Label.LocalizedLabels == nil || len(choice.Options[1].Label.LocalizedLabels) != 0 {
		t.Fatalf("unexpected expanded choice: %s", raw)
	}
	_, raw = request("GET", customAttrs+"("+pick.ID+")/"+picklistAttributeCast+"?$expand=OptionSet($select=Options)", "reader", "", 200)
	if !strings.Contains(raw, choiceID) || !strings.Contains(raw, `"Options":[`) || strings.Contains(raw, `"IsGlobal"`) {
		t.Fatalf("nested choice projection: %s", raw)
	}
	_, raw = request("GET", customAttrs+"/"+picklistAttributeCast+"?$select=LogicalName&$expand=OptionSet", "reader", "", 200)
	if !strings.Contains(raw, `"LogicalName":"unconfigured","MetadataId":`) || !strings.Contains(raw, `"OptionSet":null`) {
		t.Fatalf("missing option set must be represented as null: %s", raw)
	}
	for _, nav := range []string{"OptionSet", "GlobalOptionSet"} {
		request("GET", customAttrs+"(LogicalName='unconfigured')/"+picklistAttributeCast+"/"+nav, "reader", "", 204)
	}
	for _, address := range []string{picklist, customAttrs + "(" + pick.ID + ")/" + picklistAttributeCast} {
		for _, nav := range []string{"OptionSet", "GlobalOptionSet"} {
			_, raw = request("GET", address+"/"+nav+"?$select=Options&LabelLanguages=1044", "reader", "", 200)
			var direct map[string]json.RawMessage
			if err := json.Unmarshal([]byte(raw), &direct); err != nil || len(direct) != 3 ||
				string(direct["MetadataId"]) != `"`+choiceID+`"` ||
				!strings.Contains(string(direct["Options"]), `"Label":"Rød"`) ||
				!strings.Contains(string(direct["Options"]), `"Value":40`) ||
				!strings.Contains(string(direct["@odata.context"]), "/Attributes("+pick.ID+")/"+picklistAttributeCast+"/"+nav+"/$entity") {
				t.Fatalf("direct local choice projection: %s", raw)
			}
		}
	}
	for _, bad := range []string{"?$select=Unknown", "?$select=Options,Options", "?$filter=Name+eq+'x'", "?$expand=OptionSet", "?LabelLanguages=0", "?$select=Options&$select=Name"} {
		request("GET", picklist+"/OptionSet"+bad, "reader", "", 400)
	}
	for _, bad := range []string{customAttrs + "/" + picklistAttributeCast + "/OptionSet", customAttrs + "(LogicalName='label')/" + picklistAttributeCast + "/OptionSet", customAttrs + "(LogicalName='missing')/" + picklistAttributeCast + "/OptionSet", picklist + "/OptionSet/$ref", picklist + "/Unknown"} {
		request("GET", bad, "reader", "", 404)
	}
	request("GET", picklist+"/OptionSet", "unknown", "", 403)
	for _, method := range []string{"POST", "PATCH", "PUT", "DELETE"} {
		request(method, picklist+"/OptionSet", "admin", `{"Name":"changed"}`, 405)
	}
	request("GET", customAttrs+"?$expand=OptionSet", "reader", "", 400)
	request("GET", picklist+"?$expand=OptionSet($select=Unknown)", "reader", "", 400)
	request("GET", picklist+"?$expand=OptionSet", "unknown", "", 403)
	request("PATCH", picklist, "admin", `{"OptionSet":null}`, 405)
	request("GET", customAttrs+"(LogicalName='label')/"+picklistAttributeCast, "reader", "", 404)

	const globalID = "28596acc-1c8f-441f-b1e6-c90233888663"
	t.Cleanup(func() {
		if _, err := fixtures.Exec(ctx, "UPDATE catalog_attributes SET global_choice_id=NULL WHERE global_choice_id=$1", globalID); err != nil {
			t.Error(err)
		}
		if _, err := fixtures.Exec(ctx, "DELETE FROM catalog_choices WHERE id=$1", globalID); err != nil {
			t.Error(err)
		}
	})
	if _, err := fixtures.Exec(ctx, `WITH choice AS (
		INSERT INTO catalog_choices (id,name) VALUES ($1,'test_global_colours') RETURNING id
	) INSERT INTO catalog_choice_options (choice_id,value,position,label)
	SELECT id,100,0,'[{"Label":"Green","LanguageCode":1033},{"Label":"Grønn","LanguageCode":1044}]'::jsonb FROM choice`, globalID); err != nil {
		t.Fatal(err)
	}
	globalSetPath := base + globalChoicesSet
	globalPath := globalSetPath + "(Name='test_global_colours')"
	_, raw = request("GET", globalPath, "reader", "", 200)
	if !strings.Contains(raw, globalID) || !strings.Contains(raw, `"IsGlobal":true`) || strings.Contains(raw, `"Options"`) {
		t.Fatalf("unexpected base global choice: %s", raw)
	}
	_, raw = request("GET", globalSetPath+"("+globalID+")/"+optionSetCast+"?$select=Options&LabelLanguages=1044", "reader", "", 200)
	if !strings.Contains(raw, globalID) || !strings.Contains(raw, `"Label":"Grønn"`) || !strings.Contains(raw, `"Value":100`) || strings.Contains(raw, `"IsGlobal"`) {
		t.Fatalf("unexpected concrete global choice projection: %s", raw)
	}
	_, raw = request("GET", globalSetPath+"/"+optionSetCast, "reader", "", 200)
	if !strings.Contains(raw, globalID) || strings.Contains(raw, choiceID) {
		t.Fatalf("global collection included local choice or omitted global choice: %s", raw)
	}
	request("GET", globalSetPath+"("+choiceID+")", "reader", "", 404)
	request("GET", globalPath+"?$select=Options", "reader", "", 400)
	request("GET", globalPath+"/Microsoft.Dynamics.CRM.BooleanOptionSetMetadata", "reader", "", 404)
	request("GET", globalSetPath+"(Name='unknown')", "reader", "", 404)
	request("GET", globalSetPath+"()", "reader", "", 400)
	request("GET", globalPath, "unknown", "", 403)
	request("PATCH", globalPath, "admin", `{"Name":"changed"}`, 405)

	if _, err := fixtures.Exec(ctx, `UPDATE catalog_attributes SET global_choice_id=$1
		WHERE table_id=$2 AND logical_name='unconfigured'`, globalID, customID); err != nil {
		t.Fatal(err)
	}
	globalAttr := customAttrs + "(LogicalName='unconfigured')/" + picklistAttributeCast
	_, raw = request("GET", globalAttr+"?$expand=OptionSet,GlobalOptionSet&LabelLanguages=1044", "reader", "", 200)
	var expandedChoice struct {
		OptionSet       *json.RawMessage
		GlobalOptionSet *struct {
			ID       string `json:"MetadataId"`
			IsGlobal bool
			Options  []struct {
				Value int
				Label metadataLabel
			}
		}
	}
	if err := json.Unmarshal([]byte(raw), &expandedChoice); err != nil {
		t.Fatal(err)
	}
	g := expandedChoice.GlobalOptionSet
	if expandedChoice.OptionSet == nil || g == nil || g.ID != globalID || !g.IsGlobal ||
		len(g.Options) != 1 || g.Options[0].Value != 100 || len(g.Options[0].Label.LocalizedLabels) != 1 ||
		g.Options[0].Label.LocalizedLabels[0].Label != "Grønn" {
		t.Fatalf("unexpected expanded global choice: %s", raw)
	}
	_, raw = request("GET", picklist+"?$expand=GlobalOptionSet,OptionSet($select=Options)", "reader", "", 200)
	if strings.Contains(raw, `"GlobalOptionSet":null`) || strings.Count(raw, choiceID) != 2 {
		t.Fatalf("both local navigation names must resolve the same option set: %s", raw)
	}
	_, raw = request("GET", customAttrs+"/"+picklistAttributeCast+"?$expand=GlobalOptionSet($select=Options)", "reader", "", 200)
	if !strings.Contains(raw, globalID) || !strings.Contains(raw, choiceID) || strings.Contains(raw, `"IsGlobal"`) {
		t.Fatalf("unexpected collection expansion: %s", raw)
	}
	var expandedLocal struct{ MetadataId string }
	if err := json.Unmarshal(*expandedChoice.OptionSet, &expandedLocal); err != nil || expandedLocal.MetadataId != globalID {
		t.Fatalf("global choice alias did not resolve same definition: %+v", expandedLocal)
	}
	for _, nav := range []string{"OptionSet", "GlobalOptionSet"} {
		_, raw = request("GET", globalAttr+"/"+nav+"?$select=Options,IsGlobal&LabelLanguages=1044", "reader", "", 200)
		if !strings.Contains(raw, globalID) || !strings.Contains(raw, `"IsGlobal":true`) || !strings.Contains(raw, `"Label":"Grønn"`) || strings.Contains(raw, `"Name":`) {
			t.Fatalf("direct global definition: %s", raw)
		}
	}
	request("GET", globalAttr+"?$expand=OptionSet,OptionSet", "reader", "", 400)
	request("GET", globalAttr+"?$expand=GlobalOptionSet($select=Unknown)", "reader", "", 400)
	request("GET", globalAttr+"?$expand=GlobalOptionSet", "unknown", "", 403)
	request("PATCH", globalAttr, "admin", `{"GlobalOptionSet":null}`, 405)
	for _, invalid := range []struct{ choiceID, attr string }{
		{choiceID, "unconfigured"}, // A local choice cannot be shared.
		{globalID, "colour"},       // A local and global choice cannot coexist.
		{globalID, "label"},        // Only Picklist attributes can reference a choice.
	} {
		if _, err := fixtures.Exec(ctx, `UPDATE catalog_attributes SET global_choice_id=$1
			WHERE table_id=$2 AND logical_name=$3`, invalid.choiceID, customID, invalid.attr); err == nil {
			t.Fatalf("database accepted invalid choice link for %s", invalid.attr)
		}
	}

	_, raw = request("GET", meta+"?$select=LogicalName", "reader", "", 200)
	var list struct{ Value []map[string]any }
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Value) < 121 {
		t.Fatalf("metadata collection truncated: %d", len(list.Value))
	}
	const routeTableID = "28596acc-1c8f-441f-b1e6-c90233888710"
	const routeRowID = "28596acc-1c8f-441f-b1e6-c90233888711"
	t.Cleanup(func() {
		for _, q := range []string{
			"DELETE FROM role_field_grants WHERE entity='fixture_records'",
			"DELETE FROM catalog_record_routes WHERE table_id='" + routeTableID + "'",
			"DROP TABLE IF EXISTS record_data.fixture_records",
		} {
			if _, err := fixtures.Exec(ctx, q); err != nil {
				t.Error(err)
			}
		}
	})
	for _, q := range []string{
		`CREATE TABLE record_data.fixture_records(id uuid PRIMARY KEY, title text NOT NULL, private text, internal_note text)`,
		`INSERT INTO record_data.fixture_records VALUES ('` + routeRowID + `','Route fixture','Protected content','Uncataloged content')`,
		`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name)
			VALUES ('` + routeTableID + `','testcatalogroute','TestCatalogRoute','fixture_records','id','title','OrganizationOwned','testcatalogroutes')`,
		`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured)
			SELECT gen_random_uuid(),'` + routeTableID + `',col,col,kind,col='id',col='private'
			FROM (VALUES ('id','Uniqueidentifier'),('title','String'),('private','String')) v(col,kind)`,
		`UPDATE catalog_attributes SET display_name='[{"Label":"Title","LanguageCode":1033},{"Label":"Tittel","LanguageCode":1044}]',
			description='[{"Label":"Record title","LanguageCode":1033},{"Label":"Posttittel","LanguageCode":1044}]'
			WHERE table_id='` + routeTableID + `' AND logical_name='title'`,
		`INSERT INTO catalog_record_routes(table_id,relation_name) VALUES ('` + routeTableID + `','fixture_records')`,
	} {
		if _, err := fixtures.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	// Alternate key discovery is independent of any record permission.
	// Composite member order is catalog order, not physical index order.
	const singleKeyID = "28596acc-1c8f-441f-b1e6-c90233888820"
	const compositeKeyID = "28596acc-1c8f-441f-b1e6-c90233888821"
	const pendingKeyID = "28596acc-1c8f-441f-b1e6-c90233888822"
	keyPath := meta + "(" + routeTableID + ")/Keys"
	cleanupKeys := func() {
		if _, err := fixtures.Exec(ctx, `DELETE FROM catalog_entity_keys WHERE id=ANY($1::uuid[])`, []string{singleKeyID, compositeKeyID, pendingKeyID, "28596acc-1c8f-441f-b1e6-c90233888823"}); err != nil {
			t.Error(err)
		}
		if _, err := fixtures.Exec(ctx, `DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name='key_code'`, routeTableID); err != nil {
			t.Error(err)
		}
		if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records DROP CONSTRAINT IF EXISTS fixture_title_key, DROP COLUMN IF EXISTS key_code`); err != nil {
			t.Error(err)
		}
	}
	// The table and attributes are removed by earlier cleanup callbacks.
	keyCleanupDone := false
	t.Cleanup(func() {
		if !keyCleanupDone {
			cleanupKeys()
		}
	})
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records ADD COLUMN key_code text DEFAULT 'code';
        ALTER TABLE record_data.fixture_records ADD CONSTRAINT fixture_title_key UNIQUE(title);
        ALTER TABLE record_data.fixture_records ADD UNIQUE(key_code,title)`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type)
        VALUES(gen_random_uuid(),$1,'key_code','KeyCode','String')`, routeTableID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot,display_name)
        VALUES($1,$4,'fixture_title','FixtureTitle',1,'[{"Label":"Title key","LanguageCode":1033},{"Label":"Tittelnøkkel","LanguageCode":1044}]'),
        ($2,$4,'fixture_composite','FixtureComposite',2,'[]'),($3,$5,'account_name','AccountName',1,'[]')`, singleKeyID, compositeKeyID, pendingKeyID, routeTableID, tableID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO catalog_entity_key_attributes(key_id,table_id,attribute_id,position)
        SELECT $1::uuid,table_id,id,1 FROM catalog_attributes WHERE table_id=$4 AND logical_name='title'
        UNION ALL SELECT $2::uuid,table_id,id,CASE logical_name WHEN 'title' THEN 1 ELSE 2 END FROM catalog_attributes WHERE table_id=$4 AND logical_name IN ('title','key_code')
        UNION ALL SELECT $3::uuid,table_id,id,1 FROM catalog_attributes WHERE table_id=$5 AND logical_name='name'`, singleKeyID, compositeKeyID, pendingKeyID, routeTableID, tableID); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", keyPath, "reader", "", 200)
	var keys struct {
		Value []struct {
			MetadataId, LogicalName, SchemaName, EntityLogicalName, EntityKeyIndexStatus string
			KeyAttributes                                                                []string
		}
	}
	if err := json.Unmarshal([]byte(raw), &keys); err != nil || len(keys.Value) != 2 {
		t.Fatalf("key discovery: %s, %v", raw, err)
	}
	if k := keys.Value[0]; k.MetadataId != compositeKeyID || k.SchemaName != "FixtureComposite" || k.EntityLogicalName != "testcatalogroute" || k.EntityKeyIndexStatus != "Active" || strings.Join(k.KeyAttributes, ",") != "title,key_code" {
		t.Fatalf("composite key: %+v", k)
	}
	_, raw = request("GET", keyPath+"("+singleKeyID+")?$select=DisplayName,KeyAttributes&LabelLanguages=1044", "reader", "", 200)
	if !strings.Contains(raw, `"KeyAttributes":["title"]`) || !strings.Contains(raw, "Tittelnøkkel") || strings.Contains(raw, `"SchemaName":`) || !strings.Contains(raw, singleKeyID) {
		t.Fatalf("projected key: %s", raw)
	}
	_, raw = request("GET", meta+"(LogicalName='testcatalogroute')/Keys?$filter="+url.QueryEscape("SchemaName eq 'FixtureComposite'"), "reader", "", 200)
	if !strings.Contains(raw, compositeKeyID) || strings.Contains(raw, singleKeyID) {
		t.Fatalf("key filter: %s", raw)
	}
	_, raw = request("GET", keyPath+"?$filter="+url.QueryEscape("LogicalName eq 'fixture_title'"), "reader", "", 200)
	if !strings.Contains(raw, singleKeyID) || strings.Contains(raw, compositeKeyID) {
		t.Fatalf("logical key filter: %s", raw)
	}
	_, raw = request("GET", meta+"("+tableID+")/Keys("+pendingKeyID+")", "reader", "", 200)
	if !strings.Contains(raw, `"EntityKeyIndexStatus":"Pending"`) {
		t.Fatalf("catalog-only key status: %s", raw)
	}
	request("GET", keyPath+"("+pendingKeyID+")", "reader", "", 404)
	request("GET", keyPath+"(LogicalName='fixture_title')", "reader", "", 400)
	request("GET", keyPath+"?$select=NotAProperty", "reader", "", 400)
	request("GET", keyPath+"?$expand=Attributes", "reader", "", 400)
	request("POST", keyPath, "admin", `{"SchemaName":"Forbidden"}`, 405)
	request("DELETE", keyPath+"("+singleKeyID+")", "admin", "", 405)
	request("GET", keyPath, "unknown", "", 403)
	_, raw = request("GET", meta+"?$select=SchemaName&$expand="+url.QueryEscape("Keys($select=KeyAttributes)"), "reader", "", 200)
	var expandedKeys struct {
		Value []struct {
			MetadataId, SchemaName string
			Keys                   []map[string]any
		}
	}
	if err := json.Unmarshal([]byte(raw), &expandedKeys); err != nil || len(expandedKeys.Value) < 121 {
		t.Fatalf("schema-wide Keys expansion: %v %d", err, len(expandedKeys.Value))
	}
	keyTables := 0
	for _, row := range expandedKeys.Value {
		if row.Keys == nil {
			t.Fatal("unexpanded key collection")
		}
		if row.MetadataId == routeTableID {
			if len(row.Keys) != 2 || len(row.Keys[0]) != 2 || row.Keys[0]["MetadataId"] != compositeKeyID {
				t.Fatalf("expanded projection: %+v", row)
			}
			keyTables++
		}
	}
	if keyTables != 1 {
		t.Fatal("missing key table")
	}
	_, raw = request("GET", meta+"("+routeTableID+")?$expand="+url.QueryEscape("Keys($select=KeyAttributes),Attributes($select=LogicalName)"), "reader", "", 200)
	if !strings.Contains(raw, `"Keys":[`) || !strings.Contains(raw, `"Attributes":[`) {
		t.Fatalf("mixed expand: %s", raw)
	}
	request("GET", meta+"?$filter="+url.QueryEscape("LogicalName eq 'no_such_table'")+"&$expand=Keys", "reader", "", 200)
	request("GET", base+"fixture_records("+routeRowID+")", "reader", "", 403)

	// The data route uses the same migration-defined keys, while metadata
	// access alone continues to grant no records, including missing keys.
	altPath := base + "fixture_records(title='Route%20fixture')"
	missingAlt := base + "fixture_records(title='missing')"
	compositePath := base + "fixture_records(key_code='code',title='Route%20fixture')"
	request("GET", altPath, "reader", "", 403)
	request("GET", missingAlt, "reader", "", 403)
	request("GET", altPath, "unknown", "", 403)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES($1,'fixture_records','read','basic')`, role); err != nil {
		t.Fatal(err)
	}
	request("GET", altPath, "reader", "", 403)
	request("GET", missingAlt, "reader", "", 403)
	if _, err := fixtures.Exec(ctx, `UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity='fixture_records' AND operation='read'`, role); err != nil {
		t.Fatal(err)
	}
	_, guidProjection := request("GET", base+"fixture_records("+routeRowID+")?$select=title,private", "reader", "", 200)
	for _, path := range []string{altPath, compositePath, base + "fixture_records(title='Route%20fixture',key_code='code')"} {
		_, body := request("GET", path+"?$select=title,private", "reader", "", 200)
		if body != guidProjection || strings.Contains(body, "Protected content") {
			t.Fatalf("alternate key diverges from GUID: %s", body)
		}
	}

	rawPath := base + "fixture_records(" + routeRowID + ")"
	for _, tc := range []struct {
		path, token, want string
		status            int
	}{
		{rawPath + "/title/$value", "reader", "Route fixture", 200},
		{rawPath + "/id/$value", "reader", routeRowID, 200},
		{altPath + "/title/$value", "reader", "Route fixture", 200},
		{compositePath + "/id/$value", "reader", routeRowID, 200},
		{altPath + "/private/$value", "admin", "Protected content", 200},
		{altPath + "/private/$value", "reader", "", 404},
		{rawPath + "/internal_note/$value", "admin", "", 404},
		{rawPath + "/unknown/$value", "reader", "", 404},
		{missingAlt + "/title/$value", "reader", "", 404},
		{rawPath + "/title/$value", "unknown", "", 403},
		{rawPath + "/title/$value?$select=id", "reader", "", 400},
	} {
		header, body := request("GET", tc.path, tc.token, "", tc.status)
		if tc.status == 200 && (body != tc.want || !strings.HasPrefix(header.Get("Content-Type"), "text/plain") || header.Get("ETag") != "") {
			t.Fatalf("raw property %s: %q %v", tc.path, body, header)
		}
		if tc.status != 200 && (strings.Contains(body, "Protected content") || strings.Contains(body, "Uncataloged content")) {
			t.Fatalf("raw property exposed inaccessible content: %s", body)
		}
	}
	// The JSON property route includes only the requested scalar and a
	// canonical field-specific context, even when addressed by alternate key.
	for _, tc := range []struct {
		address, field, token, want string
		status                      int
	}{
		{rawPath, "title", "reader", "Route fixture", 200}, {altPath, "title", "reader", "Route fixture", 200},
		{compositePath, "id", "reader", routeRowID, 200}, {rawPath, "private", "admin", "Protected content", 200},
		{altPath, "private", "reader", "", 404}, {rawPath, "internal_note", "admin", "", 404},
		{rawPath, "unknown", "reader", "", 404}, {missingAlt, "title", "reader", "", 404},
		{rawPath, "title", "unknown", "", 403},
	} {
		h, body := request("GET", tc.address+"/"+tc.field, tc.token, "", tc.status)
		if tc.status == 200 {
			assertJSONProperty(t, h, body, "$metadata#fixture_records("+routeRowID+")/"+tc.field, tc.want)
		}
		if tc.status != 200 && (strings.Contains(body, "Protected content") || strings.Contains(body, "Uncataloged content")) {
			t.Fatalf("JSON property leak: %s", body)
		}
	}
	request("GET", rawPath+"/title?$select=id", "reader", "", 400)
	request("GET", rawPath+"/title/$count", "reader", "", 400)
	request("GET", rawPath+"/title?$top=1", "reader", "", 400)
	request("GET", rawPath+"/title", "reader", "", 400, "odata.maxpagesize=1")
	requestWithHeaders("GET", rawPath+"/title", "reader", "", 200, http.Header{"If-None-Match": {"null"}})
	requestWithHeaders("GET", rawPath+"/title", "reader", "", 501, http.Header{"If-None-Match": {"*"}})
	requestWithHeaders("GET", rawPath+"/title/$value", "reader", "", 200, http.Header{"If-None-Match": {"null"}})
	requestWithHeaders("GET", rawPath+"/title/$value", "reader", "", 501, http.Header{"If-None-Match": {"*"}})
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES($1,'fixture_records','private','read')`, role); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", rawPath+"/private/$value", "reader", "", 200)
	if raw != "Protected content" {
		t.Fatalf("granted raw property: %q", raw)
	}
	propertyHeader, propertyJSON := request("GET", rawPath+"/private", "reader", "", 200)
	assertJSONProperty(t, propertyHeader, propertyJSON, "$metadata#fixture_records("+routeRowID+")/private", "Protected content")
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='private' AND operation='read'`, role); err != nil {
		t.Fatal(err)
	}
	request("GET", rawPath+"/private/$value", "reader", "", 404)
	request("GET", rawPath+"/private", "reader", "", 404)
	// Raw reads do not treat an empty string as a null value.
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.fixture_records SET private='' WHERE id=$1`, routeRowID); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", rawPath+"/private/$value", "admin", "", 200)
	if raw != "" {
		t.Fatalf("empty raw string: %q", raw)
	}
	propertyHeader, propertyJSON = request("GET", rawPath+"/private", "admin", "", 200)
	assertJSONProperty(t, propertyHeader, propertyJSON, "$metadata#fixture_records("+routeRowID+")/private", "")
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.fixture_records SET private=NULL WHERE id=$1`, routeRowID); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", rawPath+"/private/$value", "admin", "", 204)
	if raw != "" {
		t.Fatalf("null raw property has propertyJSON: %q", raw)
	}
	_, propertyJSON = request("GET", rawPath+"/private", "admin", "", 204)
	if propertyJSON != "" {
		t.Fatalf("null JSON property: %q", propertyJSON)
	}
	request("GET", rawPath+"/private/$value", "reader", "", 404)
	request("GET", rawPath+"/private", "reader", "", 404)
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.fixture_records SET private='Protected content' WHERE id=$1`, routeRowID); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", altPath+"?$select=private", "admin", "", 200)
	if !strings.Contains(raw, "Protected content") || !strings.Contains(raw, routeRowID) {
		t.Fatalf("admin alternate read: %s", raw)
	}
	request("GET", missingAlt, "reader", "", 404)
	request("GET", base+"fixture_records(title='route%20fixture')", "reader", "", 404) // exact database collation
	request("GET", base+"fixture_records(key_code='code')", "reader", "", 400)
	request("GET", base+"fixture_records(id='"+routeRowID+"')", "reader", "", 400)
	request("GET", base+"fixture_records(internal_note='Uncataloged%20content')", "admin", "", 400)
	request("GET", base+"fixture_records(private='Protected%20content')", "reader", "", 403)
	request("GET", base+"fixture_records(private='Protected%20content')", "admin", "", 400)
	request("GET", altPath+"?$top=1", "reader", "", 400)
	request("GET", altPath+"?$expand=Keys", "reader", "", 404)
	request("GET", altPath+"?$select=internal_note", "reader", "", 400)
	request("PATCH", altPath, "admin", `{"title":"forbidden"}`, 404)
	request("DELETE", altPath, "admin", "", 404)
	requestWithHeaders("PATCH", altPath, "admin", `{"key_code":"forbidden"}`, 404, http.Header{"If-Match": {"*"}})
	// Escaped quotes and commas remain literal bound values, never SQL.
	escapedTitle := "D'Angelo, (nord)"
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.fixture_records SET title=$1 WHERE id=$2`, escapedTitle, routeRowID); err != nil {
		t.Fatal(err)
	}
	escapedPath := base + "fixture_records(title=" + url.PathEscape("'D''Angelo, (nord)'") + ")"
	_, raw = request("GET", escapedPath, "reader", "", 200)
	if !strings.Contains(raw, escapedTitle) || !strings.Contains(raw, routeRowID) {
		t.Fatalf("escaped key failed: %s", raw)
	}
	request("GET", base+"fixture_records(title="+url.PathEscape("'x'' OR ''1''=''1'")+")", "reader", "", 404)
	for _, path := range []string{"title=@p", "title=null", "title='x%2Fy'", "title='x%252Fy'", "title='a',title='b'", "title='x',"} {
		request("GET", base+"fixture_records("+path+")", "reader", "", 400)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.fixture_records SET title='Route fixture' WHERE id=$1`, routeRowID); err != nil {
		t.Fatal(err)
	}
	requestWithHeaders("GET", altPath, "reader", "", 200, http.Header{"If-None-Match": {"null"}})
	requestWithHeaders("GET", altPath, "reader", "", 501, http.Header{"If-None-Match": {`W/"aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"`}})
	// Reuse the GUID path's exact authorized version/ETag response.
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records ADD COLUMN _ldv_version uuid NOT NULL DEFAULT gen_random_uuid();
        CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data.fixture_records FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_record_routes SET emit_version=true WHERE table_id=$1`, routeTableID); err != nil {
		t.Fatal(err)
	}
	versionHeader, _ := request("GET", altPath+"?$select=title", "reader", "", 200)
	versionTag := versionHeader.Get("ETag")
	if versionTag == "" {
		t.Fatal("alternate read omitted ETag")
	}
	requestWithHeaders("GET", altPath+"?$select=title", "reader", "", 304, http.Header{"If-None-Match": {versionTag}})
	requestWithHeaders("GET", altPath+"?$select=title,private", "reader", "", 200, http.Header{"If-None-Match": {versionTag}})
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.fixture_records SET title='Renamed' WHERE id=$1`, routeRowID); err != nil {
		t.Fatal(err)
	}
	requestWithHeaders("GET", altPath+"?$select=title", "reader", "", 404, http.Header{"If-None-Match": {versionTag}})
	_, raw = requestWithHeaders("GET", base+"fixture_records(title='Renamed')?$select=title", "reader", "", 200, http.Header{"If-None-Match": {versionTag}})
	if !strings.Contains(raw, "Renamed") {
		t.Fatalf("changed alternate key failed: %s", raw)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.fixture_records SET title='Route fixture' WHERE id=$1`, routeRowID); err != nil {
		t.Fatal(err)
	}

	// Update-only and DELETE share the GUID mutation route and field
	// gates. Missing aliases must not leak existence to denied callers.
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_record_routes SET allow_update=true,allow_delete=true WHERE table_id=$1`, routeTableID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name IN ('title','private','key_code')`, routeTableID); err != nil {
		t.Fatal(err)
	}
	altPatch := func(path, token, body, tag string, want int) http.Header {
		t.Helper()
		h, bodyOut := requestWithHeaders("PATCH", path, token, body, want, http.Header{"If-Match": {tag}, "If-None-Match": {"null"}})
		if want == 204 && (h.Get("OData-EntityId") != base+"fixture_records("+routeRowID+")" || bodyOut != "") {
			t.Fatalf("alternate PATCH response: %v %s", h, bodyOut)
		}
		return h
	}
	altPatch(altPath, "reader", `{"key_code":"updated"}`, "*", 403)
	altPatch(missingAlt, "reader", `{"key_code":"updated"}`, "*", 403)
	request("DELETE", altPath, "reader", "", 403)
	request("DELETE", missingAlt, "reader", "", 403)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES($1,'fixture_records','write','global'),($1,'fixture_records','delete','global')`, role); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"read", "write", "delete"} {
		if _, err := fixtures.Exec(ctx, `UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity='fixture_records' AND operation=$2`, role, op); err != nil {
			t.Fatal(err)
		}
		if op != "delete" {
			altPatch(altPath, "reader", `{"key_code":"updated"}`, "*", 403)
			altPatch(missingAlt, "reader", `{"key_code":"updated"}`, "*", 403)
		}
		if op != "write" {
			request("DELETE", altPath, "reader", "", 403)
			request("DELETE", missingAlt, "reader", "", 403)
		}
		if _, err := fixtures.Exec(ctx, `UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity='fixture_records' AND operation=$2`, role, op); err != nil {
			t.Fatal(err)
		}
	}
	altPatch(altPath, "reader", `{"key_code":"updated","private":"forbidden"}`, "*", 403)
	altPatch(missingAlt, "reader", `{"private":"forbidden"}`, "*", 403)
	altPatch(altPath, "admin", `{"title":"wrong"}`, "*", 400)
	altPatch(compositePath, "admin", `{"key_code":"wrong"}`, "*", 400)
	altPatch(altPath, "admin", `{"id":"`+routeRowID+`"}`, "*", 400)
	altPatch(missingAlt, "reader", `{"key_code":"must not create"}`, "*", 404)
	request("DELETE", missingAlt, "reader", "", 404)
	requestWithHeaders("PATCH", missingAlt, "admin", `{"key_code":"must not create"}`, 404, http.Header{"If-None-Match": {"*"}})
	request("PATCH", missingAlt, "admin", `{"key_code":"must not create"}`, 404)
	var rowsBefore int
	if err := fixtures.QueryRow(ctx, `SELECT count(*) FROM record_data.fixture_records`).Scan(&rowsBefore); err != nil || rowsBefore != 1 {
		t.Fatalf("unexpected rows: %d %v", rowsBefore, err)
	}
	_, raw = request("GET", compositePath, "admin", "", 200)
	if !strings.Contains(raw, "Protected content") {
		t.Fatal("failed mutation changed private field")
	}
	// Stale tags cannot update or delete the current alias.
	altPatch(altPath, "reader", `{"key_code":"stale"}`, versionTag, 412)
	requestWithHeaders("DELETE", altPath, "reader", "", 412, http.Header{"If-Match": {versionTag}})
	liveHeader, _ := request("GET", altPath, "reader", "", 200)
	liveTag := liveHeader.Get("ETag")
	altPatch(altPath, "reader", `{"key_code":"new-code"}`, liveTag, 204)
	request("GET", compositePath, "reader", "", 404)
	newComposite := base + "fixture_records(key_code='new-code',title='Route%20fixture')"
	_, raw = request("GET", newComposite, "reader", "", 200)
	if !strings.Contains(raw, routeRowID) {
		t.Fatal("alternate PATCH changed GUID")
	}
	// Two conditional PATCHes against the same resolved row must not
	// both succeed. The second transaction retries and sees stale ETag.
	liveHeader, _ = request("GET", altPath, "reader", "", 200)
	liveTag = liveHeader.Get("ETag")
	altStart := make(chan struct{})
	altResults := make(chan int, 2)
	for _, value := range []string{"code1", "code2"} {
		go func() {
			<-altStart
			req, err := http.NewRequestWithContext(ctx, "PATCH", srv.URL+altPath, strings.NewReader(`{"key_code":"`+value+`"}`))
			if err != nil {
				altResults <- 0
				return
			}
			req.Header.Set("Authorization", "Bearer reader")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("If-Match", liveTag)
			res, err := srv.Client().Do(req)
			if err != nil {
				altResults <- 0
				return
			}
			res.Body.Close()
			altResults <- res.StatusCode
		}()
	}
	close(altStart)
	firstAltStatus, secondAltStatus := <-altResults, <-altResults
	if !((firstAltStatus == 204 && secondAltStatus == 412) || (firstAltStatus == 412 && secondAltStatus == 204)) {
		t.Fatalf("concurrent alternate update: %d %d", firstAltStatus, secondAltStatus)
	}
	altPatch(altPath, "reader", `{"key_code":"code"}`, "*", 204)
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records ADD CONSTRAINT fixture_code_unique UNIQUE(key_code)`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO record_data.fixture_records(id,title,key_code) VALUES('28596acc-1c8f-441f-b1e6-c90233888827','conflict-row','conflict-code')`); err != nil {
		t.Fatal(err)
	}
	altPatch(altPath, "reader", `{"key_code":"conflict-code"}`, "*", 409)
	request("GET", compositePath, "reader", "", 200)
	if _, err := fixtures.Exec(ctx, `DELETE FROM record_data.fixture_records WHERE id='28596acc-1c8f-441f-b1e6-c90233888827';ALTER TABLE record_data.fixture_records DROP CONSTRAINT fixture_code_unique`); err != nil {
		t.Fatal(err)
	}
	// Create-only alternate keys use URL members as authorized create
	// inputs, without requiring write permission or overwriting a match.
	for _, q := range []string{
		`UPDATE catalog_record_routes SET allow_create=true WHERE table_id=$1`,
		`UPDATE catalog_attributes SET allow_custom_create=true WHERE table_id=$1 AND logical_name IN ('title','key_code','private')`,
	} {
		if _, err := fixtures.Exec(ctx, q, routeTableID); err != nil {
			t.Fatal(err)
		}
	}
	createAlt := func(path, token, body string, want int) string {
		t.Helper()
		h, data := requestWithHeaders("PATCH", path, token, body, want, http.Header{"If-None-Match": {"*"}})
		if want != 204 {
			return ""
		}
		id := strings.TrimSuffix(strings.TrimPrefix(h.Get("OData-EntityId"), base+"fixture_records("), ")")
		if !guid.MatchString(id) || data != "" || id == routeRowID {
			t.Fatalf("invalid alternate create response: %v %s", h, data)
		}
		return id
	}
	createAlt(altPath, "reader", `{}`, 403)
	createAlt(missingAlt, "reader", `{}`, 403)
	for _, q := range []string{
		`INSERT INTO role_grants VALUES($1,'fixture_records','create','global')`,
		`DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation='write'`,
	} {
		if _, err := fixtures.Exec(ctx, q, role); err != nil {
			t.Fatal(err)
		}
	}
	createAlt(altPath, "reader", `{"private":"forbidden"}`, 403)
	createAlt(missingAlt, "reader", `{"private":"forbidden"}`, 403)
	if _, err := fixtures.Exec(ctx, `UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity='fixture_records' AND operation='read'`, role); err != nil {
		t.Fatal(err)
	}
	createAlt(altPath, "reader", `{}`, 403)
	createAlt(missingAlt, "reader", `{}`, 403)
	if _, err := fixtures.Exec(ctx, `UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity='fixture_records' AND operation='read'`, role); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_attributes SET allow_custom_create=false WHERE table_id=$1 AND logical_name='title'`, routeTableID); err != nil {
		t.Fatal(err)
	}
	createAlt(altPath, "reader", `{}`, 400)
	createAlt(missingAlt, "reader", `{}`, 400)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_attributes SET allow_custom_create=true WHERE table_id=$1 AND logical_name='title'`, routeTableID); err != nil {
		t.Fatal(err)
	}
	createAlt(altPath, "reader", `{"key_code":"must-not-change"}`, 412)
	createAlt(compositePath, "reader", `{}`, 412)
	createAlt(missingAlt, "reader", `{"title":"different"}`, 400)
	createAlt(missingAlt, "reader", `{"title":null}`, 400)
	createAlt(missingAlt, "reader", `{"id":"`+routeRowID+`"}`, 400)
	createAlt(base+"fixture_records(key_code='unknown')", "reader", `{}`, 400)
	requestWithHeaders("PATCH", missingAlt, "reader", `{}`, 501, http.Header{"If-None-Match": {"*"}, "If-Match": {"*"}})
	insertedID := createAlt(missingAlt, "reader", `{}`, 204)
	_, raw = request("GET", missingAlt, "reader", "", 200)
	if !strings.Contains(raw, insertedID) || !strings.Contains(raw, `"title":"missing"`) || !strings.Contains(raw, `"key_code":"code"`) {
		t.Fatalf("alternate create did not persist URL members/defaults: %s", raw)
	}
	createAlt(missingAlt, "reader", `{"key_code":"must-not-change"}`, 412)
	newAlias := base + "fixture_records(key_code='new-key',title='new-title')"
	compositeID := createAlt(newAlias, "reader", `{"title":"new-title"}`, 204)
	_, raw = request("GET", newAlias, "reader", "", 200)
	if !strings.Contains(raw, compositeID) || !strings.Contains(raw, `"key_code":"new-key"`) {
		t.Fatalf("composite create: %s", raw)
	}
	createAlt(base+"fixture_records(key_code='different',title='new-title')", "reader", `{}`, 409)
	// Concurrent creation of one absent alias produces exactly one row.
	racePath := base + "fixture_records(title='concurrent-create')"
	createStart := make(chan struct{})
	createResults := make(chan int, 2)
	for range 2 {
		go func() {
			<-createStart
			req, err := http.NewRequestWithContext(ctx, "PATCH", srv.URL+racePath, strings.NewReader(`{}`))
			if err != nil {
				createResults <- 0
				return
			}
			req.Header.Set("Authorization", "Bearer reader")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("If-None-Match", "*")
			res, err := srv.Client().Do(req)
			if err != nil {
				createResults <- 0
				return
			}
			res.Body.Close()
			createResults <- res.StatusCode
		}()
	}
	close(createStart)
	c1, c2 := <-createResults, <-createResults
	if !((c1 == 204 && c2 == 412) || (c1 == 412 && c2 == 204)) {
		t.Fatalf("concurrent alternate insert: %d %d", c1, c2)
	}
	if err := fixtures.QueryRow(ctx, `SELECT count(*) FROM record_data.fixture_records`).Scan(&rowsBefore); err != nil || rowsBefore != 4 {
		t.Fatalf("unexpected rows after conditional inserts: %d %v", rowsBefore, err)
	}
	request("GET", compositePath, "reader", "", 200)
	// Unconditional alternate upsert needs both branch grants, plus
	// Read for identity resolution. URL members are not update fields.
	altUpsert := func(path, token, body string, want int, headers http.Header) string {
		t.Helper()
		h, data := requestWithHeaders("PATCH", path, token, body, want, headers)
		if want != 204 {
			if h.Get("OData-EntityId") != "" {
				t.Fatal("failed alternate upsert advertised an identity")
			}
			return ""
		}
		id := strings.TrimSuffix(strings.TrimPrefix(h.Get("OData-EntityId"), base+"fixture_records("), ")")
		if !guid.MatchString(id) || data != "" {
			t.Fatalf("invalid alternate upsert response: %v %s", h, data)
		}
		return id
	}
	upsertAlias := base + "fixture_records(title='upsert-created')"
	altUpsert(altPath, "reader", `{"key_code":"denied"}`, 403, nil)
	altUpsert(upsertAlias, "reader", `{"key_code":"denied"}`, 403, nil)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES($1,'fixture_records','write','global')`, role); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"read", "create", "write"} {
		if _, err := fixtures.Exec(ctx, `UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity='fixture_records' AND operation=$2`, role, op); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{altPath, upsertAlias} {
			altUpsert(path, "reader", `{"key_code":"denied"}`, 403, nil)
		}
		if _, err := fixtures.Exec(ctx, `UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity='fixture_records' AND operation=$2`, role, op); err != nil {
			t.Fatal(err)
		}
	}
	for _, flag := range []string{"allow_create", "allow_update"} {
		if _, err := fixtures.Exec(ctx, "UPDATE catalog_record_routes SET "+flag+"=false WHERE table_id=$1", routeTableID); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{altPath, upsertAlias} {
			altUpsert(path, "admin", `{"key_code":"disabled"}`, 404, nil)
		}
		if _, err := fixtures.Exec(ctx, "UPDATE catalog_record_routes SET "+flag+"=true WHERE table_id=$1", routeTableID); err != nil {
			t.Fatal(err)
		}
	}
	for _, flag := range []string{"allow_custom_create", "allow_custom_update"} {
		if _, err := fixtures.Exec(ctx, "UPDATE catalog_attributes SET "+flag+"=false WHERE table_id=$1 AND logical_name='key_code'", routeTableID); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{altPath, upsertAlias} {
			altUpsert(path, "admin", `{"key_code":"disabled"}`, 400, nil)
		}
		if _, err := fixtures.Exec(ctx, "UPDATE catalog_attributes SET "+flag+"=true WHERE table_id=$1 AND logical_name='key_code'", routeTableID); err != nil {
			t.Fatal(err)
		}
	}
	// Both field grants remain independent even when the record exists.
	for _, granted := range []string{"create", "write"} {
		if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES($1,'fixture_records','private',$2)`, role, granted); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{altPath, upsertAlias} {
			altUpsert(path, "reader", `{"private":"denied"}`, 403, nil)
		}
		if _, err := fixtures.Exec(ctx, `DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='private' AND operation=$2`, role, granted); err != nil {
			t.Fatal(err)
		}
	}
	altUpsert(upsertAlias, "reader", `{"title":"different","key_code":"bad"}`, 400, nil)
	altUpsert(upsertAlias, "reader", `{"title":null,"key_code":"bad"}`, 400, nil)
	altUpsert(upsertAlias, "reader", `{"title":"upsert-created"}`, 400, nil)
	altUpsert(upsertAlias, "reader", `{"id":"`+routeRowID+`","key_code":"bad"}`, 400, nil)
	altUpsert(base+"fixture_records(key_code='unknown')", "reader", `{"title":"bad"}`, 400, nil)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_attributes SET allow_custom_create=false WHERE table_id=$1 AND logical_name='title'`, routeTableID); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{altPath, upsertAlias} {
		altUpsert(path, "reader", `{"key_code":"disabled"}`, 400, nil)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_attributes SET allow_custom_create=true,allow_custom_update=false WHERE table_id=$1 AND logical_name='title'`, routeTableID); err != nil {
		t.Fatal(err)
	}
	request("GET", upsertAlias, "admin", "", 404)
	reqID := altUpsert(upsertAlias, "reader", `{"key_code":"inserted"}`, 204, nil)
	hd, raw := request("GET", upsertAlias, "reader", "", 200)
	if !strings.Contains(raw, reqID) || !strings.Contains(raw, `"key_code":"inserted"`) {
		t.Fatalf("alternate upsert insert: %s", raw)
	}
	secondID := altUpsert(upsertAlias, "reader", `{"title":"upsert-created","key_code":"updated"}`, 204, http.Header{"If-None-Match": {"null"}})
	hu, raw := request("GET", upsertAlias, "reader", "", 200)
	if secondID != reqID || hd.Get("ETag") == hu.Get("ETag") || !strings.Contains(raw, `"title":"upsert-created"`) || !strings.Contains(raw, `"key_code":"updated"`) {
		t.Fatalf("alternate upsert update: %s", raw)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id=$1 AND logical_name='title'`, routeTableID); err != nil {
		t.Fatal(err)
	}
	newCompositeAlias := base + "fixture_records(key_code='pair-upsert',title='pair-title')"
	pairID := altUpsert(newCompositeAlias, "admin", `{"private":"new pair"}`, 204, nil)
	if altUpsert(newCompositeAlias, "admin", `{"private":"updated pair"}`, 204, nil) != pairID {
		t.Fatal("composite upsert changed identity")
	}
	_, raw = request("GET", newCompositeAlias, "admin", "", 200)
	if !strings.Contains(raw, `"private":"updated pair"`) {
		t.Fatalf("composite upsert: %s", raw)
	}
	altUpsert(base+"fixture_records(key_code='other',title='pair-title')", "admin", `{"private":"conflict"}`, 409, nil)
	// Competing requests must return the same generated GUID and update
	// one record, even with overlapping unique constraints on title.
	racingAlias := base + "fixture_records(title='upsert-race')"
	altUpsertStart := make(chan struct{})
	altUpsertResults := make(chan string, 2)
	for _, val := range []string{"race-one", "race-two"} {
		go func() {
			<-altUpsertStart
			req, err := http.NewRequestWithContext(ctx, "PATCH", srv.URL+racingAlias, strings.NewReader(`{"key_code":"`+val+`"}`))
			if err != nil {
				altUpsertResults <- ""
				return
			}
			req.Header.Set("Authorization", "Bearer reader")
			req.Header.Set("Content-Type", "application/json")
			res, err := srv.Client().Do(req)
			if err != nil {
				altUpsertResults <- ""
				return
			}
			res.Body.Close()
			if res.StatusCode != 204 {
				altUpsertResults <- strconv.Itoa(res.StatusCode)
				return
			}
			altUpsertResults <- res.Header.Get("OData-EntityId")
		}()
	}
	close(altUpsertStart)
	u1, u2 := <-altUpsertResults, <-altUpsertResults
	if u1 != u2 || !strings.HasPrefix(u1, base+"fixture_records(") {
		t.Fatalf("concurrent alternate upserts: %s / %s", u1, u2)
	}
	_, raw = request("GET", racingAlias, "reader", "", 200)
	if !strings.Contains(raw, `"key_code":"race-one"`) && !strings.Contains(raw, `"key_code":"race-two"`) {
		t.Fatalf("concurrent alternate upsert body: %s", raw)
	}
	if err := fixtures.QueryRow(ctx, `SELECT count(*) FROM record_data.fixture_records`).Scan(&rowsBefore); err != nil || rowsBefore != 7 {
		t.Fatalf("unexpected upsert row count: %d %v", rowsBefore, err)
	}
	request("GET", compositePath, "reader", "", 200)
	for _, q := range []struct{ sql, arg string }{
		{`DELETE FROM record_data.fixture_records WHERE id<>$1`, routeRowID},
		{`UPDATE catalog_record_routes SET allow_create=false WHERE table_id=$1`, routeTableID},
		{`UPDATE catalog_attributes SET allow_custom_create=false WHERE table_id=$1`, routeTableID},
		{`DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation='create'`, role},
	} {
		if _, err := fixtures.Exec(ctx, q.sql, q.arg); err != nil {
			t.Fatal(err)
		}
	}
	// Targeted alternate-key DELETE must never delete another row; check
	// both unconditional and concrete-token paths using two disposable IDs.
	for i, deleteName := range []string{"delete-one", "delete-two"} {
		deleteID := []string{"28596acc-1c8f-441f-b1e6-c90233888824", "28596acc-1c8f-441f-b1e6-c90233888825"}[i]
		if _, err := fixtures.Exec(ctx, `INSERT INTO record_data.fixture_records(id,title,key_code) VALUES($1,$2,'delete-code')`, deleteID, deleteName); err != nil {
			t.Fatal(err)
		}
		deleteAlias := base + "fixture_records(key_code='delete-code',title='" + deleteName + "')"
		request("DELETE", deleteAlias+"?$select=title", "reader", "", 400)
		request("DELETE", deleteAlias+"0", "reader", "", 400)
		if i == 0 {
			request("DELETE", deleteAlias, "reader", "", 204)
		} else {
			dh, _ := request("GET", deleteAlias, "reader", "", 200)
			requestWithHeaders("DELETE", deleteAlias, "reader", "", 412, http.Header{"If-Match": {versionTag}})
			requestWithHeaders("DELETE", deleteAlias, "reader", "", 204, http.Header{"If-Match": {dh.Get("ETag")}})
		}
		request("GET", base+"fixture_records("+deleteID+")", "reader", "", 404)
		request("GET", altPath, "reader", "", 200)
		request("DELETE", deleteAlias, "reader", "", 404)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_record_routes SET allow_update=false,allow_delete=false WHERE table_id=$1`, routeTableID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_attributes SET allow_custom_update=false WHERE table_id=$1`, routeTableID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation IN ('write','delete')`, role); err != nil {
		t.Fatal(err)
	}
	altPatch(altPath, "admin", `{"key_code":"blocked"}`, "*", 404)
	request("DELETE", altPath, "admin", "", 404)
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation='read'`, role); err != nil {
		t.Fatal(err)
	}
	requestWithHeaders("GET", altPath+"?$select=title", "reader", "", 403, http.Header{"If-None-Match": {versionTag}})
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_record_routes SET emit_version=false WHERE table_id=$1`, routeTableID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `DROP TRIGGER ldv_version ON record_data.fixture_records; ALTER TABLE record_data.fixture_records DROP COLUMN _ldv_version`); err != nil {
		t.Fatal(err)
	}

	// Wrong table members, duplicates and invalid positions are rejected
	// by the migration's relational constraints.
	for i, invalid := range []string{
		`INSERT INTO catalog_entity_key_attributes SELECT $1,$2,id,2 FROM catalog_attributes WHERE table_id=$3 AND logical_name='name'`,
		`INSERT INTO catalog_entity_key_attributes SELECT $1,$2,id,2 FROM catalog_attributes WHERE table_id=$2 AND logical_name='title' AND $3::uuid IS NOT NULL`,
		`INSERT INTO catalog_entity_key_attributes SELECT $1,$2,id,17 FROM catalog_attributes WHERE table_id=$2 AND logical_name='key_code' AND $3::uuid IS NOT NULL`,
	} {
		_, err := fixtures.Exec(ctx, invalid, singleKeyID, routeTableID, tableID)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != []string{"23503", "23505", "23514"}[i] {
			t.Fatalf("invalid key member did not fail its constraint: %v", err)
		}
	}
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records DROP CONSTRAINT fixture_title_key`); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", keyPath+"("+singleKeyID+")", "reader", "", 200)
	if !strings.Contains(raw, `"EntityKeyIndexStatus":"Failed"`) {
		t.Fatalf("missing unique constraint advertised Active: %s", raw)
	}
	request("GET", altPath, "admin", "", 500)
	request("GET", compositePath, "admin", "", 200)
	// A physical value's castability is not enough; the declared String
	// member must be text/varchar. Keep the unique pair while changing type.
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records ALTER COLUMN key_code DROP DEFAULT;
        ALTER TABLE record_data.fixture_records ALTER COLUMN key_code TYPE integer USING 1`); err != nil {
		t.Fatal(err)
	}
	request("GET", base+"fixture_records(key_code='1',title='Route%20fixture')", "admin", "", 500)
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records ALTER COLUMN key_code TYPE text USING 'code'::text`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot)
        VALUES('28596acc-1c8f-441f-b1e6-c90233888823',$1,'duplicate_members','DuplicateMembers',3)`, routeTableID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO catalog_entity_key_attributes SELECT '28596acc-1c8f-441f-b1e6-c90233888823',table_id,attribute_id,position
        FROM catalog_entity_key_attributes WHERE key_id=$1`, compositeKeyID); err != nil {
		t.Fatal(err)
	}
	request("GET", compositePath, "admin", "", 500)
	if _, err := fixtures.Exec(ctx, `DELETE FROM catalog_entity_keys WHERE id='28596acc-1c8f-441f-b1e6-c90233888823'`); err != nil {
		t.Fatal(err)
	}
	request("GET", compositePath, "admin", "", 200)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_attributes SET is_secured=true WHERE table_id=$1 AND logical_name='title'`, routeTableID); err != nil {
		t.Fatal(err)
	}
	request("GET", keyPath, "reader", "", 500)
	request("GET", compositePath, "admin", "", 400)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_attributes SET is_secured=false WHERE table_id=$1 AND logical_name='title'`, routeTableID); err != nil {
		t.Fatal(err)
	}
	cleanupKeys()
	keyCleanupDone = true
	_, raw = request("GET", meta+"(LogicalName='testcatalogroute')?$select=EntitySetName,LogicalCollectionName", "reader", "", 200)
	var route struct {
		MetadataID                           string `json:"MetadataId"`
		EntitySetName, LogicalCollectionName string
	}
	if err := json.Unmarshal([]byte(raw), &route); err != nil {
		t.Fatal(err)
	}
	if route.MetadataID != routeTableID || route.EntitySetName != "fixture_records" || route.LogicalCollectionName != "testcatalogroutes" {
		t.Fatalf("discovery did not reflect the migration fixture: %s", raw)
	}
	_, raw = request("GET", meta+"("+route.MetadataID+")/Attributes?$select=LogicalName,DisplayName,Description", "reader", "", 200)
	if !strings.Contains(raw, `"Label":"Tittel"`) || !strings.Contains(raw, `"Label":"Posttittel"`) || !strings.Contains(raw, `"Label":"Record title"`) ||
		!strings.Contains(raw, `"Description":{"LocalizedLabels":[],"UserLocalizedLabel":null}`) {
		t.Fatalf("localized and missing catalog labels: %s", raw)
	}
	_, raw = request("GET", base, "reader", "", 200)
	var service struct {
		Value []struct{ Name, Kind, URL string }
	}
	if err := json.Unmarshal([]byte(raw), &service); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range service.Value {
		if entry.Name == route.EntitySetName {
			found = entry.URL == route.EntitySetName && entry.Kind == "EntitySet"
		}
		if entry.Name == route.LogicalCollectionName || entry.Name == "testcatalogs1" {
			t.Fatalf("advertised unroutable table: %s", raw)
		}
	}
	if !found {
		t.Fatalf("service root did not advertise the discovered entity set: %s", raw)
	}
	_, raw = request("GET", base+"$metadata", "reader", "", 200)
	var csdl struct {
		Sets  []csdlRecordSet  `xml:"DataServices>Schema>EntityContainer>EntitySet"`
		Types []csdlRecordType `xml:"DataServices>Schema>EntityType"`
	}
	if err := xml.Unmarshal([]byte(raw), &csdl); err != nil {
		t.Fatal(err)
	}
	setOK, typeOK := false, false
	for _, set := range csdl.Sets {
		if set.Name == route.EntitySetName {
			setOK = set.Type == crmTypeNamespace+"testcatalogroute" &&
				strings.Contains(set.Restrictions, "ReadByKeyRestrictions") && strings.Contains(set.Restrictions, "Insertable")
		}
		if set.Name == route.LogicalCollectionName || set.Name == "testcatalogs1" {
			t.Fatal("CSDL advertised unroutable table")
		}
	}
	for _, typ := range csdl.Types {
		if typ.Name != "testcatalogroute" {
			continue
		}
		want := map[string]string{"id": "Edm.Guid", "title": "Edm.String", "private": "Edm.String"}
		typeOK = typ.Key.PropertyRef.Name == "id" && len(typ.Properties) == len(want)
		for _, col := range typ.Properties {
			typeOK = typeOK && want[col.Name] == col.Type && (col.Name != "id" || col.Nullable == "false")
		}
	}
	if !setOK || !typeOK {
		t.Fatal("CSDL does not describe the discovered keyed record route")
	}

	customRecordPath := base + route.EntitySetName + "(" + routeRowID + ")"
	request("GET", customRecordPath, "reader", "", 403) // Metadata access and Accounts privileges do not grant this read.
	customCollection := base + route.EntitySetName
	request("GET", customCollection, "reader", "", 403)
	request("GET", customCollection+"?$top=0", "reader", "", 403)
	request("GET", customRecordPath, "unknown", "", 403)
	request("GET", base+route.LogicalCollectionName+"("+routeRowID+")", "admin", "", 404)
	request("GET", base+"testcatalogs1("+routeRowID+")", "admin", "", 404)
	testMoneyMetadata(t, ctx, fixtures, requestWithHeaders, base, customCollection, routeTableID, routeRowID, role)
	testDoubleMetadata(t, ctx, fixtures, requestWithHeaders, base, customCollection, routeTableID, routeRowID, role)
	testDateTimeMetadata(t, ctx, fixtures, requestWithHeaders, base, customCollection, routeTableID, routeRowID, role)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,'fixture_records','read','basic')`, role); err != nil {
		t.Fatal(err)
	}
	request("GET", customRecordPath, "reader", "", 403) // Basic depth cannot read organization-owned records.
	if _, err := fixtures.Exec(ctx, `UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity='fixture_records'`, role); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", customRecordPath+"?$select=title,private", "reader", "", 200)
	var record map[string]any
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		t.Fatal(err)
	}
	if len(record) != 3 || record["id"] != routeRowID || record["title"] != "Route fixture" || record["@odata.context"] != "$metadata#fixture_records/$entity" {
		t.Fatalf("unauthorized or incorrect projection: %s", raw)
	}
	_, raw = request("GET", customCollection+"?$select=title,private", "reader", "", 200)
	var collection struct {
		Context string `json:"@odata.context"`
		Value   []map[string]any
	}
	if err := json.Unmarshal([]byte(raw), &collection); err != nil {
		t.Fatal(err)
	}
	if collection.Context != "$metadata#fixture_records" || len(collection.Value) != 1 || collection.Value[0]["id"] != routeRowID ||
		collection.Value[0]["title"] != "Route fixture" || len(collection.Value[0]) != 2 {
		t.Fatalf("unauthorized or incorrect collection: %s", raw)
	}
	testCustomBooleanReads(t, ctx, fixtures, request, requestWithHeaders, base, customCollection, routeTableID, routeRowID, role)
	testCustomIntegerRecords(t, ctx, fixtures, requestWithHeaders, base, customCollection, routeTableID, routeRowID, role)
	testCustomChoiceRecords(t, ctx, fixtures, requestWithHeaders, base, customCollection, routeTableID, routeRowID, role)
	testFormattedRecords(t, ctx, fixtures, requestWithHeaders, base, role)
	testCustomMemoRecords(t, ctx, fixtures, requestWithHeaders, base, customCollection, routeTableID, routeRowID, role)
	testCustomBigIntRecords(t, ctx, fixtures, requestWithHeaders, base, customCollection, routeTableID, routeRowID, role)
	testCustomDecimalRecords(t, ctx, fixtures, requestWithHeaders, base, customCollection, routeTableID, routeRowID, role)
	_, raw = request("GET", customCollection+"?$top=0", "reader", "", 200)
	if !strings.Contains(raw, `"value":[]`) {
		t.Fatalf("expected empty result: %s", raw)
	}
	for _, q := range []string{"?$top=1001", "?$top=-1", "?$top=1&$top=2", "?$select=internal_note"} {
		request("GET", customCollection+q, "reader", "", 400)
	}
	request("GET", customRecordPath+"?$top=1", "reader", "", 400)
	if _, err := fixtures.Exec(ctx, `INSERT INTO record_data.fixture_records(id,title)
		SELECT ('00000000-0000-4000-8000-'||lpad(i::text,12,'0'))::uuid,'extra-'||i FROM generate_series(1,1000) i`); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", customCollection+"?$top=2&$select=title", "reader", "", 200)
	collection.Value = nil
	if err := json.Unmarshal([]byte(raw), &collection); err != nil {
		t.Fatal(err)
	}
	if len(collection.Value) != 2 || collection.Value[0]["title"] != "extra-1" || collection.Value[1]["title"] != "extra-2" {
		t.Fatalf("collection limit or order not applied: %s", raw)
	}
	readPage := func(raw string) (rows []map[string]any, next string) {
		t.Helper()
		var page struct {
			Value []map[string]any
			Next  string `json:"@odata.nextLink"`
		}
		if err := json.Unmarshal([]byte(raw), &page); err != nil {
			t.Fatal(err)
		}
		return page.Value, page.Next
	}
	_, raw = request("GET", customCollection+"?$select=title,private", "reader", "", 200)
	full, next := readPage(raw)
	if len(full) != 1000 || next == "" || full[999]["title"] != "extra-1000" {
		t.Fatal("first page did not contain exactly 1000 rows in UUID order")
	}
	h, raw := request("GET", next, "reader", "", 200)
	last, again := readPage(raw)
	if len(last) != 1 || again != "" || last[0]["title"] != "Route fixture" || last[0]["private"] != nil || h.Get("Preference-Applied") != "" {
		t.Fatalf("continuation did not preserve projection or finish: %s", raw)
	}
	h, raw = request("GET", customCollection+"?$select=title", "reader", "", 200, "odata.maxpagesize=2")
	small, smallNext := readPage(raw)
	if len(small) != 2 || smallNext == "" || h.Get("Preference-Applied") != "odata.maxpagesize=2" {
		t.Fatalf("page preference ignored: %s", raw)
	}
	h, raw = request("GET", smallNext, "reader", "", 200, "odata.maxpagesize=2")
	second, third := readPage(raw)
	if len(second) != 2 || third == "" || second[0]["title"] != "extra-3" || second[1]["title"] != "extra-4" || h.Get("Preference-Applied") != "odata.maxpagesize=2" {
		t.Fatalf("incorrect second page: %s", raw)
	}
	request("GET", smallNext, "reader", "", 400, "odata.maxpagesize=3")
	request("GET", customCollection+"?$top=2", "reader", "", 400, "odata.maxpagesize=2")
	request("GET", customCollection, "reader", "", 400, "odata.maxpagesize=0")
	request("GET", customCollection+"?$skiptoken=invalid", "reader", "", 400)
	request("GET", strings.Replace(smallNext, "fixture_records", "different_records", 1), "reader", "", 400)
	request("GET", smallNext+"&$top=2", "reader", "", 400)

	request("GET", customRecordPath+"?$select=internal_note", "admin", "", 400)
	request("GET", customRecordPath+"?$filter=title", "reader", "", 400)
	request("GET", base+route.EntitySetName+"("+adminID+")", "reader", "", 404)
	_, raw = request("GET", customRecordPath, "admin", "", 200)
	if !strings.Contains(raw, "Protected content") || strings.Contains(raw, "Uncataloged content") {
		t.Fatalf("admin route projection: %s", raw)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','private','read')`, role); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", customRecordPath+"?$select=private", "reader", "", 200)
	if !strings.Contains(raw, "Protected content") || strings.Contains(raw, "Route fixture") {
		t.Fatalf("field grant or projection failed: %s", raw)
	}
	filterURL := func(filter string) string {
		return customCollection + "?$select=title&$filter=" + url.QueryEscape(filter)
	}
	_, raw = request("GET", filterURL("title eq 'route fixture'"), "reader", "", 200)
	matchingRows, _ := readPage(raw)
	if len(matchingRows) != 1 || matchingRows[0]["id"] != routeRowID {
		t.Fatalf("case-insensitive text equality: %s", raw)
	}
	_, raw = request("GET", filterURL("id eq "+strings.ToUpper(routeRowID)), "reader", "", 200)
	matchingRows, _ = readPage(raw)
	if len(matchingRows) != 1 || matchingRows[0]["id"] != routeRowID {
		t.Fatalf("GUID equality: %s", raw)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.fixture_records SET title=$1 WHERE title='extra-999'`, "D'Angelo"); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", filterURL("title eq 'D''Angelo'"), "reader", "", 200)
	matchingRows, _ = readPage(raw)
	if len(matchingRows) != 1 || matchingRows[0]["title"] != "D'Angelo" {
		t.Fatalf("escaped string equality: %s", raw)
	}
	for _, invalid := range []string{"id eq 'not-a-guid'", "title eq " + routeRowID, "internal_note eq 'Uncataloged content'", "title gt 'foo'", "title eq 'a' or"} {
		request("GET", filterURL(invalid), "reader", "", 400)
	}
	// AND binds more tightly than OR; explicit grouping changes membership.
	_, raw = request("GET", filterURL("title eq 'extra-2' or title eq 'extra-3' and id eq "+routeRowID), "reader", "", 200)
	matchingRows, _ = readPage(raw)
	if len(matchingRows) != 1 || matchingRows[0]["title"] != "extra-2" {
		t.Fatalf("incorrect filter precedence: %s", raw)
	}
	_, raw = request("GET", filterURL("(title eq 'extra-2' or title eq 'extra-3') and id eq "+routeRowID), "reader", "", 200)
	matchingRows, _ = readPage(raw)
	if len(matchingRows) != 0 {
		t.Fatalf("filter grouping ignored: %s", raw)
	}

	compound := "(title eq 'extra-2' or title eq 'D''Angelo') and private eq null"
	_, raw = request("GET", filterURL(compound)+"&$count=true", "reader", "", 200, "odata.maxpagesize=1")
	matchingRows, compoundNext := readPage(raw)
	if len(matchingRows) != 1 || matchingRows[0]["title"] != "extra-2" || compoundNext == "" || !strings.Contains(raw, `"@odata.count":2`) {
		t.Fatalf("wrong compound result or count: %s", raw)
	}
	_, raw = request("GET", compoundNext, "reader", "", 200)
	matchingRows, againCompound := readPage(raw)
	if len(matchingRows) != 1 || matchingRows[0]["title"] != "D'Angelo" || againCompound != "" || !strings.Contains(raw, `"@odata.count":2`) {
		t.Fatalf("wrong compound continuation: %s", raw)
	}

	request("GET", customRecordPath+"?$filter="+url.QueryEscape("title eq 'Route fixture'"), "reader", "", 400)
	_, raw = request("GET", filterURL("private eq 'Protected content'"), "reader", "", 200)
	matchingRows, _ = readPage(raw)
	if len(matchingRows) != 1 || matchingRows[0]["id"] != routeRowID || matchingRows[0]["private"] != nil {
		t.Fatalf("authorized filter must not change projection: %s", raw)
	}
	_, raw = request("GET", filterURL("private eq null"), "reader", "", 200, "odata.maxpagesize=2")
	matchingRows, filteredNext := readPage(raw)
	if len(matchingRows) != 2 || filteredNext == "" {
		t.Fatalf("matchingRows first page: %s", raw)
	}
	_, raw = request("GET", filteredNext, "reader", "", 200, "odata.maxpagesize=2")
	matchingRows, again = readPage(raw)
	if len(matchingRows) != 2 || again == "" || matchingRows[0]["title"] != "extra-3" {
		t.Fatalf("matchingRows continuation: %s", raw)
	}
	later, err := url.Parse(filteredNext)
	if err != nil {
		t.Fatal(err)
	}
	changed := later.Query()
	changed.Set("$filter", "title eq 'extra-3'")
	later.RawQuery = changed.Encode()
	request("GET", later.String(), "reader", "", 400)
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records'`, role); err != nil {
		t.Fatal(err)
	}
	request("GET", filterURL("private eq 'Protected content'"), "reader", "", 403)
	request("GET", filterURL("private eq null"), "reader", "", 403)
	request("GET", filteredNext, "reader", "", 403, "odata.maxpagesize=2")
	request("GET", filterURL("title eq 'extra-2' or private eq null"), "reader", "", 403)
	request("GET", filterURL("title eq 'nonexistent' and private eq null")+"&$top=0", "reader", "", 403)
	request("GET", compoundNext, "reader", "", 403)
	request("GET", customCollection+"/$count?$filter="+url.QueryEscape(compound), "reader", "", 403)
	request("PATCH", customRecordPath, "admin", `{"title":"changed"}`, 404)
	_, raw = request("GET", customRecordPath, "admin", "", 200)
	if !strings.Contains(raw, "Route fixture") {
		t.Fatalf("unsupported mutation changed the record: %s", raw)
	}

	const secondCustomID = "28596acc-1c8f-441f-b1e6-c90233888712"
	deleteURL := customCollection + "(" + secondCustomID + ")"
	if _, err := fixtures.Exec(ctx, `INSERT INTO record_data.fixture_records(id,title) VALUES ($1,'Delete fixture')`, secondCustomID); err != nil {
		t.Fatal(err)
	}
	request("DELETE", deleteURL, "admin", "", 404) // Reads alone must not opt into writes.
	request("GET", deleteURL, "admin", "", 200)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_record_routes SET allow_delete=true WHERE table_id=$1`, routeTableID); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", base+"$metadata", "reader", "", 200)
	if !strings.Contains(raw, `Property="Deletable" Bool="true"`) {
		t.Fatal("CSDL did not advertise the enabled operation")
	}
	request("DELETE", deleteURL, "reader", "", 403) // Existing global read is insufficient.
	request("GET", deleteURL, "reader", "", 200)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,'fixture_records','delete','basic')`, role); err != nil {
		t.Fatal(err)
	}
	request("DELETE", deleteURL, "reader", "", 403)
	if _, err := fixtures.Exec(ctx, `UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity='fixture_records' AND operation='delete'`, role); err != nil {
		t.Fatal(err)
	}
	request("DELETE", customCollection, "reader", "", 404)
	request("DELETE", deleteURL+"?$select=title", "reader", "", 400)
	request("DELETE", deleteURL, "reader", `{"title":"unexpected"}`, 400)
	request("GET", deleteURL, "reader", "", 200)
	_, raw = request("DELETE", deleteURL, "reader", "", 204)
	if raw != "" {
		t.Fatalf("DELETE returned a body: %s", raw)
	}
	request("GET", deleteURL, "admin", "", 404)
	request("DELETE", deleteURL, "admin", "", 404)
	request("GET", customRecordPath, "admin", "", 200)

	updateOnlyHeaders := http.Header{"If-Match": {"*"}}
	patch := func(path, token, body string, want int) string {
		t.Helper()
		_, raw := requestWithHeaders("PATCH", path, token, body, want, updateOnlyHeaders)
		return raw
	}
	patch(customRecordPath, "admin", `{"title":"not enabled"}`, 404)
	for _, q := range []string{
		`UPDATE catalog_record_routes SET allow_update=true WHERE table_id='` + routeTableID + `'`,
		`UPDATE catalog_attributes SET allow_custom_update=true WHERE table_id='` + routeTableID + `' AND logical_name IN ('private','title')`,
		`ALTER TABLE record_data.fixture_records ADD COLUMN external_id uuid`,
		`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,allow_custom_update)
			VALUES (gen_random_uuid(),'` + routeTableID + `','external_id','external_id','Uniqueidentifier',true)`,
	} {
		if _, err := fixtures.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	_, raw = request("GET", base+"$metadata", "reader", "", 200)
	if !strings.Contains(raw, `Property="Updatable" Bool="true"`) {
		t.Fatal("CSDL did not advertise the enabled operation")
	}
	requestWithHeaders("PATCH", customRecordPath, "admin", `{"title":"etag"}`, 501, http.Header{"If-Match": {`W/"1"`}})
	requestWithHeaders("PATCH", customRecordPath, "admin", `{"title":"mixed"}`, 501, http.Header{"If-Match": {"*"}, "If-None-Match": {"*"}})
	requestWithHeaders("PATCH", customRecordPath, "admin", `{"title":"invalid date condition"}`, 501, http.Header{"If-Match": {"*"}, "If-Unmodified-Since": {"*"}})
	requestWithHeaders("PATCH", customRecordPath, "admin", `{"title":"representation"}`, 501, updateOnlyHeaders, "return=representation")
	patch(customRecordPath, "reader", `{"title":"needs write grant"}`, 403)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,'fixture_records','write','global')`, role); err != nil {
		t.Fatal(err)
	}
	patch(customRecordPath, "reader", `{"title":"non-atomic","private":"requires field grant"}`, 403)
	for _, bad := range []string{
		`{}`, `{"title":"one","title":"two"}`, `{"title":"extra"}{}`, `{"title":123}`, `{"title":null}`,
		`{"id":"` + secondCustomID + `"}`, `{"internal_note":"hidden"}`, `{"external_id":"not-uuid"}`, `{"external_id":"28596accX1c8fX441fXb1e6Xc90233888712"}`, `{"title":"\u0000"}`,
	} {
		patch(customRecordPath, "admin", bad, 400)
	}
	_, raw = request("GET", customRecordPath, "admin", "", 200)
	if !strings.Contains(raw, "Route fixture") || !strings.Contains(raw, "Protected content") {
		t.Fatalf("rejected PATCH modified the row: %s", raw)
	}
	if got := patch(customRecordPath, "reader", `{"title":"Reader updated title","external_id":"`+secondCustomID+`"}`, 204); got != "" {
		t.Fatalf("PATCH unexpectedly returned a body: %s", got)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','private','write')`, role); err != nil {
		t.Fatal(err)
	}
	patch(customRecordPath, "reader", `{"private":"write-only field"}`, 204)
	_, raw = request("GET", customRecordPath, "reader", "", 200)
	if !strings.Contains(raw, "Reader updated title") || !strings.Contains(raw, secondCustomID) || strings.Contains(raw, "write-only field") {
		t.Fatalf("unexpected reader state: %s", raw)
	}
	_, raw = request("GET", customRecordPath, "admin", "", 200)
	if !strings.Contains(raw, "write-only field") {
		t.Fatalf("authorized protected field update missing: %s", raw)
	}
	patch(customRecordPath, "admin", `{"private":null,"external_id":null}`, 204)
	_, raw = request("GET", customRecordPath, "admin", "", 200)
	if !strings.Contains(raw, `"private":null`) || !strings.Contains(raw, `"external_id":null`) {
		t.Fatalf("explicit null updates missing: %s", raw)
	}
	patch(deleteURL, "admin", `{"title":"must not be inserted"}`, 404)
	request("GET", deleteURL, "admin", "", 404)

	var beforeCreates int
	if err := fixtures.QueryRow(ctx, `SELECT count(*) FROM record_data.fixture_records`).Scan(&beforeCreates); err != nil {
		t.Fatal(err)
	}
	request("POST", customCollection, "admin", `{"title":"disabled create"}`, 404)
	createOnlyHeaders := http.Header{"If-None-Match": {"*"}}
	const conditionalKey = "b9ac07b4-5b3c-4b41-84d1-e1f73f48b943"
	conditionalURL := customCollection + "(" + conditionalKey + ")"
	conditionalPatch := func(path, token, body string, want int, prefer ...string) (http.Header, string) {
		t.Helper()
		return requestWithHeaders("PATCH", path, token, body, want, createOnlyHeaders, prefer...)
	}
	conditionalPatch(conditionalURL, "admin", `{"title":"disabled create"}`, 404)
	upsert := func(path, token, body string, want int, headers http.Header) {
		t.Helper()
		h, raw := requestWithHeaders("PATCH", path, token, body, want, headers)
		if want == 204 && (raw != "" || h.Get("OData-EntityId") != path) {
			t.Fatalf("invalid upsert success: %v %q", h, raw)
		}
		if want != 204 && h.Get("OData-EntityId") != "" {
			t.Fatal("failed upsert advertised a committed record")
		}
	}
	upsert(customRecordPath, "admin", `{"title":"disabled create"}`, 404, nil)
	upsert(conditionalURL, "admin", `{"title":"disabled create"}`, 404, nil)
	const explicitID = "d28a6695-ac78-4d3f-82ad-882f94f8d637"
	explicitBody := `{"id":"` + strings.ToUpper(explicitID) + `","title":"Created with client ID"}`
	for _, q := range []string{
		`UPDATE catalog_record_routes SET allow_create=true WHERE table_id='` + routeTableID + `'`,
		`UPDATE catalog_attributes SET allow_custom_create=true WHERE table_id='` + routeTableID + `' AND logical_name IN ('title','private')`,
		`ALTER TABLE record_data.fixture_records ALTER COLUMN title SET DEFAULT 'From migration default'`,
	} {
		if _, err := fixtures.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	_, raw = request("GET", base+"$metadata", "reader", "", 200)
	if !strings.Contains(raw, `Property="Insertable" Bool="true"`) {
		t.Fatal("CSDL did not advertise custom creation")
	}
	request("POST", customCollection, "reader", explicitBody, 403)
	conditionalPatch(customRecordPath, "reader", `{"title":"existing key without create grant"}`, 403)
	conditionalPatch(conditionalURL, "reader", `{"title":"missing key without create grant"}`, 403)
	upsert(customRecordPath, "reader", `{"title":"missing create grant"}`, 403, nil)
	upsert(conditionalURL, "reader", `{"title":"missing create grant"}`, 403, nil)
	request("POST", customCollection, "reader", `{"id":"`+secondCustomID+`","title":"must not reveal duplicate"}`, 403)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,'fixture_records','create','basic')`, role); err != nil {
		t.Fatal(err)
	}
	request("POST", customCollection, "reader", `{"title":"basic create is insufficient"}`, 403)
	if _, err := fixtures.Exec(ctx, `UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity='fixture_records' AND operation='create'`, role); err != nil {
		t.Fatal(err)
	}
	request("POST", customCollection, "reader", `{"title":"field failure","private":"write is not create"}`, 403)
	upsert(customRecordPath, "reader", `{"title":"not atomic","private":"missing create field grant"}`, 403, nil)
	upsert(conditionalURL, "reader", `{"title":"not atomic","private":"missing create field grant"}`, 403, nil)
	upsert(customRecordPath, "admin", `{"external_id":"`+secondCustomID+`"}`, 400, nil) // update-only field.
	upsert(conditionalURL, "admin", `{"id":"`+conditionalKey+`"}`, 400, nil)
	upsert(conditionalURL+"?$select=title", "admin", `{"title":"bad query"}`, 400, nil)
	request("PATCH", conditionalURL, "admin", `{"title":"unsupported representation"}`, 501, "return=representation")
	requestWithHeaders("PATCH", conditionalURL, "admin", `{"title":"update must not insert"}`, 404, http.Header{"If-Match": {"*"}, "If-None-Match": {"null"}})
	for _, body := range []string{
		`{"title":null}`, `{"title":400}`, `{"title":"first","title":"second"}`, `{"id":null}`, `{"id":"not-a-guid"}`, `{"id":"d28a6695Xac78X4d3fX82adX882f94f8d637"}`,
		`{"title":"valid","external_id":"` + secondCustomID + `"}`, `{"title":"valid","internal_note":"hidden"}`,
	} {
		request("POST", customCollection, "admin", body, 400)
	}
	request("POST", customCollection+"?$select=title", "reader", `{"title":"bad query"}`, 400)
	request("POST", customCollection, "reader", `{"title":"unsupported representation"}`, 501, "return=representation")
	request("POST", customRecordPath, "admin", `{"title":"not a collection"}`, 404)
	request("POST", customCollection, "reader", `{"id":"`+explicitID+`","title":"valid","private":"not authorized"}`, 403)
	conditionalPatch(customRecordPath, "reader", `{"private":"forbidden even on conflict"}`, 403)
	conditionalPatch(conditionalURL, "reader", `{"title":"valid","private":"forbidden on create"}`, 403)
	conditionalPatch(conditionalURL, "reader", `{"id":"`+conditionalKey+`"}`, 400)
	conditionalPatch(conditionalURL+"?$select=title", "reader", `{}`, 400)
	conditionalPatch(conditionalURL, "reader", `{}`, 501, "return=representation")
	requestWithHeaders("PATCH", conditionalURL, "admin", `{}`, 501, http.Header{"If-None-Match": {"*", "*"}})
	var afterRejectedCreates int
	if err := fixtures.QueryRow(ctx, `SELECT count(*) FROM record_data.fixture_records`).Scan(&afterRejectedCreates); err != nil || beforeCreates != afterRejectedCreates {
		t.Fatalf("rejected creates changed row count: %d -> %d, %v", beforeCreates, afterRejectedCreates, err)
	}

	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','private','create')`, role); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation='read'`, role); err != nil {
		t.Fatal(err)
	}
	h, raw = request("POST", customCollection, "reader", `{"title":"Created through API","private":"Create-only secret"}`, 204)
	createdURL := h.Get("OData-EntityId")
	if raw != "" || !strings.HasPrefix(createdURL, customCollection+"(") || !guid.MatchString(strings.TrimSuffix(strings.TrimPrefix(createdURL, customCollection+"("), ")")) {
		t.Fatalf("invalid create response: %s %q", createdURL, raw)
	}
	request("GET", createdURL, "reader", "", 403)
	_, raw = request("GET", createdURL, "admin", "", 200)
	if !strings.Contains(raw, "Created through API") || !strings.Contains(raw, "Create-only secret") {
		t.Fatalf("created values missing: %s", raw)
	}
	h, raw = request("POST", customCollection, "reader", explicitBody, 204)
	explicitURL := customCollection + "(" + explicitID + ")"
	if h.Get("OData-EntityId") != explicitURL || raw != "" {
		t.Fatalf("invalid caller-supplied create response: %v %q", h, raw)
	}
	h, _ = request("POST", customCollection, "reader", `{"id":"`+explicitID+`","title":"Must not replace"}`, 409)
	if h.Get("OData-EntityId") != "" {
		t.Fatal("conflict advertised a created record")
	}
	request("GET", explicitURL, "reader", "", 403)
	_, raw = request("GET", explicitURL, "admin", "", 200)
	if !strings.Contains(raw, "Created with client ID") || strings.Contains(raw, "Must not replace") {
		t.Fatalf("caller-supplied create lost or replaced: %s", raw)
	}
	patch(explicitURL, "admin", `{"id":"`+explicitID+`"}`, 400)
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation='write'`, role); err != nil {
		t.Fatal(err)
	}

	// Same URL and no read/write grant: exactly one request creates the
	// record, and the other cannot replace it even under contention.
	type createAttempt struct {
		status int
		header string
		err    error
	}
	start := make(chan struct{})
	results := make(chan createAttempt, 2)
	for range 2 {
		go func() {
			<-start
			req, err := http.NewRequestWithContext(ctx, "PATCH", srv.URL+conditionalURL, strings.NewReader(`{"title":"Created conditionally"}`))
			if err != nil {
				results <- createAttempt{err: err}
				return
			}
			req.Header.Set("Authorization", "Bearer reader")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("If-None-Match", "*")
			res, err := srv.Client().Do(req)
			if err != nil {
				results <- createAttempt{err: err}
				return
			}
			res.Body.Close()
			results <- createAttempt{status: res.StatusCode, header: res.Header.Get("OData-EntityId")}
		}()
	}
	close(start)
	statuses := map[int]int{}
	for range 2 {
		got := <-results
		if got.err != nil || (got.status == 204 && got.header != conditionalURL) || (got.status != 204 && got.header != "") {
			t.Errorf("unexpected conditional create response: %+v", got)
		}
		statuses[got.status]++
	}
	if statuses[204] != 1 || statuses[412] != 1 {
		t.Fatalf("expected one insert and one failed condition: %v", statuses)
	}
	conditionalPatch(conditionalURL, "reader", `{"title":"Would overwrite"}`, 412)
	upsert(conditionalURL, "reader", `{"title":"missing write grant"}`, 403, nil)
	upsert(deleteURL, "reader", `{"title":"missing write grant"}`, 403, nil)
	request("GET", conditionalURL, "reader", "", 403)
	_, raw = request("GET", conditionalURL, "admin", "", 200)
	if !strings.Contains(raw, "Created conditionally") || strings.Contains(raw, "Would overwrite") {
		t.Fatalf("conditional operation replaced original: %s", raw)
	}
	if _, err := fixtures.Exec(ctx, `CREATE UNIQUE INDEX ON record_data.fixture_records(title) WHERE title='Created conditionally'`); err != nil {
		t.Fatal(err)
	}
	conditionalPatch(deleteURL, "reader", `{"title":"Created conditionally"}`, 409)
	request("GET", deleteURL, "admin", "", 404)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,'fixture_records','write','global')`, role); err != nil {
		t.Fatal(err)
	}

	if _, err := fixtures.Exec(ctx, `UPDATE catalog_record_routes SET allow_update=false WHERE table_id=$1`, routeTableID); err != nil {
		t.Fatal(err)
	}
	upsert(deleteURL, "admin", `{"title":"disabled update route"}`, 404, nil)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_record_routes SET allow_update=true WHERE table_id=$1`, routeTableID); err != nil {
		t.Fatal(err)
	}
	// No read grant is needed to perform the already-authorized mutation;
	// both create and update are subject to the full field checks.
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='private' AND operation='write'`, role); err != nil {
		t.Fatal(err)
	}
	upsert(conditionalURL, "reader", `{"private":"missing write field grant"}`, 403, nil)
	upsert(deleteURL, "reader", `{"private":"missing write field grant"}`, 403, nil)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','private','write')`, role); err != nil {
		t.Fatal(err)
	}
	// Two concurrent upserts of a missing GUID must both return success,
	// serialize to one record, and not lose track of the key.
	upsertStart := make(chan struct{})
	upsertResults := make(chan createAttempt, 2)
	for _, title := range []string{"Upsert first", "Upsert second"} {
		go func(title string) {
			<-upsertStart
			req, err := http.NewRequestWithContext(ctx, "PATCH", srv.URL+deleteURL, strings.NewReader(`{"title":"`+title+`"}`))
			if err != nil {
				upsertResults <- createAttempt{err: err}
				return
			}
			req.Header.Set("Authorization", "Bearer reader")
			req.Header.Set("Content-Type", "application/json")
			res, err := srv.Client().Do(req)
			if err != nil {
				upsertResults <- createAttempt{err: err}
				return
			}
			res.Body.Close()
			upsertResults <- createAttempt{status: res.StatusCode, header: res.Header.Get("OData-EntityId")}
		}(title)
	}
	close(upsertStart)
	for range 2 {
		if got := <-upsertResults; got.err != nil || got.status != 204 || got.header != deleteURL {
			t.Fatalf("concurrent upsert: %+v", got)
		}
	}
	var upsertCount int
	if err := fixtures.QueryRow(ctx, `SELECT count(*) FROM record_data.fixture_records WHERE id=$1`, secondCustomID).Scan(&upsertCount); err != nil || upsertCount != 1 {
		t.Fatalf("upsert key count: %d, %v", upsertCount, err)
	}
	request("GET", deleteURL, "reader", "", 403)
	upsert(deleteURL, "reader", `{"title":"Updated via upsert"}`, 204, http.Header{"If-None-Match": {"null"}})
	// On update, an omitted required field must not be treated as a missing
	// insert value. The same request must fail when inserting a new row.
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records ALTER COLUMN title DROP DEFAULT`); err != nil {
		t.Fatal(err)
	}
	upsert(deleteURL, "reader", `{"private":"Updated without title"}`, 204, nil)
	_, raw = request("GET", deleteURL, "admin", "", 200)
	if !strings.Contains(raw, "Updated via upsert") || !strings.Contains(raw, "Updated without title") {
		t.Fatalf("upsert failed to preserve unspecified property: %s", raw)
	}
	const absentUpsertID = "77000000-7700-4770-8770-770000000077"
	absentUpsertURL := customCollection + "(" + absentUpsertID + ")"
	request("GET", absentUpsertURL, "admin", "", 404)
	upsert(absentUpsertURL, "reader", `{"private":"cannot create without title"}`, 400, nil)
	request("GET", absentUpsertURL, "admin", "", 404)
	request("DELETE", deleteURL, "admin", "", 204)
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records ALTER COLUMN title SET DEFAULT 'From migration default'`); err != nil {
		t.Fatal(err)
	}

	h, _ = request("POST", customCollection, "admin", `{}`, 204)
	_, raw = request("GET", h.Get("OData-EntityId"), "admin", "", 200)
	if !strings.Contains(raw, "From migration default") {
		t.Fatalf("database defaults not applied: %s", raw)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,'fixture_records','read','global')`, role); err != nil {
		t.Fatal(err)
	}

	countURL := customCollection + "/$count"
	counted := func(body string, want int) {
		t.Helper()
		var envelope struct {
			Count *int `json:"@odata.count"`
		}
		if err := json.Unmarshal([]byte(body), &envelope); err != nil || envelope.Count == nil || *envelope.Count != want {
			t.Fatalf("want count %d, got: %s", want, body)
		}
	}
	_, raw = request("GET", customCollection+"?$count=true&$select=title", "reader", "", 200, "odata.maxpagesize=1")
	counted(raw, beforeCreates+4)
	pageRows, countNext := readPage(raw)
	if len(pageRows) != 1 || countNext == "" {
		t.Fatalf("counted first page: %s", raw)
	}
	_, raw = request("GET", countNext, "reader", "", 200)
	counted(raw, beforeCreates+4)
	request("GET", strings.Replace(countNext, "%24count=true", "%24count=false", 1), "reader", "", 400)
	_, raw = request("GET", customCollection+"?$count=false&$top=0", "reader", "", 200)
	if strings.Contains(raw, `"@odata.count"`) {
		t.Fatalf("unrequested count: %s", raw)
	}
	filteredCount := "?$filter=" + url.QueryEscape("title eq 'Reader updated title'")
	_, raw = request("GET", customCollection+filteredCount+"&$count=true&$top=0", "reader", "", 200)
	counted(raw, 1)
	if rows, _ := readPage(raw); len(rows) != 0 {
		t.Fatalf("top zero returned records: %s", raw)
	}
	h, raw = request("GET", countURL+filteredCount, "reader", "", 200)
	if raw != "1" || !strings.HasPrefix(h.Get("Content-Type"), "text/plain") {
		t.Fatalf("count segment response: %q, %v", raw, h)
	}
	_, raw = request("GET", countURL+"?$filter="+url.QueryEscape("title eq 'does not exist'"), "reader", "", 200)
	if raw != "0" {
		t.Fatalf("empty count: %q", raw)
	}
	protectedCount := "?$filter=" + url.QueryEscape("private eq 'Create-only secret'")
	request("GET", countURL+protectedCount, "reader", "", 403)
	request("GET", customCollection+protectedCount+"&$count=true", "reader", "", 403)
	_, raw = request("GET", countURL+protectedCount, "admin", "", 200)
	if raw != "1" {
		t.Fatalf("authorized protected filter count: %q", raw)
	}
	for _, q := range []string{"?$count=false", "?$top=1", "?$select=id", "?$skiptoken=x", "?$filter=bad"} {
		request("GET", countURL+q, "reader", "", 400)
	}
	request("GET", customRecordPath+"?$count=true", "reader", "", 400)
	request("GET", customCollection+"?$count=1", "reader", "", 400)
	request("POST", countURL, "admin", `{}`, 405)
	if _, err := fixtures.Exec(ctx, `INSERT INTO record_data.fixture_records(id,title)
		SELECT ('10000000-0000-4000-8000-'||lpad(i::text,12,'0'))::uuid,'cap fixture' FROM generate_series(1,5001) i`); err != nil {
		t.Fatal(err)
	}
	capFilter := "?$filter=" + url.QueryEscape("title eq 'cap fixture'")
	_, raw = request("GET", customCollection+capFilter+"&$count=true&$top=1", "reader", "", 200)
	counted(raw, 5000)
	_, raw = request("GET", countURL+capFilter, "reader", "", 200)
	if raw != "5000" {
		t.Fatalf("uncapped count segment: %q", raw)
	}

	// Deliberately interleave nulls, duplicate field values, and UUID keys.
	const sortKeyPrefix = "20000000-0000-4000-8000-00000000000"
	if _, err := fixtures.Exec(ctx, `INSERT INTO record_data.fixture_records(id,title,external_id)
		SELECT ($1::text||i::text)::uuid,'Sort fixture',
		CASE WHEN i IN (1,5) THEN NULL WHEN i IN (2,3) THEN ($1::text||'7')::uuid ELSE ($1::text||'8')::uuid END
		FROM generate_series(1,5) i`, sortKeyPrefix); err != nil {
		t.Fatal(err)
	}
	// Restrict to this fixture while checking OData's null comparison rules.
	for _, tc := range []struct{ predicate, count string }{
		{"external_id ne null", "3"},
		{"external_id ne " + sortKeyPrefix + "7", "3"}, // Nulls and the distinct UUID.
		{"contains(title,'rT FiX') and startswith(title,'SORT') and endswith(title,'TURE')", "5"},
		{"contains(title,'%') or startswith(title,'_')", "0"},
		{"endswith(title,'')", "5"},
		{"not (external_id eq " + sortKeyPrefix + "7)", "3"},
		{"not (external_id eq null or external_id eq " + sortKeyPrefix + "7)", "1"},
		{"not (external_id eq null and id eq " + sortKeyPrefix + "1)", "4"},
		{"not not startswith(title,'Sort') and not endswith(title,'xyz')", "5"},
		{"not contains(title,'fixture') and id eq " + sortKeyPrefix + "1 or id eq " + sortKeyPrefix + "5", "1"},
		{"title ne 'sOrT FiXtUrE'", "0"}, // Same folding as eq.
		{"(external_id ne null and external_id ne " + sortKeyPrefix + "7) or id eq " + sortKeyPrefix + "1", "2"},
	} {
		q := "title eq 'Sort fixture' and (" + tc.predicate + ")"
		_, result := request("GET", countURL+"?$filter="+url.QueryEscape(q), "reader", "", 200)
		if result != tc.count {
			t.Fatalf("count for %s = %q, want %s", q, result, tc.count)
		}
	}
	request("GET", filterURL("title eq 'Sort fixture' or private ne null")+"&$top=0", "reader", "", 403)
	request("GET", countURL+"?$filter="+url.QueryEscape("private ne null"), "reader", "", 403)
	request("GET", filterURL("external_id ne 'wrong type'"), "reader", "", 400)
	request("GET", filterURL("contains(external_id,'2000')"), "reader", "", 400)
	request("GET", filterURL("title eq 'Sort fixture' or startswith(private,'Create')")+"&$top=0", "reader", "", 403)
	request("GET", filterURL("not (title eq 'Sort fixture' or startswith(private,'Create'))")+"&$top=0", "reader", "", 403)
	_, raw = request("GET", countURL+"?$filter="+url.QueryEscape("not contains(private,'Create-only')"), "admin", "", 200)
	if raw != "0" {
		t.Fatalf("negating a string predicate matched nulls: %q", raw)
	}
	_, raw = request("GET", countURL+"?$filter="+url.QueryEscape("contains(private,'Create-only')"), "admin", "", 200)
	if raw != "1" {
		t.Fatalf("nullable secured string comparison: %q", raw)
	}
	sortURL := filterURL("title eq 'Sort fixture'") + "&$count=true&$orderby="
	sortPages := func(fieldOrder, want string) {
		t.Helper()
		path := sortURL + url.QueryEscape(fieldOrder)
		for i := range want {
			_, body := request("GET", path, "reader", "", 200, "odata.maxpagesize=1")
			items, continuation := readPage(body)
			counted(body, 5)
			if len(items) != 1 || items[0]["id"] != sortKeyPrefix+string(want[i]) || items[0]["external_id"] != nil {
				t.Fatalf("sort %q page %d: %s", fieldOrder, i+1, body)
			}
			if (continuation != "") != (i < len(want)-1) {
				t.Fatalf("wrong continuation: %s", body)
			}
			path = continuation
		}
	}
	sortPages("external_id asc", "15234")
	sortPages("external_id desc", "42315")
	sortPages("id desc", "54321")
	sortPages("external_id desc,id desc", "43251")
	sortPages("title,external_id desc", "42315")
	sortPages("external_id asc,id desc,title", "51324")
	for i, title := range []string{"Sort beta", "Sort alpha", "Sort beta", "Sort alpha", "Sort alpha"} {
		if _, err := fixtures.Exec(ctx, `UPDATE record_data.fixture_records SET title=$1 WHERE id=$2`, title, sortKeyPrefix+strconv.Itoa(i+1)); err != nil {
			t.Fatal(err)
		}
	}
	singleTitleSortURL := sortURL
	sortURL = filterURL("title eq 'Sort alpha' or title eq 'Sort beta'") + "&$count=true&$orderby="
	sortPages("external_id asc,title desc", "15324")
	sortPages("title desc,external_id desc", "31425")
	_, raw = request("GET", sortURL+url.QueryEscape("title desc,external_id desc"), "reader", "", 200, "odata.maxpagesize=1")
	_, multiNext := readPage(raw)
	request("GET", strings.Replace(multiNext, "%2Cexternal_id+desc", "%2Cexternal_id+asc", 1), "reader", "", 400)
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.fixture_records SET title='Sort fixture' WHERE title IN ('Sort alpha','Sort beta')`); err != nil {
		t.Fatal(err)
	}
	sortURL = singleTitleSortURL
	stringSort := filterURL("title eq 'extra-2' or title eq 'extra-3'") + "&$orderby=" + url.QueryEscape("title desc")
	_, raw = request("GET", stringSort, "reader", "", 200, "odata.maxpagesize=1")
	items, stringNext := readPage(raw)
	if len(items) != 1 || items[0]["title"] != "extra-3" || stringNext == "" {
		t.Fatalf("string order: %s", raw)
	}
	_, raw = request("GET", stringNext, "reader", "", 200)
	items, _ = readPage(raw)
	if len(items) != 1 || items[0]["title"] != "extra-2" {
		t.Fatalf("string continuation: %s", raw)
	}
	request("GET", strings.Replace(stringNext, "title+desc", "title+asc", 1), "reader", "", 400)
	request("GET", customCollection+"?$orderby=private&$top=0", "reader", "", 403)
	request("GET", customCollection+"?$orderby=id,private&$top=0", "reader", "", 403)
	for _, invalid := range []string{"missing", "internal_note", "title nope", "id,id desc", "title,", "title,,id", "title desc id", "a,b,c,d,e,f,g,h,i"} {
		request("GET", customCollection+"?$orderby="+url.QueryEscape(invalid), "reader", "", 400)
	}
	request("GET", customRecordPath+"?$orderby=title", "reader", "", 400)
	request("GET", countURL+"?$orderby=title", "reader", "", 400)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','private','read')`, role); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", sortURL+"title,private", "reader", "", 200, "odata.maxpagesize=1")
	_, securedNext := readPage(raw)
	if securedNext == "" {
		t.Fatalf("missing authorized continuation: %s", raw)
	}
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='private' AND operation='read'`, role); err != nil {
		t.Fatal(err)
	}
	request("GET", securedNext, "reader", "", 403)

	staleURL := sortURL + url.QueryEscape("external_id asc")
	_, raw = request("GET", staleURL, "reader", "", 200, "odata.maxpagesize=1")
	_, staleNext := readPage(raw)
	request("DELETE", customCollection+"("+sortKeyPrefix+"1)", "admin", "", 204)
	request("GET", staleNext, "reader", "", 400)

	const navTableID = "28596acc-1c8f-441f-b1e6-c90233888901"
	const navRecordID = "28596acc-1c8f-441f-b1e6-c90233888902"
	const navLookupID = "28596acc-1c8f-441f-b1e6-c90233888903"
	const navRelationshipID = "28596acc-1c8f-441f-b1e6-c90233888904"
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM role_field_grants WHERE entity='fixture_records' AND field='parent_lookup'`,
			`DELETE FROM catalog_one_to_many_relationships WHERE id='` + navRelationshipID + `'`,
			`DELETE FROM catalog_lookup_targets WHERE attribute_id='` + navLookupID + `'`,
			`DELETE FROM catalog_attributes WHERE id='` + navLookupID + `' OR table_id='` + navTableID + `'`,
			`ALTER TABLE IF EXISTS record_data.fixture_records DROP COLUMN IF EXISTS parent_lookup`,
			`DROP TABLE IF EXISTS record_data.navigation_parents`,
			`DELETE FROM catalog_record_routes WHERE table_id='` + navTableID + `'`,
			`DELETE FROM catalog_tables WHERE id='` + navTableID + `'`,
		} {
			if _, err := fixtures.Exec(ctx, q); err != nil {
				t.Error(err)
			}
		}
	})
	for _, q := range []string{
		`CREATE TABLE record_data.navigation_parents(id uuid PRIMARY KEY,title text NOT NULL,private text)`,
		`INSERT INTO record_data.navigation_parents VALUES ('` + navRecordID + `','Navigation target','Protected target data')`,
		`ALTER TABLE record_data.fixture_records ADD COLUMN parent_lookup uuid REFERENCES record_data.navigation_parents(id)`,
		`UPDATE record_data.fixture_records SET parent_lookup='` + navRecordID + `' WHERE id='` + routeRowID + `'`,
		`INSERT INTO catalog_tables(id,logical_name,schema_name,entity_set_name,primary_id,primary_name,ownership,logical_collection_name)
		 VALUES ('` + navTableID + `','navigation_parent','NavigationParent','navigation_parents','id','title','OrganizationOwned','navigation_parents')`,
		`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured)
		 SELECT gen_random_uuid(),'` + navTableID + `',col,col,kind,col='id',col='private'
		 FROM (VALUES ('id','Uniqueidentifier'),('title','String'),('private','String')) v(col,kind)`,
		`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_secured)
		 VALUES ('` + navLookupID + `','` + routeTableID + `','parent_lookup','ParentLookup','Lookup',true)`,
		`INSERT INTO catalog_lookup_targets VALUES ('` + navLookupID + `','Lookup','` + navTableID + `')`,
		`INSERT INTO catalog_record_routes(table_id,relation_name) VALUES ('` + navTableID + `','navigation_parents')`,
		`INSERT INTO catalog_one_to_many_relationships(id,schema_name,referencing_attribute_id,referenced_table_id,referenced_navigation,referencing_navigation)
		 VALUES ('` + navRelationshipID + `','NavigationParent_FixtureRecords','` + navLookupID + `','` + navTableID + `','fixtureChildren','parentAccount')`,
	} {
		if _, err := fixtures.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	checkBinding := func(want bool) {
		t.Helper()
		_, body := request("GET", base+"$metadata", "reader", "", 200)
		var doc struct {
			Sets  []csdlRecordSet  `xml:"DataServices>Schema>EntityContainer>EntitySet"`
			Types []csdlRecordType `xml:"DataServices>Schema>EntityType"`
		}
		if err := xml.Unmarshal([]byte(body), &doc); err != nil {
			t.Fatal(err)
		}
		var props, bindings int
		for _, typ := range doc.Types {
			if typ.Name != "testcatalogroute" {
				continue
			}
			for _, n := range typ.Navigation {
				if n.Name != "parentAccount" || n.Type != crmTypeNamespace+"navigation_parent" {
					t.Fatalf("unexpected lookup property: %+v", n)
				}
				props++
			}
		}
		for _, set := range doc.Sets {
			if set.Name != "fixture_records" {
				continue
			}
			for _, n := range set.Bindings {
				if n.Path != "parentAccount" || n.Target != "navigation_parents" {
					t.Fatalf("unexpected lookup binding: %+v", n)
				}
				bindings++
			}
		}
		if (want && (props != 1 || bindings != 1)) || (!want && (props != 0 || bindings != 0)) {
			t.Fatalf("expected navigation binding=%t; got %d properties, %d bindings", want, props, bindings)
		}
	}
	navigationPath := customRecordPath + "/parentAccount"
	expandQuery := "?$select=title&$expand=" + url.QueryEscape("parentAccount($select=title,private)")
	expandPath := customRecordPath + expandQuery
	request("GET", expandPath, "admin", "", 404) // disabled lookup
	request("GET", navigationPath, "admin", "", 404)
	checkBinding(false)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET allow_record_navigation=true WHERE id=$1`, navRelationshipID); err != nil {
		t.Fatal(err)
	}
	checkBinding(true) // shape is discoverable even without record permissions
	testLookupProperty(t, ctx, fixtures, requestWithHeaders, base, customCollection, routeRowID, sortKeyPrefix+"2", navLookupID, navRecordID, routeTableID, role)
	testLookupAlternateKeys(t, ctx, fixtures, requestWithHeaders, base, srv.URL, navTableID, navRecordID, role)
	if _, err := fixtures.Exec(ctx, `INSERT INTO catalog_lookup_targets VALUES ($1,'Lookup',$2)`, navLookupID, routeTableID); err != nil {
		t.Fatal(err)
	}
	checkBinding(false)
	request("GET", navigationPath, "admin", "", 404)
	if _, err := fixtures.Exec(ctx, `DELETE FROM catalog_lookup_targets WHERE attribute_id=$1 AND target_table_id=$2`, navLookupID, routeTableID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET referencing_navigation='title' WHERE id=$1`, navRelationshipID); err != nil {
		t.Fatal(err)
	}
	checkBinding(false)
	propertyHeader, propertyJSON = request("GET", customRecordPath+"/title", "admin", "", 200)
	var scalar map[string]any
	if err := json.Unmarshal([]byte(propertyJSON), &scalar); err != nil || len(scalar) != 2 || scalar["@odata.context"] != "$metadata#fixture_records("+routeRowID+")/title" || scalar["value"] == nil {
		t.Fatalf("structural property shadowed by relationship: %s", propertyJSON)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET referencing_navigation='parentAccount' WHERE id=$1`, navRelationshipID); err != nil {
		t.Fatal(err)
	}
	checkBinding(true)
	reversePath := base + "navigation_parents(" + navRecordID + ")/fixtureChildren"
	request("GET", reversePath, "admin", "", 404)
	request("GET", reversePath+"/$count", "admin", "", 404)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET allow_reverse_navigation=true WHERE id=$1`, navRelationshipID); err != nil {
		t.Fatal(err)
	}
	request("GET", reversePath, "reader", "", 403) // parent table
	request("GET", reversePath+"/$count", "reader", "", 403)
	_, raw = request("GET", base+"$metadata", "reader", "", 200)
	if !strings.Contains(raw, `Name="fixtureChildren" Type="Collection(Microsoft.Dynamics.CRM.testcatalogroute)"`) ||
		!strings.Contains(raw, `Path="fixtureChildren" Target="fixture_records"`) {
		t.Fatal("reverse route missing from CSDL")
	}
	request("GET", navigationPath, "reader", "", 403) // secured lookup
	request("GET", expandPath, "reader", "", 403)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','parent_lookup','read')`, role); err != nil {
		t.Fatal(err)
	}
	request("GET", navigationPath, "reader", "", 403)                                        // target table
	request("GET", expandPath, "reader", "", 403)                                            // target table
	request("GET", customCollection+"("+sortKeyPrefix+"2)"+expandQuery, "reader", "", 403)   // null is not a bypass
	request("GET", customCollection+"("+sortKeyPrefix+"2)/parentAccount", "reader", "", 403) // even if null
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,'navigation_parents','read','global')`, role); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", navigationPath+"?$select=title,private", "reader", "", 200)
	if !strings.Contains(raw, `"id":"`+navRecordID+`"`) || !strings.Contains(raw, "Navigation target") ||
		!strings.Contains(raw, "$metadata#navigation_parents/$entity") || strings.Contains(raw, "Protected target data") {
		t.Fatalf("wrong lookup result or destination projection: %s", raw)
	}
	// A catalog collision with a newly supported Boolean must not resolve
	// to the related row, even if the caller has both navigation grants.
	for _, q := range []string{
		`ALTER TABLE record_data.fixture_records ADD COLUMN flag_collision boolean DEFAULT false`,
		`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_secured) VALUES(gen_random_uuid(),'` + routeTableID + `','flag_collision','FlagCollision','Boolean',true)`,
		`UPDATE catalog_one_to_many_relationships SET referencing_navigation='flag_collision' WHERE id='` + navRelationshipID + `'`,
	} {
		if _, err := fixtures.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	checkBinding(false)
	request("GET", customRecordPath+"/flag_collision", "reader", "", 404)
	propertyHeader, propertyJSON = request("GET", customRecordPath+"/flag_collision", "admin", "", 200)
	assertJSONProperty(t, propertyHeader, propertyJSON, "$metadata#fixture_records("+routeRowID+")/flag_collision", false)
	request("GET", customRecordPath+"?$expand=flag_collision", "admin", "", 404)
	for _, q := range []string{
		`UPDATE catalog_one_to_many_relationships SET referencing_navigation='parentAccount' WHERE id='` + navRelationshipID + `'`,
		`DELETE FROM catalog_attributes WHERE table_id='` + routeTableID + `' AND logical_name='flag_collision'`,
		`ALTER TABLE record_data.fixture_records DROP COLUMN flag_collision`,
	} {
		if _, err := fixtures.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	checkBinding(true)
	_, raw = request("GET", navigationPath+"?$select=private", "admin", "", 200)
	if !strings.Contains(raw, "Protected target data") || strings.Contains(raw, "Navigation target") {
		t.Fatalf("admin projection ignored: %s", raw)
	}
	_, raw = request("GET", customCollection+"("+sortKeyPrefix+"2)/parentAccount", "reader", "", 204)
	if raw != "" {
		t.Fatalf("null navigation body: %s", raw)
	}
	request("GET", customCollection+"("+secondCustomID+")/parentAccount", "reader", "", 404)
	_, raw = request("GET", expandPath, "reader", "", 200)
	var expanded struct {
		Context string         `json:"@odata.context"`
		ID      string         `json:"id"`
		Title   string         `json:"title"`
		Related map[string]any `json:"parentAccount"`
	}
	if err := json.Unmarshal([]byte(raw), &expanded); err != nil || expanded.Context != "$metadata#fixture_records/$entity" ||
		expanded.ID != routeRowID || expanded.Title == "" || len(expanded.Related) != 2 ||
		expanded.Related["id"] != navRecordID || expanded.Related["title"] != "Navigation target" ||
		strings.Contains(raw, "Protected target data") {
		t.Fatalf("wrong expansion or projection: %s", raw)
	}
	_, raw = request("GET", expandPath, "admin", "", 200)
	if !strings.Contains(raw, `"private":"Protected target data"`) {
		t.Fatalf("authorized nested field missing: %s", raw)
	}
	_, raw = request("GET", customCollection+"("+sortKeyPrefix+"2)"+expandQuery, "reader", "", 200)
	if !strings.Contains(raw, `"parentAccount":null`) {
		t.Fatalf("null expansion: %s", raw)
	}
	request("GET", customCollection+"("+sortKeyPrefix+"2)?$expand=parentAccount($select=not_a_field)", "reader", "", 400)
	request("GET", customCollection+"?$expand=parentAccount", "reader", "", 400)
	request("GET", navigationPath+"?$expand=parentAccount", "reader", "", 400)
	reverseExpansion := "?$expand=" + url.QueryEscape("fixtureChildren($select=title,private)")
	request("GET", strings.TrimSuffix(reversePath, "/fixtureChildren")+reverseExpansion, "reader", "", 200)
	for _, option := range []string{"parentAccount,parentAccount", "parentAccount($expand=other)", "parentAccount($select=title;$top=1)", "parentAccount($select=)", "parentAccount()"} {
		request("GET", customRecordPath+"?$expand="+url.QueryEscape(option), "reader", "", 400)
	}

	const alternateLookupID = "28596acc-1c8f-441f-b1e6-c90233888906"
	const alternateRelID = "28596acc-1c8f-441f-b1e6-c90233888907"
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM role_field_grants WHERE entity='fixture_records' AND field='alternate_lookup'`,
			`DELETE FROM catalog_one_to_many_relationships WHERE id='` + alternateRelID + `'`,
			`DELETE FROM catalog_attributes WHERE id='` + alternateLookupID + `'`,
			`ALTER TABLE record_data.fixture_records DROP COLUMN IF EXISTS alternate_lookup`,
		} {
			if _, err := fixtures.Exec(ctx, q); err != nil {
				t.Error(err)
			}
		}
	})
	for _, q := range []string{
		`ALTER TABLE record_data.fixture_records ADD COLUMN alternate_lookup uuid REFERENCES record_data.navigation_parents(id)`,
		`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,is_secured)
		  VALUES ('` + alternateLookupID + `','` + routeTableID + `','alternate_lookup','AlternateLookup','Lookup',true)`,
		`INSERT INTO catalog_lookup_targets VALUES ('` + alternateLookupID + `','Lookup','` + navTableID + `')`,
		`INSERT INTO catalog_one_to_many_relationships
		 (id,schema_name,referencing_attribute_id,referenced_table_id,referenced_navigation,referencing_navigation,allow_record_navigation)
		 VALUES ('` + alternateRelID + `','AlternateParent','` + alternateLookupID + `','` + navTableID + `','alternateChildren','alternateAccount',true)`,
	} {
		if _, err := fixtures.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	multiPath := customRecordPath + "?$select=title&$expand=" +
		url.QueryEscape("parentAccount($select=title,private),alternateAccount($select=private)")
	_, raw = request("GET", multiPath, "reader", "", 403)
	if strings.Contains(raw, "Navigation target") || strings.Contains(raw, "parentAccount") {
		t.Fatalf("denied expansion returned a partial record: %s", raw)
	}
	_, raw = request("GET", multiPath, "admin", "", 200)
	if !strings.Contains(raw, `"alternateAccount":null`) || !strings.Contains(raw, "Navigation target") {
		t.Fatalf("mixed null and non-null expansions: %s", raw)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.fixture_records SET alternate_lookup=$1 WHERE id=$2`, navRecordID, routeRowID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','alternate_lookup','read')`, role); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", multiPath, "reader", "", 200)
	var both struct {
		Parent    map[string]any `json:"parentAccount"`
		Alternate map[string]any `json:"alternateAccount"`
	}
	if err := json.Unmarshal([]byte(raw), &both); err != nil || len(both.Parent) != 2 || len(both.Alternate) != 1 ||
		both.Parent["title"] != "Navigation target" || both.Alternate["id"] != navRecordID ||
		strings.Contains(raw, "Protected target data") {
		t.Fatalf("lookup projections crossed or leaked: %s", raw)
	}
	request("GET", customRecordPath+"?$expand=parentAccount,notRouted", "reader", "", 404)
	request("GET", customRecordPath+"?$expand=a,b,c,d,e,f,g,h,i", "reader", "", 400)

	request("GET", customRecordPath+"/noSuchRelationship", "admin", "", 404)
	request("GET", navigationPath+"?$select=parent_lookup", "reader", "", 400)
	request("GET", navigationPath+"?$top=1", "reader", "", 400)
	request("PATCH", navigationPath, "admin", `{"title":"not writable via navigation"}`, 405)

	const emptyParentID = "28596acc-1c8f-441f-b1e6-c90233888905"
	if _, err := fixtures.Exec(ctx, `INSERT INTO record_data.navigation_parents(id,title) VALUES ($1,'Empty parent');`, emptyParentID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.fixture_records SET parent_lookup=$1 WHERE id=$2`, navRecordID, sortKeyPrefix+"3"); err != nil {
		t.Fatal(err)
	}
	parentExpandPath := strings.TrimSuffix(reversePath, "/fixtureChildren") + "?$select=title&" + strings.TrimPrefix(reverseExpansion, "?")
	h, raw = request("GET", parentExpandPath, "reader", "", 200, "odata.maxpagesize=1")
	var expandedChildren struct {
		Title    string           `json:"title"`
		Children []map[string]any `json:"fixtureChildren"`
		Next     string           `json:"fixtureChildren@odata.nextLink"`
	}
	if err := json.Unmarshal([]byte(raw), &expandedChildren); err != nil || expandedChildren.Title != "Navigation target" ||
		len(expandedChildren.Children) != 1 || !strings.HasPrefix(expandedChildren.Next, reversePath+"?") ||
		h.Get("Preference-Applied") != "odata.maxpagesize=1" || strings.Contains(raw, `"private"`) {
		t.Fatalf("bad expanded collection: %s %v", raw, h)
	}
	_, raw = request("GET", expandedChildren.Next, "reader", "", 200)
	remainder, nestedNext := readPage(raw)
	if len(remainder) != 1 || remainder[0]["id"] == expandedChildren.Children[0]["id"] ||
		remainder[0]["title"] == nil || strings.Contains(raw, `"private"`) || nestedNext != "" {
		t.Fatalf("bad expanded continuation: %s", raw)
	}
	emptyExpand := strings.Replace(parentExpandPath, navRecordID, emptyParentID, 1)
	_, raw = request("GET", emptyExpand, "reader", "", 200)
	if !strings.Contains(raw, `"fixtureChildren":[]`) || strings.Contains(raw, "odata.nextLink") {
		t.Fatalf("bad empty expansion: %s", raw)
	}
	request("GET", strings.Replace(expandedChildren.Next, navRecordID, emptyParentID, 1), "reader", "", 400)
	request("GET", parentExpandPath, "reader", "", 400, "odata.maxpagesize=0")
	// The filter has an OData-escaped apostrophe and punctuation that must
	// not be split as expansion delimiters. One matching row is unrelated.
	const punctuatedTitle = "Nora's (A,B); note"
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.fixture_records SET title=$1 WHERE id=$2 OR id=$3`,
		punctuatedTitle, routeRowID, sortKeyPrefix+"2"); err != nil {
		t.Fatal(err)
	}
	filter := "(contains(title,'Nora''s (A,B); note') or id eq " + sortKeyPrefix + "3) and not (id eq " + sortKeyPrefix + "4)"
	sortedExpand := strings.TrimSuffix(reversePath, "/fixtureChildren") + "?$expand=" +
		url.QueryEscape("fixtureChildren($select=title;$filter="+filter+";$orderby=title desc,id asc)")
	_, raw = request("GET", sortedExpand, "reader", "", 200, "odata.maxpagesize=1")
	if err := json.Unmarshal([]byte(raw), &expandedChildren); err != nil ||
		len(expandedChildren.Children) != 1 || expandedChildren.Children[0]["id"] != sortKeyPrefix+"3" || expandedChildren.Next == "" {
		t.Fatalf("wrong sorted expansion: %s", raw)
	}
	u, err := url.Parse(expandedChildren.Next)
	if err != nil || u.Query().Get("$filter") != filter || u.Query().Get("$orderby") != "title desc,id asc" {
		t.Fatalf("continuation lost filter or order: %s", expandedChildren.Next)
	}
	_, raw = request("GET", expandedChildren.Next, "reader", "", 200)
	remainder, nestedNext = readPage(raw)
	if len(remainder) != 1 || remainder[0]["id"] != routeRowID || remainder[0]["title"] != punctuatedTitle || nestedNext != "" {
		t.Fatalf("filter or relationship changed between pages: %s", raw)
	}
	for option, want := range map[string]int{"$filter=private eq 'hidden'": 403, "$orderby=private": 403,
		"$filter=id eq 'unterminated": 400, "$orderby=id;$orderby=title": 400, "$top=1001": 400, "$top=-1": 400, "$top=1;$top=2": 400} {
		request("GET", strings.TrimSuffix(reversePath, "/fixtureChildren")+"?$expand="+url.QueryEscape("fixtureChildren("+option+")"), "reader", "", want)
	}
	request("GET", customRecordPath+"?$expand="+url.QueryEscape("parentAccount($filter=title eq 'Navigation target')"), "reader", "", 400)
	request("GET", customRecordPath+"?$expand="+url.QueryEscape("parentAccount($orderby=title)"), "reader", "", 400)
	expandTop := func(options string) string {
		return strings.TrimSuffix(reversePath, "/fixtureChildren") + "?$expand=" +
			url.QueryEscape("fixtureChildren("+options+")")
	}
	h, raw = request("GET", expandTop("$select=title;$filter="+filter+";$orderby=id asc;$top=1"), "reader", "", 200, "odata.maxpagesize=2")
	var limited struct {
		Children []map[string]any `json:"fixtureChildren"`
		Next     string           `json:"fixtureChildren@odata.nextLink"`
	}
	if err := json.Unmarshal([]byte(raw), &limited); err != nil || len(limited.Children) != 1 ||
		limited.Children[0]["id"] != sortKeyPrefix+"3" || limited.Next != "" || h.Get("Preference-Applied") != "" {
		t.Fatalf("wrong expanded top/filter/order: %s %v", raw, h)
	}
	_, raw = request("GET", expandTop("$top=2"), "reader", "", 200, "odata.maxpagesize=1")
	if err := json.Unmarshal([]byte(raw), &limited); err != nil || len(limited.Children) != 2 || limited.Next != "" {
		t.Fatalf("page preference overrode explicit top: %s", raw)
	}
	_, raw = request("GET", expandTop("$top=0"), "reader", "", 200)
	if !strings.Contains(raw, `"fixtureChildren":[]`) || strings.Contains(raw, "odata.nextLink") {
		t.Fatalf("expected a bounded empty array: %s", raw)
	}
	request("GET", expandTop("$top=0;$filter=private eq 'hidden'"), "reader", "", 403)
	request("GET", expandTop("$top=0;$orderby=private"), "reader", "", 403)
	// A broad OR filter also matches unrelated rows, but may not escape
	// the mandatory relationship predicate.
	parentFilter := "$filter=" + url.QueryEscape("title ne 'impossible'")
	_, raw = request("GET", reversePath+"?$count=true&"+parentFilter, "reader", "", 200)
	counted(raw, 2)
	grouped := "$filter=" + url.QueryEscape("id eq "+routeRowID+" or id eq "+sortKeyPrefix+"3"+" or id eq "+sortKeyPrefix+"2")
	reverseURL := reversePath + "?$select=title,private&$count=true&" + grouped
	_, raw = request("GET", reverseURL, "reader", "", 200, "odata.maxpagesize=1")
	counted(raw, 2)
	rows, continuation := readPage(raw)
	if len(rows) != 1 || continuation == "" || !strings.HasPrefix(continuation, reversePath+"?") ||
		!strings.Contains(raw, "$metadata#fixture_records") || strings.Contains(raw, `"private"`) {
		t.Fatalf("wrong reverse page: %s", raw)
	}
	_, raw = request("GET", continuation, "reader", "", 200)
	counted(raw, 2)
	lastRows, lastNext := readPage(raw)
	if len(lastRows) != 1 || lastNext != "" || lastRows[0]["id"] == rows[0]["id"] ||
		(lastRows[0]["id"] != routeRowID && lastRows[0]["id"] != sortKeyPrefix+"3") {
		t.Fatalf("wrong reverse continuation: %s", raw)
	}
	countPath := reversePath + "/$count"
	h, raw = request("GET", countPath+"?"+grouped, "reader", "", 200)
	if raw != "2" || !strings.HasPrefix(h.Get("Content-Type"), "text/plain") {
		t.Fatalf("wrong navigation count segment: %q, %v", raw, h)
	}
	_, raw = request("GET", countPath+"?$filter="+url.QueryEscape("id eq "+sortKeyPrefix+"2"), "reader", "", 200)
	if raw != "0" {
		t.Fatalf("count segment included unrelated row: %s", raw)
	}
	for _, option := range []string{"$top=0", "$count=false", "$select=title", "$orderby=title", "$filter=x&$filter=y"} {
		request("GET", countPath+"?"+option, "reader", "", 400)
	}
	request("GET", countPath, "reader", "", 400, "odata.maxpagesize=1")
	request("GET", countPath+protectedCount, "reader", "", 403)
	request("GET", navigationPath+"/$count", "reader", "", 400)
	request("PATCH", countPath, "admin", `{}`, 405)
	emptyPath := strings.Replace(reversePath, navRecordID, emptyParentID, 1)
	request("GET", strings.Replace(continuation, navRecordID, emptyParentID, 1), "reader", "", 400)
	_, raw = request("GET", emptyPath+"?$count=true", "reader", "", 200)
	counted(raw, 0)
	_, emptyCount := request("GET", emptyPath+"/$count", "reader", "", 200)
	if emptyCount != "0" {
		t.Fatalf("expected zero for an empty relationship: %s", emptyCount)
	}
	request("GET", strings.Replace(countPath, navRecordID, secondCustomID, 1), "reader", "", 404)
	if !strings.Contains(raw, `"value":[]`) {
		t.Fatalf("expected empty collection: %s", raw)
	}
	request("GET", strings.Replace(reversePath, navRecordID, secondCustomID, 1), "reader", "", 404)
	request("GET", reversePath+"?"+strings.TrimPrefix(protectedCount, "?"), "reader", "", 403)
	request("PATCH", reversePath, "admin", `{}`, 405)
	// Discovery uses the same migration and physical-trigger conditions
	// as record IO, with a Boolean capability independent of caller grants.
	const concurrencyProperty = "IsOptimisticConcurrencyEnabled"
	concurrencyCapability := func(key, token, expectedID string, want bool) {
		t.Helper()
		_, body := request("GET", meta+"("+key+")?$select="+concurrencyProperty, token, "", 200)
		var row map[string]any
		if err := json.Unmarshal([]byte(body), &row); err != nil || row[concurrencyProperty] != want ||
			row["MetadataId"] != expectedID || len(row) != 3 {
			t.Fatalf("unexpected concurrency discovery: %s", body)
		}
	}
	concurrencyCollection := func(want bool) map[string]bool {
		t.Helper()
		_, body := request("GET", meta+"?$select="+concurrencyProperty+"&$filter="+url.QueryEscape(concurrencyProperty+" eq "+strconv.FormatBool(want)), "reader", "", 200)
		var response struct{ Value []map[string]any }
		if err := json.Unmarshal([]byte(body), &response); err != nil {
			t.Fatal(err)
		}
		ids := map[string]bool{}
		for _, row := range response.Value {
			id, ok := row["MetadataId"].(string)
			if !ok || row[concurrencyProperty] != want || len(row) != 2 || ids[id] {
				t.Fatalf("unexpected filtered capability: %s", body)
			}
			ids[id] = true
		}
		return ids
	}
	concurrencyCapability("LogicalName='account'", "reader", tableID, false)
	concurrencyCapability("LogicalName='testcatalogroute'", "reader", routeTableID, false)
	concurrencyCapability(navTableID, "reader", navTableID, false)
	concurrencyCapability(customID, "reader", customID, false)
	if ids := concurrencyCollection(true); ids[routeTableID] || ids[navTableID] || ids[tableID] {
		t.Fatalf("unversioned routes advertised concurrency: %v", ids)
	}
	if ids := concurrencyCollection(false); !ids[routeTableID] || !ids[navTableID] || !ids[tableID] || !ids[customID] {
		t.Fatalf("missing disabled capability: %v", ids)
	}
	for _, filter := range []string{concurrencyProperty + " eq 'true'", concurrencyProperty + " eq 1", concurrencyProperty + " ne true"} {
		request("GET", meta+"?$filter="+url.QueryEscape(filter), "reader", "", 400)
	}
	request("GET", meta+"("+routeTableID+")?$filter="+url.QueryEscape(concurrencyProperty+" eq true"), "reader", "", 400)
	request("GET", meta+"("+routeTableID+")/Attributes?$filter="+url.QueryEscape(concurrencyProperty+" eq true"), "reader", "", 400)
	request("PATCH", meta+"("+routeTableID+")", "admin", `{"IsOptimisticConcurrencyEnabled":true}`, 405)
	concurrencyCapability(routeTableID, "admin", routeTableID, false)
	// Versioning remains opt-in and cannot be enabled through HTTP. A
	// registered route with a missing private version column/trigger fails closed.
	h, raw = request("GET", customRecordPath, "reader", "", 200)
	if h.Get("ETag") != "" || strings.Contains(raw, `"@odata.etag"`) {
		t.Fatal("non-versioned route emitted an ETag")
	}
	retrieveIfChanged := func(path, token, tag string, want int, prefer ...string) (http.Header, string) {
		t.Helper()
		return requestWithHeaders("GET", path, token, "", want, http.Header{"If-None-Match": {tag}}, prefer...)
	}
	retrieveIfChanged(customRecordPath, "reader", `W/"foreign"`, 501)
	retrieveIfChanged(customRecordPath, "reader", "null", 200)
	retrieveIfChanged(customRecordPath, "unknown", `W/"foreign"`, 403)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_record_routes SET emit_version=true WHERE table_id=$1`, routeTableID); err != nil {
		t.Fatal(err)
	}
	concurrencyCapability(routeTableID, "reader", routeTableID, false)
	request("GET", customRecordPath, "reader", "", 500)
	request("GET", customRecordPath, "unknown", "", 403)
	for _, relation := range []string{"fixture_records", "navigation_parents"} {
		// Identifiers come from the test's trusted fixture definitions.
		for _, q := range []string{
			"ALTER TABLE record_data." + relation + " ADD COLUMN _ldv_version uuid NOT NULL DEFAULT gen_random_uuid()",
			"CREATE TRIGGER ldv_version BEFORE INSERT OR UPDATE ON record_data." + relation + " FOR EACH ROW EXECUTE FUNCTION record_data.refresh_record_version()",
		} {
			if _, err := fixtures.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_record_routes SET emit_version=true WHERE table_id=$1`, navTableID); err != nil {
		t.Fatal(err)
	}
	concurrencyCapability("LogicalName='testcatalogroute'", "reader", routeTableID, true)
	concurrencyCapability(routeTableID, "admin", routeTableID, true)
	concurrencyCapability("LogicalName='navigation_parent'", "reader", navTableID, true)
	concurrencyCapability("LogicalName='account'", "reader", tableID, false)
	if ids := concurrencyCollection(true); !ids[routeTableID] || !ids[navTableID] || ids[tableID] || ids[customID] {
		t.Fatalf("filtered enabled capabilities: %v", ids)
	}
	if ids := concurrencyCollection(false); ids[routeTableID] || ids[navTableID] || !ids[tableID] || !ids[customID] {
		t.Fatalf("filtered disabled capabilities: %v", ids)
	}
	// No data privilege is implied by metadata discovery.
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation='read'`, role); err != nil {
		t.Fatal(err)
	}
	concurrencyCapability(routeTableID, "reader", routeTableID, true)
	request("GET", customRecordPath, "reader", "", 403)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,'fixture_records','read','global')`, role); err != nil {
		t.Fatal(err)
	}
	tagOf := func(body string) string {
		t.Helper()
		var row map[string]any
		if err := json.Unmarshal([]byte(body), &row); err != nil {
			t.Fatal(err)
		}
		tag, ok := row["@odata.etag"].(string)
		if !ok || !strings.HasPrefix(tag, `W/"`) || !strings.HasSuffix(tag, `"`) ||
			!guid.MatchString(strings.TrimSuffix(strings.TrimPrefix(tag, `W/"`), `"`)) || row["_ldv_version"] != nil {
			t.Fatalf("invalid versioned record: %s", body)
		}
		return tag
	}
	h, raw = request("GET", customRecordPath+"?$select=title,private", "reader", "", 200)
	oldTag := tagOf(raw)
	if h.Get("ETag") != oldTag || strings.Contains(raw, `"private":`) {
		t.Fatalf("versioned projection: %v %s", h, raw)
	}
	_, raw = request("GET", customRecordPath+"?$select=id", "reader", "", 200)
	if tagOf(raw) != oldTag {
		t.Fatal("version changed between projections")
	}
	publicProjection := customRecordPath + "?$select=title"
	h, raw = retrieveIfChanged(publicProjection, "reader", oldTag, 304)
	if raw != "" || h.Get("ETag") != oldTag || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("invalid not-modified response: %v %q", h, raw)
	}
	testPostgresReadBatch(t, ctx, srv, fixtures, customRecordPath, customCollection, oldTag, role)
	_, raw = retrieveIfChanged(publicProjection, "reader", `W/"foreign"`, 200)
	if tagOf(raw) != oldTag {
		t.Fatal("foreign version changed the current token")
	}
	retrieveIfChanged(publicProjection, "reader", "null", 200)
	retrieveIfChanged(publicProjection, "reader", oldTag, 200, `odata.include-annotations="*"`)
	retrieveIfChanged(publicProjection, "reader", oldTag, 200, "odata.maxpagesize=2", `ODATA.INCLUDE-ANNOTATIONS="*"`)
	retrieveIfChanged(publicProjection, "unknown", oldTag, 403)
	retrieveIfChanged(customRecordPath+"?$select=not_a_field", "reader", oldTag, 400)
	retrieveIfChanged(customCollection+"(00000000-0000-0000-0000-000000000000)", "admin", oldTag, 404)
	retrieveIfChanged(customCollection, "reader", oldTag, 501)
	retrieveIfChanged(navigationPath, "reader", oldTag, 501)
	for _, headers := range []http.Header{
		{"If-None-Match": {oldTag, oldTag}},
		{"If-None-Match": {oldTag + ", " + oldTag}},
		{"If-None-Match": {strings.TrimPrefix(oldTag, "W/")}},
		{"If-None-Match": {"*"}},
		{"If-None-Match": {oldTag}, "If-Match": {"*"}},
		{"If-None-Match": {oldTag}, "If-Modified-Since": {"Wed, 21 Oct 2015 07:28:00 GMT"}},
	} {
		requestWithHeaders("GET", publicProjection, "reader", "", 501, headers)
	}
	// A secured projection cannot be validated by the row version, even
	// while the caller has the field grant. A grant can change independently.
	protectedProjection := customRecordPath + "?$select=title,private"
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','private','read')`, role); err != nil {
		t.Fatal(err)
	}
	_, raw = retrieveIfChanged(protectedProjection, "reader", oldTag, 200)
	if tagOf(raw) != oldTag || !strings.Contains(raw, `"private":`) {
		t.Fatalf("granted projection was not returned: %s", raw)
	}
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='private' AND operation='read'`, role); err != nil {
		t.Fatal(err)
	}
	for _, projection := range []string{protectedProjection, customRecordPath} {
		_, raw = retrieveIfChanged(projection, "reader", oldTag, 200)
		if tagOf(raw) != oldTag || strings.Contains(raw, `"private":`) {
			t.Fatalf("revoked projection returned a protected field: %s", raw)
		}
	}
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation='read'`, role); err != nil {
		t.Fatal(err)
	}
	retrieveIfChanged(publicProjection, "reader", oldTag, 403)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,'fixture_records','read','global')`, role); err != nil {
		t.Fatal(err)
	}
	request("GET", customRecordPath+"?$select=_ldv_version", "admin", "", 400)
	patch(customRecordPath, "admin", `{"_ldv_version":"`+navRecordID+`"}`, 400)
	_, raw = request("GET", navigationPath, "reader", "", 200)
	parentTag := tagOf(raw)
	_, raw = request("GET", expandPath, "reader", "", 200)
	var versionedExpansion struct {
		Tag    string         `json:"@odata.etag"`
		Parent map[string]any `json:"parentAccount"`
	}
	if err := json.Unmarshal([]byte(raw), &versionedExpansion); err != nil || versionedExpansion.Tag != oldTag || versionedExpansion.Parent["@odata.etag"] != parentTag {
		t.Fatalf("expanded versions do not match their records: %s", raw)
	}
	retrieveIfChanged(expandPath, "reader", oldTag, 200)
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.navigation_parents SET title='Changed related row' WHERE id=$1`, navRecordID); err != nil {
		t.Fatal(err)
	}
	_, raw = retrieveIfChanged(expandPath, "reader", oldTag, 200)
	if err := json.Unmarshal([]byte(raw), &versionedExpansion); err != nil || versionedExpansion.Tag != oldTag ||
		versionedExpansion.Parent["title"] != "Changed related row" || versionedExpansion.Parent["@odata.etag"] == parentTag {
		t.Fatalf("expanded related update was not returned: %s", raw)
	}
	_, raw = request("GET", reversePath+"?$select=id&$filter="+url.QueryEscape("id eq "+routeRowID), "reader", "", 200)
	versionedRows, _ := readPage(raw)
	if len(versionedRows) != 1 || versionedRows[0]["@odata.etag"] != oldTag {
		t.Fatalf("reverse collection token: %s", raw)
	}
	// Changes from either the API or a migration/operator invalidate the
	// row token, even for a secured property omitted from this projection.
	patch(customRecordPath, "admin", `{"private":"changed by authorized writer"}`, 204)
	_, raw = request("GET", customRecordPath+"?$select=title,private", "reader", "", 200)
	newTag := tagOf(raw)
	if newTag == oldTag || strings.Contains(raw, "changed by authorized writer") {
		t.Fatalf("version did not rotate or write leaked: %s", raw)
	}
	_, raw = retrieveIfChanged(publicProjection, "reader", oldTag, 200)
	if tagOf(raw) != newTag || strings.Contains(raw, "changed by authorized writer") {
		t.Fatalf("stale conditional read did not return the current authorized projection: %s", raw)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.fixture_records SET title=title WHERE id=$1`, routeRowID); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", customRecordPath, "reader", "", 200)
	if tagOf(raw) == newTag {
		t.Fatal("database update did not rotate the row version")
	}
	// Stale and foreign opaque tags do not authorize a mutation. Verify
	// both the record values and the version stay unchanged on rejection.
	conditionalWrite := func(method, path, token, body, tag string, want int) {
		t.Helper()
		requestWithHeaders(method, path, token, body, want, http.Header{"If-Match": {tag}, "If-None-Match": {"null"}})
	}
	h, _ = request("POST", customCollection, "admin", `{"title":"Versioned insert"}`, 204)
	versionedURL := h.Get("OData-EntityId")
	_, raw = request("GET", versionedURL, "admin", "", 200)
	createdTag := tagOf(raw)
	conditionalWrite("PATCH", versionedURL, "unknown", `{"title":"denied"}`, createdTag, 403)
	conditionalWrite("DELETE", versionedURL, "unknown", "", createdTag, 403)
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation IN ('write','delete')`, role); err != nil {
		t.Fatal(err)
	}
	conditionalWrite("PATCH", versionedURL, "reader", `{"title":"denied"}`, createdTag, 403)
	conditionalWrite("DELETE", versionedURL, "reader", "", `W/"stale"`, 403)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,'fixture_records','write','global'),($1,'fixture_records','delete','global')`, role); err != nil {
		t.Fatal(err)
	}
	conditionalWrite("PATCH", versionedURL, "admin", `{"title":"foreign"}`, `W/"1"`, 412)
	conditionalWrite("PATCH", versionedURL, "admin", `{"title":"foreign"}`, `W/""`, 412)
	for _, headers := range []http.Header{
		{"If-Match": {createdTag, createdTag}},
		{"If-Match": {createdTag + ", " + createdTag}},
		{"If-Match": {strings.TrimPrefix(createdTag, "W/")}},
		{"If-Match": {createdTag}, "If-None-Match": {"*"}},
		{"If-Match": {createdTag}, "If-Unmodified-Since": {"Wed, 21 Oct 2015 07:28:00 GMT"}},
	} {
		requestWithHeaders("PATCH", versionedURL, "admin", `{"title":"invalid condition"}`, 501, headers)
		requestWithHeaders("DELETE", versionedURL, "admin", "", 501, headers)
	}
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='private' AND operation='write'`, role); err != nil {
		t.Fatal(err)
	}
	conditionalWrite("PATCH", versionedURL, "reader", `{"title":"denied","private":"denied"}`, createdTag, 403)
	conditionalWrite("PATCH", versionedURL, "reader", `{"private":"denied"}`, `W/"stale"`, 403)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','private','write')`, role); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", versionedURL, "admin", "", 200)
	if tagOf(raw) != createdTag || !strings.Contains(raw, "Versioned insert") {
		t.Fatalf("failed versioned write changed record: %s", raw)
	}
	// No implicit read requirement for a write-only caller.
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation='read'`, role); err != nil {
		t.Fatal(err)
	}
	conditionalWrite("PATCH", versionedURL, "reader", `{"title":"Authorized versioned write"}`, createdTag, 204)
	request("GET", versionedURL, "reader", "", 403)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,'fixture_records','read','global')`, role); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", versionedURL, "admin", "", 200)
	currentTag := tagOf(raw)
	if currentTag == createdTag || !strings.Contains(raw, "Authorized versioned write") {
		t.Fatalf("matching ETag did not update and rotate: %s", raw)
	}
	conditionalWrite("PATCH", versionedURL, "admin", `{"title":"stale"}`, createdTag, 412)
	conditionalWrite("DELETE", versionedURL, "admin", "", createdTag, 412)
	// Competing writes using the same token: exactly one wins, even
	// if the other request acquired an older repeatable-read snapshot.
	writeStart := make(chan struct{})
	writeResults := make(chan createAttempt, 2)
	for _, body := range []string{`{"title":"First contender"}`, `{"title":"Second contender"}`} {
		go func(body string) {
			<-writeStart
			req, err := http.NewRequestWithContext(ctx, "PATCH", srv.URL+versionedURL, strings.NewReader(body))
			if err != nil {
				writeResults <- createAttempt{err: err}
				return
			}
			req.Header.Set("Authorization", "Bearer admin")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("If-Match", currentTag)
			res, err := srv.Client().Do(req)
			if err != nil {
				writeResults <- createAttempt{err: err}
				return
			}
			res.Body.Close()
			writeResults <- createAttempt{status: res.StatusCode}
		}(body)
	}
	close(writeStart)
	writeStatuses := map[int]int{}
	for range 2 {
		got := <-writeResults
		if got.err != nil {
			t.Fatal(got.err)
		}
		writeStatuses[got.status]++
	}
	if writeStatuses[204] != 1 || writeStatuses[412] != 1 {
		t.Fatalf("expected one versioned update and one stale request: %v", writeStatuses)
	}
	_, raw = request("GET", versionedURL, "admin", "", 200)
	winnerTag := tagOf(raw)
	if winnerTag == currentTag || !strings.Contains(raw, "contender") {
		t.Fatalf("concurrent update result: %s", raw)
	}
	conditionalWrite("DELETE", versionedURL, "admin", "", currentTag, 412)
	conditionalWrite("DELETE", versionedURL, "admin", "", winnerTag, 204)
	conditionalWrite("PATCH", versionedURL, "admin", `{"title":"must not recreate"}`, winnerTag, 404)
	conditionalWrite("DELETE", versionedURL, "admin", "", winnerTag, 404)
	request("GET", versionedURL, "admin", "", 404)
	explicitKey := strings.TrimSuffix(strings.TrimPrefix(versionedURL, customCollection+"("), ")")
	request("POST", customCollection, "admin", `{"id":"`+explicitKey+`","title":"Recreated versioned row"}`, 204)
	_, raw = request("GET", versionedURL, "admin", "", 200)
	recreatedTag := tagOf(raw)
	if recreatedTag == winnerTag {
		t.Fatal("recreated record reused stale version")
	}
	conditionalWrite("DELETE", versionedURL, "admin", "", winnerTag, 412)
	conditionalWrite("PATCH", versionedURL, "admin", `{"title":"stale"}`, winnerTag, 412)
	conditionalWrite("DELETE", versionedURL, "admin", "", recreatedTag, 204)
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records DISABLE TRIGGER ldv_version`); err != nil {
		t.Fatal(err)
	}
	concurrencyCapability(routeTableID, "reader", routeTableID, false)
	if ids := concurrencyCollection(true); ids[routeTableID] || !ids[navTableID] {
		t.Fatalf("disabled trigger advertised a capability: %v", ids)
	}
	request("GET", customRecordPath, "admin", "", 500)
	patch(customRecordPath, "admin", `{"title":"invalid version configuration"}`, 500)
	conditionalWrite("PATCH", customRecordPath, "admin", `{"title":"invalid version configuration"}`, newTag, 500)
	conditionalWrite("DELETE", customRecordPath, "admin", "", newTag, 500)
	retrieveIfChanged(publicProjection, "admin", newTag, 500)
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records ENABLE TRIGGER ldv_version`); err != nil {
		t.Fatal(err)
	}
	concurrencyCapability(routeTableID, "reader", routeTableID, true)

	// Single-valued reference writes require an independent relationship
	// opt-in, ordinary source update permission, and both-end grants.
	refURL := navigationPath + "/$ref"
	refBody := func(targetID string) string {
		return `{"@odata.id":"` + srv.URL + base + "navigation_parents(" + targetID + `)"}`
	}
	refWrite := func(method, path, token, body string, want int) {
		t.Helper()
		_, response := requestWithHeaders(method, path, token, body, want, http.Header{"If-None-Match": {"null"}})
		if want == 204 && response != "" {
			t.Fatalf("reference write returned response data: %s", response)
		}
	}
	refValue := func(want *string) {
		t.Helper()
		var actual *string
		if err := fixtures.QueryRow(ctx, `SELECT parent_lookup::text FROM record_data.fixture_records WHERE id=$1`, routeRowID).Scan(&actual); err != nil {
			t.Fatal(err)
		}
		if (want == nil) != (actual == nil) || (want != nil && actual != nil && *want != *actual) {
			t.Fatalf("unexpected lookup: %v, want %v", actual, want)
		}
	}
	originalParent, replacementParent := navRecordID, emptyParentID
	// Declare physical keys on the target independently of the source.
	// Use escaped apostrophes, commas and an encoded # to exercise URI
	// decoding exactly once. Local # behavior is not differential parity.
	const targetSingleKey = "28596acc-1c8f-441f-b1e6-c90233888830"
	const targetCompositeKey = "28596acc-1c8f-441f-b1e6-c90233888831"
	const targetNumericKey = "28596acc-1c8f-441f-b1e6-c90233888832"
	const targetDecimalKey = "28596acc-1c8f-441f-b1e6-c90233888833"
	const targetTemporalKey = "28596acc-1c8f-441f-b1e6-c90233888834"
	for _, q := range []string{
		`ALTER TABLE record_data.navigation_parents ADD COLUMN integration_code text UNIQUE, ADD COLUMN integration_region text DEFAULT 'north', ADD COLUMN integration_number integer UNIQUE, ADD COLUMN integration_decimal numeric(22,10) UNIQUE, ADD COLUMN integration_instant timestamptz UNIQUE`,
		`ALTER TABLE record_data.navigation_parents ADD UNIQUE(integration_region,integration_code)`,
		`UPDATE record_data.navigation_parents SET integration_code='D''Angelo, north',integration_number=-5,integration_decimal=99999999999.0000000001,integration_instant='2026-10-25T02:30:00+02:00' WHERE id='` + originalParent + `'`,
		`UPDATE record_data.navigation_parents SET integration_code='E#2',integration_number=7,integration_decimal=99999999999.0000000002,integration_instant='2026-10-25T02:30:00+01:00' WHERE id='` + replacementParent + `'`,
		`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type)
		 SELECT gen_random_uuid(),'` + navTableID + `',col,col,typ FROM (VALUES ('integration_code','String'),('integration_region','String'),('integration_number','Integer'),('integration_decimal','Decimal')) v(col,typ)`,
		`INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type,datetime_behavior,datetime_format)
        VALUES(gen_random_uuid(),'` + navTableID + `','integration_instant','IntegrationInstant','DateTime','UserLocal','DateAndTime')`,
		`INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot) VALUES
         ('` + targetSingleKey + `','` + navTableID + `','target_code','TargetCode',1),
		 ('` + targetCompositeKey + `','` + navTableID + `','target_pair','TargetPair',2),
		 ('` + targetNumericKey + `','` + navTableID + `','target_number','TargetNumber',3),
        ('` + targetDecimalKey + `','` + navTableID + `','target_decimal','TargetDecimal',4),
        ('` + targetTemporalKey + `','` + navTableID + `','target_instant','TargetInstant',5)`,
		`INSERT INTO catalog_entity_key_attributes SELECT '` + targetTemporalKey + `',table_id,id,1 FROM catalog_attributes WHERE table_id='` + navTableID + `' AND logical_name='integration_instant'`,
		`INSERT INTO catalog_entity_key_attributes SELECT '` + targetDecimalKey + `',table_id,id,1 FROM catalog_attributes WHERE table_id='` + navTableID + `' AND logical_name='integration_decimal'`,
		`INSERT INTO catalog_entity_key_attributes SELECT '` + targetNumericKey + `',table_id,id,1 FROM catalog_attributes WHERE table_id='` + navTableID + `' AND logical_name='integration_number'`,
		`INSERT INTO catalog_entity_key_attributes SELECT '` + targetSingleKey + `',table_id,id,1 FROM catalog_attributes WHERE table_id='` + navTableID + `' AND logical_name='integration_code'`,
		`INSERT INTO catalog_entity_key_attributes SELECT '` + targetCompositeKey + `',table_id,id,CASE logical_name WHEN 'integration_region' THEN 1 ELSE 2 END FROM catalog_attributes WHERE table_id='` + navTableID + `' AND logical_name IN ('integration_code','integration_region')`,
	} {
		if _, err := fixtures.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if _, err := fixtures.Exec(ctx, `DELETE FROM catalog_entity_keys WHERE id=ANY($1::uuid[])`, []string{targetSingleKey, targetCompositeKey, targetNumericKey, targetDecimalKey, targetTemporalKey}); err != nil {
			t.Error(err)
		}
	})
	originalTargetAlias := "navigation_parents(integration_code=" + url.PathEscape("'D''Angelo, north'") + ")"
	replacementTargetAlias := "navigation_parents(integration_code='E%232')"
	replacementTargetComposite := "navigation_parents(integration_region='north',integration_code='E%232')"
	missingTargetAlias := "navigation_parents(integration_code='missing')"
	aliasRefBody := func(path string) string { return `{"@odata.id":"` + srv.URL + base + path + `"}` }
	refWrite("PUT", refURL, "admin", aliasRefBody(replacementTargetAlias), 404)
	refWrite("PUT", refURL, "admin", refBody(replacementParent), 404)
	refWrite("DELETE", refURL, "admin", "", 404)
	refValue(&originalParent)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET allow_reference_write=true WHERE id=$1`, navRelationshipID); err != nil {
		t.Fatal(err)
	}
	request("GET", refURL, "admin", "", 405)
	request("POST", refURL, "admin", refBody(replacementParent), 404)
	refWrite("DELETE", reversePath+"/$ref", "admin", "", 404)
	refWrite("PUT", refURL, "unknown", refBody(replacementParent), 403)
	refWrite("PUT", refURL, "reader", refBody(replacementParent), 403)
	refWrite("DELETE", refURL, "reader", "", 403)
	for _, grant := range []string{
		`INSERT INTO role_grants VALUES ($1,'fixture_records','append','basic')`,
		`UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity='fixture_records' AND operation='append'`,
		`INSERT INTO role_grants VALUES ($1,'navigation_parents','appendto','global')`,
	} {
		if _, err := fixtures.Exec(ctx, grant, role); err != nil {
			t.Fatal(err)
		}
		refWrite("PUT", refURL, "reader", refBody(replacementParent), 403)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','parent_lookup','write')`, role); err != nil {
		t.Fatal(err)
	}
	for _, revoked := range []struct{ entity, operation string }{
		{"fixture_records", "read"}, {"fixture_records", "write"},
		{"fixture_records", "append"}, {"navigation_parents", "read"}, {"navigation_parents", "appendto"},
	} {
		if _, err := fixtures.Exec(ctx, `DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation=$3`, role, revoked.entity, revoked.operation); err != nil {
			t.Fatal(err)
		}
		refWrite("PUT", refURL, "reader", aliasRefBody(replacementTargetAlias), 403)
		refWrite("PUT", refURL, "reader", aliasRefBody(missingTargetAlias), 403)
		refWrite("PUT", refURL, "reader", refBody(replacementParent), 403)
		refWrite("DELETE", refURL, "reader", "", 403)
		if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,$2,$3,'global')`, role, revoked.entity, revoked.operation); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='parent_lookup' AND operation='read'`, role); err != nil {
		t.Fatal(err)
	}
	refWrite("PUT", refURL, "reader", refBody(replacementParent), 403)
	refWrite("DELETE", refURL, "reader", "", 403)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','parent_lookup','read')`, role); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`{}`, `{"@odata.id":null}`, `{"@odata.id":123}`,
		`{"@odata.id":"` + base + "navigation_parents(" + replacementParent + `)"}`,
		`{"@odata.id":"https://example.invalid` + base + "navigation_parents(" + replacementParent + `)"}`,
		`{"@odata.id":"` + srv.URL + base + "navigation_parents(" + replacementParent + `)?$select=id"}`,
		`{"@odata.id":"` + srv.URL + base + "fixture_records(" + routeRowID + `)"}`,
		`{"@odata.id":"` + srv.URL + base + "navigation_parents(" + replacementParent + `)/$ref"}`,
		strings.TrimSuffix(refBody(replacementParent), "}") + `,"@odata.id":"duplicate"}`,
		strings.TrimSuffix(refBody(replacementParent), "}") + `,"extra":true}`,
		refBody(replacementParent) + `{}`,
	} {
		refWrite("PUT", refURL, "admin", bad, 400)
	}
	refWrite("PUT", refURL, "admin", refBody("00000000-0000-0000-0000-000000000000"), 404)
	refWrite("PUT", strings.Replace(refURL, routeRowID, "00000000-0000-0000-0000-000000000000", 1), "admin", refBody(replacementParent), 404)
	refWrite("DELETE", refURL, "admin", refBody(replacementParent), 400)
	refWrite("PUT", refURL+"?$select=id", "admin", refBody(replacementParent), 400)
	requestWithHeaders("PUT", refURL, "admin", refBody(replacementParent), 501, http.Header{"If-Match": {"*"}})
	patch(customRecordPath, "admin", `{"parent_lookup":"`+replacementParent+`"}`, 400)
	refValue(&originalParent)
	// Rejected alternate targets do not mutate a reference. In particular
	// a relative @odata.id, raw fragment and double-escaped input are invalid.
	for _, path := range []string{
		"navigation_parents(integration_code='E#2')",
		"navigation_parents(integration_code='E%25232')",
		"navigation_parents(integration_code='x%2Fy')",
		"navigation_parents(integration_code='E%232',integration_code='E%232')",
		"navigation_parents(integration_region='north')",
		"navigation_parents(id='" + replacementParent + "')",
		"fixture_records(title='anything')",
		"navigation_parents(integration_code='E%232')?$select=id",
	} {
		refWrite("PUT", refURL, "admin", aliasRefBody(path), 400)
	}
	refWrite("PUT", refURL, "admin", aliasRefBody(missingTargetAlias), 404)
	refWrite("PUT", refURL, "admin", `{"@odata.id":"`+base+replacementTargetAlias+`"}`, 400)
	refWrite("PUT", refURL, "admin", `{"@odata.id":"https://example.invalid`+base+replacementTargetAlias+`"}`, 400)
	refWrite("POST", refURL, "admin", aliasRefBody(replacementTargetAlias), 404)
	refValue(&originalParent)
	// Catalog key is mandatory; physical uniqueness alone does not suffice.
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.navigation_parents DROP CONSTRAINT navigation_parents_integration_code_key`); err != nil {
		t.Fatal(err)
	}
	refWrite("PUT", refURL, "reader", aliasRefBody(replacementTargetAlias), 500)
	refWrite("PUT", refURL, "reader", aliasRefBody(replacementTargetComposite), 204)
	refValue(&replacementParent)
	// Changing the target alias does not rewrite the child's stored GUID
	// and the old URI must no longer resolve in later transactions.
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.navigation_parents SET integration_code='renamed' WHERE id=$1`, replacementParent); err != nil {
		t.Fatal(err)
	}
	refWrite("PUT", refURL, "reader", aliasRefBody(replacementTargetComposite), 404)
	refValue(&replacementParent)
	refWrite("PUT", refURL, "reader", aliasRefBody("navigation_parents(integration_region='north',integration_code='renamed')"), 204)
	refValue(&replacementParent)
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.navigation_parents SET integration_code='E#2' WHERE id=$1`, replacementParent); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.navigation_parents ADD UNIQUE(integration_code)`); err != nil {
		t.Fatal(err)
	}
	refWrite("PUT", refURL, "reader", aliasRefBody("navigation_parents(integration_number=7)"), 204)
	refValue(&replacementParent)
	refWrite("PUT", refURL, "reader", aliasRefBody("navigation_parents(integration_number='7')"), 400)
	refValue(&replacementParent)
	refWrite("PUT", refURL, "reader", aliasRefBody("navigation_parents(integration_number=8)"), 404)
	refValue(&replacementParent)
	refWrite("PUT", refURL, "reader", aliasRefBody("navigation_parents(integration_number=-5)"), 204)
	refValue(&originalParent)
	request("GET", base+"navigation_parents(integration_number=-5)?$select=title", "reader", "", 200)
	refWrite("PUT", refURL, "reader", aliasRefBody("navigation_parents(integration_decimal=99999999999.0000000002)"), 204)
	refValue(&replacementParent)
	refWrite("PUT", refURL, "reader", aliasRefBody("navigation_parents(integration_decimal=99999999999.0000000003)"), 404)
	refValue(&replacementParent)
	refWrite("PUT", refURL, "reader", aliasRefBody("navigation_parents(integration_decimal=99999999999.0000000001)"), 204)
	refValue(&originalParent)
	refWrite("PUT", refURL, "reader", aliasRefBody("navigation_parents(integration_instant=2026-10-25T02:30:00%2B01:00)"), 204)
	refValue(&replacementParent)
	refWrite("PUT", refURL, "reader", aliasRefBody("navigation_parents(integration_instant=2026-10-25T02:30:00Z)"), 404)
	refValue(&replacementParent)
	refWrite("PUT", refURL, "reader", aliasRefBody("navigation_parents(integration_instant=2026-10-25T00:30:00Z)"), 204)
	refValue(&originalParent)
	// The source update flag and validated physical FK are separate gates.
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_record_routes SET allow_update=false WHERE table_id=$1`, routeTableID); err != nil {
		t.Fatal(err)
	}
	refWrite("PUT", refURL, "admin", refBody(replacementParent), 404)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_record_routes SET allow_update=true WHERE table_id=$1`, routeTableID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records DROP CONSTRAINT fixture_records_parent_lookup_fkey`); err != nil {
		t.Fatal(err)
	}
	refWrite("PUT", refURL, "admin", refBody(replacementParent), 500)
	refWrite("DELETE", refURL, "admin", "", 500)
	refValue(&originalParent)
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records ADD FOREIGN KEY(parent_lookup) REFERENCES record_data.navigation_parents(id)`); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", customRecordPath, "admin", "", 200)
	beforeRefTag := tagOf(raw)
	refWrite("PUT", refURL, "reader", refBody(replacementParent), 204)
	refValue(&replacementParent)
	_, raw = request("GET", navigationPath, "reader", "", 200)
	if !strings.Contains(raw, replacementParent) {
		t.Fatalf("associated target not navigable: %s", raw)
	}
	_, raw = request("GET", customRecordPath, "admin", "", 200)
	if tagOf(raw) == beforeRefTag {
		t.Fatal("reference write did not rotate version")
	}
	refWrite("DELETE", refURL, "reader", "", 204)
	refValue(nil)
	request("GET", navigationPath, "reader", "", 204)
	request("GET", base+"navigation_parents("+replacementParent+")", "reader", "", 200)
	request("GET", base+"navigation_parents("+originalParent+")", "reader", "", 200)
	refWrite("PUT", refURL, "admin", refBody(originalParent), 204)
	refValue(&originalParent)

	// PATCH bindings share the exact reference-write path, but combine
	// all lookup and scalar changes into one atomic row mutation.
	bindHeaders := http.Header{"If-Match": {"*"}, "If-None-Match": {"null"}}
	bind := func(token, body string, want int) {
		t.Helper()
		requestWithHeaders("PATCH", customRecordPath, token, body, want, bindHeaders)
	}
	binding := func(nav, target string) string {
		return `"` + nav + `@odata.bind":"` + target + `"`
	}
	targetKey := func(id string) string { return "navigation_parents(" + id + ")" }
	type bindingState struct{ title, parent, alternate, version string }
	bindingRead := func() bindingState {
		t.Helper()
		var state bindingState
		if err := fixtures.QueryRow(ctx, `SELECT title,COALESCE(parent_lookup::text,''),COALESCE(alternate_lookup::text,''),_ldv_version::text FROM record_data.fixture_records WHERE id=$1`, routeRowID).Scan(&state.title, &state.parent, &state.alternate, &state.version); err != nil {
			t.Fatal(err)
		}
		return state
	}
	// A separate migration-defined alias addresses the existing source.
	// Test scalar+lookup mutations through the alternate-key route as
	// well as the original GUID path, using the same transaction gates.
	const bindAliasID = "28596acc-1c8f-441f-b1e6-c90233888826"
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records ADD COLUMN integration_alias text UNIQUE`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.fixture_records SET integration_alias='binding-source' WHERE id=$1`, routeRowID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO catalog_attributes(id,table_id,logical_name,schema_name,attribute_type)
        VALUES(gen_random_uuid(),$1,'integration_alias','IntegrationAlias','String')`, routeTableID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO catalog_entity_keys(id,table_id,logical_name,schema_name,slot)
        VALUES($1,$2,'binding_source','BindingSource',1)`, bindAliasID, routeTableID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := fixtures.Exec(ctx, `DELETE FROM catalog_entity_keys WHERE id=$1`, bindAliasID); err != nil {
			t.Error(err)
		}
	})
	if _, err := fixtures.Exec(ctx, `INSERT INTO catalog_entity_key_attributes SELECT $1,table_id,id,1 FROM catalog_attributes
        WHERE table_id=$2 AND logical_name='integration_alias'`, bindAliasID, routeTableID); err != nil {
		t.Fatal(err)
	}
	bindingAlias := customCollection + "(integration_alias='binding-source')"
	bindingAliasMissing := customCollection + "(integration_alias='missing')"
	initialBinding := bindingRead()
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET allow_reference_write=true WHERE id=$1`, alternateRelID); err != nil {
		t.Fatal(err)
	}
	newBinding := `{` + binding("parentAccount", "/"+replacementTargetComposite) + `,` + binding("alternateAccount", srv.URL+base+replacementTargetAlias) + `,"title":"Atomic binding"}`
	// A valid first reference and scalar field cannot mask a denied second
	// reference, nor may a missing first target reveal existence before
	// all other lookup permissions are checked.
	bind("reader", newBinding, 403)
	requestWithHeaders("PATCH", bindingAlias, "reader", newBinding, 403, bindHeaders)
	requestWithHeaders("PATCH", bindingAliasMissing, "reader", newBinding, 403, bindHeaders)
	if bindingRead() != initialBinding {
		t.Fatal("denied binding changed record")
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','alternate_lookup','write')`, role); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='parent_lookup' AND operation='write'`, role); err != nil {
		t.Fatal(err)
	}
	missingTarget := "00000000-0000-0000-0000-000000000000"
	bind("reader", `{`+binding("alternateAccount", missingTargetAlias)+`,`+binding("parentAccount", replacementTargetComposite)+`,"title":"Denied"}`, 403)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','parent_lookup','write')`, role); err != nil {
		t.Fatal(err)
	}
	bind("reader", `{`+binding("alternateAccount", targetKey(replacementParent))+`,`+binding("parentAccount", targetKey(missingTarget))+`,"title":"Missing target"}`, 404)
	bind("admin", `{`+binding("parentAccount", targetKey(replacementParent))+`,"id":"`+replacementParent+`"}`, 400)
	bind("admin", `{`+binding("parentAccount", targetKey(replacementParent))+`,"parent_lookup":null}`, 400)
	for _, body := range []string{
		`{"parentAccount@odata.bind":[]}`,
		`{` + binding("parentAccount", targetKey(replacementParent)) + `,` + binding("parentAccount", targetKey(originalParent)) + `}`,
		`{` + binding("parentAccount", targetKey(replacementParent)) + `,"parentAccount":null}`,
		`{` + binding("parentAccount", "https://example.invalid"+base+targetKey(replacementParent)) + `}`,
		`{` + binding("parentAccount", targetKey(replacementParent)+"?$select=id") + `}`,
		`{` + binding("parentAccount", "fixture_records("+routeRowID+")") + `}`,
		`{` + binding("parentAccount", "//example.invalid"+base+replacementTargetAlias) + `}`,
		`{` + binding("parentAccount", replacementTargetAlias+"?$select=id") + `}`,
		`{` + binding("parentAccount", "navigation_parents(integration_code='E#2')") + `}`,
		`{` + binding("parentAccount", "navigation_parents(integration_code='E%25232')") + `}`,
		`{` + binding("parentAccount", "navigation_parents(integration_code='x%2fy')") + `}`,
	} {
		bind("admin", body, 400)
	}
	bind("admin", `{`+binding("notANavigation", targetKey(replacementParent))+`}`, 404)
	request("PATCH", customRecordPath, "admin", newBinding, 404) // create binding opt-in disabled
	request("POST", customCollection, "admin", newBinding, 404)
	requestWithHeaders("PATCH", strings.Replace(customRecordPath, routeRowID, missingTarget, 1), "admin", newBinding, 404, bindHeaders)
	if bindingRead() != initialBinding {
		t.Fatal("failed bindings changed fields, relationship or version")
	}
	requestWithHeaders("PATCH", bindingAliasMissing, "reader", newBinding, 404, bindHeaders)
	requestWithHeaders("PATCH", bindingAlias, "reader", `{`+binding("alternateAccount", targetKey(replacementParent))+`,`+binding("parentAccount", targetKey(missingTarget))+`,"title":"Missing target"}`, 404, bindHeaders)
	if bindingRead() != initialBinding {
		t.Fatal("failed alternate source binding mutated data")
	}
	aliasHeader, _ := requestWithHeaders("PATCH", bindingAlias, "reader", newBinding, 204, bindHeaders)
	if aliasHeader.Get("OData-EntityId") != customRecordPath {
		t.Fatal("incorrect alternate binding response identity")
	}
	afterBinding := bindingRead()
	if afterBinding.parent != replacementParent || afterBinding.alternate != replacementParent ||
		afterBinding.title != "Atomic binding" || afterBinding.version == initialBinding.version {
		t.Fatalf("atomic binding failed: %+v", afterBinding)
	}
	// Concrete If-Match protects the entire mutation, and all accepted
	// binding URL forms are resolved to local table identities.
	restoreTarget := `{` + binding("parentAccount", "navigation_parents(integration_number=-5)") + `,` + binding("alternateAccount", base+originalTargetAlias) + `}`
	requestWithHeaders("PATCH", bindingAlias, "admin", restoreTarget, 412, http.Header{"If-Match": {weakRecordETag(initialBinding.version)}})
	if bindingRead() != afterBinding {
		t.Fatal("stale conditional binding changed source")
	}
	requestWithHeaders("PATCH", customRecordPath, "admin", restoreTarget, 204, http.Header{"If-Match": {weakRecordETag(afterBinding.version)}})
	finalBinding := bindingRead()
	if finalBinding.parent != originalParent || finalBinding.alternate != originalParent ||
		finalBinding.title != afterBinding.title || finalBinding.version == afterBinding.version {
		t.Fatalf("conditional binding failed: %+v", finalBinding)
	}
	// Both Microsoft-documented clearing forms share the lookup grants
	// and the source ETag, including when mixed with structural updates.
	clearBody := `{"parentAccount":null,"alternateAccount@odata.bind":null,"title":"Cleared both lookups"}`
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='parent_lookup' AND operation='write'`, role); err != nil {
		t.Fatal(err)
	}
	bind("reader", clearBody, 403)
	bind("reader", `{"parentAccount@odata.bind":null}`, 403)
	if bindingRead() != finalBinding {
		t.Fatal("denied clearing altered record")
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','parent_lookup','write')`, role); err != nil {
		t.Fatal(err)
	}
	requestWithHeaders("PATCH", customRecordPath, "admin", clearBody, 412, http.Header{"If-Match": {weakRecordETag(initialBinding.version)}})
	bind("admin", `{"parentAccount":null,"parentAccount@odata.bind":null}`, 400)
	bind("admin", `{"parent_lookup":null}`, 400)
	bind("admin", `{"parentAccount":"not a null reference"}`, 400)
	bind("admin", `{"unknownNavigation":null}`, 400)
	request("PATCH", customRecordPath, "admin", clearBody, 400)
	request("POST", customCollection, "admin", clearBody, 400)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET allow_reference_write=false WHERE id=$1`, navRelationshipID); err != nil {
		t.Fatal(err)
	}
	bind("admin", clearBody, 404)
	bind("admin", `{"parentAccount@odata.bind":null}`, 404)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET allow_reference_write=true WHERE id=$1`, navRelationshipID); err != nil {
		t.Fatal(err)
	}
	// Database nullability is still authoritative, with no partial commit.
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records ADD CONSTRAINT ref_test_required CHECK (id<>'`+routeRowID+`' OR parent_lookup IS NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	bind("admin", clearBody, 400)
	if bindingRead() != finalBinding {
		t.Fatal("failed clearing modified scalar or reference state")
	}
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records DROP CONSTRAINT ref_test_required`); err != nil {
		t.Fatal(err)
	}
	h, raw = requestWithHeaders("PATCH", customRecordPath, "reader", clearBody, 204, http.Header{"If-Match": {weakRecordETag(finalBinding.version)}, "If-None-Match": {"null"}})
	if h.Get("OData-EntityId") != customRecordPath || raw != "" {
		t.Fatalf("invalid successful update response: %v %q", h, raw)
	}
	cleared := bindingRead()
	if cleared.parent != "" || cleared.alternate != "" || cleared.title != "Cleared both lookups" ||
		cleared.version == finalBinding.version {
		t.Fatalf("atomic disassociation did not clear both lookups: %+v", cleared)
	}
	request("GET", navigationPath, "reader", "", 204)
	request("GET", customRecordPath+"/alternateAccount", "reader", "", 204)
	request("GET", base+"navigation_parents("+originalParent+")", "reader", "", 200)
	bind("reader", restoreTarget, 204)
	// Lowercase names are not guessed by the transport: the catalog
	// distinguishes a structural null from a navigation null.
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET referencing_navigation='parent_account' WHERE id=$1`, navRelationshipID); err != nil {
		t.Fatal(err)
	}
	bind("reader", `{"parent_account":null,"external_id":null}`, 204)
	if state := bindingRead(); state.parent != "" || state.alternate != originalParent {
		t.Fatalf("lowercase navigation was not cleared: %+v", state)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET referencing_navigation='parentAccount' WHERE id=$1`, navRelationshipID); err != nil {
		t.Fatal(err)
	}
	bind("reader", restoreTarget, 204)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET referencing_navigation='external_id' WHERE id=$1`, navRelationshipID); err != nil {
		t.Fatal(err)
	}
	// A catalog scalar collision must never be interpreted as a reference.
	bind("admin", `{"external_id@odata.bind":null}`, 404)
	bind("reader", `{"external_id":null}`, 204)
	refValue(&originalParent)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET referencing_navigation='parentAccount' WHERE id=$1`, navRelationshipID); err != nil {
		t.Fatal(err)
	}
	beforeLimit := bindingRead()
	tooMany := []string{`"parentAccount":null`}
	for n := range records.MaxReferenceChanges {
		tooMany = append(tooMany, binding("notNavigation"+strconv.Itoa(n), targetKey(originalParent)))
	}
	bind("admin", "{"+strings.Join(tooMany, ",")+"}", 400)
	if bindingRead() != beforeLimit {
		t.Fatal("reference-count limit modified the source")
	}

	// Creation has its own relationship opt-in and field operation. An
	// existing row must not change on POST conflict or create-only PATCH.
	const boundID = "8ad59315-2e81-45fa-9731-832838dc060c"
	const conditionalBoundID = "8ad59315-2e81-45fa-9731-832838dc060d"
	boundURL := customCollection + "(" + boundID + ")"
	conditionalBoundURL := customCollection + "(" + conditionalBoundID + ")"
	withID := func(body, key string) string { return strings.TrimSuffix(body, "}") + `,"id":"` + key + `"}` }
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_attributes SET allow_custom_create=true WHERE table_id=$1 AND logical_name='integration_alias'`, routeTableID); err != nil {
		t.Fatal(err)
	}
	createBinding := func(token, body string, want int) {
		t.Helper()
		request("POST", customCollection, token, withID(body, boundID), want)
		conditionalPatch(conditionalBoundURL, token, body, want)
		conditionalPatch(bindingAliasMissing, token, body, want)
	}
	createBinding("admin", newBinding, 404)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET allow_reference_create=true WHERE id=ANY($1::uuid[])`, []string{navRelationshipID, alternateRelID}); err != nil {
		t.Fatal(err)
	}
	createBinding("reader", newBinding, 403)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','parent_lookup','create'),($1,'fixture_records','alternate_lookup','create')`, role); err != nil {
		t.Fatal(err)
	}
	for _, revoked := range []struct{ entity, operation string }{
		{"fixture_records", "create"}, {"fixture_records", "read"}, {"fixture_records", "append"},
		{"navigation_parents", "read"}, {"navigation_parents", "appendto"},
	} {
		if _, err := fixtures.Exec(ctx, `DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation=$3`, role, revoked.entity, revoked.operation); err != nil {
			t.Fatal(err)
		}
		createBinding("reader", newBinding, 403)
		if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,$2,$3,'global')`, role, revoked.entity, revoked.operation); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='parent_lookup' AND operation='create'`, role); err != nil {
		t.Fatal(err)
	}
	createBinding("reader", `{`+binding("alternateAccount", missingTargetAlias)+`,`+binding("parentAccount", replacementTargetComposite)+`}`, 403)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','parent_lookup','create')`, role); err != nil {
		t.Fatal(err)
	}
	createBinding("reader", `{`+binding("alternateAccount", missingTargetAlias)+`,`+binding("parentAccount", replacementTargetComposite)+`}`, 404)
	for _, bad := range []string{
		`{"parentAccount@odata.bind":null}`, `{"parentAccount":null}`, `{"parentAccount@odata.bind":[]}`,
		`{` + binding("parentAccount", "https://example.invalid"+base+targetKey(replacementParent)) + `}`,
		`{` + binding("parentAccount", targetKey(replacementParent)) + `,"parent_lookup":null}`,
	} {
		createBinding("admin", bad, 400)
	}
	request("GET", boundURL, "admin", "", 404)
	request("GET", conditionalBoundURL, "admin", "", 404)
	// A binding on create never needs the source write grant or reference
	// update opt-in; those are independent capabilities.
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation='write'`, role); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field IN ('parent_lookup','alternate_lookup') AND operation='write'`, role); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET allow_reference_write=false WHERE id=ANY($1::uuid[])`, []string{navRelationshipID, alternateRelID}); err != nil {
		t.Fatal(err)
	}
	h, raw = request("POST", customCollection, "reader", withID(newBinding, boundID), 204)
	if h.Get("OData-EntityId") != boundURL || raw != "" {
		t.Fatalf("created bound row response: %v %q", h, raw)
	}
	conditionalPatch(conditionalBoundURL, "reader", newBinding, 204)
	altCreated, raw := requestWithHeaders("PATCH", bindingAliasMissing, "reader", newBinding, 204, http.Header{"If-None-Match": {"*"}})
	altCreatedURL := altCreated.Get("OData-EntityId")
	altCreatedID := strings.TrimSuffix(strings.TrimPrefix(altCreatedURL, customCollection+"("), ")")
	if !guid.MatchString(altCreatedID) || raw != "" || altCreatedID == routeRowID {
		t.Fatalf("conditional alternate reference creation: %v %s", altCreated, raw)
	}
	conditionalPatch(bindingAliasMissing, "reader", restoreTarget, 412)
	conditionalPatch(bindingAlias, "reader", newBinding, 412)
	request("POST", customCollection, "reader", withID(restoreTarget, boundID), 409)
	conditionalPatch(conditionalBoundURL, "reader", restoreTarget, 412)
	for _, key := range []string{boundID, conditionalBoundID, altCreatedID} {
		var actual bindingState
		if err := fixtures.QueryRow(ctx, `SELECT title,parent_lookup::text,alternate_lookup::text,_ldv_version::text FROM record_data.fixture_records WHERE id=$1`, key).Scan(&actual.title, &actual.parent, &actual.alternate, &actual.version); err != nil {
			t.Fatal(err)
		}
		if actual.title != "Atomic binding" || actual.parent != replacementParent || actual.alternate != replacementParent || actual.version == "" {
			t.Fatalf("created binding mismatch: %+v", actual)
		}
		request("GET", customCollection+"("+key+")/parentAccount", "reader", "", 200)
		request("DELETE", customCollection+"("+key+")", "admin", "", 204)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,'fixture_records','write','global')`, role); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','parent_lookup','write'),($1,'fixture_records','alternate_lookup','write')`, role); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET allow_reference_write=true WHERE id=ANY($1::uuid[])`, []string{navRelationshipID, alternateRelID}); err != nil {
		t.Fatal(err)
	}

	// Unconditional binding upserts require both relationship and table
	// operation opt-ins and both field permissions before either row lookup.
	beforeUpsertBinding := bindingRead()
	bindingUpsert := func(token, body string, want int) {
		t.Helper()
		upsert(customRecordPath, token, body, want, nil)
		upsert(boundURL, token, body, want, http.Header{"If-None-Match": {"null"}})
		altUpsert(bindingAlias, token, body, want, nil)
		altUpsert(bindingAliasMissing, token, body, want, http.Header{"If-None-Match": {"null"}})
	}
	for _, flag := range []string{"allow_reference_create", "allow_reference_write"} {
		if _, err := fixtures.Exec(ctx, "UPDATE catalog_one_to_many_relationships SET "+flag+"=false WHERE id=$1", navRelationshipID); err != nil {
			t.Fatal(err)
		}
		bindingUpsert("admin", newBinding, 404)
		if _, err := fixtures.Exec(ctx, "UPDATE catalog_one_to_many_relationships SET "+flag+"=true WHERE id=$1", navRelationshipID); err != nil {
			t.Fatal(err)
		}
	}
	for _, revoked := range []struct{ entity, operation string }{
		{"fixture_records", "create"}, {"fixture_records", "write"},
		{"fixture_records", "read"}, {"fixture_records", "append"},
		{"navigation_parents", "read"}, {"navigation_parents", "appendto"},
	} {
		if _, err := fixtures.Exec(ctx, `DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation=$3`, role, revoked.entity, revoked.operation); err != nil {
			t.Fatal(err)
		}
		bindingUpsert("reader", newBinding, 403)
		if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,$2,$3,'global')`, role, revoked.entity, revoked.operation); err != nil {
			t.Fatal(err)
		}
	}
	missingBinding := `{` + binding("alternateAccount", missingTargetAlias) + `,` + binding("parentAccount", replacementTargetAlias) + `,"title":"Must not change"}`
	for _, op := range []string{"create", "write", "read"} {
		if _, err := fixtures.Exec(ctx, `DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='parent_lookup' AND operation=$2`, role, op); err != nil {
			t.Fatal(err)
		}
		bindingUpsert("reader", newBinding, 403)
		bindingUpsert("reader", missingBinding, 403)
		if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','parent_lookup',$2)`, role, op); err != nil {
			t.Fatal(err)
		}
	}
	bindingUpsert("reader", missingBinding, 404)
	for _, bad := range []string{
		`{"parentAccount@odata.bind":null}`, `{"parentAccount":null}`, `{"parentAccount@odata.bind":[]}`,
		`{` + binding("parentAccount", "https://example.invalid"+base+targetKey(replacementParent)) + `}`,
		`{` + binding("parentAccount", targetKey(replacementParent)) + `,"id":"` + boundID + `"}`,
		`{` + binding("parentAccount", targetKey(replacementParent)) + `,"parent_lookup":null}`,
	} {
		bindingUpsert("admin", bad, 400)
	}
	request("GET", boundURL, "admin", "", 404)
	if bindingRead() != beforeUpsertBinding {
		t.Fatal("failed upsert changed existing record")
	}
	upsert(boundURL, "reader", newBinding, 204, nil)
	boundState := func(key string) bindingState {
		t.Helper()
		var actual bindingState
		if err := fixtures.QueryRow(ctx, `SELECT title,parent_lookup::text,alternate_lookup::text,_ldv_version::text FROM record_data.fixture_records WHERE id=$1`, key).Scan(&actual.title, &actual.parent, &actual.alternate, &actual.version); err != nil {
			t.Fatal(err)
		}
		return actual
	}
	firstBound := boundState(boundID)
	if firstBound.title != "Atomic binding" || firstBound.parent != replacementParent || firstBound.alternate != replacementParent || firstBound.version == "" {
		t.Fatalf("insert upsert mismatch: %+v", firstBound)
	}
	upsert(boundURL, "reader", restoreTarget, 204, http.Header{"If-None-Match": {"null"}})
	nextBound := boundState(boundID)
	if nextBound.title != firstBound.title || nextBound.parent != originalParent || nextBound.alternate != originalParent || nextBound.version == firstBound.version {
		t.Fatalf("update upsert mismatch: %+v", nextBound)
	}
	request("DELETE", boundURL, "admin", "", 204)

	// A migration-defined alternate alias uses the same reference policy
	// on both insert and update branches, preserving GUID and atomicity.
	request("GET", bindingAliasMissing, "admin", "", 404)
	aliasCreatedID := altUpsert(bindingAliasMissing, "reader", newBinding, 204, nil)
	aliasBefore := boundState(aliasCreatedID)
	if aliasBefore.title != "Atomic binding" || aliasBefore.parent != replacementParent || aliasBefore.alternate != replacementParent || aliasBefore.version == "" {
		t.Fatalf("alternate binding insert: %+v", aliasBefore)
	}
	if altUpsert(bindingAliasMissing, "reader", restoreTarget, 204, http.Header{"If-None-Match": {"null"}}) != aliasCreatedID {
		t.Fatal("alternate binding upsert changed identity")
	}
	aliasAfter := boundState(aliasCreatedID)
	if aliasAfter.title != aliasBefore.title || aliasAfter.parent != originalParent || aliasAfter.alternate != originalParent || aliasAfter.version == aliasBefore.version {
		t.Fatalf("alternate binding update: %+v", aliasAfter)
	}
	request("DELETE", customCollection+"("+aliasCreatedID+")", "admin", "", 204)
	// Competing upserts of the same absent key must commit complete
	// reference/scalar tuples, never a mixture of the two requests.
	bindingStart := make(chan struct{})
	bindingResults := make(chan createAttempt, 2)
	for _, target := range []string{originalParent, replacementParent} {
		go func(target string) {
			<-bindingStart
			body := `{"title":"` + target + `",` + binding("parentAccount", targetKey(target)) + `,` + binding("alternateAccount", targetKey(target)) + `}`
			req, err := http.NewRequestWithContext(ctx, "PATCH", srv.URL+conditionalBoundURL, strings.NewReader(body))
			if err != nil {
				bindingResults <- createAttempt{err: err}
				return
			}
			req.Header.Set("Authorization", "Bearer reader")
			req.Header.Set("Content-Type", "application/json")
			res, err := srv.Client().Do(req)
			if err != nil {
				bindingResults <- createAttempt{err: err}
				return
			}
			res.Body.Close()
			bindingResults <- createAttempt{status: res.StatusCode, header: res.Header.Get("OData-EntityId")}
		}(target)
	}
	close(bindingStart)
	for range 2 {
		if got := <-bindingResults; got.err != nil || got.status != 204 || got.header != conditionalBoundURL {
			t.Fatalf("concurrent binding upsert: %+v", got)
		}
	}
	winnerBinding := boundState(conditionalBoundID)
	if (winnerBinding.title != originalParent && winnerBinding.title != replacementParent) || winnerBinding.parent != winnerBinding.title || winnerBinding.alternate != winnerBinding.title {
		t.Fatalf("mixed concurrent upsert: %+v", winnerBinding)
	}
	request("DELETE", conditionalBoundURL, "admin", "", 204)

	// Standalone single-valued reference mutations resolve alternate
	// source and target addresses in the existing authorized update.
	sourceRef := strings.Replace(refURL, customRecordPath, bindingAlias, 1)
	missingSourceRef := strings.Replace(refURL, customRecordPath, bindingAliasMissing, 1)
	refWrite("PUT", missingSourceRef, "reader", aliasRefBody(replacementTargetComposite), 404)
	refWrite("PUT", sourceRef, "unknown", aliasRefBody(replacementTargetComposite), 403)
	for _, op := range []string{"read", "write", "append"} {
		if _, err := fixtures.Exec(ctx, `DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation=$2`, role, op); err != nil {
			t.Fatal(err)
		}
		refWrite("PUT", missingSourceRef, "reader", aliasRefBody(replacementTargetComposite), 403)
		refWrite("DELETE", sourceRef, "reader", "", 403)
		if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,'fixture_records',$2,'global')`, role, op); err != nil {
			t.Fatal(err)
		}
	}
	refWrite("PUT", sourceRef, "reader", aliasRefBody(missingTargetAlias), 404)
	refValue(&originalParent)
	refWrite("PUT", sourceRef, "reader", aliasRefBody(replacementTargetComposite), 204)
	refValue(&replacementParent)
	refWrite("DELETE", sourceRef, "reader", "", 204)
	refValue(nil)
	request("GET", bindingAlias+"/parentAccount", "reader", "", 204)
	request("GET", bindingAlias+"/parentAccount?$select=nonexistent", "reader", "", 400)
	_, nullAlias := request("GET", bindingAlias+"?$expand=parentAccount", "reader", "", 200)
	if !strings.Contains(nullAlias, `"parentAccount":null`) {
		t.Fatalf("null alternate expansion: %s", nullAlias)
	}
	request("GET", bindingAlias+"?$expand="+url.QueryEscape("parentAccount($select=nonexistent)"), "reader", "", 400)
	refWrite("PUT", sourceRef, "reader", aliasRefBody(originalTargetAlias), 204)
	refValue(&originalParent)
	requestWithHeaders("DELETE", sourceRef, "reader", "", 501, http.Header{"If-Match": {"*"}})

	// Reverse collection mutations are explicitly enabled separately and
	// resolve to the same child foreign-key mutation as the forward path.
	childRefBody := `{"@odata.id":"` + srv.URL + customRecordPath + `"}`
	reverseRef := reversePath + "/$ref"
	childRemoval := reversePath + "(" + routeRowID + ")/$ref"
	otherReverse := strings.Replace(reversePath, originalParent, replacementParent, 1)
	otherRemoval := otherReverse + "(" + routeRowID + ")/$ref"
	reverseAlias := strings.Replace(reversePath, base+targetKey(originalParent), base+originalTargetAlias, 1)
	otherReverseAlias := strings.Replace(otherReverse, base+targetKey(replacementParent), base+replacementTargetComposite, 1)
	missingReverseAlias := strings.Replace(reversePath, base+targetKey(originalParent), base+missingTargetAlias, 1)
	relativeChildKey := "(integration_alias='binding-source')"
	aliasChildRemoval := reverseAlias + relativeChildKey + "/$ref"
	otherAliasChildRemoval := otherReverseAlias + relativeChildKey + "/$ref"
	queryRemoval := func(path string) string { return path + "/$ref?$id=" + url.QueryEscape(srv.URL+customRecordPath) }
	childAliasBody := `{"@odata.id":"` + srv.URL + bindingAlias + `"}`
	missingChildAliasBody := `{"@odata.id":"` + srv.URL + bindingAliasMissing + `"}`
	aliasRemoval := func(path, target string) string {
		return path + "/$ref?$id=" + url.QueryEscape(srv.URL+target)
	}
	reverseBefore := bindingRead()
	refWrite("POST", reverseRef, "admin", childRefBody, 404)
	refWrite("POST", reverseRef, "admin", childAliasBody, 404)
	refWrite("DELETE", childRemoval, "admin", "", 404)
	refWrite("POST", reverseAlias+"/$ref", "admin", childAliasBody, 404)
	refWrite("DELETE", aliasChildRemoval, "admin", "", 404)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_one_to_many_relationships SET allow_reverse_reference_write=true WHERE id=$1`, navRelationshipID); err != nil {
		t.Fatal(err)
	}
	for _, revoked := range []struct{ entity, operation string }{
		{"fixture_records", "read"}, {"fixture_records", "write"}, {"fixture_records", "append"},
		{"navigation_parents", "read"}, {"navigation_parents", "appendto"},
	} {
		if _, err := fixtures.Exec(ctx, `DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation=$3`, role, revoked.entity, revoked.operation); err != nil {
			t.Fatal(err)
		}
		refWrite("POST", otherReverse+"/$ref", "reader", childRefBody, 403)
		refWrite("DELETE", childRemoval, "reader", "", 403)
		refWrite("DELETE", queryRemoval(reversePath), "reader", "", 403)
		refWrite("POST", otherReverse+"/$ref", "reader", missingChildAliasBody, 403)
		refWrite("DELETE", aliasRemoval(reversePath, bindingAlias), "reader", "", 403)
		refWrite("POST", missingReverseAlias+"/$ref", "reader", childAliasBody, 403)
		refWrite("DELETE", aliasChildRemoval, "reader", "", 403)
		if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,$2,$3,'global')`, role, revoked.entity, revoked.operation); err != nil {
			t.Fatal(err)
		}
	}
	for _, op := range []string{"read", "write"} {
		if _, err := fixtures.Exec(ctx, `DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='parent_lookup' AND operation=$2`, role, op); err != nil {
			t.Fatal(err)
		}
		refWrite("POST", otherReverse+"/$ref", "reader", childRefBody, 403)
		refWrite("DELETE", childRemoval, "reader", "", 403)
		refWrite("POST", otherReverse+"/$ref", "reader", childAliasBody, 403)
		if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','parent_lookup',$2)`, role, op); err != nil {
			t.Fatal(err)
		}
	}
	refWrite("POST", reverseRef, "admin", refBody(replacementParent), 400) // wrong child table
	refWrite("POST", reverseRef, "admin", aliasRefBody(originalTargetAlias), 400)
	refWrite("POST", reverseRef, "admin", missingChildAliasBody, 404)
	refWrite("POST", reverseRef, "admin", aliasRefBody("fixture_records(title='anything')"), 400)
	refWrite("DELETE", aliasRemoval(otherReverse, bindingAlias), "admin", "", 404)
	refWrite("DELETE", aliasRemoval(reversePath, bindingAliasMissing), "admin", "", 404)
	refWrite("DELETE", otherAliasChildRemoval, "reader", "", 404)
	refWrite("DELETE", reverseAlias+"(integration_alias='missing')/$ref", "reader", "", 404)
	refWrite("POST", missingReverseAlias+"/$ref", "reader", childAliasBody, 404)
	refWrite("DELETE", aliasChildRemoval+"?$id="+url.QueryEscape(srv.URL+bindingAlias), "reader", "", 400)
	refWrite("POST", aliasChildRemoval, "reader", childAliasBody, 400)
	refWrite("PUT", aliasChildRemoval, "reader", childAliasBody, 400)
	refWrite("DELETE", reverseAlias+"(title='not-a-key')/$ref", "reader", "", 400)
	refWrite("POST", reverseRef, "admin", `{"@odata.id":"https://example.invalid`+customRecordPath+`"}`, 400)
	refWrite("POST", reverseRef, "admin", `{"@odata.id":"`+srv.URL+strings.Replace(customRecordPath, routeRowID, missingTarget, 1)+`"}`, 404)
	refWrite("POST", strings.Replace(reverseRef, originalParent, missingTarget, 1), "admin", childRefBody, 404)
	refWrite("DELETE", otherRemoval, "admin", "", 404) // wrong parent
	refWrite("DELETE", queryRemoval(otherReverse), "admin", "", 404)
	refWrite("DELETE", reverseRef, "admin", "", 404) // never clear collection
	refWrite("DELETE", childRemoval+"?$id="+url.QueryEscape(srv.URL+customRecordPath), "admin", "", 400)
	refWrite("DELETE", queryRemoval(reversePath)+"&$id="+url.QueryEscape(srv.URL+customRecordPath), "admin", "", 400)
	refWrite("DELETE", reverseRef+"?$id="+url.QueryEscape("https://example.invalid"+customRecordPath), "admin", "", 400)
	refWrite("DELETE", reverseRef+"?$id="+url.QueryEscape(srv.URL+base+targetKey(replacementParent)), "admin", "", 400)
	requestWithHeaders("POST", reverseRef, "admin", childRefBody, 501, http.Header{"If-Match": {"*"}})
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_record_routes SET allow_update=false WHERE table_id=$1`, routeTableID); err != nil {
		t.Fatal(err)
	}
	refWrite("POST", otherReverse+"/$ref", "admin", childRefBody, 404)
	refWrite("DELETE", childRemoval, "admin", "", 404)
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_record_routes SET allow_update=true WHERE table_id=$1`, routeTableID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records ADD CONSTRAINT reverse_test_required CHECK (id<>'`+routeRowID+`' OR parent_lookup IS NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	refWrite("DELETE", childRemoval, "admin", "", 400)
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records DROP CONSTRAINT reverse_test_required`); err != nil {
		t.Fatal(err)
	}
	if bindingRead() != reverseBefore {
		t.Fatal("failed reverse mutations changed child")
	}
	refWrite("POST", otherReverse+"/$ref", "reader", childAliasBody, 204)
	reparented := bindingRead()
	if reparented.parent != replacementParent || reparented.alternate != reverseBefore.alternate || reparented.title != reverseBefore.title || reparented.version == reverseBefore.version {
		t.Fatalf("reverse association not atomic: %+v", reparented)
	}
	refWrite("DELETE", childRemoval, "reader", "", 404)
	refValue(&replacementParent)
	refWrite("DELETE", aliasRemoval(otherReverse, bindingAlias), "reader", "", 204)
	refValue(nil)
	refWrite("DELETE", aliasRemoval(otherReverse, bindingAlias), "reader", "", 404)
	refWrite("DELETE", otherRemoval, "reader", "", 404)
	request("GET", customRecordPath, "reader", "", 200)
	request("GET", base+targetKey(replacementParent), "reader", "", 200)
	refWrite("POST", reverseRef, "reader", childRefBody, 204)
	refValue(&originalParent)
	refWrite("DELETE", childRemoval, "reader", "", 204)
	refValue(nil)
	refWrite("POST", reverseAlias+"/$ref", "reader", childAliasBody, 204)
	refValue(&originalParent)
	refWrite("DELETE", aliasChildRemoval, "reader", "", 204)
	refValue(nil)
	refWrite("DELETE", aliasChildRemoval, "reader", "", 404)
	refWrite("POST", reverseAlias+"/$ref", "reader", childRefBody, 204)
	refValue(&originalParent)
	refWrite("DELETE", reverseAlias+"("+routeRowID+")/$ref", "reader", "", 204)
	refValue(nil)
	refWrite("POST", reverseRef, "reader", childAliasBody, 204)
	refValue(&originalParent)

	// N:N record navigation is independent from metadata discovery. The
	// operator's private bridge has two validated UUID foreign keys and is
	// never exposed as a public record source by the relationship.
	const navManyID = "28596acc-1c8f-441f-b1e6-c90233888915"
	if _, err := fixtures.Exec(ctx, `CREATE TABLE record_data.fixture_intersect(
		child_id uuid NOT NULL REFERENCES record_data.fixture_records(id),
		parent_id uuid NOT NULL REFERENCES record_data.navigation_parents(id))`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO record_data.fixture_intersect VALUES ($1,$2),($1,$3),($4,$2),($1,$2)`, routeRowID, navRecordID, emptyParentID, sortKeyPrefix+"3"); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO catalog_many_to_many_relationships VALUES ($1,'Fixture_NavigationMany',$2,$3,'child_id','parent_id','manyParents','manyChildren','fixture_intersect',false,false)`, navManyID, routeTableID, navTableID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := fixtures.Exec(ctx, `DELETE FROM catalog_many_to_many_relationships WHERE id=$1`, navManyID); err != nil {
			t.Error(err)
		}
		if _, err := fixtures.Exec(ctx, `DROP TABLE record_data.fixture_intersect`); err != nil {
			t.Error(err)
		}
	})
	manyParents := customRecordPath + "/manyParents"
	manyChildren := base + targetKey(navRecordID) + "/manyChildren"
	manyOtherChildren := base + targetKey(emptyParentID) + "/manyChildren"
	manyExpand := customRecordPath + "?$expand=" + url.QueryEscape("manyParents($select=title,private;$orderby=title asc)")
	request("GET", manyParents, "admin", "", 404)
	_, raw = request("GET", base+"$metadata", "reader", "", 200)
	if strings.Contains(raw, `Name="manyParents"`) {
		t.Fatal("disabled N:N advertised")
	}
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_many_to_many_relationships SET allow_record_navigation=true WHERE id=$1`, navManyID); err != nil {
		t.Fatal(err)
	}
	_, raw = request("GET", base+"$metadata", "reader", "", 200)
	for _, want := range []string{`Name="manyParents" Type="Collection(Microsoft.Dynamics.CRM.navigation_parent)"`, `Path="manyParents" Target="navigation_parents"`, `Name="manyChildren" Type="Collection(Microsoft.Dynamics.CRM.testcatalogroute)"`, `Path="manyChildren" Target="fixture_records"`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("N:N CSDL missing %s", want)
		}
	}
	if strings.Contains(raw, `Name="fixture_intersect"`) {
		t.Fatal("private bridge advertised")
	}
	request("GET", base+"fixture_intersect", "admin", "", 404)
	request("GET", manyParents, "unknown", "", 403)
	_, raw = request("GET", manyParents+"?$select=title,private&$orderby=id%20asc", "reader", "", 200)
	parents, _ := readPage(raw)
	if len(parents) != 2 || strings.Contains(raw, "Protected target data") {
		t.Fatalf("N:N duplicates or field data: %s", raw)
	}
	_, raw = request("GET", manyParents+"?$select=private", "admin", "", 200)
	if !strings.Contains(raw, "Protected target data") {
		t.Fatal("admin projection missing")
	}
	_, raw = request("GET", manyChildren+"?$select=id", "reader", "", 200)
	children, _ := readPage(raw)
	if len(children) != 2 {
		t.Fatalf("N:N reverse result %s", raw)
	}
	_, raw = request("GET", manyOtherChildren+"?$select=id", "reader", "", 200)
	children, _ = readPage(raw)
	if len(children) != 1 || children[0]["id"] != routeRowID {
		t.Fatalf("N:N association scope: %s", raw)
	}
	_, raw = request("GET", manyChildren+"/$count", "reader", "", 200)
	if raw != "2" {
		t.Fatalf("N:N count: %s", raw)
	}
	_, raw = request("GET", manyChildren+"/$count?$filter="+url.QueryEscape("id eq "+routeRowID), "reader", "", 200)
	if raw != "1" {
		t.Fatalf("N:N filtered count: %s", raw)
	}
	request("GET", manyParents+"?$filter="+url.QueryEscape("private eq 'Protected target data'"), "reader", "", 403)
	request("GET", manyParents+"?$orderby=private", "reader", "", 403)
	_, raw = request("GET", manyExpand, "reader", "", 200, "odata.maxpagesize=1")
	var manyExpanded struct {
		Parents []map[string]any `json:"manyParents"`
		Next    string           `json:"manyParents@odata.nextLink"`
	}
	if err := json.Unmarshal([]byte(raw), &manyExpanded); err != nil || len(manyExpanded.Parents) != 1 || !strings.HasPrefix(manyExpanded.Next, manyParents+"?") || strings.Contains(raw, "Protected target data") {
		t.Fatalf("N:N expansion: %s", raw)
	}
	_, raw = request("GET", manyExpanded.Next, "reader", "", 200)
	parents, manyNext := readPage(raw)
	if len(parents) != 1 || parents[0]["id"] == manyExpanded.Parents[0]["id"] || manyNext != "" {
		t.Fatalf("N:N continuation failed: %s", raw)
	}
	request("GET", strings.Replace(manyExpanded.Next, routeRowID, sortKeyPrefix+"3", 1), "reader", "", 400)
	_, raw = request("GET", customCollection+"("+sortKeyPrefix+"2)/manyParents", "reader", "", 200)
	parents, _ = readPage(raw)
	if len(parents) != 0 {
		t.Fatalf("N:N empty association: %s", raw)
	}
	request("GET", strings.Replace(manyParents, routeRowID, missingTarget, 1), "reader", "", 404)
	for _, entity := range []string{"fixture_records", "navigation_parents"} {
		if _, err := fixtures.Exec(ctx, `DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='read'`, role, entity); err != nil {
			t.Fatal(err)
		}
		request("GET", manyParents, "reader", "", 403)
		request("GET", manyChildren, "reader", "", 403)
		request("GET", manyExpanded.Next, "reader", "", 403)
		request("GET", manyExpand, "reader", "", 403)
		request("GET", strings.Replace(manyParents, routeRowID, missingTarget, 1), "reader", "", 403)
		if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,$2,'read','global')`, role, entity); err != nil {
			t.Fatal(err)
		}
	}
	// A colliding navigation (including across relationship kinds) is not
	// an alias for whichever relationship happens to be read first.
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_many_to_many_relationships SET entity1_navigation='parentAccount' WHERE id=$1`, navManyID); err != nil {
		t.Fatal(err)
	}
	request("GET", navigationPath, "admin", "", 404)
	_, raw = request("GET", base+"$metadata", "reader", "", 200)
	if strings.Contains(raw, `Name="parentAccount"`) {
		t.Fatal("ambiguous navigation advertised")
	}
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_many_to_many_relationships SET entity1_navigation='manyParents' WHERE id=$1`, navManyID); err != nil {
		t.Fatal(err)
	}
	// A relation that is already registered as a direct record route must
	// not be reinterpreted as a private bridge.
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_many_to_many_relationships SET intersect_entity_name='fixture_records' WHERE id=$1`, navManyID); err != nil {
		t.Fatal(err)
	}
	request("GET", manyParents, "admin", "", 404)
	_, raw = request("GET", base+"$metadata", "reader", "", 200)
	if strings.Contains(raw, `Name="manyParents"`) {
		t.Fatal("direct record relation advertised as bridge")
	}
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_many_to_many_relationships SET intersect_entity_name='fixture_intersect' WHERE id=$1`, navManyID); err != nil {
		t.Fatal(err)
	}
	// A catalog name cannot substitute for either validated FK.
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_intersect DROP CONSTRAINT fixture_intersect_parent_id_fkey`); err != nil {
		t.Fatal(err)
	}
	request("GET", manyParents, "admin", "", 500)
	request("GET", manyChildren, "admin", "", 500)
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_intersect ADD FOREIGN KEY(parent_id) REFERENCES record_data.navigation_parents(id)`); err != nil {
		t.Fatal(err)
	}
	request("POST", manyParents+"/$ref", "admin", refBody(replacementParent), 404)
	request("DELETE", manyParents+"("+replacementParent+")/$ref", "admin", "", 404)
	patch(customRecordPath, "admin", `{"manyParents@odata.bind":"`+targetKey(replacementParent)+`"}`, 404)
	var edgeCount int
	if err := fixtures.QueryRow(ctx, `SELECT count(*) FROM record_data.fixture_intersect`).Scan(&edgeCount); err != nil || edgeCount != 4 {
		t.Fatalf("read-only bridge changed: %d %v", edgeCount, err)
	}
	request("GET", manyParents, "reader", "", 200)

	// Mutation has a separate migration opt-in and stricter physical
	// bridge requirements. Existing duplicates remain untouched on failure.
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_many_to_many_relationships SET allow_record_navigation=false,allow_reference_write=true WHERE id=$1`, navManyID); err == nil {
		t.Fatal("enabled N:N writes without navigation")
	}
	if _, err := fixtures.Exec(ctx, `UPDATE catalog_many_to_many_relationships SET allow_reference_write=true WHERE id=$1`, navManyID); err != nil {
		t.Fatal(err)
	}
	refWrite("POST", manyParents+"/$ref", "admin", refBody(navRecordID), 500)
	refWrite("DELETE", manyParents+"("+navRecordID+")/$ref", "admin", "", 500)
	if err := fixtures.QueryRow(ctx, `SELECT count(*) FROM record_data.fixture_intersect`).Scan(&edgeCount); err != nil || edgeCount != 4 {
		t.Fatalf("invalid bridge changed: %d %v", edgeCount, err)
	}
	if _, err := fixtures.Exec(ctx, `DELETE FROM record_data.fixture_intersect WHERE ctid IN (
        SELECT ctid FROM record_data.fixture_intersect WHERE child_id=$1 AND parent_id=$2 LIMIT 1
    )`, routeRowID, navRecordID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_intersect ADD UNIQUE(parent_id,child_id)`); err != nil {
		t.Fatal(err)
	}

	newChildID := sortKeyPrefix + "2"
	newChildPath := customCollection + "(" + newChildID + ")"
	newParents := newChildPath + "/manyParents"
	newChildBody := `{"@odata.id":"` + srv.URL + newChildPath + `"}`
	newChildRemoval := manyChildren + "(" + newChildID + ")/$ref"
	newParentRemoval := newParents + "(" + navRecordID + ")/$ref"
	parentQueryRemoval := newParents + "/$ref?$id=" + url.QueryEscape(srv.URL+base+targetKey(navRecordID))
	countEdges := func(want int) {
		t.Helper()
		var actual int
		if err := fixtures.QueryRow(ctx, `SELECT count(*) FROM record_data.fixture_intersect`).Scan(&actual); err != nil || actual != want {
			t.Fatalf("edge count: %d, want %d: %v", actual, want, err)
		}
	}
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.fixture_records SET integration_alias='many-child' WHERE id=$1`, newChildID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.navigation_parents SET integration_code='many#parent' WHERE id=$1`, navRecordID); err != nil {
		t.Fatal(err)
	}
	manyChildAlias := customCollection + "(integration_alias='many-child')"
	manyChildAliasBody := `{"@odata.id":"` + srv.URL + manyChildAlias + `"}`
	manyParentAlias := "navigation_parents(integration_code='many%23parent',integration_region='north')"
	manyParentAliasBody := aliasRefBody(manyParentAlias)
	aliasNewParents := manyChildAlias + "/manyParents"
	aliasManyChildren := base + manyParentAlias + "/manyChildren"
	aliasParentRemoval := aliasNewParents + "(integration_code='many%23parent',integration_region='north')/$ref"
	aliasManyChildRemoval := aliasManyChildren + "(integration_alias='many-child')/$ref"
	_, beforeChild := request("GET", newChildPath, "admin", "", 200)
	_, beforeParent := request("GET", base+targetKey(navRecordID), "admin", "", 200)
	refWrite("POST", newParents+"/$ref", "reader", refBody(navRecordID), 403)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,'navigation_parents','write','global'),
        ($1,'navigation_parents','append','global'),($1,'fixture_records','appendto','global')`, role); err != nil {
		t.Fatal(err)
	}
	for _, revoked := range []struct{ entity, operation string }{
		{"fixture_records", "read"}, {"navigation_parents", "read"},
		{"fixture_records", "write"}, {"navigation_parents", "write"},
		{"fixture_records", "append"}, {"navigation_parents", "append"},
		{"fixture_records", "appendto"}, {"navigation_parents", "appendto"},
	} {
		if _, err := fixtures.Exec(ctx, `UPDATE role_grants SET depth='basic' WHERE role_id=$1 AND entity=$2 AND operation=$3`, role, revoked.entity, revoked.operation); err != nil {
			t.Fatal(err)
		}
		// Append To is directional; every other grant is symmetric.
		if revoked.operation != "appendto" || revoked.entity == "fixture_records" {
			refWrite("POST", newParents+"/$ref", "reader", refBody(navRecordID), 403)
			refWrite("DELETE", manyParents+"("+navRecordID+")/$ref", "reader", "", 403)
			refWrite("POST", newParents+"/$ref", "reader", refBody(missingTarget), 403)
			refWrite("POST", newParents+"/$ref", "reader", aliasRefBody(missingTargetAlias), 403)
			refWrite("DELETE", aliasRemoval(newParents, base+manyParentAlias), "reader", "", 403)
			refWrite("DELETE", aliasParentRemoval, "reader", "", 403)
			refWrite("POST", bindingAliasMissing+"/manyParents/$ref", "reader", manyParentAliasBody, 403)
		}
		if revoked.operation != "appendto" || revoked.entity == "navigation_parents" {
			refWrite("POST", manyChildren+"/$ref", "reader", newChildBody, 403)
			refWrite("DELETE", manyChildren+"("+routeRowID+")/$ref", "reader", "", 403)
			refWrite("POST", manyChildren+"/$ref", "reader", manyChildAliasBody, 403)
			refWrite("DELETE", aliasManyChildRemoval, "reader", "", 403)
		}
		countEdges(3)
		if _, err := fixtures.Exec(ctx, `UPDATE role_grants SET depth='global' WHERE role_id=$1 AND entity=$2 AND operation=$3`, role, revoked.entity, revoked.operation); err != nil {
			t.Fatal(err)
		}
	}
	refWrite("POST", newParents+"/$ref", "reader", childRefBody, 400)
	refWrite("POST", newParents+"/$ref", "reader", `{"@odata.id":"https://example.invalid`+base+targetKey(navRecordID)+`"}`, 400)
	refWrite("POST", newParents+"/$ref", "reader", refBody(missingTarget), 404)
	refWrite("POST", strings.Replace(newParents, newChildID, missingTarget, 1)+"/$ref", "reader", refBody(navRecordID), 404)
	refWrite("DELETE", newParentRemoval, "reader", "", 404)
	refWrite("POST", newParents+"/$ref", "reader", aliasRefBody(missingTargetAlias), 404)
	refWrite("POST", newParents+"/$ref", "reader", manyChildAliasBody, 400)
	refWrite("POST", newParents+"/$ref", "reader", aliasRefBody("navigation_parents(integration_region='north')"), 400)
	refWrite("DELETE", aliasRemoval(newParents, base+manyParentAlias), "reader", "", 404)
	refWrite("POST", bindingAliasMissing+"/manyParents/$ref", "reader", manyParentAliasBody, 404)
	refWrite("DELETE", aliasParentRemoval, "reader", "", 404)
	refWrite("DELETE", aliasManyChildRemoval, "reader", "", 404)
	countEdges(3)
	testPostgresReferenceChangesets(t, ctx, srv, fixtures, role, routeTableID,
		newParents+"/$ref", refBody(navRecordID),
		base+targetKey(replacementParent)+"/manyChildren/$ref", newChildBody,
		newParentRemoval, base+targetKey(replacementParent)+"/manyChildren("+newChildID+")/$ref",
		refBody(missingTarget), countEdges)
	// Concurrent opposite-direction additions of the same pair are
	// idempotent and cannot create duplicate edges.
	edgeStart := make(chan struct{})
	edgeResults := make(chan createAttempt, 2)
	for _, attempt := range []struct{ path, body string }{
		{aliasNewParents + "/$ref", manyParentAliasBody},
		{aliasManyChildren + "/$ref", manyChildAliasBody},
	} {
		go func() {
			<-edgeStart
			req, err := http.NewRequestWithContext(ctx, "POST", srv.URL+attempt.path, strings.NewReader(attempt.body))
			if err != nil {
				edgeResults <- createAttempt{err: err}
				return
			}
			req.Header.Set("Authorization", "Bearer reader")
			req.Header.Set("Content-Type", "application/json")
			res, err := srv.Client().Do(req)
			if err != nil {
				edgeResults <- createAttempt{err: err}
				return
			}
			res.Body.Close()
			edgeResults <- createAttempt{status: res.StatusCode}
		}()
	}
	close(edgeStart)
	for range 2 {
		if got := <-edgeResults; got.err != nil || got.status != 204 {
			t.Fatalf("concurrent many-to-many association: %+v", got)
		}
	}
	countEdges(4)
	_, raw = request("GET", newParents+"/$count", "reader", "", 200)
	if raw != "1" {
		t.Fatalf("new edge missing: %s", raw)
	}
	refWrite("DELETE", aliasRemoval(manyChildren, manyChildAlias), "reader", "", 204)
	countEdges(3)
	refWrite("POST", manyChildren+"/$ref", "reader", manyChildAliasBody, 204)
	countEdges(4)
	refWrite("DELETE", newParents+"("+replacementParent+")/$ref", "reader", "", 404)
	countEdges(4)
	refWrite("DELETE", aliasRemoval(newParents, base+manyParentAlias), "reader", "", 204)
	countEdges(3)
	refWrite("DELETE", parentQueryRemoval, "reader", "", 404)
	// The original GUID query and keyed removal routes remain supported.
	refWrite("POST", newParents+"/$ref", "reader", refBody(navRecordID), 204)
	refWrite("DELETE", parentQueryRemoval, "reader", "", 204)
	refWrite("POST", manyChildren+"/$ref", "reader", newChildBody, 204)
	refWrite("DELETE", newChildRemoval, "reader", "", 204)
	countEdges(3)
	refWrite("POST", aliasNewParents+"/$ref", "reader", refBody(navRecordID), 204)
	refWrite("DELETE", aliasManyChildRemoval, "reader", "", 204)
	refWrite("POST", aliasManyChildren+"/$ref", "reader", manyChildAliasBody, 204)
	refWrite("DELETE", aliasParentRemoval, "reader", "", 204)
	countEdges(3)
	numericParentAlias := "navigation_parents(integration_number=-5)"
	refWrite("POST", aliasNewParents+"/$ref", "reader", aliasRefBody(numericParentAlias), 204)
	countEdges(4)
	refWrite("DELETE", base+numericParentAlias+"/manyChildren(integration_alias='many-child')/$ref", "reader", "", 204)
	countEdges(3)
	refWrite("POST", base+numericParentAlias+"/manyChildren/$ref", "reader", manyChildAliasBody, 204)
	countEdges(4)
	refWrite("DELETE", aliasNewParents+"(integration_number=-5)/$ref", "reader", "", 204)
	countEdges(3)
	_, afterChild := request("GET", newChildPath, "admin", "", 200)
	_, afterParent := request("GET", base+targetKey(navRecordID), "admin", "", 200)
	if beforeChild != afterChild || beforeParent != afterParent {
		t.Fatal("N:N mutation changed an endpoint record or ETag")
	}
	refValue(&originalParent)
	patch(customRecordPath, "admin", `{"manyParents@odata.bind":"`+targetKey(replacementParent)+`"}`, 404)
	request("POST", base+"fixture_intersect", "admin", `{"child_id":"`+newChildID+`","parent_id":"`+navRecordID+`"}`, 404)
	countEdges(3)

	// Alternate source navigation uses the same target projection and
	// relationship predicate. Paging follows canonical GUID paths, not
	// a mutable integration alias, and each page rechecks permissions.
	aliasLookup := bindingAlias + "/parentAccount"
	aliasReverse := base + manyParentAlias + "/fixtureChildren"
	missingAliasReverse := base + missingTargetAlias + "/fixtureChildren"
	aliasManyParents := bindingAlias + "/manyParents"
	_, guidLookupResult := request("GET", navigationPath+"?$select=title,private", "reader", "", 200)
	_, aliasLookupResult := request("GET", aliasLookup+"?$select=title,private", "reader", "", 200)
	if guidLookupResult != aliasLookupResult || strings.Contains(aliasLookupResult, "Protected target data") {
		t.Fatalf("alternate lookup projection: %s", aliasLookupResult)
	}
	request("GET", bindingAliasMissing+"/parentAccount", "reader", "", 404)
	request("GET", aliasLookup+"/$count", "reader", "", 400)
	request("GET", aliasLookup+"?$orderby=title", "reader", "", 400)
	request("GET", aliasLookup+"?$select=missing", "reader", "", 400)
	request("PATCH", aliasLookup, "admin", `{}`, 405)
	request("GET", missingAliasReverse, "reader", "", 404)
	request("GET", missingAliasReverse+"/$count", "reader", "", 404)
	request("GET", base+"navigation_parents(integration_region='north')/fixtureChildren", "reader", "", 400)
	for _, collection := range []struct{ guid, alias string }{
		{reversePath, aliasReverse}, {manyParents, aliasManyParents}, {manyChildren, aliasManyChildren},
		{reversePath, base + numericParentAlias + "/fixtureChildren"}, {manyChildren, base + numericParentAlias + "/manyChildren"},
	} {
		_, guidCount := request("GET", collection.guid+"/$count", "reader", "", 200)
		_, aliasCount := request("GET", collection.alias+"/$count", "reader", "", 200)
		if guidCount != aliasCount {
			t.Fatalf("alternate navigation count %s: %s != %s", collection.alias, guidCount, aliasCount)
		}
		q := "?$select=id,title&$orderby=title%20asc&$count=true"
		_, guidPage := request("GET", collection.guid+q, "reader", "", 200, "odata.maxpagesize=1")
		_, aliasPage := request("GET", collection.alias+q, "reader", "", 200, "odata.maxpagesize=1")
		if guidPage != aliasPage {
			t.Fatalf("alternate page differs: %s vs %s", guidPage, aliasPage)
		}
		_, canonical := readPage(aliasPage)
		if !strings.HasPrefix(canonical, collection.guid+"?") {
			t.Fatalf("alternate continuation not canonical: %s", aliasPage)
		}
		request("GET", canonical, "reader", "", 200)
		request("GET", strings.Replace(canonical, collection.guid, collection.alias, 1), "reader", "", 400)
	}
	_, guidCount := request("GET", reversePath+"/$count?$filter="+url.QueryEscape("id eq "+routeRowID), "reader", "", 200)
	_, aliasCount := request("GET", aliasReverse+"/$count?$filter="+url.QueryEscape("id eq "+routeRowID), "reader", "", 200)
	if guidCount != "1" || aliasCount != guidCount {
		t.Fatalf("alternate filtered count: %s vs %s", aliasCount, guidCount)
	}
	request("GET", aliasManyParents+"?$filter="+url.QueryEscape("private eq 'Protected target data'"), "reader", "", 403)
	request("GET", aliasManyParents+"?$orderby=private", "reader", "", 403)
	// Expansion with an alternate source reads the parent and every sibling
	// under the same authorization policy and snapshot as the GUID route.
	aliasExpand := strings.Replace(multiPath, customRecordPath, bindingAlias, 1)
	_, guidExpansion := request("GET", multiPath, "reader", "", 200)
	_, aliasExpansion := request("GET", aliasExpand, "reader", "", 200)
	if aliasExpansion != guidExpansion || strings.Contains(aliasExpansion, "Protected target data") {
		t.Fatalf("alternate sibling expansion: %s vs %s", aliasExpansion, guidExpansion)
	}
	_, adminExpansion := request("GET", aliasExpand, "admin", "", 200)
	if !strings.Contains(adminExpansion, "Protected target data") {
		t.Fatal("authorized alternate expansion suppressed protected field")
	}
	aliasMixed := bindingAlias + "?$select=title&$expand=" + url.QueryEscape("parentAccount($select=title),manyParents($select=title)")
	mixedGUID := strings.Replace(aliasMixed, bindingAlias, customRecordPath, 1)
	_, guidMixed := request("GET", mixedGUID, "reader", "", 200, "odata.maxpagesize=1")
	_, aliasMixedBody := request("GET", aliasMixed, "reader", "", 200, "odata.maxpagesize=1")
	if aliasMixedBody != guidMixed {
		t.Fatalf("alternate mixed expansion: %s vs %s", aliasMixedBody, guidMixed)
	}
	aliasRoot := base + manyParentAlias
	rootGUID := base + targetKey(navRecordID)
	siblings := "?$select=title&$expand=" + url.QueryEscape("fixtureChildren($select=id,title;$filter=id ne "+sortKeyPrefix+"4;$orderby=id asc),manyChildren($select=id;$orderby=id asc)")
	h, aliasSiblings := request("GET", aliasRoot+siblings, "reader", "", 200, "odata.maxpagesize=1")
	_, guidSiblings := request("GET", rootGUID+siblings, "reader", "", 200, "odata.maxpagesize=1")
	if aliasSiblings != guidSiblings || h.Get("Preference-Applied") != "odata.maxpagesize=1" {
		t.Fatalf("alternate collection sibling expansion: %s vs %s", aliasSiblings, guidSiblings)
	}
	var siblingPage struct {
		ID          string           `json:"id"`
		Reverse     []map[string]any `json:"fixtureChildren"`
		Many        []map[string]any `json:"manyChildren"`
		ReverseNext string           `json:"fixtureChildren@odata.nextLink"`
		ManyNext    string           `json:"manyChildren@odata.nextLink"`
	}
	if err := json.Unmarshal([]byte(aliasSiblings), &siblingPage); err != nil || siblingPage.ID != navRecordID ||
		len(siblingPage.Reverse) != 1 || len(siblingPage.Many) != 1 ||
		!strings.HasPrefix(siblingPage.ReverseNext, reversePath+"?") ||
		!strings.HasPrefix(siblingPage.ManyNext, manyChildren+"?") {
		t.Fatalf("alternate expansion canonical links: %s", aliasSiblings)
	}
	_, expansionRemainder := request("GET", siblingPage.ReverseNext, "reader", "", 200)
	_, manyRemainder := request("GET", siblingPage.ManyNext, "reader", "", 200)
	for _, pair := range []struct{ path, alias string }{
		{siblingPage.ReverseNext, aliasReverse}, {siblingPage.ManyNext, aliasManyChildren},
	} {
		request("GET", pair.alias+"?"+strings.SplitN(pair.path, "?", 2)[1], "reader", "", 400)
	}
	limitedExpansion := "?$expand=" + url.QueryEscape("fixtureChildren($select=id;$top=1),manyChildren($select=id;$top=0)")
	_, limitedAlias := request("GET", aliasRoot+limitedExpansion, "reader", "", 200)
	_, limitedGUID := request("GET", rootGUID+limitedExpansion, "reader", "", 200)
	if limitedAlias != limitedGUID || strings.Contains(limitedAlias, "@odata.nextLink") {
		t.Fatalf("alternate limited expansion: %s", limitedAlias)
	}
	request("GET", bindingAliasMissing+expandQuery, "reader", "", 404)
	request("GET", base+"navigation_parents(integration_region='north')"+siblings, "reader", "", 400)
	for _, invalid := range []string{"parentAccount,parentAccount", "parentAccount($expand=other)", "parentAccount($top=1)", "a,b,c,d,e,f,g,h,i"} {
		request("GET", bindingAlias+"?$expand="+url.QueryEscape(invalid), "reader", "", 400)
	}
	request("GET", bindingAlias+"?$expand=parentAccount,notRouted", "reader", "", 404)
	request("GET", aliasRoot+siblings, "reader", "", 400, "odata.maxpagesize=0")
	request("GET", aliasMixed, "unknown", "", 403)
	// The unchanged parent's ETag must not suppress a changed related row.
	_, parentOnly := request("GET", bindingAlias+"?$select=id", "reader", "", 200)
	unchangedTag := tagOf(parentOnly)
	_, raw = retrieveIfChanged(bindingAlias+expandQuery, "reader", unchangedTag, 200)
	if tagOf(raw) != unchangedTag {
		t.Fatalf("alternate expanded ETag missing: %s", raw)
	}
	var priorRelatedTitle string
	if err := fixtures.QueryRow(ctx, `SELECT title FROM record_data.navigation_parents WHERE id=$1`, navRecordID).Scan(&priorRelatedTitle); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.navigation_parents SET title='Alternate expansion refreshed' WHERE id=$1`, navRecordID); err != nil {
		t.Fatal(err)
	}
	_, raw = retrieveIfChanged(bindingAlias+expandQuery, "reader", unchangedTag, 200)
	if !strings.Contains(raw, "Alternate expansion refreshed") || tagOf(raw) != unchangedTag {
		t.Fatalf("alternate conditional expansion stale: %s", raw)
	}
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.navigation_parents SET title=$1 WHERE id=$2`, priorRelatedTitle, navRecordID); err != nil {
		t.Fatal(err)
	}
	// Revoking any sibling's permission fails the entire response.
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='alternate_lookup' AND operation='read'`, role); err != nil {
		t.Fatal(err)
	}
	_, deniedAlias := request("GET", aliasExpand, "reader", "", 403)
	if strings.Contains(deniedAlias, "parentAccount") || strings.Contains(deniedAlias, routeRowID) {
		t.Fatalf("partial denied expansion: %s", deniedAlias)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','alternate_lookup','read')`, role); err != nil {
		t.Fatal(err)
	}
	_, aliasFirst := request("GET", aliasReverse+"?$select=id", "reader", "", 200, "odata.maxpagesize=1")
	_, aliasNext := readPage(aliasFirst)
	_, expectedNext := request("GET", aliasNext, "reader", "", 200)
	for _, revoked := range []string{"fixture_records", "navigation_parents"} {
		if _, err := fixtures.Exec(ctx, `DELETE FROM role_grants WHERE role_id=$1 AND entity=$2 AND operation='read'`, role, revoked); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{aliasLookup, bindingAliasMissing + "/parentAccount", aliasReverse, missingAliasReverse + "/$count", aliasManyParents, aliasManyChildren, aliasNext, aliasMixed, aliasRoot + siblings, siblingPage.ReverseNext, siblingPage.ManyNext} {
			request("GET", path, "reader", "", 403)
		}
		if _, err := fixtures.Exec(ctx, `INSERT INTO role_grants VALUES ($1,$2,'read','global')`, role, revoked); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='parent_lookup' AND operation='read'`, role); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{aliasLookup, bindingAliasMissing + "/parentAccount", aliasReverse, missingAliasReverse + "/$count", aliasNext, aliasMixed, aliasRoot + siblings, siblingPage.ReverseNext} {
		request("GET", path, "reader", "", 403)
	}
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','parent_lookup','read')`, role); err != nil {
		t.Fatal(err)
	}
	// Rename then reuse the source alias. The continuation must still
	// enumerate the original parent, while a new alias query does not.
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.navigation_parents SET integration_code='renamed-many' WHERE id=$1`, navRecordID); err != nil {
		t.Fatal(err)
	}
	request("GET", aliasReverse, "reader", "", 404)
	if _, err := fixtures.Exec(ctx, `UPDATE record_data.navigation_parents SET integration_code='many#parent' WHERE id=$1`, emptyParentID); err != nil {
		t.Fatal(err)
	}
	_, freshAlias := request("GET", aliasReverse+"/$count", "reader", "", 200)
	if freshAlias != "0" {
		t.Fatalf("alias reassignment unexpectedly retained old collection: %s", freshAlias)
	}
	_, actualNext := request("GET", aliasNext, "reader", "", 200)
	if actualNext != expectedNext {
		t.Fatalf("alias reassignment changed continuation: %s != %s", actualNext, expectedNext)
	}
	_, postRenameReverse := request("GET", siblingPage.ReverseNext, "reader", "", 200)
	_, postRenameMany := request("GET", siblingPage.ManyNext, "reader", "", 200)
	if postRenameReverse != expansionRemainder || postRenameMany != manyRemainder {
		t.Fatal("alias reassignment changed expanded continuation identity")
	}
	_, reassignedExpansion := request("GET", aliasRoot+siblings, "reader", "", 200, "odata.maxpagesize=1")
	if !strings.Contains(reassignedExpansion, emptyParentID) || strings.Contains(reassignedExpansion, "fixtureChildren@odata.nextLink") {
		t.Fatalf("new alias expansion retained old parent: %s", reassignedExpansion)
	}

	if _, err := fixtures.Exec(ctx, `DELETE FROM catalog_entity_keys WHERE id=$1`, bindAliasID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name='integration_alias'`, routeTableID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.fixture_records DROP COLUMN integration_alias`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `DELETE FROM catalog_entity_keys WHERE id=ANY($1::uuid[])`, []string{targetSingleKey, targetCompositeKey, targetNumericKey, targetDecimalKey, targetTemporalKey}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `DELETE FROM catalog_attributes WHERE table_id=$1 AND logical_name IN ('integration_code','integration_region','integration_number','integration_decimal','integration_instant')`, navTableID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `ALTER TABLE record_data.navigation_parents DROP COLUMN integration_code,DROP COLUMN integration_region,DROP COLUMN integration_number,DROP COLUMN integration_decimal,DROP COLUMN integration_instant`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_field_grants WHERE role_id=$1 AND entity='fixture_records' AND field='parent_lookup'`, role); err != nil {
		t.Fatal(err)
	}
	request("GET", continuation, "reader", "", 403) // field revoked
	request("GET", parentExpandPath, "reader", "", 403)
	request("GET", expandedChildren.Next, "reader", "", 403)
	request("GET", countPath, "reader", "", 403)
	if _, err := fixtures.Exec(ctx, `INSERT INTO role_field_grants VALUES ($1,'fixture_records','parent_lookup','read')`, role); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Exec(ctx, `DELETE FROM role_grants WHERE role_id=$1 AND entity='fixture_records' AND operation='read'`, role); err != nil {
		t.Fatal(err)
	}
	request("GET", continuation, "reader", "", 403) // child table revoked
	request("GET", parentExpandPath, "reader", "", 403)
	request("GET", countPath, "reader", "", 403)

	if _, e = fixtures.Exec(ctx, "DELETE FROM group_roles WHERE group_id=$1", testGroup); e != nil {
		t.Fatal(e)
	}
	request("GET", navigationPath, "reader", "", 403)
	refWrite("PUT", refURL, "reader", refBody(replacementParent), 403)
	refWrite("DELETE", refURL, "reader", "", 403)
	refWrite("POST", reverseRef, "reader", childRefBody, 403)
	refWrite("DELETE", childRemoval, "reader", "", 403)
	refWrite("POST", manyChildren+"/$ref", "reader", newChildBody, 403)
	refWrite("DELETE", newChildRemoval, "reader", "", 403)
	countEdges(3)
	refValue(&originalParent)
	request("GET", expandPath, "reader", "", 403)
	request("GET", countURL, "reader", "", 403)
	request("GET", countNext, "reader", "", 403)
	patch(customRecordPath, "reader", `{"title":"revoked"}`, 403)
	request("POST", customCollection, "reader", `{"title":"revoked"}`, 403)
	request("GET", recordURL, "reader", "", 403)
	request("GET", customRecordPath, "reader", "", 403)
	request("GET", customCollection+"?$top=2", "reader", "", 403)
	request("GET", next, "reader", "", 403)
	request("GET", keyed+"/Attributes", "reader", "", 200)
	request("GET", parentRelationships, "reader", "", 200)
	request("GET", path, "unknown", "", 403)
	request("DELETE", path, "admin", "", 204)
}
