package api

import (
	"net/http"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

const createMultipleAction = "Microsoft.Dynamics.CRM.CreateMultiple"

func createMultiplePath(path string) (string, bool) {
	set, ok := strings.CutSuffix(path, "/"+createMultipleAction)
	return set, ok && customProperty.MatchString(set)
}
func isCreateMultiple(path string) bool { _, ok := createMultiplePath(path); return ok }
func bulkActionDecoder(path string) (string, func(http.ResponseWriter, *http.Request, string) (records.CustomMutation, bool), bool) {
	if set, ok := updateMultiplePath(path); ok {
		return set, decodeUpdateMultiple, true
	}
	if set, ok := createMultiplePath(path); ok {
		return set, decodeCreateMultiple, true
	}
	if set, ok := upsertMultiplePath(path); ok {
		return set, decodeUpsertMultiple, true
	}
	return "", nil, false
}
func decodeCreateMultiple(w http.ResponseWriter, r *http.Request, set string) (records.CustomMutation, bool) {
	targets, ok := decodeBulkTargets(w, r, set)
	if !ok {
		return records.CustomMutation{}, false
	}
	return records.CustomMutation{CreateMultiple: &records.RecordCreateMultiple{EntitySet: set, Targets: targets}}, true
}
func validBulkIDs(ids []string, count int) bool {
	if len(ids) != count {
		return false
	}
	for _, id := range ids {
		if !guid.MatchString(id) {
			return false
		}
	}
	return true
}
func writeCreateMultipleResult(w http.ResponseWriter, ids []string) {
	jsonReply(w, http.StatusOK, map[string]any{"@odata.context": "$metadata#Microsoft.Dynamics.CRM.CreateMultipleResponse", "Ids": ids})
}
func (s *server) serveCreateMultiple(w http.ResponseWriter, r *http.Request, p security.Principal, set string) {
	if r.Method != http.MethodPost {
		unsupported(w, "POST")
		return
	}
	change, ok := decodeCreateMultiple(w, r, set)
	if !ok {
		problem(w, 400, "Invalid or unsupported CreateMultiple Targets payload.")
		return
	}
	writer, ok := s.records.(records.CustomMutationChangesetWriter)
	if !ok {
		problem(w, 501, "CreateMultiple is not enabled.")
		return
	}
	results, _, err := writer.ApplyCustomMutations(r.Context(), p, []records.CustomMutation{change})
	if err != nil {
		operationProblem(w, err)
		return
	}
	if len(results) != 1 || !validBulkIDs(results[0].RecordIDs, len(change.CreateMultiple.Targets)) {
		problem(w, 500, "Mutation group committed but its response could not be encoded.")
		return
	}
	writeCreateMultipleResult(w, results[0].RecordIDs)
}
