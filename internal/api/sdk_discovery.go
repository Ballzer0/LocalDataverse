package api

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

const sdkMessageSet = "sdkmessages"
const sdkFilterSet = "sdkmessagefilters"

func isSDKDiscoveryPath(path string) bool {
	for _, set := range []string{sdkMessageSet, sdkFilterSet} {
		if path == set || strings.HasPrefix(path, set+"(") || strings.HasPrefix(path, set+"/") {
			return true
		}
	}
	return false
}

type sdkAddress struct {
	set, id           string
	messageNavigation bool
}

func parseSDKAddress(path string) (sdkAddress, bool) {
	if path == sdkMessageSet || path == sdkFilterSet {
		return sdkAddress{set: path}, true
	}
	prefix, tail, nav := strings.Cut(path, "/")
	if nav && (tail != "sdkmessageid" || !strings.HasPrefix(prefix, sdkFilterSet+"(")) {
		return sdkAddress{}, false
	}
	match := customKeyedPath.FindStringSubmatch(prefix)
	if match == nil || (match[1] != sdkMessageSet && match[1] != sdkFilterSet) || !guid.MatchString(match[2]) {
		return sdkAddress{}, false
	}
	return sdkAddress{set: match[1], id: strings.ToLower(match[2]), messageNavigation: nav}, true
}

type sdkReadOptions struct {
	query         records.SDKDiscoveryQuery
	selects       map[string]bool
	selectText    string
	expand, count bool
}

var sdkNameLiteral = regexp.MustCompile(`^'[A-Za-z][A-Za-z0-9_]{0,62}'$`)

// Deliberately closed equality/alias grammar for the documented capability
// queries. Aliases are decoded as exact literals, never substituted into
// a filter expression. Unknown operators, paths and unused aliases fail.
func parseSDKFilter(text, set string, aliases map[string]string) (logical, message string, ok bool) {
	parts := strings.Fields(text)
	if len(parts) != 3 && len(parts) != 7 {
		return "", "", false
	}
	used := map[string]bool{}
	for i := 0; i < len(parts); i += 4 {
		if parts[i+1] != "eq" || (i > 0 && parts[i-1] != "and") {
			return "", "", false
		}
		token := parts[i+2]
		if strings.HasPrefix(token, "@") {
			var found bool
			token, found = aliases[token]
			if !found {
				return "", "", false
			}
			used[parts[i+2]] = true
		}
		if !sdkNameLiteral.MatchString(token) {
			return "", "", false
		}
		value := token[1 : len(token)-1]
		switch parts[i] {
		case "primaryobjecttypecode":
			if set != sdkFilterSet || logical != "" || !customProperty.MatchString(value) {
				return "", "", false
			}
			logical = value
		case "sdkmessageid/name":
			if set != sdkFilterSet || message != "" {
				return "", "", false
			}
			message = value
		case "name":
			if set != sdkMessageSet || message != "" {
				return "", "", false
			}
			message = value
		default:
			return "", "", false
		}
	}
	return logical, message, len(used) == len(aliases)
}

