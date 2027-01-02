package api

import (
	"encoding/xml"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
)

func inspectionAddress(set, id string) string {
	return sharedPrincipalsFunction + "(Target=@p1)?@p1=" + url.QueryEscape(`{"@odata.id":"`+set+"("+id+`)"}`)
}

func TestShareInspectionTarget(t *testing.T) {
	path := sharedPrincipalsFunction + "(Target=@p1)"
	ref := "sample_items(" + rowID + ")"
	valid := []string{`{"@odata.id":"` + ref + `"}`, "{'@odata.id':'" + ref + "'}"}
	for _, payload := range valid {
		r := httptest.NewRequest("GET", base+path+"?@p1="+url.QueryEscape(payload), nil)
		got, ok := decodeSharedPrincipals(r, path)
		if !ok || got.EntitySet != "sample_items" || got.ID != rowID || got.Alternate != nil || got.PriorCreate != 0 {
			t.Fatalf("target %+v %v", got, ok)
		}
	}
	for _, payload := range []string{
		`{"@odata.id":"` + ref + `","@odata.id":"` + ref + `"}`,
		`{"@odata.id":null}`, `{"@odata.id":"` + ref + `","x":1}`, `{"@odata.id":"` + ref + `"}{}`,
		`{"@odata.id":"https://example.org/` + ref + `"}`, `{"@odata.id":"` + ref + `/id"}`,
		`{"@odata.id":"sample_items(title='x')"}`, `{"@odata.id":"sample_items($1)"}`,
		`{"@odata.id":"accounts(` + rowID + `)"}`, "{'@odataXid':'" + ref + "'}",
		"{'@odata.id':'" + ref + "','x':'ignored'}", `{"@odata.id":"` + ref + `?x=1"}`,
		strings.Repeat(" ", 4100),
	} {
		r := httptest.NewRequest("GET", base+path+"?@p1="+url.QueryEscape(payload), nil)
		if _, ok := decodeSharedPrincipals(r, path); ok {
			t.Fatalf("accepted invalid target %q", payload)
		}
	}
	good := "@p1=" + url.QueryEscape(valid[0])
	for _, query := range []string{"", good + "&" + good, good + "&$select=id", "@p2=" + url.QueryEscape(valid[0]), "@p1=%ff", "@p1=%ZZ"} {
		r := httptest.NewRequest("GET", base+path+"?"+query, nil)
		if _, ok := decodeSharedPrincipals(r, path); ok {
			t.Fatalf("accepted bad alias %s", query)
		}
	}
	for _, badPath := range []string{sharedPrincipalsFunction, sharedPrincipalsFunction + "(Target=@p1,Target=@p1)", sharedPrincipalsFunction + "(Target=@p1)/value"} {
		r := httptest.NewRequest("GET", base+badPath+"?"+good, nil)
		if _, ok := decodeSharedPrincipals(r, badPath); ok {
			t.Fatalf("accepted bad path %s", badPath)
		}
	}
	h := New(testVerifier{}, &testStore{}, nil)
	for _, tc := range []struct {
		method, path, token string
		status              int
	}{
		{"GET", inspectionAddress("sample_items", rowID), "", 401},
		{"GET", inspectionAddress("sample_items", rowID), "admin", 501},
		{"POST", inspectionAddress("sample_items", rowID), "admin", 405},
		{"GET", sharedPrincipalsFunction + "()", "admin", 400},
	} {
		if w := request(t, h, tc.method, tc.path, tc.token, ""); w.Code != tc.status {
			t.Fatalf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
	r := httptest.NewRequest("GET", base+path+"?"+good, strings.NewReader("{}"))
	if _, ok := decodeSharedPrincipals(r, path); ok {
		t.Fatal("GET body accepted")
	}
}

func TestShareInspectionModel(t *testing.T) {
	model, err := serviceCSDL(nil)
	if err != nil {
		t.Fatal(err)
	}
	type named struct {
		Name     string `xml:"Name,attr"`
		Type     string `xml:"Type,attr"`
		Nullable string `xml:"Nullable,attr"`
	}
	var doc struct {
		Functions []struct {
			Name   string  `xml:"Name,attr"`
			Bound  string  `xml:"IsBound,attr"`
			Params []named `xml:"Parameter"`
			Return named   `xml:"ReturnType"`
		} `xml:"DataServices>Schema>Function"`
		Complex []struct {
			Name  string  `xml:"Name,attr"`
			Props []named `xml:"Property"`
		} `xml:"DataServices>Schema>ComplexType"`
		Imports []struct {
			Name     string `xml:"Name,attr"`
			Function string `xml:"Function,attr"`
		} `xml:"DataServices>Schema>EntityContainer>FunctionImport"`
	}
	if err := xml.Unmarshal([]byte(model), &doc); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, f := range doc.Functions {
		if f.Name == sharedPrincipalsFunction {
			if f.Bound == "true" || len(f.Params) != 1 || f.Params[0] != (named{"Target", crmTypeNamespace + "crmbaseentity", "false"}) || f.Return.Type != crmTypeNamespace+"RetrieveSharedPrincipalsAndAccessResponse" || f.Return.Nullable != "false" {
				t.Fatalf("function %+v", f)
			}
			found++
		}
	}
	for _, c := range doc.Complex {
		if c.Name == "RetrieveSharedPrincipalsAndAccessResponse" {
			if len(c.Props) != 1 || c.Props[0] != (named{"PrincipalAccesses", "Collection(" + crmTypeNamespace + "PrincipalAccess)", "false"}) {
				t.Fatalf("response %+v", c)
			}
			found++
		}
	}
	for _, i := range doc.Imports {
		if i.Name == sharedPrincipalsFunction {
			if i.Function != crmTypeNamespace+sharedPrincipalsFunction {
				t.Fatal(i)
			}
			found++
		}
	}
	if found != 3 {
		t.Fatalf("incomplete function model %d", found)
	}
	if got := shareMaskText(records.ShareRead | records.ShareWrite | records.ShareDelete | records.ShareAssign); got != "ReadAccess, WriteAccess, DeleteAccess, AssignAccess" {
		t.Fatal(got)
	}
}

func TestDirectionalShareMask(t *testing.T) {
	rights := records.ShareRead | records.ShareAppend | records.ShareAppendTo
	if got := shareMaskText(rights); got != "ReadAccess, AppendAccess, AppendToAccess" || !rights.Valid() || rights.Grantable() {
		t.Fatalf("directional explicit mask %s", got)
	}
}
