package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/identity"
	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

const apiPath = "/api/data/v9.2/"
const rowID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
const otherID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
const adminID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
const readerID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
const unknownID = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
const testGroup = "ffffffff-ffff-4fff-8fff-ffffffffffff"

type testVerifier struct{}

func (testVerifier) Verify(_ context.Context, token string) (identity.Principal, error) {
	switch token {
	case "reader":
		return identity.Principal{ObjectID: readerID, Groups: []string{testGroup}}, nil
	case "reader-team-id-only":
		return identity.Principal{ObjectID: readerID, Groups: []string{mappedFixtureTeamID}}, nil
	case "reader-no-groups":
		return identity.Principal{ObjectID: readerID}, nil
	case "admin":
		return identity.Principal{ObjectID: adminID}, nil
	case "unknown":
		return identity.Principal{ObjectID: unknownID}, nil
	default:
		return identity.Principal{}, errors.New("invalid bearer")
	}
}

type testStore struct {
	reads, writes int
	lastPrincipal string
	lastGroups    []string
}

func (s *testStore) Principal(_ context.Context, oid string, groups []string) (security.Principal, error) {
	s.lastPrincipal = oid
	s.lastGroups = append([]string(nil), groups...)
	if oid == unknownID {
		return security.Principal{}, records.ErrForbidden
	}
	return security.Principal{ID: oid, Admin: oid == adminID,
		Grants: []security.Grant{{Entity: "accounts", Operation: "read", Depth: "global"}},
	}, nil
}

func (s *testStore) Accounts(_ context.Context, _ security.Principal) ([]records.Account, error) {
	s.reads++
	return []records.Account{testAccount()}, nil
}
func testAccount() records.Account {
	secret := "protected-test-value"
	return records.Account{ID: rowID, Name: "Sample", Secret: &secret}
}
func (s *testStore) Account(_ context.Context, _ security.Principal, id string) (records.Account, error) {
	s.reads++
	if id != rowID {
		return records.Account{}, records.ErrNotFound
	}
	return testAccount(), nil
}
func (s *testStore) CreateAccount(_ context.Context, p security.Principal, _ string, _ *string) (records.Account, error) {
	s.writes++
	if !p.Admin {
		return records.Account{}, records.ErrForbidden
	}
	return testAccount(), nil
}
func (s *testStore) PatchAccount(_ context.Context, p security.Principal, id string, _ *string, _ **string) error {
	s.writes++
	if !p.Admin {
		return records.ErrForbidden
	}
	if id != rowID {
		return records.ErrNotFound
	}
	return nil
}
func (s *testStore) DeleteAccount(_ context.Context, p security.Principal, id string) error {
	s.writes++
	if !p.Admin {
		return records.ErrForbidden
	}
	if id != rowID {
		return records.ErrNotFound
	}
	return nil
}

