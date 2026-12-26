package api

import (
	"github.com/Ballzer0/LocalDataverse/internal/decimal"
	"mime"
	"net/http"
	"strconv"
	"strings"
)

// Number encoding is negotiated per HTTP operation, never per database
// connection or principal. The response wrapper only changes JSON encoding.
type stringNumberWriter struct{ http.ResponseWriter }

// Within the supported application/json response format, choose the
// highest-quality explicit JSON alternative. Default remains numeric;
// a wildcard is not a request for string-valued numbers.
func wantsStringNumbers(accepts []string) bool {
	best := -1.0
	var stringsRequested bool
	for _, accept := range accepts {
		for _, item := range strings.Split(accept, ",") {
			media, params, err := mime.ParseMediaType(strings.TrimSpace(item))
			if err != nil || media != "application/json" {
				continue
			}
			quality := 1.0
			if q, present := params["q"]; present {
				quality, err = strconv.ParseFloat(q, 64)
				if err != nil || !(quality > 0 && quality <= 1) {
					continue
				}
			}
			flag := params["ieee754compatible"]
			if flag != "" && !strings.EqualFold(flag, "true") && !strings.EqualFold(flag, "false") {
				continue
			}
			if quality > best {
				best = quality
				stringsRequested = strings.EqualFold(flag, "true")
			}
		}
	}
	return stringsRequested
}

// Only Edm.Int64 values (including explicitly typed inline counts) carry a
// native int64 in the response model. Do not stringify Int32, booleans,
// GUIDs, labels or arbitrary numbers in strings. Existing dynamic payloads
// consist of maps and slices of maps, including record expansions and
// metadata navigation. Copy them to avoid mutating an application result.
func stringNumberPayload(value any) any {
	switch v := value.(type) {
	case decimal.Value:
		return v.String()
	case *decimal.Value:
		if v == nil {
			return nil
		}
		return v.String()
	case int64:
		return strconv.FormatInt(v, 10)
	case *int64:
		if v == nil {
			return nil
		}
		return strconv.FormatInt(*v, 10)
	case map[string]any:
		if v == nil {
			return v
		}
		out := make(map[string]any, len(v))
		for name, field := range v {
			out[name] = stringNumberPayload(field)
		}
		return out
	case []map[string]any:
		if v == nil {
			return v
		}
		out := make([]map[string]any, len(v))
		for i, row := range v {
			out[i] = stringNumberPayload(row).(map[string]any)
		}
		return out
	case []any:
		if v == nil {
			return v
		}
		out := make([]any, len(v))
		for i, field := range v {
			out[i] = stringNumberPayload(field)
		}
		return out
	default:
		return value
	}
}
