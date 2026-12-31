package api

import (
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
)

func grantBody(logical, key, row, recipient string) string {
	return `{"Target":{"@odata.type":"Microsoft.Dynamics.CRM.` + logical + `","` + key + `":"` + row +
		`"},"PrincipalAccess":{"AccessMask":"ReadAccess","Principal":{"systemuserid":"` + recipient +
		`","@odata.type":"#Microsoft.Dynamics.CRM.systemuser"}}}`
}

func grantTeamBody(logical, key, row, recipient string) string {
	return strings.Replace(strings.Replace(grantBody(logical, key, row, recipient), "systemuserid", "teamid", 1), "CRM.systemuser", "CRM.team", 1)
}

func TestGrantAccessStrictPayload(t *testing.T) {
	good := grantBody("sample_item", "sample_id", rowID, readerID)
	cases := map[string]string{
		"duplicate outer":          strings.Replace(good, `"Target":`, `"Target":null,"Target":`, 1),
		"duplicate target":         strings.Replace(good, `"sample_id":`, `"sample_id":null,"sample_id":`, 1),
		"duplicate access":         strings.Replace(good, `"AccessMask":`, `"AccessMask":"WriteAccess","AccessMask":`, 1),
		"duplicate principal":      strings.Replace(good, `"systemuserid":`, `"systemuserid":null,"systemuserid":`, 1),
		"unknown property":         strings.Replace(good, `"sample_id":`, `"name":"unsafe","sample_id":`, 1),
		"wrong case":               strings.Replace(good, "PrincipalAccess", "principalAccess", 1),
		"wrong type":               strings.Replace(good, "Microsoft.Dynamics.CRM.sample_item", "https://example.org/sample_item", 1),
		"wrong principal":          strings.Replace(good, "CRM.systemuser", "CRM.team", 1),
		"wrong principal property": strings.Replace(good, "systemuserid", "teamid", 1),
		"extra rights":             strings.Replace(good, "ReadAccess", "ReadAccess, WriteAccess", 1),
		"numeric mask":             strings.Replace(good, `"ReadAccess"`, "1", 1),
		"null mask":                strings.Replace(good, `"ReadAccess"`, "null", 1),
		"bad guid":                 strings.Replace(good, rowID, "$1", 1),
		"trailing value":           good + "{}",
		"array":                    "[" + good + "]",
		"too large":                good + strings.Repeat(" ", 8192),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest("POST", base+grantAccessAction, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			if _, ok := decodeGrantAccess(httptest.NewRecorder(), r); ok {
				t.Fatal("invalid payload accepted")
			}
		})
	}
	for _, wire := range []string{good, strings.Replace(good, "Microsoft.Dynamics.CRM.sample_item", "#Microsoft.Dynamics.CRM.sample_item", 1)} {
		r := httptest.NewRequest("POST", base+grantAccessAction, strings.NewReader(wire))
		r.Header.Set("Content-Type", "application/json; charset=utf-8")
		c, ok := decodeGrantAccess(httptest.NewRecorder(), r)
		if !ok || c.GrantRead == nil || c.GrantRead.TypedSource == nil ||
			*c.GrantRead.TypedSource != (records.TypedRecordTarget{LogicalName: "sample_item", PrimaryProperty: "sample_id", ID: rowID}) ||
			c.GrantRead.RecipientPrimaryProperty != "systemuserid" || c.GrantRead.Recipient.EntitySet != "systemusers" || c.GrantRead.Recipient.ID != readerID || c.GrantRead.Recipient.Alternate != nil || c.GrantRead.Recipient.PriorCreate != 0 {
			t.Fatalf("incorrect typed mutation %+v %t", c, ok)
		}
	}
	for _, key := range []string{"teamid", "ownerid"} {
		wire := strings.Replace(grantTeamBody("sample_item", "sample_id", rowID, readerID), "teamid", key, 1)
		r := httptest.NewRequest("POST", base+grantAccessAction, strings.NewReader(wire))
		r.Header.Set("Content-Type", "application/json")
		c, ok := decodeGrantAccess(httptest.NewRecorder(), r)
		if !ok || c.GrantRead == nil || c.GrantRead.Recipient.EntitySet != "teams" || c.GrantRead.Recipient.ID != readerID || c.GrantRead.RecipientPrimaryProperty != key {
			t.Fatalf("incorrect team mutation %+v %t", c, ok)
		}
	}

}

