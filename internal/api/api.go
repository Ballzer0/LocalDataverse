package api

import (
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
	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

const base = "/api/data/v9.2/"
const entity = "accounts"

var guid = regexp.MustCompile(`^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$`)
var nameEq = regexp.MustCompile(`^name eq '((?:[^']|'')*)'$`)

type server struct {
	auth    identity.Verifier
	records records.Backend
	catalog catalog.Reader
}

func New(auth identity.Verifier, backend records.Backend, catalogReader catalog.Reader) http.Handler {
	return &server{auth: auth, records: backend, catalog: catalogReader}
}

func jsonReply(w http.ResponseWriter, status int, data any) {
	if _, ok := w.(stringNumberWriter); ok {
		w.Header().Set("Content-Type", "application/json; odata.metadata=minimal; IEEE754Compatible=true; charset=utf-8")
		data = stringNumberPayload(data)
	} else {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}
func problem(w http.ResponseWriter, status int, msg string) {
	jsonReply(w, status, map[string]any{"error": map[string]string{"code": strconv.Itoa(status), "message": msg}})
}
func operationProblem(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, records.ErrVersionMismatch):
		problem(w, http.StatusPreconditionFailed, "The record version does not match.")
	case errors.Is(err, records.ErrVersionUnsupported):
		problem(w, http.StatusNotImplemented, "Record version preconditions are not enabled.")
	case errors.Is(err, records.ErrRecordExists):
		problem(w, http.StatusPreconditionFailed, "A record with the supplied key already exists.")
	case errors.Is(err, records.ErrCreateConflict):
		problem(w, http.StatusConflict, "Record already exists or conflicts with existing data.")
	case errors.Is(err, records.ErrInvalidAlternateKey):
		problem(w, 400, "Invalid or unsupported alternate key.")
	case errors.Is(err, records.ErrInvalidUpdate):
		problem(w, 400, "Invalid, unsupported, or read-only record property.")
	case errors.Is(err, records.ErrForbidden):
		problem(w, 403, "Access denied.")
	case errors.Is(err, records.ErrNotFound):
		problem(w, 404, "Resource not found.")
	default:
		problem(w, 500, "Request could not be completed.")
	}
}
func unsupported(w http.ResponseWriter, allowed string) {
	w.Header().Set("Allow", allowed)
	problem(w, 405, "Method not allowed.")
}

