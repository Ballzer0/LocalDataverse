package api

import (
	"net/http"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

func customPropertyPath(path string) (records.RecordReference, string, bool) {
	prefix, property, found := strings.Cut(path, "/")
	if !found || !customProperty.MatchString(property) {
		return records.RecordReference{}, "", false
	}
	source, ok := parseCustomRecordAddress(prefix)
	return source, property, ok
}

func isPropertyWriteMethod(method string) bool {
	return method == http.MethodPut || method == http.MethodDelete
}

// Property writes never insert. Accept the ordinary weak row version,
// wildcard existence guard and documented null cache-bypass convention;
// no other conditional semantics are inferred from the property path.
func isPropertyWriteCondition(r *http.Request, header string) bool {
	if header != "If-Match" && header != "If-None-Match" {
		return false
	}
	if len(r.Header.Values("If-Match")) == 0 {
		return header == "If-None-Match" && nullCondition(r)
	}
	return (concreteVersion(r) != nil || wildcardCondition(r, "If-Match")) &&
		(len(r.Header.Values("If-None-Match")) == 0 || nullCondition(r))
}

func decodeCustomPropertyWrite(w http.ResponseWriter, r *http.Request, property string) (records.RecordUpdate, bool) {
	if !isPropertyWriteMethod(r.Method) || !customProperty.MatchString(property) ||
		r.URL.RawQuery != "" || r.URL.ForceQuery || len(r.Header.Values("Prefer")) > 0 {
		problem(w, 400, "Unsupported property write options.")
		return records.RecordUpdate{}, false
	}
	var value records.Scalar
	if r.Method == http.MethodDelete {
		if r.ContentLength != 0 {
			problem(w, 400, "Property deletion takes no request body.")
			return records.RecordUpdate{}, false
		}
	} else {
		body, ok := parseCustomObject(w, r, false)
		v, exists := body["value"]
		if !ok || !exists || len(body) != 1 {
			problem(w, 400, "Expected exactly one supported scalar value.")
			return records.RecordUpdate{}, false
		}
		value = v
	}
	return records.RecordUpdate{Fields: map[string]records.Scalar{property: value}, StructuralOnly: true}, true
}

func (s *server) serveCustomPropertyWrite(w http.ResponseWriter, r *http.Request, p security.Principal, source records.RecordReference, property string) {
	changes, ok := decodeCustomPropertyWrite(w, r, property)
	if !ok {
		return
	}
	var err error
	if source.Alternate != nil {
		writer, ok := s.records.(records.CustomAlternateWriter)
		if !ok {
			problem(w, 404, "Resource not found.")
			return
		}
		_, err = writer.UpdateCustomRecordByAlternateKey(r.Context(), p, source.EntitySet, source.Alternate, changes, concreteVersion(r))
	} else {
		writer, ok := s.records.(records.CustomUpdater)
		if !ok {
			problem(w, 404, "Resource not found.")
			return
		}
		err = writer.UpdateCustomRecord(r.Context(), p, source.EntitySet, source.ID, changes, concreteVersion(r))
	}
	if err != nil {
		operationProblem(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