func TestGrantAccessModel(t *testing.T) {
	sets := []records.ReadSet{
		{EntitySet: "sample_items", LogicalName: "sample", PrimaryKey: "id", Properties: []records.ReadProperty{{Name: "id", Kind: "Uniqueidentifier"}}},
		{EntitySet: "systemusers", LogicalName: "systemuser", PrimaryKey: "ownerid", InheritedPrincipalKey: true, Properties: []records.ReadProperty{{Name: "ownerid", Kind: "Uniqueidentifier"}}},
	}
	model, err := serviceCSDL(sets)
	if err != nil {
		t.Fatal(err)
	}
	type named struct {
		Name     string `xml:"Name,attr"`
		Type     string `xml:"Type,attr"`
		Nullable string `xml:"Nullable,attr"`
	}
	var doc struct {
		Schema struct {
			Types []struct {
				Name     string         `xml:"Name,attr"`
				Base     string         `xml:"BaseType,attr"`
				Abstract string         `xml:"Abstract,attr"`
				Key      *csdlRecordKey `xml:"Key"`
			} `xml:"EntityType"`
			Complex []struct {
				Name  string  `xml:"Name,attr"`
				Props []named `xml:"Property"`
				Navs  []named `xml:"NavigationProperty"`
			} `xml:"ComplexType"`
			Enums []struct {
				Name    string `xml:"Name,attr"`
				Flags   string `xml:"IsFlags,attr"`
				Members []struct {
					Name  string `xml:"Name,attr"`
					Value int    `xml:"Value,attr"`
				} `xml:"Member"`
			} `xml:"EnumType"`
			Actions []struct {
				Name   string  `xml:"Name,attr"`
				Bound  string  `xml:"IsBound,attr"`
				Params []named `xml:"Parameter"`
				Return *named  `xml:"ReturnType"`
			} `xml:"Action"`
			Imports []struct {
				Name   string `xml:"Name,attr"`
				Action string `xml:"Action,attr"`
			} `xml:"EntityContainer>ActionImport"`
		} `xml:"DataServices>Schema"`
	}
	if err = xml.Unmarshal([]byte(model), &doc); err != nil {
		t.Fatal(err)
	}
	byName := map[string]string{}
	seenBase := false
	for _, typ := range doc.Schema.Types {
		if _, ok := byName[typ.Name]; ok {
			t.Fatalf("duplicate entity type %s", typ.Name)
		}
		byName[typ.Name] = typ.Base
		if typ.Name == "crmbaseentity" {
			seenBase = typ.Abstract == "true" && typ.Key == nil
		}
	}
	if !seenBase || byName["sample"] != crmTypeNamespace+"crmbaseentity" ||
		byName["account"] != crmTypeNamespace+"crmbaseentity" ||
		byName["principal"] != crmTypeNamespace+"crmbaseentity" || byName["systemuser"] != crmTypeNamespace+"principal" {
		t.Fatalf("incorrect action type hierarchy %+v", byName)
	}
	rights := map[string]int{"None": 0, "ReadAccess": 1, "WriteAccess": 2, "AppendAccess": 4, "AppendToAccess": 16, "CreateAccess": 32, "DeleteAccess": 65536, "ShareAccess": 262144, "AssignAccess": 524288}
	for _, enum := range doc.Schema.Enums {
		if enum.Name != "AccessRights" {
			continue
		}
		if enum.Flags != "true" {
			t.Fatal("AccessRights not flags")
		}
		for _, member := range enum.Members {
			want, ok := rights[member.Name]
			if !ok || want != member.Value {
				t.Fatalf("unexpected AccessRights member %+v", member)
			}
			delete(rights, member.Name)
		}
	}
	if len(rights) != 0 {
		t.Fatalf("missing access rights %v", rights)
	}
	checked := false
	for _, typ := range doc.Schema.Complex {
		if typ.Name == "PrincipalAccess" {
			checked = len(typ.Props) == 1 && typ.Props[0].Name == "AccessMask" && typ.Props[0].Type == crmTypeNamespace+"AccessRights" &&
				len(typ.Navs) == 1 && typ.Navs[0] == (named{"Principal", crmTypeNamespace + "crmbaseentity", "false"})
		}
	}
	if !checked || len(doc.Schema.Actions) != 1 || len(doc.Schema.Imports) != 1 {
		t.Fatal("missing action model")
	}
	a, imp := doc.Schema.Actions[0], doc.Schema.Imports[0]
	if a.Name != grantAccessAction || a.Bound == "true" || a.Return != nil || len(a.Params) != 2 ||
		a.Params[0] != (named{"Target", crmTypeNamespace + "crmbaseentity", "false"}) ||
		a.Params[1].Name != "PrincipalAccess" || a.Params[1].Type != crmTypeNamespace+"PrincipalAccess" ||
		imp.Name != grantAccessAction || imp.Action != crmTypeNamespace+grantAccessAction {
		t.Fatalf("invalid action model %+v %+v", a, imp)
	}
	sets[0].LogicalName = "crmbaseentity"
	if _, err = serviceCSDL(sets); err == nil {
		t.Fatal("reserved base collision accepted")
	}
	h := New(testVerifier{}, &testStore{}, nil)
	if w := request(t, h, http.MethodPost, grantAccessAction, "", grantBody("sample", "id", rowID, readerID)); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := request(t, h, http.MethodGet, grantAccessAction, "admin", ""); w.Code != 405 {
		t.Fatal(w.Code)
	}
	if w := request(t, h, http.MethodPost, grantAccessAction, "admin", grantBody("sample", "id", rowID, readerID)); w.Code != 501 {
		t.Fatal(w.Code)
	}
}
