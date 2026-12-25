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

func customReferencePath(path string) (source records.RecordReference, nav string, child *records.RecordReference, ok bool) {
	prefix, tail, found := strings.Cut(path, "/")
	if !found {
		return
	}
	source, ok = parseCustomRecordAddress(prefix)
	if !ok {
		return
	}
	nav, child, ok = customReferenceTail(tail)
	return
}

// Parse the navigation suffix independently of the source identity.
func customReferenceTail(tail string) (nav string, child *records.RecordReference, ok bool) {
	nav, found := strings.CutSuffix(tail, "/$ref")
	if !found {
		return
	}
	if name, predicate, keyed := strings.Cut(nav, "("); keyed {
		nav = name
		if value, closed := strings.CutSuffix(predicate, ")"); closed && guid.MatchString(value) {
			child = &records.RecordReference{ID: strings.ToLower(value)}
		} else {
			key, valid := alternateKeyPredicate(predicate)
			if !valid {
				return
			}
			child = &records.RecordReference{Alternate: key}
		}
	}
	ok = customNavigationName.MatchString(nav)
	return
}

func isReferenceCondition(r *http.Request, path, header string) bool {
	_, _, _, ok := customReferencePath(path)
	return ok && isReferenceWriteCondition(r, header)
}

func isReferenceWriteCondition(r *http.Request, header string) bool {
	return header == "If-None-Match" && nullCondition(r) && len(r.Header.Values("If-Match")) == 0 &&
		(r.Method == http.MethodPut || r.Method == http.MethodPost || r.Method == http.MethodDelete)
}

func (s *server) serveCustomReference(w http.ResponseWriter, r *http.Request, p security.Principal, source records.RecordReference, nav string, child *records.RecordReference) {
	target, collection, valid := decodeCustomReference(w, r, child, parseLocalReference)
	if !valid {
		return
	}
	var err error
	if collection {
		writer, ok := s.records.(records.CustomCollectionReferenceWriter)
		if !ok {
			problem(w, 404, "Resource not found.")
			return
		}
		err = writer.ChangeCustomCollectionReference(r.Context(), p, source, nav, *target, r.Method == http.MethodDelete)
	} else {
		writer, ok := s.records.(records.CustomReferenceWriter)
		if !ok {
			problem(w, 404, "Resource not found.")
			return
		}
		err = writer.SetCustomReference(r.Context(), p, source, nav, target)
	}
	if err != nil {
		operationProblem(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Shared request validation for standalone and atomic collection reference writes.
func decodeCustomReference(w http.ResponseWriter, r *http.Request, child *records.RecordReference, resolve referenceParser) (*records.RecordReference, bool, bool) {
	if r.Method != http.MethodPut && r.Method != http.MethodPost && r.Method != http.MethodDelete {
		unsupported(w, "PUT, POST, DELETE")
		return nil, false, false
	}
	if len(r.Header.Values("Prefer")) > 0 || (r.URL.ForceQuery && r.URL.RawQuery == "") {
		problem(w, 400, "Reference writes do not support preferences or empty query options.")
		return nil, false, false
	}
	var target *records.RecordReference
	var collection bool
	switch r.Method {
	case http.MethodPut, http.MethodPost:
		if child != nil || r.URL.RawQuery != "" {
			problem(w, 400, "Reference association takes no child key or query options.")
			return nil, false, false
		}
		collection = r.Method == http.MethodPost
		target = parseReferenceBody(w, r, resolve)
		if target == nil {
			problem(w, 400, "Expected one absolute same-service @odata.id record reference.")
			return nil, false, false
		}
	case http.MethodDelete:
		if r.ContentLength != 0 {
			problem(w, 400, "Reference deletion takes no request body.")
			return nil, false, false
		}
		if child != nil {
			if r.URL.RawQuery != "" {
				problem(w, 400, "Specify only one child reference.")
				return nil, false, false
			}
			collection = true
			target = child
		} else if r.URL.RawQuery != "" {
			if len(r.URL.RawQuery) > 8192 {
				problem(w, 400, "Reference query too long.")
				return nil, false, false
			}
			query, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil || len(query) != 1 || len(query["$id"]) != 1 {
				problem(w, 400, "Expected exactly one $id reference.")
				return nil, false, false
			}
			collection = true
			target = parseLocalReference(r, query["$id"][0])
			if target == nil {
				problem(w, 400, "Expected an absolute same-service $id record reference.")
				return nil, false, false
			}
		}
	}
	return target, collection, true
}

type referenceParser func(*http.Request, string) *records.RecordReference

func parseReferenceBody(w http.ResponseWriter, r *http.Request, resolve referenceParser) *records.RecordReference {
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
	return resolve(r, reference)
}

// Decode the URI path exactly once. A literal fragment is never part of a
// reference; percent-encoded characters are validated by the key grammar.
// Only direct same-origin absolute references are allowed; no URL is fetched.
func parseLocalReference(r *http.Request, reference string) *records.RecordReference {
	if strings.Contains(reference, "#") {
		return nil
	}
	u, err := url.ParseRequestURI(reference)
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if err != nil || u.Scheme != scheme || u.Host == "" || !strings.EqualFold(u.Host, r.Host) ||
		u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		!strings.HasPrefix(u.Path, base) {
		return nil
	}
	return parseDecodedReference(u, strings.TrimPrefix(u.Path, base))
}

func parseDecodedReference(u *url.URL, path string) *records.RecordReference {
	key := customKeyedPath.FindStringSubmatch(path)
	if key != nil && key[1] != entity && guid.MatchString(key[2]) {
		// Preserve the existing canonical GUID URI restriction.
		if u.RawPath != "" && u.RawPath != u.Path {
			return nil
		}
		return &records.RecordReference{EntitySet: key[1], ID: strings.ToLower(key[2])}
	}
	set, alternate, ok := alternateKeyPath(path)
	if !ok || set == entity {
		return nil
	}
	return &records.RecordReference{EntitySet: set, Alternate: alternate}
}

// Dataverse binding values may be relative to the service root, with an
// optional leading slash, or absolute same-origin references.
func parseBindReference(r *http.Request, value string) *records.RecordReference {
	if strings.Contains(value, "#") || strings.HasPrefix(value, "//") {
		return nil
	}
	if strings.Contains(value, "://") {
		return parseLocalReference(r, value)
	}
	u, err := url.ParseRequestURI("/" + strings.TrimPrefix(value, "/"))
	if err != nil || u.Scheme != "" || u.Host != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil
	}
	path := strings.TrimPrefix(u.Path, "/")
	if strings.HasPrefix(u.Path, base) {
		path = strings.TrimPrefix(u.Path, base)
	}
	return parseDecodedReference(u, path)
}
