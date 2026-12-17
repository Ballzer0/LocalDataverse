package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/catalog"
	"github.com/Ballzer0/LocalDataverse/internal/identity"
	"github.com/Ballzer0/LocalDataverse/internal/security"
	"github.com/Ballzer0/LocalDataverse/internal/store"
)

const base = "/api/data/v9.2/"
const entity = "accounts"

var guid = regexp.MustCompile(`^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$`)
var nameEq = regexp.MustCompile(`^name eq '((?:[^']|'')*)'$`)

type Backend interface {
	Principal(context.Context, string, []string) (security.Principal, error)
	Accounts(context.Context, security.Principal) ([]store.Account, error)
	Account(context.Context, security.Principal, string) (store.Account, error)
	CreateAccount(context.Context, security.Principal, string, *string) (store.Account, error)
	PatchAccount(context.Context, security.Principal, string, *string, **string) error
	DeleteAccount(context.Context, security.Principal, string) error
}
type server struct {
	auth    identity.Verifier
	db      Backend
	catalog catalog.Reader
}

func New(auth identity.Verifier, db Backend, catalogReader catalog.Reader) http.Handler {
	return &server{auth: auth, db: db, catalog: catalogReader}
}

func jsonReply(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}
func problem(w http.ResponseWriter, status int, msg string) {
	jsonReply(w, status, map[string]any{"error": map[string]string{"code": strconv.Itoa(status), "message": msg}})
}
func storeProblem(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrForbidden):
		problem(w, 403, "Access denied.")
	case errors.Is(err, store.ErrNotFound):
		problem(w, 404, "Resource not found.")
	default:
		problem(w, 500, "Request could not be completed.")
	}
}
func unsupported(w http.ResponseWriter, allowed string) {
	w.Header().Set("Allow", allowed)
	problem(w, 405, "Method not allowed.")
}
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("OData-Version", "4.0")
	if !strings.HasPrefix(r.URL.Path, base) {
		problem(w, 404, "Resource not found.")
		return
	}
	token := strings.Fields(r.Header.Get("Authorization"))
	if len(r.Header.Values("Authorization")) != 1 || len(token) != 2 || !strings.EqualFold(token[0], "Bearer") {
		w.Header().Set("WWW-Authenticate", "Bearer")
		problem(w, 401, "Bearer authentication required.")
		return
	}
	id, err := s.auth.Verify(r.Context(), token[1])
	if err != nil {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		problem(w, 401, "Invalid access token.")
		return
	}
	p, err := s.db.Principal(r.Context(), id.ObjectID, id.Groups)
	if err != nil {
		storeProblem(w, err)
		return
	}
	if p.ID == "" {
		problem(w, 403, "Access denied.")
		return
	}
	for _, k := range []string{"If-Match", "If-None-Match", "If-Unmodified-Since", "If-Modified-Since"} {
		if len(r.Header.Values(k)) > 0 {
			problem(w, 501, "Conditional requests are not implemented.")
			return
		}
	}
	path := strings.TrimPrefix(r.URL.Path, base)
	if path == "EntityDefinitions" || strings.HasPrefix(path, "EntityDefinitions(") {
		s.serveMetadata(w, r, path)
		return
	}
	switch path {
	case "", "$metadata", "WhoAmI", "WhoAmI()":
		if r.Method != http.MethodGet {
			unsupported(w, "GET")
			return
		}
		if r.URL.RawQuery != "" {
			problem(w, 400, "Query options are not supported here.")
			return
		}
		switch path {
		case "$metadata":
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			_, _ = io.WriteString(w, metadata)
		case "WhoAmI", "WhoAmI()":
			jsonReply(w, 200, map[string]any{"@odata.context": "$metadata#Microsoft.Dynamics.CRM.WhoAmIResponse", "UserId": p.ID})
		default:
			jsonReply(w, 200, map[string]any{"@odata.context": "$metadata", "value": []map[string]string{{"name": "accounts", "kind": "EntitySet", "url": "accounts"}}})
		}
		return
	}
	if path == "$batch" {
		problem(w, 501, "Batch requests are not implemented.")
		return
	}
	key := ""
	if path != entity {
		if !strings.HasPrefix(path, "accounts(") || !strings.HasSuffix(path, ")") {
			problem(w, 404, "Resource not found.")
			return
		}
		key = strings.TrimSuffix(strings.TrimPrefix(path, "accounts("), ")")
		if !guid.MatchString(key) {
			problem(w, 400, "Invalid account GUID.")
			return
		}
		key = strings.ToLower(key)
	}
	ctx := r.Context()
	if r.Method == http.MethodGet {
		q, err := parseQuery(r.URL.RawQuery, key != "")
		if err != nil {
			problem(w, 400, err.Error())
			return
		}
		if key != "" {
			a, err := s.db.Account(ctx, p, key)
			if err != nil {
				storeProblem(w, err)
				return
			}
			v := project(p, a, q.selects)
			v["@odata.context"] = "$metadata#accounts/$entity"
			jsonReply(w, 200, v)
			return
		}
		list, err := s.db.Accounts(ctx, p)
		if err != nil {
			storeProblem(w, err)
			return
		}
		filtered := make([]store.Account, 0, len(list))
		for _, a := range list {
			if q.match(a) {
				filtered = append(filtered, a)
			}
		}
		slices.SortFunc(filtered, func(a, b store.Account) int {
			c := 0
			if q.order == "name" {
				c = strings.Compare(a.Name, b.Name)
			}
			if c == 0 {
				c = strings.Compare(a.ID, b.ID)
			}
			if q.desc {
				return -c
			}
			return c
		})
		n := len(filtered)
		if q.top >= 0 && q.top < n {
			filtered = filtered[:q.top]
		}
		rows := make([]map[string]any, 0, len(filtered))
		for _, a := range filtered {
			rows = append(rows, project(p, a, q.selects))
		}
		resp := map[string]any{"@odata.context": "$metadata#accounts", "value": rows}
		if q.count {
			resp["@odata.count"] = n
		}
		jsonReply(w, 200, resp)
		return
	}
	if r.URL.RawQuery != "" {
		problem(w, 400, "Write query options are not implemented.")
		return
	}
	if key == "" {
		if r.Method != http.MethodPost {
			unsupported(w, "GET, POST")
			return
		}
		in, err := parseBody(w, r, true)
		if err != nil {
			problem(w, 400, err.Error())
			return
		}
		var secret *string
		if in.secret != nil {
			secret = *in.secret
		} else if in.hasSecret {
			problem(w, 400, "Omit secret rather than supplying null on create.")
			return
		}
		a, err := s.db.CreateAccount(ctx, p, *in.name, secret)
		if err != nil {
			storeProblem(w, err)
			return
		}
		w.Header().Set("OData-EntityId", base+"accounts("+a.ID+")")
		if strings.EqualFold(strings.TrimSpace(r.Header.Get("Prefer")), "return=representation") {
			readable, readErr := s.db.Account(ctx, p, a.ID)
			if readErr != nil {
				// The write committed. It must not become a read authorization bypass,
				// or be reported as a failed write that a caller may retry.
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.Header().Set("Preference-Applied", "return=representation")
			v := project(p, readable, nil)
			v["@odata.context"] = "$metadata#accounts/$entity"
			jsonReply(w, 201, v)
			return
		}
		w.WriteHeader(204)
		return
	}
	switch r.Method {
	case http.MethodPatch:
		in, err := parseBody(w, r, false)
		if err != nil {
			problem(w, 400, err.Error())
			return
		}
		if r.Header.Get("Prefer") != "" {
			problem(w, 501, "PATCH response preferences are not implemented.")
			return
		}
		if err := s.db.PatchAccount(ctx, p, key, in.name, in.secret); err != nil {
			storeProblem(w, err)
			return
		}
		w.WriteHeader(204)
	case http.MethodDelete:
		if err := s.db.DeleteAccount(ctx, p, key); err != nil {
			storeProblem(w, err)
			return
		}
		w.WriteHeader(204)
	default:
		unsupported(w, "GET, PATCH, DELETE")
	}
}
func project(p security.Principal, a store.Account, selected map[string]bool) map[string]any {
	out := map[string]any{"accountid": a.ID}
	if selected == nil || selected["name"] {
		out["name"] = a.Name
	}
	if (selected == nil || selected["secret"]) && security.CanField(p, entity, "secret", "read", true) {
		out["secret"] = a.Secret
	}
	return out
}

