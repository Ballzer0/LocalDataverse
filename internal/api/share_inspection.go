package api

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

const sharedPrincipalsFunction = "RetrieveSharedPrincipalsAndAccess"

var sharedPrincipalsPath = regexp.MustCompile(`^RetrieveSharedPrincipalsAndAccess\(Target=(@[A-Za-z][A-Za-z0-9_]{0,31})\)$`)

// Microsoft's examples use a single-quoted object. Accept only its exact
// singleton @odata.id shape, alongside strict JSON, never general quote
// rewriting or arbitrary OData expressions.
var singleQuotedTarget = regexp.MustCompile(`^\{\s*'@odata\.id'\s*:\s*'([a-z][a-z0-9_]{0,62}\([0-9a-fA-F-]+\))'\s*\}$`)

func isShareInspection(path string) bool {
	return path == sharedPrincipalsFunction || strings.HasPrefix(path, sharedPrincipalsFunction+"(")
}

func isShareInspectionCondition(r *http.Request, name string) bool {
	return r.Method == http.MethodGet && name == "If-None-Match" && nullCondition(r) &&
		len(r.Header.Values("If-Match")) == 0
}

func decodeSharedPrincipals(r *http.Request, path string) (records.RecordReference, bool) {
	var target records.RecordReference
	match := sharedPrincipalsPath.FindStringSubmatch(path)
	if match == nil {
		return target, false
	}
	return decodeInspectionTarget(r, match[1])
}

func decodeInspectionTarget(r *http.Request, alias string) (records.RecordReference, bool) {
	var target records.RecordReference
	if len(r.URL.RawQuery) > 4096 || len(r.Header.Values("Prefer")) != 0 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		return target, false
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q) != 1 || len(q[alias]) != 1 {
		return target, false
	}
	raw := q[alias][0]
	if !utf8.ValidString(raw) {
		return target, false
	}
	var ref string
	if obj, ok := actionObject([]byte(raw), 1); ok {
		ref, ok = actionString(obj["@odata.id"])
		if !ok {
			return target, false
		}
	} else if m := singleQuotedTarget.FindStringSubmatch(raw); m != nil {
		ref = m[1]
	} else {
		return target, false
	}
	parts := customKeyedPath.FindStringSubmatch(ref)
	if parts == nil || parts[1] == entity || !guid.MatchString(parts[2]) {
		return target, false
	}
	return records.RecordReference{EntitySet: parts[1], ID: strings.ToLower(parts[2])}, true
}

func shareMaskText(rights records.ShareRights) string {
	var names []string
	for _, right := range []struct {
		bit  records.ShareRights
		name string
	}{{records.ShareRead, "ReadAccess"}, {records.ShareWrite, "WriteAccess"}, {records.ShareAppend, "AppendAccess"}, {records.ShareAppendTo, "AppendToAccess"}, {records.ShareDelete, "DeleteAccess"}, {records.ShareAssign, "AssignAccess"}} {
		if rights&right.bit != 0 {
			names = append(names, right.name)
		}
	}
	return strings.Join(names, ", ")
}

func (s *server) serveShareInspection(w http.ResponseWriter, r *http.Request, p security.Principal, path string) {
	if r.Method != http.MethodGet {
		unsupported(w, "GET")
		return
	}
	target, ok := decodeSharedPrincipals(r, path)
	if !ok {
		problem(w, 400, "Invalid or unsupported Target parameter.")
		return
	}
	reader, ok := s.records.(records.ShareInspector)
	if !ok {
		problem(w, 501, sharedPrincipalsFunction+" is not enabled.")
		return
	}
	principals, err := reader.SharedPrincipals(r.Context(), p, target)
	if errors.Is(err, records.ErrListLimit) {
		problem(w, 413, "Shared principal limit exceeded.")
		return
	}
	if err != nil {
		operationProblem(w, err)
		return
	}
	items := make([]map[string]any, 0, len(principals))
	for _, item := range principals {
		items = append(items, map[string]any{
			"AccessMask": shareMaskText(item.Rights),
			"Principal":  map[string]string{"@odata.type": "#" + crmTypeNamespace + item.LogicalName, item.PrimaryProperty: item.ID},
		})
	}
	jsonReply(w, 200, map[string]any{
		"@odata.context":    "$metadata#" + crmTypeNamespace + "RetrieveSharedPrincipalsAndAccessResponse",
		"PrincipalAccesses": items,
	})
}