func parseSDKReadOptions(raw string, address sdkAddress) (sdkReadOptions, bool) {
	var out sdkReadOptions
	out.query = records.SDKDiscoveryQuery{EntitySet: address.set, ID: address.id, Top: -1}
	if len(raw) > 8192 {
		return out, false
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return out, false
	}
	propsSet := address.set
	if address.messageNavigation {
		propsSet = sdkMessageSet
	}
	aliases := map[string]string{}
	filter := ""
	for key, list := range values {
		if len(list) != 1 || list[0] == "" {
			return out, false
		}
		value := list[0]
		switch key {
		case "$select":
			out.selects = map[string]bool{}
			for _, name := range strings.Split(value, ",") {
				if out.selects[name] {
					return out, false
				}
				switch name {
				case "sdkmessageid":
					if propsSet != sdkMessageSet {
						return out, false
					}
				case "name":
				case "sdkmessagefilterid", "primaryobjecttypecode", "_sdkmessageid_value":
					if propsSet != sdkFilterSet {
						return out, false
					}
				default:
					return out, false
				}
				out.selects[name] = true
			}
			out.selectText = value
		case "$filter":
			if address.id != "" {
				return out, false
			}
			filter = value
		case "$top":
			if address.id != "" || !customTop.MatchString(value) {
				return out, false
			}
			n, err := strconv.Atoi(value)
			if err != nil || n > records.MaxCustomTop {
				return out, false
			}
			out.query.Top = n
		case "$count":
			if address.id != "" || (value != "true" && value != "false") {
				return out, false
			}
			out.count = value == "true"
		case "$expand":
			if propsSet != sdkFilterSet || (value != "sdkmessageid" && value != "sdkmessageid($select=name)") {
				return out, false
			}
			out.expand = true
		default:
			if !customAliasName.MatchString(key) {
				return out, false
			}
			aliases[key] = value
		}
	}
	if filter != "" {
		logical, message, ok := parseSDKFilter(filter, address.set, aliases)
		if !ok {
			return out, false
		}
		out.query.LogicalName, out.query.MessageName = logical, message
	} else if len(aliases) != 0 {
		return out, false
	}
	return out, true
}

func sdkRowPayload(row records.SDKDiscoveryRow, set string, selected map[string]bool, expand bool) map[string]any {
	include := func(name string) bool { return selected == nil || selected[name] }
	out := map[string]any{}
	if set == sdkMessageSet {
		out["sdkmessageid"] = row.ID
		if include("name") {
			out["name"] = row.Name
		}
		return out
	}
	out["sdkmessagefilterid"] = row.ID
	if include("name") {
		out["name"] = row.Name
	}
	if include("primaryobjecttypecode") {
		out["primaryobjecttypecode"] = row.LogicalName
	}
	if include("_sdkmessageid_value") {
		out["_sdkmessageid_value"] = row.MessageID
	}
	if expand {
		out["sdkmessageid"] = map[string]any{"sdkmessageid": row.MessageID, "name": row.Name}
	}
	return out
}

func (s *server) serveSDKDiscovery(w http.ResponseWriter, r *http.Request, p security.Principal, path string) {
	address, ok := parseSDKAddress(path)
	if !ok {
		problem(w, 404, "Resource not found.")
		return
	}
	if r.Method != http.MethodGet {
		unsupported(w, "GET")
		return
	}
	if r.URL.ForceQuery && r.URL.RawQuery == "" || len(r.Header.Values("Prefer")) != 0 {
		problem(w, 400, "Unsupported SDK message query options.")
		return
	}
	opts, ok := parseSDKReadOptions(r.URL.RawQuery, address)
	if !ok {
		problem(w, 400, "Unsupported SDK message query options.")
		return
	}
	reader, ok := s.records.(records.SDKDiscoveryReader)
	if !ok {
		problem(w, 501, "SDK message discovery is not enabled.")
		return
	}
	rows, total, err := reader.SDKDiscovery(r.Context(), p, opts.query)
	if errors.Is(err, records.ErrListLimit) {
		problem(w, 413, "SDK message result limit exceeded; filter or use $top.")
		return
	}
	if err != nil {
		operationProblem(w, err)
		return
	}
	set := address.set
	if address.messageNavigation {
		set = sdkMessageSet
	}
	contextURL := "$metadata#" + set
	if opts.selectText != "" {
		contextURL += "(" + opts.selectText + ")"
	}
	if address.id != "" {
		if len(rows) != 1 {
			operationProblem(w, records.ErrNotFound)
			return
		}
		row := rows[0]
		if address.messageNavigation {
			row.ID = row.MessageID
		}
		out := sdkRowPayload(row, set, opts.selects, opts.expand)
		out["@odata.context"] = contextURL + "/$entity"
		jsonReply(w, 200, out)
		return
	}
	values := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		values = append(values, sdkRowPayload(row, set, opts.selects, opts.expand))
	}
	out := map[string]any{"@odata.context": contextURL, "value": values}
	if opts.count {
		out["@odata.count"] = int64(total)
	}
	jsonReply(w, 200, out)
}