type input struct {
	name      *string
	secret    **string
	hasSecret bool
}

func parseBody(w http.ResponseWriter, r *http.Request, create bool) (input, error) {
	var out input
	typ, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || typ != "application/json" {
		return out, errors.New("Expected application/json.")
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return out, errors.New("Expected a JSON object.")
	}
	seen := map[string]bool{}
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return out, errors.New("Invalid JSON object.")
		}
		field, ok := k.(string)
		if !ok || seen[field] || (field != "name" && field != "secret") {
			return out, errors.New("Unknown, duplicate or read-only property.")
		}
		seen[field] = true
		var x *string
		if err := d.Decode(&x); err != nil {
			return out, errors.New("Invalid property type.")
		}
		if field == "name" {
			if x == nil || strings.TrimSpace(*x) == "" || len(*x) > 400 {
				return out, errors.New("Invalid name.")
			}
			out.name = x
		} else {
			if x != nil && len(*x) > 4096 {
				return out, errors.New("Invalid secret length.")
			}
			out.hasSecret = true
			if x != nil || !create {
				out.secret = &x
			}
		}
	}
	if _, err = d.Token(); err != nil {
		return out, errors.New("Invalid JSON object.")
	}
	if _, err = d.Token(); err != io.EOF {
		return out, errors.New("Unexpected trailing JSON.")
	}
	if (create && out.name == nil) || len(seen) == 0 {
		return out, errors.New("Required properties are missing.")
	}
	return out, nil
}

