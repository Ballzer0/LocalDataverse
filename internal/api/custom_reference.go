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

func customReferencePath(path string) (set, id, nav string, ok bool) {
	prefix, tail, found := strings.Cut(path, "/")
	if !found {
		return
	}
	nav, found = strings.CutSuffix(tail, "/$ref")
	key := customKeyedPath.FindStringSubmatch(prefix)
	if !found || key == nil || key[1] == entity || !guid.MatchString(key[2]) || !customNavigationName.MatchString(nav) {
		return "", "", "", false
	}
	return key[1], strings.ToLower(key[2]), nav, true
}

func isReferenceCondition(r *http.Request, path, header string) bool {
	if header != "If-None-Match" || !nullCondition(r) || len(r.Header.Values("If-Match")) != 0 ||
		(r.Method != http.MethodPut && r.Method != http.MethodDelete) {
		return false
	}
	_, _, _, ok := customReferencePath(path)
	return ok
}

func (s *server) serveCustomReference(w http.ResponseWriter, r *http.Request, p security.Principal, set, id, nav string) {
	if r.Method != http.MethodPut && r.Method != http.MethodDelete {
		unsupported(w, "PUT, DELETE")
		return
	}
	writer, ok := s.records.(records.CustomReferenceWriter)
	if !ok {
		problem(w, 404, "Resource not found.")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery || len(r.Header.Values("Prefer")) > 0 {
		problem(w, 400, "Reference writes do not support query options or preferences.")
		return
	}
	var target *records.RecordReference
	if r.Method == http.MethodPut {
		target = parseReferenceBody(w, r)
		if target == nil {
			problem(w, 400, "Expected one absolute same-service @odata.id GUID reference.")
			return
		}
	} else if r.ContentLength != 0 {
		problem(w, 400, "Reference deletion takes no request body.")
		return
	}
	if err := writer.SetCustomReference(r.Context(), p, set, id, nav, target); err != nil {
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
	key := customKeyedPath.FindStringSubmatch(strings.TrimPrefix(u.Path, base))
	if key == nil || key[1] == entity || !guid.MatchString(key[2]) {
		return nil
	}
	return &records.RecordReference{EntitySet: key[1], ID: strings.ToLower(key[2])}
}