func request(t *testing.T, h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, apiPath+path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestAuthorizationAndErrorEnvelope(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, token, body string
		status                          int
	}{
		{"no token", "GET", "accounts", "", "", 401},
		{"invalid token", "GET", "accounts", "invalid", "", 401},
		{"unprovisioned", "GET", "accounts", "unknown", "", 403},
		{"create denied", "POST", "accounts", "reader", `{"name":"Sample"}`, 403},
		{"patch denied", "PATCH", "accounts(" + rowID + ")", "reader", `{"name":"Changed"}`, 403},
		{"delete denied", "DELETE", "accounts(" + rowID + ")", "reader", "", 403},
		{"missing row", "GET", "accounts(" + otherID + ")", "reader", "", 404},
		{"unknown entity", "GET", "opportunities", "admin", "", 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &testStore{}
			w := request(t, New(testVerifier{}, b, nil), tc.method, tc.path, tc.token, tc.body)
			if w.Code != tc.status {
				t.Fatalf("got %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
			if tc.status == 401 || tc.name == "unprovisioned" || tc.name == "unknown entity" {
				if b.reads+b.writes != 0 {
					t.Fatalf("unexpected storage access: %+v", b)
				}
			}
			var p struct {
				Error struct{ Code, Message string }
			}
			if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || p.Error.Message == "" {
				t.Fatalf("missing OData error message: %s", w.Body.String())
			}
		})
	}
}

func TestReadProjectionAndFieldSecurity(t *testing.T) {
	h := New(testVerifier{}, &testStore{}, nil)
	for _, tc := range []struct {
		path, token string
		wantSecret  bool
	}{
		{"accounts", "reader", false},
		{"accounts?$select=accountid,name,secret", "reader", false},
		{"accounts(" + rowID + ")", "reader", false},
		{"accounts(" + rowID + ")", "admin", true},
		{"accounts(" + rowID + ")?$select=name", "admin", false},
	} {
		t.Run(tc.token+" "+tc.path, func(t *testing.T) {
			w := request(t, h, "GET", tc.path, tc.token, "")
			if w.Code != 200 || !strings.Contains(w.Body.String(), `"Sample"`) {
				t.Fatalf("unexpected response %d: %s", w.Code, w.Body.String())
			}
			if strings.Contains(w.Body.String(), "protected-test-value") != tc.wantSecret {
				t.Fatalf("unexpected field visibility: %s", w.Body.String())
			}
		})
	}
}

func TestFailClosedQueriesAndMassAssignment(t *testing.T) {
	for _, tc := range []struct{ method, path, body, token string }{
		{"GET", "accounts?$expand=anything", "", "reader"},
		{"GET", "accounts?$filter=secret%20eq%20%27protected-test-value%27", "", "reader"},
		{"GET", "accounts?$orderby=secret", "", "reader"},
		{"POST", "accounts", `{"name":"Sample","ownerid":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"}`, "admin"},
		{"PATCH", "accounts(" + rowID + ")", `{"name":"Sample","accountid":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"}`, "admin"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			b := &testStore{}
			w := request(t, New(testVerifier{}, b, nil), tc.method, tc.path, tc.token, tc.body)
			if w.Code != 400 && w.Code != 403 && w.Code != 501 {
				t.Fatalf("must explicitly reject, got %d: %s", w.Code, w.Body.String())
			}
			if b.writes != 0 {
				t.Fatalf("invalid operation passed to storage: %+v", b)
			}
		})
	}
}

func TestAdministrativeMutationContract(t *testing.T) {
	b := &testStore{}
	h := New(testVerifier{}, b, nil)
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"POST", "accounts", `{"name":"Sample"}`, 204},
		{"PATCH", "accounts(" + rowID + ")", `{"name":"Changed"}`, 204},
		{"DELETE", "accounts(" + rowID + ")", "", 204},
	} {
		w := request(t, h, tc.method, tc.path, "admin", tc.body)
		if w.Code != tc.status && !(tc.method == "POST" && w.Code == 201) {
			t.Fatalf("%s got %d: %s", tc.method, w.Code, w.Body.String())
		}
	}
	if b.writes != 3 {
		t.Fatalf("expected 3 writes, got %d", b.writes)
	}
}

func TestWhoAmIUsesVerifiedIdentity(t *testing.T) {
	b := &testStore{}
	h := New(testVerifier{}, b, nil)
	w := request(t, h, "GET", "WhoAmI", "reader", "")
	if w.Code != 200 {
		t.Fatalf("WhoAmI status %d: %s", w.Code, w.Body.String())
	}
	var response struct{ UserId string }
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.UserId != readerID {
		t.Fatalf("unexpected WhoAmI identity: %s", w.Body.String())
	}
	if b.lastPrincipal != readerID || len(b.lastGroups) != 1 || b.lastGroups[0] != testGroup {
		t.Fatalf("verified identity not passed through: %q %v", b.lastPrincipal, b.lastGroups)
	}
}