type query struct {
	selects              map[string]bool
	top                  int
	count                bool
	order                string
	desc                 bool
	filterName, filterID *string
}

func (q query) match(a store.Account) bool {
	return (q.filterName == nil || a.Name == *q.filterName) && (q.filterID == nil || a.ID == *q.filterID)
}
func parseQuery(raw string, item bool) (query, error) {
	q := query{top: -1}
	bad := errors.New("Unsupported or invalid OData query option.")
	if len(raw) > 8192 {
		return q, bad
	}
	v, err := url.ParseQuery(raw)
	if err != nil {
		return q, bad
	}
	for k, x := range v {
		if len(x) != 1 || (item && k != "$select") {
			return q, bad
		}
		s := x[0]
		switch k {
		case "$select":
			q.selects = map[string]bool{}
			for _, col := range strings.Split(s, ",") {
				col = strings.TrimSpace(col)
				if col != "name" && col != "accountid" && col != "secret" {
					return q, bad
				}
				q.selects[col] = true
			}
		case "$count":
			if s != "true" && s != "false" {
				return q, bad
			}
			q.count = s == "true"
		case "$top":
			n, err := strconv.Atoi(s)
			if err != nil || n < 0 || n > 5000 {
				return q, bad
			}
			q.top = n
		case "$orderby":
			f := strings.Fields(s)
			if len(f) < 1 || len(f) > 2 || (f[0] != "name" && f[0] != "accountid") {
				return q, bad
			}
			q.order = f[0]
			if len(f) == 2 {
				if f[1] != "asc" && f[1] != "desc" {
					return q, bad
				}
				q.desc = f[1] == "desc"
			}
		case "$filter":
			if m := nameEq.FindStringSubmatch(s); m != nil {
				x := strings.ReplaceAll(m[1], "''", "'")
				q.filterName = &x
				continue
			}
			if strings.HasPrefix(s, "accountid eq ") {
				id := strings.ToLower(strings.TrimPrefix(s, "accountid eq "))
				if guid.MatchString(id) {
					q.filterID = &id
					continue
				}
			}
			return q, bad
		default:
			return q, bad
		}
	}
	return q, nil
}

const metadata = `<?xml version="1.0" encoding="utf-8"?>
<edmx:Edmx Version="4.0" xmlns:edmx="http://docs.oasis-open.org/odata/ns/edmx"><edmx:DataServices>
<Schema Namespace="Microsoft.Dynamics.CRM" xmlns="http://docs.oasis-open.org/odata/ns/edm">
<EntityType Name="account"><Key><PropertyRef Name="accountid"/></Key><Property Name="accountid" Type="Edm.Guid" Nullable="false"/><Property Name="name" Type="Edm.String" Nullable="false"/><Property Name="secret" Type="Edm.String"/></EntityType>
<ComplexType Name="WhoAmIResponse"><Property Name="UserId" Type="Edm.Guid" Nullable="false"/></ComplexType>
<Function Name="WhoAmI"><ReturnType Type="Microsoft.Dynamics.CRM.WhoAmIResponse"/></Function>
<EntityContainer Name="Default"><EntitySet Name="accounts" EntityType="Microsoft.Dynamics.CRM.account"/><FunctionImport Name="WhoAmI" Function="Microsoft.Dynamics.CRM.WhoAmI"/></EntityContainer>
</Schema></edmx:DataServices></edmx:Edmx>`
