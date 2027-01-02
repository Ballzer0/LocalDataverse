package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

const updateMultipleAction = "Microsoft.Dynamics.CRM.UpdateMultiple"
const bulkRequestLimit = 4 << 20

func updateMultiplePath(path string) (string, bool) {
	set, ok := strings.CutSuffix(path, "/"+updateMultipleAction)
	return set, ok && customProperty.MatchString(set)
}
func isUpdateMultiple(path string) bool { _, ok := updateMultiplePath(path); return ok }

func (s *server) serveUpdateMultiple(w http.ResponseWriter, r *http.Request, p security.Principal, set string) {
	if r.Method != http.MethodPost {
		unsupported(w, "POST")
		return
	}
	change, ok := decodeUpdateMultiple(w, r, set)
	if !ok {
		problem(w, 400, "Invalid or unsupported UpdateMultiple Targets payload.")
		return
	}
	writer, ok := s.records.(records.CustomMutationChangesetWriter)
	if !ok {
		problem(w, 501, "UpdateMultiple is not enabled.")
		return
	}
	if _, _, err := writer.ApplyCustomMutations(r.Context(), p, []records.CustomMutation{change}); err != nil {
		operationProblem(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Strictly parse the bounded action envelope. Only scalar properties
// cross this port; exact table identity and named primary are validated
// inside the same mutation transaction as the capability and row policy.
func decodeUpdateMultiple(w http.ResponseWriter, r *http.Request, set string) (records.CustomMutation, bool) {
	targets, ok := decodeBulkTargets(w, r, set)
	if !ok {
		return records.CustomMutation{}, false
	}
	return records.CustomMutation{UpdateMultiple: &records.RecordUpdateMultiple{EntitySet: set, Targets: targets}}, true
}

func decodeBulkTargets(w http.ResponseWriter, r *http.Request, set string) ([]records.BulkScalarTarget, bool) {
	return decodeBulkTargetsMode(w, r, set, false)
}

func decodeBulkTargetsMode(w http.ResponseWriter, r *http.Request, set string, allowAlternate bool) ([]records.BulkScalarTarget, bool) {
	var bad []records.BulkScalarTarget
	if r.URL.RawQuery != "" || r.URL.ForceQuery || len(r.Header.Values("Prefer")) != 0 || !customProperty.MatchString(set) {
		return bad, false
	}
	d, stringNumbers, ok := readCustomJSON(w, r, bulkRequestLimit)
	if !ok {
		return bad, false
	}
	expect := func(want any) bool { value, err := d.Token(); return err == nil && value == want }
	if !expect(json.Delim('{')) || !expect("Targets") || !expect(json.Delim('[')) {
		return bad, false
	}
	var targets []records.BulkScalarTarget
	for d.More() {
		if len(targets) >= records.MaxMutationUnits || !expect(json.Delim('{')) {
			return bad, false
		}
		target := records.BulkScalarTarget{Fields: map[string]records.Scalar{}}
		for d.More() {
			tok, err := d.Token()
			name, ok := tok.(string)
			if err != nil || !ok {
				return bad, false
			}
			var raw any
			if err = d.Decode(&raw); err != nil {
				return bad, false
			}
			if name == "@odata.type" {
				if target.LogicalName != "" {
					return bad, false
				}
				typ, ok := raw.(string)
				if !ok {
					return bad, false
				}
				logical, ok := strings.CutPrefix(strings.TrimPrefix(typ, "#"), crmTypeNamespace)
				if !ok || !customProperty.MatchString(logical) {
					return bad, false
				}
				target.LogicalName = logical
				continue
			}
			if name == "@odata.id" && allowAlternate {
				if target.Alternate != nil {
					return bad, false
				}
				value, ok := raw.(string)
				if !ok {
					return bad, false
				}
				key, ok := parseBulkAlternate(set, value)
				if !ok {
					return bad, false
				}
				target.Alternate = key
				continue
			}
			if !customProperty.MatchString(name) || len(target.Fields) >= records.MaxBulkFields {
				return bad, false
			}
			if _, exists := target.Fields[name]; exists {
				return bad, false
			}
			value, ok := decodeCustomScalar(raw, stringNumbers)
			if !ok {
				return bad, false
			}
			target.Fields[name] = value
		}
		if !expect(json.Delim('}')) || target.LogicalName == "" || len(target.Fields) == 0 {
			return bad, false
		}
		targets = append(targets, target)
	}
	if !expect(json.Delim(']')) || !expect(json.Delim('}')) || len(targets) == 0 {
		return bad, false
	}
	if _, err := d.Token(); err != io.EOF {
		return bad, false
	}
	return targets, true
}
