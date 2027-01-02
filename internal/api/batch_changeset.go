package api

import (
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"regexp"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
)

type changesetOperation struct {
	contentID string
	change    records.CustomMutation
	entitySet string // direct create/PATCH response only; reference PATCH has no header
}

var changesetContentID = regexp.MustCompile(`^[0-9]{1,16}$`)

// Each atomic group contains supported, explicitly typed mutations.
// Only earlier creates in this changeset may be deferred identities.
func parseMutationChangeset(outer *http.Request, part *multipart.Part) ([]changesetOperation, error) {
	_, params, err := mime.ParseMediaType(part.Header.Get("Content-Type"))
	if err != nil || len(part.Header) != 1 || len(params) != 1 ||
		multipart.NewWriter(io.Discard).SetBoundary(params["boundary"]) != nil {
		return nil, errBatchInvalid
	}
	reader := multipart.NewReader(part, params["boundary"])
	var changes []changesetOperation
	ids := make(map[string]bool)
	created := make(map[string]records.RecordReference)
	for {
		p, err := reader.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errBatchInvalid
		}
		if len(changes) >= batchOperationLimit {
			return nil, errBatchSize
		}
		media, _, err := mime.ParseMediaType(p.Header.Get("Content-Type"))
		if err != nil || len(p.Header.Values("Content-Type")) != 1 {
			return nil, errBatchInvalid
		}
		if media == "multipart/mixed" {
			return nil, errBatchUnsupported
		}
		id := p.Header.Get("Content-ID")
		if media != "application/http" || len(p.Header) != 3 ||
			len(p.Header.Values("Content-Transfer-Encoding")) != 1 || !strings.EqualFold(p.Header.Get("Content-Transfer-Encoding"), "binary") ||
			len(p.Header.Values("Content-ID")) != 1 || !changesetContentID.MatchString(id) || ids[id] {
			return nil, errBatchInvalid
		}
		ids[id] = true
		raw, err := io.ReadAll(p)
		if err != nil {
			return nil, errBatchInvalid
		}
		change, err := parseBatchMutation(outer, raw, id, created)
		if err != nil {
			return nil, err
		}
		changes = append(changes, change)
		if change.change.Create != nil {
			created[id] = records.RecordReference{EntitySet: change.change.Create.Source.EntitySet, PriorCreate: len(changes)}
		}
	}
	if len(changes) == 0 {
		return nil, errBatchUnsupported
	}
	return changes, nil
}

// Only exact "$<Content-ID>" decoded body values may address a prior
// create. Ordinary URLs retain the standalone parser and same-origin rules.
// A missing/forward/cross-group ID is rejected during whole-batch preflight.
func batchReferenceParser(created map[string]records.RecordReference, ordinary referenceParser) referenceParser {
	return func(r *http.Request, value string) *records.RecordReference {
		if strings.HasPrefix(value, "$") {
			if ref, ok := created[strings.TrimPrefix(value, "$")]; ok {
				return &ref
			}
			return nil
		}
		return ordinary(r, value)
	}
}

