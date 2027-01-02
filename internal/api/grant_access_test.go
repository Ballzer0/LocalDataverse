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
		"extra rights":             strings.Replace(good, "ReadAccess", "ReadAccess, ShareAccess", 1),
		"duplicate flags":          strings.Replace(good, "ReadAccess", "ReadAccess, ReadAccess", 1),
		"empty flag":               strings.Replace(good, "ReadAccess", "ReadAccess,", 1),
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
			if _, ok := decodeShareAction(httptest.NewRecorder(), r, grantAccessAction); ok {
				t.Fatal("invalid payload accepted")
			}
		})
	}
	for _, wire := range []string{good, strings.Replace(good, "Microsoft.Dynamics.CRM.sample_item", "#Microsoft.Dynamics.CRM.sample_item", 1)} {
		r := httptest.NewRequest("POST", base+grantAccessAction, strings.NewReader(wire))
		r.Header.Set("Content-Type", "application/json; charset=utf-8")
		c, ok := decodeShareAction(httptest.NewRecorder(), r, grantAccessAction)
		if !ok || c.GrantShare == nil || c.GrantShare.Rights != records.ShareRead || c.GrantShare.TypedSource == nil ||
			*c.GrantShare.TypedSource != (records.TypedRecordTarget{LogicalName: "sample_item", PrimaryProperty: "sample_id", ID: rowID}) ||
			c.GrantShare.RecipientPrimaryProperty != "systemuserid" || c.GrantShare.Recipient.EntitySet != "systemusers" || c.GrantShare.Recipient.ID != readerID || c.GrantShare.Recipient.Alternate != nil || c.GrantShare.Recipient.PriorCreate != 0 {
			t.Fatalf("incorrect typed mutation %+v %t", c, ok)
		}
	}
	for _, key := range []string{"teamid", "ownerid"} {
		wire := strings.Replace(grantTeamBody("sample_item", "sample_id", rowID, readerID), "teamid", key, 1)
		r := httptest.NewRequest("POST", base+grantAccessAction, strings.NewReader(wire))
		r.Header.Set("Content-Type", "application/json")
		c, ok := decodeShareAction(httptest.NewRecorder(), r, grantAccessAction)
		if !ok || c.GrantShare == nil || c.GrantShare.Recipient.EntitySet != "teams" || c.GrantShare.Recipient.ID != readerID || c.GrantShare.RecipientPrimaryProperty != key {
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
	if !checked || len(doc.Schema.Actions) != 3 || len(doc.Schema.Imports) != 3 {
		t.Fatal("missing action model")
	}
	a, imp := doc.Schema.Actions[0], doc.Schema.Imports[0]
	if a.Name != grantAccessAction || a.Bound == "true" || a.Return != nil || len(a.Params) != 2 ||
		a.Params[0] != (named{"Target", crmTypeNamespace + "crmbaseentity", "false"}) ||
		a.Params[1].Name != "PrincipalAccess" || a.Params[1].Type != crmTypeNamespace+"PrincipalAccess" ||
		imp.Name != grantAccessAction || imp.Action != crmTypeNamespace+grantAccessAction {
		t.Fatalf("invalid action model %+v %+v", a, imp)
	}
	mod, modImp := doc.Schema.Actions[1], doc.Schema.Imports[1]
	if mod.Name != modifyAccessAction || mod.Bound == "true" || mod.Return != nil || len(mod.Params) != 2 || mod.Params[0] != a.Params[0] || mod.Params[1] != a.Params[1] || modImp.Name != modifyAccessAction || modImp.Action != crmTypeNamespace+modifyAccessAction {
		t.Fatalf("invalid ModifyAccess model %+v %+v", mod, modImp)
	}
	rev, revImp := doc.Schema.Actions[2], doc.Schema.Imports[2]
	if rev.Name != revokeAccessAction || rev.Bound == "true" || rev.Return != nil || len(rev.Params) != 2 ||
		rev.Params[0] != (named{"Target", crmTypeNamespace + "crmbaseentity", "false"}) ||
		rev.Params[1] != (named{"Revokee", crmTypeNamespace + "crmbaseentity", "false"}) ||
		revImp.Name != revokeAccessAction || revImp.Action != crmTypeNamespace+revokeAccessAction {
		t.Fatalf("invalid RevokeAccess CSDL %+v %+v", rev, revImp)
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

func revokeBody(logical, key, row, recipient, typ, recipientKey string) string {
	return `{"Target":{"@odata.type":"Microsoft.Dynamics.CRM.` + logical + `","` + key + `":"` + row +
		`"},"Revokee":{"` + recipientKey + `":"` + recipient + `","@odata.type":"#Microsoft.Dynamics.CRM.` + typ + `"}}`
}

func TestRevokeAccessStrictPayload(t *testing.T) {
	good := revokeBody("sample_item", "sample_id", rowID, readerID, "systemuser", "systemuserid")
	for name, wire := range map[string]string{
		"grant envelope":    grantBody("sample_item", "sample_id", rowID, readerID),
		"mask":              strings.Replace(good, `"Revokee":`, `"AccessMask":"ReadAccess","Revokee":`, 1),
		"duplicate target":  strings.Replace(good, `"Target":`, `"Target":null,"Target":`, 1),
		"duplicate revokee": strings.Replace(good, `"Revokee":`, `"Revokee":null,"Revokee":`, 1),
		"duplicate key":     strings.Replace(good, `"systemuserid":`, `"systemuserid":null,"systemuserid":`, 1),
		"wrong kind":        strings.Replace(good, "CRM.systemuser", "CRM.team", 1),
		"wrong key":         strings.Replace(good, "systemuserid", "teamid", 1),
		"wrong case":        strings.Replace(good, "Revokee", "revokee", 1),
		"non-guid":          strings.Replace(good, readerID, "$1", 1),
		"organization":      strings.Replace(good, "CRM.systemuser", "CRM.organization", 1),
		"null":              strings.Replace(good, `"Revokee":{`, `"Revokee":null,"extra":{`, 1),
		"oversized":         good + strings.Repeat(" ", 8192),
		"trailing":          good + "{}",
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest("POST", base+revokeAccessAction, strings.NewReader(wire))
			r.Header.Set("Content-Type", "application/json")
			if _, ok := decodeShareAction(httptest.NewRecorder(), r, revokeAccessAction); ok {
				t.Fatal("invalid revoke payload accepted")
			}
		})
	}
	for _, tc := range []struct{ typ, key, set string }{{"systemuser", "systemuserid", "systemusers"}, {"team", "teamid", "teams"}, {"team", "ownerid", "teams"}} {
		r := httptest.NewRequest("POST", base+revokeAccessAction, strings.NewReader(revokeBody("sample_item", "sample_id", rowID, readerID, tc.typ, tc.key)))
		r.Header.Set("Content-Type", "application/json")
		c, ok := decodeShareAction(httptest.NewRecorder(), r, revokeAccessAction)
		if !ok || c.GrantShare != nil || c.RevokeShare == nil || c.RevokeShare.TypedSource == nil ||
			*c.RevokeShare.TypedSource != (records.TypedRecordTarget{LogicalName: "sample_item", PrimaryProperty: "sample_id", ID: rowID}) ||
			c.RevokeShare.RecipientPrimaryProperty != tc.key || c.RevokeShare.Recipient.EntitySet != tc.set || c.RevokeShare.Recipient.ID != readerID {
			t.Fatalf("incorrect revoke change %+v", c)
		}
	}
	h := New(testVerifier{}, &testStore{}, nil)
	if w := request(t, h, http.MethodPost, revokeAccessAction, "", good); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := request(t, h, http.MethodGet, revokeAccessAction, "admin", ""); w.Code != 405 {
		t.Fatal(w.Code)
	}
	if w := request(t, h, http.MethodPost, revokeAccessAction, "admin", good); w.Code != 501 {
		t.Fatal(w.Code)
	}
}

func TestShareRights(t *testing.T) {
	for mask, want := range map[string]records.ShareRights{"ReadAccess": records.ShareRead, "WriteAccess": records.ShareWrite, "ReadAccess, WriteAccess": records.ShareRead | records.ShareWrite, "WriteAccess,ReadAccess": records.ShareRead | records.ShareWrite, "DeleteAccess": records.ShareDelete, "DeleteAccess, ReadAccess, WriteAccess": records.ShareDelete | records.ShareRead | records.ShareWrite, "AppendAccess": records.ShareAppend, "AppendToAccess,AppendAccess,ReadAccess": records.ShareAppendTo | records.ShareAppend | records.ShareRead, "ReadAccess,WriteAccess,AppendAccess,AppendToAccess,DeleteAccess,AssignAccess": records.ShareRead | records.ShareWrite | records.ShareAppend | records.ShareAppendTo | records.ShareDelete | records.ShareAssign, "AssignAccess": records.ShareAssign, "AssignAccess, DeleteAccess, ReadAccess, WriteAccess": records.ShareAssign | records.ShareDelete | records.ShareRead | records.ShareWrite} {
		r := httptest.NewRequest("POST", base+grantAccessAction, strings.NewReader(strings.Replace(grantBody("sample_item", "sample_id", rowID, readerID), "ReadAccess", mask, 1)))
		r.Header.Set("Content-Type", "application/json")
		m, ok := decodeShareAction(httptest.NewRecorder(), r, grantAccessAction)
		if !ok || m.GrantShare == nil || m.GrantShare.Rights != want {
			t.Fatalf("invalid decoded mask %s", mask)
		}
	}
}

func TestModifyAccessPayload(t *testing.T) {
	good := grantBody("sample_item", "sample_id", rowID, readerID)
	for mask, want := range map[string]records.ShareRights{"ReadAccess": records.ShareRead, "WriteAccess": records.ShareWrite, "ReadAccess, WriteAccess": records.ShareRead | records.ShareWrite, "None": 0, "DeleteAccess": records.ShareDelete, "AppendAccess": records.ShareAppend, "AppendToAccess": records.ShareAppendTo, "AppendAccess,AppendAccess": 0, "ShareAccess": 0, "AssignAccess": records.ShareAssign, "AssignAccess,AssignAccess": 0, "DeleteAccess,DeleteAccess": 0, "ReadAccess, ReadAccess": 0} {
		r := httptest.NewRequest("POST", base+modifyAccessAction, strings.NewReader(strings.Replace(good, "ReadAccess", mask, 1)))
		r.Header.Set("Content-Type", "application/json")
		m, ok := decodeShareAction(httptest.NewRecorder(), r, modifyAccessAction)
		valid := want != 0
		if ok != valid || (ok && (m.ModifyShare == nil || m.GrantShare != nil || m.RevokeShare != nil || m.ModifyShare.Rights != want)) {
			t.Fatalf("incorrect modify payload %s %+v %t", mask, m, ok)
		}
	}
}
