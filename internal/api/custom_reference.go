package api

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

func customReferencePath(path string) (set, id, nav, childID string, ok bool) {
	prefix, tail, found := strings.Cut(path, "/")
	if !found {
		return
	}
	nav, found = strings.CutSuffix(tail, "/$ref")
	key := customKeyedPath.FindStringSubmatch(prefix)
	if !found || key == nil || key[1] == entity || !guid.MatchString(key[2]) {
		return "", "", "", "", false
	}
	if name, child, keyed := strings.Cut(nav, "("); keyed {
		value, closed := strings.CutSuffix(child, ")")
		if !closed || !guid.MatchString(value) {
			return "", "", "", "", false
		}
		nav, childID = name, strings.ToLower(value)
	}
	if !customNavigationName.MatchString(nav) {
		return "", "", "", "", false
	}
	return key[1], strings.ToLower(key[2]), nav, childID, true
}

func isReferenceCondition(r *http.Request, path, header string) bool {
	if header != "If-None-Match" || !nullCondition(r) || len(r.Header.Values("If-Match")) != 0 ||
		(r.Method != http.MethodPut && r.Method != http.MethodPost && r.Method != http.MethodDelete) {
		return false
	}
	_, _, _, _, ok := customReferencePath(path)
	return ok
}

func (s *server) serveCustomReference(w http.ResponseWriter, r *http.Request, p security.Principal, set, id, nav, childID string) {
	if r.Method != http.MethodPut && r.Method != http.MethodPost && r.Method != http.MethodDelete {
		unsupported(w, "PUT, POST, DELETE")
		return
	}
	if len(r.Header.Values("Prefer")) > 0 || (r.URL.ForceQuery && r.URL.RawQuery == "") {
		problem(w, 400, "Reference writes do not support preferences or empty query options.")
		return
	}
	var target *records.RecordReference
	var collection bool
	switch r.Method {
	case http.MethodPut, http.MethodPost:
		if childID != "" || r.URL.RawQuery != "" {
			problem(w, 400, "Reference association takes no child key or query options.")
			return
		}
		collection = r.Method == http.MethodPost
		target = parseReferenceBody(w, r)
		if target == nil {
			problem(w, 400, "Expected one absolute same-service @odata.id GUID reference.")
			return
		}
	case http.MethodDelete:
		if r.ContentLength != 0 {
			problem(w, 400, "Reference deletion takes no request body.")
			return
		}
		if childID != "" {
			if r.URL.RawQuery != "" {
				problem(w, 400, "Specify only one child reference.")
				return
			}
			collection = true
			target = &records.RecordReference{ID: childID}
		} else if r.URL.RawQuery != "" {
			if len(r.URL.RawQuery) > 8192 {
				problem(w, 400, "Reference query too long.")
				return
			}
			query, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil || len(query) != 1 || len(query["$id"]) != 1 {
				problem(w, 400, "Expected exactly one $id reference.")
				return
			}
			collection = true
			target = parseLocalReference(r, query["$id"][0])
			if target == nil {
				problem(w, 400, "Expected an absolute same-service $id GUID reference.")
				return
			}
		}
	}
	var err error
	if collection {
		writer, ok := s.records.(records.CustomCollectionReferenceWriter)
		if !ok {
			problem(w, 404, "Resource not found.")
			return
		}
		err = writer.ChangeCustomCollectionReference(r.Context(), p, set, id, nav, *target, r.Method == http.MethodDelete)
	} else {
		writer, ok := s.records.(records.CustomReferenceWriter)
		if !ok {
			problem(w, 404, "Resource not found.")
			return
		}
		err = writer.SetCustomReference(r.Context(), p, set, id, nav, target)
	}
	if err != nil {
		operationProblem(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func parseReferenceBody(w http.ResponseWriter, r *http.Request) *records.RecordReference {
	if len(r.Header.Values("Content-Type")) != 1 {
		return nil
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return nil
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<10))
	if err != nil || !utf8.Valid(raw) {
		return nil
	}
	d := json.NewDecoder(strings.NewReader(string(raw)))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil
	}
	if tok, err := d.Token(); err != nil || tok != "@odata.id" {
		return nil
	}
	var reference string
	if err := d.Decode(&reference); err != nil {
		return nil
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return nil
	}
	if _, err := d.Token(); err != io.EOF {
		return nil
	}
	return parseLocalReference(r, reference)
}

func parseLocalReference(r *http.Request, reference string) *records.RecordReference {
	u, err := url.ParseRequestURI(reference)
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	// Only compare the current direct request's origin. Never trust a
	// forwarded host/scheme or make an HTTP request to a reference URL.
	if err != nil || u.Scheme != scheme || u.Host == "" || !strings.EqualFold(u.Host, r.Host) ||
		u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		u.RawPath != "" && u.RawPath != u.Path || !strings.HasPrefix(u.Path, base) {
		return nil
	}
	return parseReferenceKey(strings.TrimPrefix(u.Path, base))
}

func parseReferenceKey(path string) *records.RecordReference {
	key := customKeyedPath.FindStringSubmatch(path)
	if key == nil || key[1] == entity || !guid.MatchString(key[2]) {
		return nil
	}
	return &records.RecordReference{EntitySet: key[1], ID: strings.ToLower(key[2])}
}

// Dataverse binding values may be relative to the service root, with an
// optional leading slash, or absolute same-origin references.
func parseBindReference(r *http.Request, value string) *records.RecordReference {
	if strings.HasPrefix(value, base) {
		return parseReferenceKey(strings.TrimPrefix(value, base))
	}
	if ref := parseReferenceKey(strings.TrimPrefix(value, "/")); ref != nil {
		return ref
	}
	return parseLocalReference(r, value)
}