func parseBatchMutation(outer *http.Request, raw []byte, id string, created map[string]records.RecordReference) (changesetOperation, error) {
	req, err := parseBatchOperation(outer, raw, true)
	if err != nil {
		return changesetOperation{}, err
	}
	path := strings.TrimPrefix(req.URL.Path, base)
	check := &batchResponseWriter{header: make(http.Header), body: boundedBatchBuffer{limit: batchPartResponseLimit}}
	if isSDKDiscoveryPath(path) {
		return changesetOperation{}, errBatchUnsupported
	}
	if set, ok := updateMultiplePath(path); ok {
		if req.Method != http.MethodPost {
			return changesetOperation{}, errBatchUnsupported
		}
		for _, name := range []string{"If-Match", "If-None-Match", "If-Unmodified-Since", "If-Modified-Since"} {
			if len(req.Header.Values(name)) > 0 && !isShareActionCondition(req, name) {
				return changesetOperation{}, errBatchUnsupported
			}
		}
		change, valid := decodeUpdateMultiple(check, req, set)
		if !valid {
			return changesetOperation{}, errBatchInvalid
		}
		return changesetOperation{contentID: id, change: change}, nil
	}
	if isShareAction(path) {
		if req.Method != http.MethodPost {
			return changesetOperation{}, errBatchUnsupported
		}
		for _, name := range []string{"If-Match", "If-None-Match", "If-Unmodified-Since", "If-Modified-Since"} {
			if len(req.Header.Values(name)) > 0 && !isShareActionCondition(req, name) {
				return changesetOperation{}, errBatchUnsupported
			}
		}
		change, ok := decodeShareAction(check, req, path)
		if !ok {
			return changesetOperation{}, errBatchInvalid
		}
		return changesetOperation{contentID: id, change: change}, nil
	}
	// Resolve the literal relative Content-ID segment to a typed ordinal,
	// never a fabricated GUID or a substituted URI. Normal path parsing
	// remains unchanged for actual record addresses.
	var deferred records.RecordReference
	refSource, nav, child, refPath := customReferencePath(path)
	propertySource, property, propertyPath := customPropertyPath(path)
	if strings.HasPrefix(path, "$") {
		prefix, tail, hasTail := strings.Cut(path, "/")
		line, _, _ := strings.Cut(string(raw), "\r\n")
		_, wireTarget, _ := splitBatchRequestLine(line)
		if wireTarget != prefix && !strings.HasPrefix(wireTarget, prefix+"/") && !strings.HasPrefix(wireTarget, prefix+"?") {
			return changesetOperation{}, errBatchInvalid
		}
		var found bool
		deferred, found = created[strings.TrimPrefix(prefix, "$")]
		if !found {
			return changesetOperation{}, errBatchInvalid
		}
		if hasTail {
			nav, child, refPath = customReferenceTail(tail)
			if refPath {
				refSource = deferred
			} else if customProperty.MatchString(tail) && isPropertyWriteMethod(req.Method) {
				propertyPath, propertySource, property = true, deferred, tail
			} else {
				return changesetOperation{}, errBatchUnsupported
			}
		}
	}
	if refPath {
		source := refSource
		for _, name := range []string{"If-Match", "If-None-Match", "If-Unmodified-Since", "If-Modified-Since"} {
			if len(req.Header.Values(name)) > 0 && !isReferenceWriteCondition(req, name) {
				return changesetOperation{}, errBatchUnsupported
			}
		}
		target, collection, ok := decodeCustomReference(check, req, child, batchReferenceParser(created, parseLocalReference))
		if !ok {
			return changesetOperation{}, errBatchInvalid
		}
		if collection {
			if target == nil {
				return changesetOperation{}, errBatchUnsupported
			}
			return changesetOperation{contentID: id, change: records.CustomMutation{Collection: &records.CollectionReferenceChange{
				Source: source, Navigation: nav, Target: *target, Remove: req.Method == http.MethodDelete,
			}}}, nil
		}
		// Single-valued reference writes are the same authorized lookup
		// update used by the standalone SetCustomReference path.
		return changesetOperation{contentID: id, change: records.CustomMutation{Patch: &records.RecordPatch{
			Source: source, Changes: records.RecordUpdate{References: map[string]*records.RecordReference{nav: target}},
		}}}, nil
	}
	if propertyPath && isPropertyWriteMethod(req.Method) {
		for _, name := range []string{"If-Match", "If-None-Match", "If-Unmodified-Since", "If-Modified-Since"} {
			if len(req.Header.Values(name)) > 0 && !isPropertyWriteCondition(req, name) {
				return changesetOperation{}, errBatchUnsupported
			}
		}
		changes, ok := decodeCustomPropertyWrite(check, req, property)
		if !ok {
			return changesetOperation{}, errBatchInvalid
		}
		return changesetOperation{contentID: id, change: records.CustomMutation{Patch: &records.RecordPatch{
			Source: propertySource, Changes: changes, Version: concreteVersion(req),
		}}}, nil
	}
	// Collection POST is an ordinary create, not a keyed write or schema
	// mutation. Special service paths and legacy Accounts are excluded.
	if req.Method == http.MethodPost && customProperty.MatchString(path) && path != entity {
		for _, name := range []string{"If-Match", "If-None-Match", "If-Unmodified-Since", "If-Modified-Since"} {
			if len(req.Header.Values(name)) > 0 {
				return changesetOperation{}, errBatchUnsupported
			}
		}
		return parseBatchCreate(check, req, id, records.RecordReference{EntitySet: path}, batchReferenceParser(created, parseBindReference))
	}
	source, ok := parseCustomRecordAddress(path)
	if deferred.PriorCreate != 0 {
		source, ok = deferred, true
	}
	if !ok {
		return changesetOperation{}, errBatchUnsupported
	}
	for _, name := range []string{"If-Match", "If-None-Match", "If-Unmodified-Since", "If-Modified-Since"} {
		if len(req.Header.Values(name)) > 0 && !isRecordWriteCondition(req, source.Alternate != nil, name) {
			return changesetOperation{}, errBatchUnsupported
		}
	}
	if req.Method == http.MethodPatch && wildcardCondition(req, "If-None-Match") && len(req.Header.Values("If-Match")) == 0 {
		if source.PriorCreate != 0 {
			return changesetOperation{}, errBatchUnsupported
		}
		return parseBatchCreate(check, req, id, source, batchReferenceParser(created, parseBindReference))
	}
	if req.Method == http.MethodDelete {
		if req.URL.RawQuery != "" || req.ContentLength != 0 {
			return changesetOperation{}, errBatchInvalid
		}
		return changesetOperation{contentID: id, change: records.CustomMutation{Delete: &records.RecordDelete{
			Source: source, Version: concreteVersion(req),
		}}}, nil
	}
	if req.Method != http.MethodPatch {
		return changesetOperation{}, errBatchUnsupported
	}
	updateOnly := wildcardCondition(req, "If-Match") || concreteVersion(req) != nil
	// All other accepted PATCH conditions are the ordinary unconditional
	// upsert (no conditions or the single If-None-Match: null convention).
	if !updateOnly && (len(req.Header.Values("If-Match")) != 0 ||
		(len(req.Header.Values("If-None-Match")) != 0 && !nullCondition(req))) {
		return changesetOperation{}, errBatchUnsupported
	}
	changes, ok := decodeCustomPatch(check, req, updateOnly, batchReferenceParser(created, parseBindReference))
	if !ok {
		return changesetOperation{}, errBatchInvalid
	}
	if !updateOnly {
		return changesetOperation{contentID: id, entitySet: source.EntitySet, change: records.CustomMutation{Upsert: &records.RecordUpsert{
			Source: source, Changes: changes,
		}}}, nil
	}
	// The ordinary canonical GUID response is obtained from the committed
	// transaction, never from a separate lookup of an alternate key.
	return changesetOperation{contentID: id, entitySet: source.EntitySet, change: records.CustomMutation{Patch: &records.RecordPatch{
		Source: source, Changes: changes, Version: concreteVersion(req),
	}}}, nil
}

