package api

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

const (
	grantAccessAction  = "GrantAccess"
	modifyAccessAction = "ModifyAccess"
	revokeAccessAction = "RevokeAccess"
)

func isShareAction(path string) bool {
	return path == grantAccessAction || path == modifyAccessAction || path == revokeAccessAction
}

// Microsoft's sample sends If-None-Match: null. It has no record-version
// meaning on this unbound action. Other preconditions remain unsupported.
func isShareActionCondition(r *http.Request, name string) bool {
	return r.Method == http.MethodPost && name == "If-None-Match" && nullCondition(r) &&
		len(r.Header.Values("If-Match")) == 0
}

func (s *server) serveShareAction(w http.ResponseWriter, r *http.Request, p security.Principal, action string) {
	if r.Method != http.MethodPost {
		unsupported(w, "POST")
		return
	}
	change, ok := decodeShareAction(w, r, action)
	if !ok {
		problem(w, 400, "Invalid or unsupported "+action+" payload.")
		return
	}
	writer, ok := s.records.(records.CustomMutationChangesetWriter)
	if !ok {
		problem(w, 501, action+" is not enabled.")
		return
	}
	if _, _, err := writer.ApplyCustomMutations(r.Context(), p, []records.CustomMutation{change}); err != nil {
		operationProblem(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Reject duplicate keys at every parsed object level, unknown fields,
// null objects and trailing JSON. RawMessage avoids case-insensitive
// struct-field matching and never interprets client strings as SQL.
func actionObject(raw []byte, count int) (map[string]json.RawMessage, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	out := make(map[string]json.RawMessage, count)
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		if err != nil || !ok || len(out) >= count {
			return nil, false
		}
		if _, exists := out[key]; exists {
			return nil, false
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil, false
		}
		out[key] = value
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') || len(out) != count {
		return nil, false
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, false
	}
	return out, true
}

func actionString(raw json.RawMessage) (string, bool) {
	var value *string
	if json.Unmarshal(raw, &value) != nil || value == nil {
		return "", false
	}
	return *value, true
}

func typedActionTarget(raw json.RawMessage) (records.TypedRecordTarget, bool) {
	obj, ok := actionObject(raw, 2)
	if !ok {
		return records.TypedRecordTarget{}, false
	}
	typ, ok := actionString(obj["@odata.type"])
	if !ok {
		return records.TypedRecordTarget{}, false
	}
	logical, ok := strings.CutPrefix(strings.TrimPrefix(typ, "#"), crmTypeNamespace)
	if !ok || !customProperty.MatchString(logical) {
		return records.TypedRecordTarget{}, false
	}
	for key, rawValue := range obj {
		if key == "@odata.type" {
			continue
		}
		id, ok := actionString(rawValue)
		if !ok || !customProperty.MatchString(key) || !guid.MatchString(id) {
			return records.TypedRecordTarget{}, false
		}
		return records.TypedRecordTarget{LogicalName: logical, PrimaryProperty: key, ID: strings.ToLower(id)}, true
	}
	return records.TypedRecordTarget{}, false
}

func decodeShareAction(w http.ResponseWriter, r *http.Request, action string) (records.CustomMutation, bool) {
	if !isShareAction(action) {
		return records.CustomMutation{}, false
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery || len(r.Header.Values("Prefer")) != 0 || len(r.Header.Values("Content-Type")) != 1 {
		return records.CustomMutation{}, false
	}
	typ, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || typ != "application/json" {
		return records.CustomMutation{}, false
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<10))
	if err != nil || !utf8.Valid(raw) {
		return records.CustomMutation{}, false
	}
	obj, ok := actionObject(raw, 2)
	if !ok {
		return records.CustomMutation{}, false
	}
	target, ok := typedActionTarget(obj["Target"])
	if !ok {
		return records.CustomMutation{}, false
	}
	var rights records.ShareRights
	recipientRaw := obj["Revokee"]
	if action != revokeAccessAction {
		access, ok := actionObject(obj["PrincipalAccess"], 2)
		if !ok {
			return records.CustomMutation{}, false
		}
		mask, ok := actionString(access["AccessMask"])
		if !ok {
			return records.CustomMutation{}, false
		}
		rights, ok = decodeShareRights(mask)
		if !ok {
			return records.CustomMutation{}, false
		}
		recipientRaw = access["Principal"]
	}
	recipient, ok := typedActionTarget(recipientRaw)
	if !ok {
		return records.CustomMutation{}, false
	}
	var entitySet, primary string
	switch recipient.LogicalName {
	case "systemuser":
		entitySet, primary = "systemusers", "systemuserid"
	case "team":
		entitySet, primary = "teams", "teamid"
	default:
		return records.CustomMutation{}, false
	}
	if recipient.PrimaryProperty != primary && recipient.PrimaryProperty != "ownerid" {
		return records.CustomMutation{}, false
	}
	share := &records.ShareTarget{
		TypedSource: &target, RecipientPrimaryProperty: recipient.PrimaryProperty,
		Recipient: records.RecordReference{EntitySet: entitySet, ID: recipient.ID},
	}
	if action == revokeAccessAction {
		return records.CustomMutation{RevokeShare: share}, true
	}
	grant := &records.ShareGrant{ShareTarget: *share, Rights: rights}
	if action == modifyAccessAction {
		return records.CustomMutation{ModifyShare: grant}, true
	}
	return records.CustomMutation{GrantShare: grant}, true
}

// Only the explicitly implemented rights are accepted, in either order.
// Numeric, duplicate, empty and unsupported flags fail closed.
func decodeShareRights(mask string) (records.ShareRights, bool) {
	var rights records.ShareRights
	for _, part := range strings.Split(mask, ",") {
		var right records.ShareRights
		switch strings.TrimSpace(part) {
		case "ReadAccess":
			right = records.ShareRead
		case "WriteAccess":
			right = records.ShareWrite
		case "DeleteAccess":
			right = records.ShareDelete
		case "AppendAccess":
			right = records.ShareAppend
		case "AppendToAccess":
			right = records.ShareAppendTo
		case "AssignAccess":
			right = records.ShareAssign
		default:
			return 0, false
		}
		if rights&right != 0 {
			return 0, false
		}
		rights |= right
	}
	return rights, rights.Valid()
}
