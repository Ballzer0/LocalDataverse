package api

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

const principalAccessFunction = "RetrievePrincipalAccess"
const principalAccessQualified = crmTypeNamespace + principalAccessFunction

var principalAccessPath = regexp.MustCompile(`^Microsoft\.Dynamics\.CRM\.RetrievePrincipalAccess\(Target=(@[A-Za-z][A-Za-z0-9_]{0,31})\)$`)

func isPrincipalInspection(path string) bool {
	_, tail, ok := strings.Cut(path, "/")
	return ok && (tail == principalAccessQualified || strings.HasPrefix(tail, principalAccessQualified+"("))
}

func decodePrincipalAccess(r *http.Request, path string) (string, records.RecordReference, bool) {
	binding, tail, ok := strings.Cut(path, "/")
	if !ok {
		return "", records.RecordReference{}, false
	}
	user := customKeyedPath.FindStringSubmatch(binding)
	fn := principalAccessPath.FindStringSubmatch(tail)
	if user == nil || user[1] != "systemusers" || !guid.MatchString(user[2]) || fn == nil {
		return "", records.RecordReference{}, false
	}
	target, ok := decodeInspectionTarget(r, fn[1])
	return strings.ToLower(user[2]), target, ok
}

func principalAccessText(rights records.RecordAccessRights) string {
	var names []string
	for _, right := range []struct {
		bit  records.RecordAccessRights
		name string
	}{
		{records.AccessRead, "ReadAccess"}, {records.AccessWrite, "WriteAccess"}, {records.AccessDelete, "DeleteAccess"}, {records.AccessShare, "ShareAccess"}, {records.AccessAssign, "AssignAccess"},
	} {
		if rights&right.bit != 0 {
			names = append(names, right.name)
		}
	}
	if len(names) == 0 {
		return "None"
	}
	return strings.Join(names, ", ")
}

func (s *server) servePrincipalInspection(w http.ResponseWriter, r *http.Request, p security.Principal, path string) {
	if r.Method != http.MethodGet {
		unsupported(w, "GET")
		return
	}
	bound, target, ok := decodePrincipalAccess(r, path)
	if !ok {
		problem(w, 400, "Invalid or unsupported principal access parameters.")
		return
	}
	reader, ok := s.records.(records.PrincipalAccessInspector)
	if !ok {
		problem(w, 501, principalAccessFunction+" is not enabled.")
		return
	}
	rights, err := reader.PrincipalAccess(r.Context(), p, bound, target)
	if err != nil {
		operationProblem(w, err)
		return
	}
	jsonReply(w, 200, map[string]any{"@odata.context": "$metadata#" + crmTypeNamespace + "RetrievePrincipalAccessResponse", "AccessRights": principalAccessText(rights)})
}