func parseBatchCreate(check http.ResponseWriter, req *http.Request, id string, source records.RecordReference, resolve referenceParser) (changesetOperation, error) {
	if len(req.Header.Values("Prefer")) > 0 {
		return changesetOperation{}, errBatchUnsupported
	}
	if req.URL.RawQuery != "" {
		return changesetOperation{}, errBatchInvalid
	}
	changes, ok := parseCustomMutation(check, req, true, false, resolve)
	if !ok {
		return changesetOperation{}, errBatchInvalid
	}
	return changesetOperation{contentID: id, entitySet: source.EntitySet, change: records.CustomMutation{Create: &records.RecordCreate{
		Source: source, Changes: changes,
	}}}, nil
}

func changesetResponseHeader(id string) textproto.MIMEHeader {
	h := textproto.MIMEHeader{"Content-Type": {"application/http"}, "Content-Transfer-Encoding": {"binary"}}
	if id != "" {
		h.Set("Content-ID", id)
	}
	return h
}

func changesetResponse() *batchResponseWriter {
	return &batchResponseWriter{header: http.Header{
		"Cache-Control":          {"no-store"},
		"X-Content-Type-Options": {"nosniff"},
		"Odata-Version":          {"4.0"},
	}, body: boundedBatchBuffer{limit: batchPartResponseLimit}}
}