// Authenticate the actual bearer and resolve local roles. A batch reuses
// this boundary for each independent operation or transaction group.
func (s *server) authenticate(w http.ResponseWriter, r *http.Request) (security.Principal, bool) {
	token := strings.Fields(r.Header.Get("Authorization"))
	if len(r.Header.Values("Authorization")) != 1 || len(token) != 2 || !strings.EqualFold(token[0], "Bearer") {
		w.Header().Set("WWW-Authenticate", "Bearer")
		problem(w, 401, "Bearer authentication required.")
		return security.Principal{}, false
	}
	id, err := s.auth.Verify(r.Context(), token[1])
	if err != nil {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		problem(w, 401, "Invalid access token.")
		return security.Principal{}, false
	}
	p, err := s.records.Principal(r.Context(), id.ObjectID, id.Groups)
	if err != nil {
		operationProblem(w, err)
		return security.Principal{}, false
	}
	if p.ID == "" {
		problem(w, 403, "Access denied.")
		return security.Principal{}, false
	}
	return p, true
}
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("OData-Version", "4.0")
	if !strings.HasPrefix(r.URL.Path, base) {
		problem(w, 404, "Resource not found.")
		return
	}
	p, authenticated := s.authenticate(w, r)
	if !authenticated {
		return
	}
	w.Header().Add("Vary", "Accept")
	if wantsStringNumbers(r.Header.Values("Accept")) {
		w = stringNumberWriter{w}
	}
	path := strings.TrimPrefix(r.URL.Path, base)
	for _, k := range []string{"If-Match", "If-None-Match", "If-Unmodified-Since", "If-Modified-Since"} {
		if len(r.Header.Values(k)) > 0 {
			// SDK capability rows are derived, not versioned stored records.
			// Do not inherit the generic keyed record ETag exemptions.
			if isSDKDiscoveryPath(path) {
				if r.Method == http.MethodGet && k == "If-None-Match" && nullCondition(r) && len(r.Header.Values("If-Match")) == 0 {
					continue
				}
				problem(w, 501, "Conditional SDK discovery is not implemented.")
				return
			}
			if ((isShareAction(path) || isUpdateMultiple(path) || isCreateMultiple(path) || isUpsertMultiple(path)) && isShareActionCondition(r, k)) || ((isShareInspection(path) || isPrincipalInspection(path)) && isShareInspectionCondition(r, k)) || isCustomWriteCondition(r, path, k) || isCustomReadCondition(r, path, k) || isReferenceCondition(r, path, k) {
				continue
			}
			problem(w, 501, "Conditional requests are not implemented.")
			return
		}
	}
	if path == entityDefinitionsSet || strings.HasPrefix(path, entityDefinitionsSet+"(") {
		s.serveMetadata(w, r, path, p.UILanguageID)
		return
	}
	if path == relationshipDefinitionsSet || strings.HasPrefix(path, relationshipDefinitionsSet+"(") || strings.HasPrefix(path, relationshipDefinitionsSet+"/") {
		s.serveRelationshipDefinitions(w, r, path)
		return
	}
	if path == globalChoicesSet || strings.HasPrefix(path, globalChoicesSet+"(") || strings.HasPrefix(path, globalChoicesSet+"/") {
		s.serveGlobalChoices(w, r, path, p.UILanguageID)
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
			sets, err := s.customReadSets(r.Context())
			if err != nil {
				operationProblem(w, err)
				return
			}
			csdl, err := serviceCSDL(sets)
			if err != nil {
				operationProblem(w, err)
				return
			}
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			_, _ = io.WriteString(w, csdl)
		case "WhoAmI", "WhoAmI()":
			jsonReply(w, 200, map[string]any{"@odata.context": "$metadata#Microsoft.Dynamics.CRM.WhoAmIResponse", "UserId": p.ID})
		default:
			sets, err := s.customReadSets(r.Context())
			if err != nil {
				operationProblem(w, err)
				return
			}
			entries := serviceEntries()
			for _, set := range sets {
				entries = append(entries, map[string]string{"name": set.EntitySet, "kind": "EntitySet", "url": set.EntitySet})
			}
			jsonReply(w, 200, map[string]any{"@odata.context": "$metadata", "value": entries})
		}
		return
	}
	if isPrincipalInspection(path) {
		s.servePrincipalInspection(w, r, p, path)
		return
	}
	if isShareInspection(path) {
		s.serveShareInspection(w, r, p, path)
		return
	}
	if isSDKDiscoveryPath(path) {
		s.serveSDKDiscovery(w, r, p, path)
		return
	}
	if set, ok := upsertMultiplePath(path); ok {
		s.serveUpsertMultiple(w, r, p, set)
		return
	}
	if set, ok := createMultiplePath(path); ok {
		s.serveCreateMultiple(w, r, p, set)
		return
	}
	if set, ok := updateMultiplePath(path); ok {
		s.serveUpdateMultiple(w, r, p, set)
		return
	}
	if isShareAction(path) {
		s.serveShareAction(w, r, p, path)
		return
	}
	if path == "$batch" {
		s.serveBatch(w, r)
		return
	}
	key := ""
	if path != entity {
		if !strings.HasPrefix(path, "accounts(") || !strings.HasSuffix(path, ")") {
			s.serveCustomRecord(w, r, p, path)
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
			a, err := s.records.Account(ctx, p, key)
			if err != nil {
				operationProblem(w, err)
				return
			}
			v := project(p, a, q.selects)
			v["@odata.context"] = "$metadata#accounts/$entity"
			jsonReply(w, 200, v)
			return
		}
		list, err := s.records.Accounts(ctx, p)
		if err != nil {
			operationProblem(w, err)
			return
		}
		filtered := make([]records.Account, 0, len(list))
		for _, a := range list {
			if q.match(a) {
				filtered = append(filtered, a)
			}
		}
		slices.SortFunc(filtered, func(a, b records.Account) int {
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
			resp["@odata.count"] = int64(n)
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
		a, err := s.records.CreateAccount(ctx, p, *in.name, secret)
		if err != nil {
			operationProblem(w, err)
			return
		}
		w.Header().Set("OData-EntityId", base+"accounts("+a.ID+")")
		if strings.EqualFold(strings.TrimSpace(r.Header.Get("Prefer")), "return=representation") {
			readable, readErr := s.records.Account(ctx, p, a.ID)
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
		if err := s.records.PatchAccount(ctx, p, key, in.name, in.secret); err != nil {
			operationProblem(w, err)
			return
		}
		w.WriteHeader(204)
	case http.MethodDelete:
		if err := s.records.DeleteAccount(ctx, p, key); err != nil {
			operationProblem(w, err)
			return
		}
		w.WriteHeader(204)
	default:
		unsupported(w, "GET, PATCH, DELETE")
	}
}
func project(p security.Principal, a records.Account, selected map[string]bool) map[string]any {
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

func (q query) match(a records.Account) bool {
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
