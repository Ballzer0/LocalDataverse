package api

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

const upsertMultipleAction = "Microsoft.Dynamics.CRM.UpsertMultiple"

func upsertMultiplePath(path string) (string, bool) {
	set, ok := strings.CutSuffix(path, "/"+upsertMultipleAction)
	return set, ok && customProperty.MatchString(set)
}
func isUpsertMultiple(path string) bool { _, ok := upsertMultiplePath(path); return ok }

// The documented @odata.id is a relative entity-set alternate address,
// not a network request, reference binding or Content-ID substitution.
func parseBulkAlternate(set, value string) (records.AlternateKey, bool) {
	if !strings.HasPrefix(value, set+"(") || strings.Contains(value, "#") {
		return nil, false
	}
	u, err := url.ParseRequestURI("/" + value)
	if err != nil || u.RawQuery != "" || u.ForceQuery || u.Scheme != "" || u.Host != "" {
		return nil, false
	}
	ref, ok := parseCustomRecordAddress(strings.TrimPrefix(u.Path, "/"))
	if !ok || ref.EntitySet != set || ref.Alternate == nil {
		return nil, false
	}
	// This slice uses scalar alternate addresses only.
	for name := range ref.Alternate {
		if !customProperty.MatchString(name) {
			return nil, false
		}
	}
	return ref.Alternate, true
}
func decodeUpsertMultiple(w http.ResponseWriter, r *http.Request, set string) (records.CustomMutation, bool) {
	targets, ok := decodeBulkTargetsMode(w, r, set, true)
	if !ok {
		return records.CustomMutation{}, false
	}
	return records.CustomMutation{UpsertMultiple: &records.RecordUpsertMultiple{EntitySet: set, Targets: targets}}, true
}
func (s *server) serveUpsertMultiple(w http.ResponseWriter, r *http.Request, p security.Principal, set string) {
	if r.Method != http.MethodPost {
		unsupported(w, "POST")
		return
	}
	change, ok := decodeUpsertMultiple(w, r, set)
	if !ok {
		problem(w, 400, "Invalid or unsupported UpsertMultiple Targets payload.")
		return
	}
	writer, ok := s.records.(records.CustomMutationChangesetWriter)
	if !ok {
		problem(w, 501, "UpsertMultiple is not enabled.")
		return
	}
	if _, _, err := writer.ApplyCustomMutations(r.Context(), p, []records.CustomMutation{change}); err != nil {
		operationProblem(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
