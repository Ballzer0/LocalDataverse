package api

import (
	"encoding/xml"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
)

func principalInspectionAddress(user, set, id string) string {
	return "systemusers(" + user + ")/" + principalAccessQualified + "(Target=@p1)?@p1=" + url.QueryEscape(`{"@odata.id":"`+set+"("+id+`)"}`)
}

func TestPrincipalAccessParameter(t *testing.T) {
	address := principalInspectionAddress(readerID, "sample_items", rowID)
	r := httptest.NewRequest("GET", base+address, nil)
	user, target, ok := decodePrincipalAccess(r, strings.TrimPrefix(r.URL.Path, base))
	if !ok || user != readerID || target.ID != rowID || target.EntitySet != "sample_items" || target.Alternate != nil || target.PriorCreate != 0 {
		t.Fatalf("principal access params %s %+v %t", user, target, ok)
	}
	for _, bad := range []string{
		strings.Replace(address, "systemusers(", "teams(", 1),
		strings.Replace(address, "systemusers(", "organizations(", 1),
		strings.Replace(address, readerID, "ownerid='test'", 1),
		strings.Replace(address, principalAccessQualified, "RetrievePrincipalAccess", 1),
		strings.Replace(address, "Target=@p1", "Target=@p1,Target=@p1", 1),
		address + "&@p1=x", address + "&$select=AccessRights",
		strings.Replace(address, "sample_items", "accounts", 1),
		strings.Replace(address, url.QueryEscape(rowID), url.QueryEscape("$1"), 1),
	} {
		r = httptest.NewRequest("GET", base+bad, nil)
		if _, _, ok := decodePrincipalAccess(r, strings.TrimPrefix(r.URL.Path, base)); ok {
			t.Fatalf("accepted %s", bad)
		}
	}
	h := New(testVerifier{}, &testStore{}, nil)
	for _, tc := range []struct {
		method, token string
		status        int
	}{{"GET", "", 401}, {"GET", "reader", 501}, {"POST", "reader", 405}} {
		if w := request(t, h, tc.method, address, tc.token, ""); w.Code != tc.status {
			t.Fatalf("%s %d %s", tc.method, w.Code, w.Body.String())
		}
	}
	if principalAccessText(records.AccessRead|records.AccessWrite|records.AccessDelete|records.AccessShare|records.AccessAssign) != "ReadAccess, WriteAccess, DeleteAccess, ShareAccess, AssignAccess" || principalAccessText(0) != "None" {
		t.Fatal("incorrect mask")
	}
}

func TestPrincipalAccessModel(t *testing.T) {
	type param struct {
		Name     string `xml:"Name,attr"`
		Type     string `xml:"Type,attr"`
		Nullable string `xml:"Nullable,attr"`
	}
	type function struct {
		Name       string  `xml:"Name,attr"`
		Bound      string  `xml:"IsBound,attr"`
		Parameters []param `xml:"Parameter"`
		Return     param   `xml:"ReturnType"`
	}
	for _, enabled := range []bool{false, true} {
		sets := []records.ReadSet{{EntitySet: "systemusers", LogicalName: "systemuser", PrimaryKey: "systemuserid", IdentityDirectory: enabled, Properties: []records.ReadProperty{{Name: "systemuserid", Kind: "Uniqueidentifier"}}}}
		model, err := serviceCSDL(sets)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Functions []function `xml:"DataServices>Schema>Function"`
			Complex   []struct {
				Name  string  `xml:"Name,attr"`
				Props []param `xml:"Property"`
			} `xml:"DataServices>Schema>ComplexType"`
		}
		if err := xml.Unmarshal([]byte(model), &doc); err != nil {
			t.Fatal(err)
		}
		found := false
		response := false
		for _, f := range doc.Functions {
			if f.Name == principalAccessFunction {
				found = true
				if f.Bound != "true" || len(f.Parameters) != 2 || f.Parameters[0] != (param{"entity", crmTypeNamespace + "systemuser", "false"}) || f.Parameters[1] != (param{"Target", crmTypeNamespace + "crmbaseentity", "false"}) || f.Return.Type != crmTypeNamespace+"RetrievePrincipalAccessResponse" || f.Return.Nullable != "false" {
					t.Fatalf("incorrect function %+v", f)
				}
			}
		}
		for _, c := range doc.Complex {
			if c.Name == "RetrievePrincipalAccessResponse" {
				response = len(c.Props) == 1 && c.Props[0] == (param{"AccessRights", crmTypeNamespace + "AccessRights", "false"})
			}
		}
		if found != enabled || !response {
			t.Fatalf("binding model enabled=%v found=%v response=%v", enabled, found, response)
		}
	}
}
