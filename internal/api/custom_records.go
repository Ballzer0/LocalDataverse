package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Ballzer0/LocalDataverse/internal/decimal"
	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

var customKeyedPath = regexp.MustCompile(`^([a-z][a-z0-9_]{0,62})\(([0-9a-fA-F-]+)\)$`)
var customProperty = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

var lookupPropertyName = regexp.MustCompile(`^_[a-z][a-z0-9_]{0,62}_value$`)

func customReadableProperty(name string) bool {
	return customProperty.MatchString(name) || lookupPropertyName.MatchString(name)
}

var customTop = regexp.MustCompile(`^[0-9]+$`)

func (s *server) serveCustomRecord(w http.ResponseWriter, r *http.Request, p security.Principal, path string) {
	if source, property, ok := customRawPropertyPath(path); ok {
		s.serveCustomRawProperty(w, r, p, source, property)
		return
	}
	if source, nav, child, ok := customReferencePath(path); ok {
		s.serveCustomReference(w, r, p, source, nav, child)
		return
	}
	if source, property, ok := customPropertyPath(path); ok && isPropertyWriteMethod(r.Method) {
		s.serveCustomPropertyWrite(w, r, p, source, property)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodDelete && r.Method != http.MethodPatch && r.Method != http.MethodPost {
		problem(w, 404, "Resource not found.")
		return
	}
	if collection, ok := strings.CutSuffix(path, "/$count"); ok && customProperty.MatchString(collection) {
		if r.Method != http.MethodGet {
			unsupported(w, "GET")
			return
		}
		s.countCustomRecords(w, r, p, collection)
		return
	}
	if prefix, tail, ok := strings.Cut(path, "/"); ok {
		nav, count := strings.CutSuffix(tail, "/$count")
		if source, valid := parseCustomRecordAddress(prefix); valid && (customNavigationName.MatchString(nav) || lookupPropertyName.MatchString(nav)) {
			s.serveCustomMember(w, r, p, source, nav, count)
			return
		}
	}
	entitySet, id := path, ""
	var alternate records.AlternateKey
	if key := customKeyedPath.FindStringSubmatch(path); key != nil && guid.MatchString(key[2]) {
		entitySet, id = key[1], strings.ToLower(key[2])
	} else if !customProperty.MatchString(path) {
		set, key, ok := alternateKeyPath(path)
		if !ok {
			if prefix, _, found := strings.Cut(path, "("); found && customProperty.MatchString(prefix) && strings.Contains(path, "=") {
				operationProblem(w, records.ErrInvalidAlternateKey)
			} else {
				problem(w, 404, "Resource not found.")
			}
			return
		}
		if r.Method == http.MethodPost {
			unsupported(w, "GET, PATCH, DELETE")
			return
		}
		entitySet, alternate = set, key
	}
	if r.Method == http.MethodDelete {
		s.deleteCustomRecord(w, r, p, entitySet, id, alternate)
		return
	}
	if r.Method == http.MethodPatch {
		if wildcardCondition(r, "If-None-Match") {
			s.createCustomRecord(w, r, p, entitySet, id, alternate)
		} else {
			s.updateCustomRecord(w, r, p, entitySet, id, alternate)
		}
		return
	}
	if r.Method == http.MethodPost {
		s.createCustomRecord(w, r, p, entitySet, id, alternate)
		return
	}
	reader, ok := s.records.(records.CustomReader)
	if !ok {
		problem(w, 404, "Resource not found.")
		return
	}
	query, ok := parseCustomReadOptionsMode(r.URL.RawQuery, id != "" || alternate != nil, id != "" || alternate != nil)
	if !ok {
		problem(w, 400, "Unsupported or invalid custom record query.")
		return
	}
	r, annotationOptions := annotationRead(r)
	version := weakHeaderVersion(r, "If-None-Match")
	contextURL := "$metadata#" + entitySet
	var payload any
	var err error
	if id == "" && alternate == nil {
		pageRequest, preferred, valid := customListRequest(r, query, entitySet, "")
		if !valid {
			problem(w, 400, "Invalid custom continuation token or page size.")
			return
		}
		var page records.RecordPage
		page, err = reader.CustomRecords(r.Context(), p, entitySet, query.selected, pageRequest)
		if err == nil {
			payload = customListPayload(w, page, entitySet, entitySet, "", query, pageRequest.PageSize, preferred, annotationOptions)
		}
	} else if query.expand != nil {
		expander, ok := s.records.(records.CustomExpander)
		if !ok {
			problem(w, 400, "Record expansion is not supported.")
			return
		}
		size, preferred, valid := customPagePreference(r.Header.Values("Prefer"))
		if !valid {
			problem(w, 400, "Invalid expansion page size.")
			return
		}
		expansions := make([]records.RecordExpansion, 0, len(query.expand))
		for _, expand := range query.expand {
			expansions = append(expansions, records.RecordExpansion{Name: expand.name,
				Selected: expand.query.selected, Top: expand.query.top, Filter: expand.query.filter, Order: expand.query.order})
		}
		var row records.ExpandedRecord
		row, err = expander.CustomExpandedRecord(r.Context(), p, records.RecordReference{EntitySet: entitySet, ID: id, Alternate: alternate}, query.selected, expansions, size)
		if err == nil {
			if !guid.MatchString(row.SourceID) {
				problem(w, 500, "Invalid expanded record identity.")
				return
			}
			// A parent version says nothing about expanded records.
			if version != nil && row.Record.Version == "" {
				operationProblem(w, records.ErrVersionUnsupported)
				return
			}
			result := make(map[string]any, len(row.Record.Values)+2+len(row.Related))
			for field, value := range customRecordPayload(row.Record, annotationOptions) {
				result[field] = value
			}
			result["@odata.context"] = contextURL + "/$entity"
			hasPagedCollection := false
			for _, expand := range query.expand {
				related := row.Related[expand.name]
				if related.Collection == nil {
					if related.Record == nil {
						result[expand.name] = nil
					} else {
						result[expand.name] = customRelatedPayload(related, annotationOptions)
					}
					continue
				}
				hasPagedCollection = hasPagedCollection || expand.query.top < 0
				result[expand.name] = customRecordList(related.Collection.Rows, annotationOptions)
				if related.Collection.NextAfter != "" {
					scope := entitySet + "(" + row.SourceID + ")/" + expand.name
					result[expand.name+"@odata.nextLink"] = customNextLink(entitySet, scope, related.Collection.NextAfter, expand.query, size)
				}
			}
			if hasPagedCollection && preferred {
				w.Header().Set("Preference-Applied", "odata.maxpagesize="+strconv.Itoa(size))
			}
			payload = result
		}
	} else {
		var row records.Record
		if alternate != nil {
			alternateReader, ok := s.records.(records.CustomAlternateReader)
			if !ok {
				problem(w, 501, "Alternate key reads unavailable.")
				return
			}
			row, err = alternateReader.CustomRecordByAlternateKey(r.Context(), p, entitySet, alternate, query.selected)
		} else {
			row, err = reader.CustomRecord(r.Context(), p, entitySet, id, query.selected)
		}
		if err == nil {
			contextURL += "/$entity"
			data := customRecordPayload(row, annotationOptions)
			data["@odata.context"] = &contextURL
			if version != nil && row.Version == "" {
				operationProblem(w, records.ErrVersionUnsupported)
				return
			}
			if row.Version != "" {
				w.Header().Set("ETag", weakRecordETag(row.Version))
				if version != nil && row.Version == *version && row.VersionSufficient &&
					!prefersAnnotations(r) {
					applyAnnotationPreference(w, records.AnnotationOptions{})
					w.WriteHeader(http.StatusNotModified)
					return
				}
			}
			payload = data
		}
	}
	switch {
	case errors.Is(err, records.ErrInvalidFilter):
		problem(w, 400, "Invalid record filter.")
	case errors.Is(err, records.ErrInvalidOrder):
		problem(w, 400, "Invalid record sort order.")
	case errors.Is(err, records.ErrInvalidContinuation):
		problem(w, 400, "Continuation record is no longer available. Restart the query.")
	case errors.Is(err, records.ErrInvalidNavigationQuery):
		problem(w, 400, "Invalid record expansion.")
	case errors.Is(err, records.ErrInvalidProjection):
		problem(w, 400, "Invalid record projection.")
	case err != nil:
		operationProblem(w, err)
	default:
		applyAnnotationPreference(w, annotationOptions)
		jsonReply(w, 200, payload)
	}
}

func customListRequest(r *http.Request, query customReadQuery, set, scope string) (records.PageRequest, bool, bool) {
	size, preferred, valid := customPagePreference(r.Header.Values("Prefer"))
	out := records.PageRequest{Top: query.top, PageSize: size, Filter: query.filter, Count: query.count, Order: query.order}
	if !valid || (query.top >= 0 && preferred) {
		return out, preferred, false
	}
	if query.cursor != "" {
		after, cursorSize, ok := parseCustomCursor(query.cursor, set, query.fingerprint(scope))
		if !ok || (preferred && cursorSize != size) {
			return out, preferred, false
		}
		out.After, out.PageSize = after, cursorSize
	}
	return out, preferred, true
}

func weakRecordETag(version string) string {
	return `W/"` + version + `"`
}

func customRecordPayload(row records.Record, annotationOptions records.AnnotationOptions) map[string]any {
	out := make(map[string]any, len(row.Values)+1)
	for name, value := range row.Values {
		out[name] = value.Value()
		if value.IsNull() {
			continue
		}
		if annotationOptions.Formatted {
			if label, ok := row.Formatted[name]; ok {
				out[name+"@"+formattedTerm] = label
			}
		}
		if identity, ok := row.LookupIdentities[name]; ok && lookupPropertyName.MatchString(name) {
			if annotationOptions.AssociatedNavigation && identity.Navigation != "" {
				out[name+"@"+associatedNavigationTerm] = identity.Navigation
			}
			if annotationOptions.LookupLogicalName && identity.LogicalName != "" {
				out[name+"@"+lookupLogicalNameTerm] = identity.LogicalName
			}
		}
	}
	if row.Version != "" {
		tag := weakRecordETag(row.Version)
		out["@odata.etag"] = &tag
	}
	return out
}

// A polymorphic navigation declares the principal base type in CSDL.
// Its actual authorized directory type is part of the representation,
// not an optional lookup-preference annotation.
func customRelatedPayload(related records.RelatedRecord, options records.AnnotationOptions) map[string]any {
	data := customRecordPayload(*related.Record, options)
	if related.DerivedLogicalName != "" {
		data["@odata.type"] = "#" + crmTypeNamespace + related.DerivedLogicalName
	}
	return data
}

func customRecordList(rows []records.Record, annotationOptions records.AnnotationOptions) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, customRecordPayload(row, annotationOptions))
	}
	return out
}

func customListPayload(w http.ResponseWriter, page records.RecordPage, targetSet, sourceSet, scope string, query customReadQuery, size int, preferred bool, annotationOptions records.AnnotationOptions) map[string]any {
	list := map[string]any{"@odata.context": "$metadata#" + targetSet, "value": customRecordList(page.Rows, annotationOptions)}
	if page.Count != nil {
		list["@odata.count"] = int64(*page.Count)
	}
	if preferred {
		w.Header().Set("Preference-Applied", "odata.maxpagesize="+strconv.Itoa(size))
	}
	if page.NextAfter != "" {
		list["@odata.nextLink"] = customNextLink(sourceSet, scope, page.NextAfter, query, size)
	}
	return list
}

func customNextLink(sourceSet, scope, after string, query customReadQuery, size int) string {
	path := scope
	if path == "" {
		path = sourceSet
	}
	next := query.linkOptions()
	next.Set("$skiptoken", encodeCustomCursor(sourceSet, after, size, query.fingerprint(scope)))
	return base + path + "?" + next.Encode()
}

type customReadQuery struct {
	selected           map[string]bool
	top                int
	cursor, filterText string
	filter             *records.FilterExpression
	aliases            map[string]string
	count              bool
	order              []records.RecordOrder
	expand             []customExpansion
}

func (q customReadQuery) linkOptions() url.Values {
	options := url.Values{}
	if q.selected != nil {
		options.Set("$select", strings.Join(slices.Sorted(maps.Keys(q.selected)), ","))
	}
	if q.filter != nil {
		options.Set("$filter", q.filterText)
		for name, value := range q.aliases {
			options.Set(name, value)
		}
	}
	if q.count {
		options.Set("$count", "true")
	}
	if len(q.order) > 0 {
		terms := make([]string, 0, len(q.order))
		for _, order := range q.order {
			direction := "asc"
			if order.Desc {
				direction = "desc"
			}
			terms = append(terms, order.Field+" "+direction)
		}
		options.Set("$orderby", strings.Join(terms, ","))
	}
	return options
}

func (q customReadQuery) fingerprint(scope string) string {
	input := q.linkOptions().Encode()
	if scope != "" {
		input = scope + "\n" + input
	}
	sum := sha256.Sum256([]byte(input))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func parseCustomReadOptions(raw string, keyed bool) (customReadQuery, bool) {
	return parseCustomReadOptionsMode(raw, keyed, false)
}

func parseCustomReadOptionsMode(raw string, keyed, allowExpand bool) (customReadQuery, bool) {
	q := customReadQuery{top: -1}
	if raw == "" {
		return q, true
	}
	if len(raw) > 8192 {
		return q, false
	}
	values, err := url.ParseQuery(raw)
	if err != nil || len(values) == 0 {
		return q, false
	}
	// Resolve only request-local definitions, before interpreting options.
	// Up to two aliases per bounded filter term, never in $expand or $orderby.
	for key, entries := range values {
		if !strings.HasPrefix(key, "@") {
			continue
		}
		if keyed || !values.Has("$filter") || !customAliasName.MatchString(key) || len(entries) != 1 ||
			len(q.aliases) >= 2*records.MaxCustomFilterTerms {
			return q, false
		}
		if q.aliases == nil {
			q.aliases = make(map[string]string)
		}
		q.aliases[key] = entries[0]
	}
	for key, entries := range values {
		if strings.HasPrefix(key, "@") {
			continue // Validated above; parser requires every binding be consumed.
		}
		if len(entries) != 1 {
			return q, false
		}
		value := entries[0]
		switch key {
		case "$select":
			q.selected = map[string]bool{}
			for _, name := range strings.Split(value, ",") {
				name = strings.TrimSpace(name)
				if !customReadableProperty(name) || q.selected[name] {
					return q, false
				}
				q.selected[name] = true
			}
		case "$expand":
			if !keyed || !allowExpand {
				return q, false
			}
			var ok bool
			q.expand, ok = parseRecordExpansions(value)
			if !ok {
				return q, false
			}
		case "$orderby":
			terms := strings.Split(value, ",")
			if keyed || len(terms) > records.MaxCustomOrderTerms {
				return q, false
			}
			seen := map[string]bool{}
			for _, term := range terms {
				fields := strings.Fields(term)
				if len(fields) < 1 || len(fields) > 2 || !customProperty.MatchString(fields[0]) || seen[fields[0]] ||
					(len(fields) == 2 && fields[1] != "asc" && fields[1] != "desc") {
					return q, false
				}
				seen[fields[0]] = true
				q.order = append(q.order, records.RecordOrder{Field: fields[0], Desc: len(fields) == 2 && fields[1] == "desc"})
			}
		case "$count":
			if keyed || (value != "true" && value != "false") {
				return q, false
			}
			q.count = value == "true"
		case "$top":
			n, err := strconv.Atoi(value)
			if keyed || err != nil || !customTop.MatchString(value) || n > records.MaxCustomTop {
				return q, false
			}
			q.top = n
		case "$skiptoken":
			if keyed || value == "" || len(value) > 256 {
				return q, false
			}
			q.cursor = value
		case "$filter":
			f, ok := parseCustomFilterWithAliases(value, q.aliases)
			if keyed || !ok {
				return q, false
			}
			q.filter, q.filterText = f, value
		default:
			return q, false
		}
	}
	if q.cursor != "" && q.top >= 0 {
		return q, false
	}
	// Keep enough room for the continuation URL we may emit.
	if len(q.linkOptions().Encode()) > 7800 {
		return q, false
	}
	return q, true
}

// A continuation is an untrusted bookmark, never authorization. Each page
// resolves the current principal and applies the same table and field grants.
func encodeCustomCursor(entitySet, id string, size int, fingerprint string) string {
	return base64.RawURLEncoding.EncodeToString([]byte("v2." + entitySet + "." + id + "." + strconv.Itoa(size) + "." + fingerprint))
}
func parseCustomCursor(token, entitySet, fingerprint string) (string, int, bool) {
	data, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil {
		return "", 0, false
	}
	parts := strings.Split(string(data), ".")
	if len(parts) != 5 || parts[0] != "v2" || parts[4] != fingerprint || parts[1] != entitySet || !guid.MatchString(parts[2]) {
		return "", 0, false
	}
	size, err := strconv.Atoi(parts[3])
	if err != nil || size < 1 || size > records.MaxCustomTop || encodeCustomCursor(entitySet, parts[2], size, fingerprint) != token {
		return "", 0, false
	}
	return parts[2], size, true
}

func customPagePreference(headers []string) (int, bool, bool) {
	size, found := records.MaxCustomTop, false
	for _, header := range headers {
		parts, valid := splitPreferences(header)
		if !valid {
			return 0, false, false
		}
		for _, pref := range parts {
			name, value, ok := strings.Cut(pref, "=")
			if !strings.EqualFold(strings.TrimSpace(name), "odata.maxpagesize") {
				continue
			}
			value = strings.TrimSpace(value)
			n, err := strconv.Atoi(value)
			if found || !ok || err != nil || n < 1 || !customTop.MatchString(value) {
				return 0, false, false
			}
			size, found = min(n, records.MaxCustomTop), true
		}
	}
	return size, found, true
}

func (s *server) deleteCustomRecord(w http.ResponseWriter, r *http.Request, p security.Principal, entitySet, id string, alternate records.AlternateKey) {
	deleter, ok := s.records.(records.CustomDeleter)
	alternateWriter, canAlternate := s.records.(records.CustomAlternateWriter)
	if (alternate == nil && (id == "" || !ok)) || (alternate != nil && !canAlternate) {
		problem(w, 404, "Resource not found.")
		return
	}
	if r.URL.RawQuery != "" || r.ContentLength != 0 {
		problem(w, 400, "Delete takes no query options or request body.")
		return
	}
	var err error
	if alternate != nil {
		err = alternateWriter.DeleteCustomRecordByAlternateKey(r.Context(), p, entitySet, alternate, concreteVersion(r))
	} else {
		err = deleter.DeleteCustomRecord(r.Context(), p, entitySet, id, concreteVersion(r))
	}
	if err != nil {
		operationProblem(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// A single weak opaque ETag is compared literally; never interpret it as a
// timestamp, counter or UUID supplied by the client. Strong tags and lists
// are outside this subset. Dataverse examples also send If-None-Match: null.
var weakVersion = regexp.MustCompile(`^W/"([!#-~]*)"$`)

func concreteVersion(r *http.Request) *string {
	return weakHeaderVersion(r, "If-Match")
}

func weakHeaderVersion(r *http.Request, header string) *string {
	v := r.Header.Values(header)
	if len(v) != 1 {
		return nil
	}
	match := weakVersion.FindStringSubmatch(strings.TrimSpace(v[0]))
	if match == nil {
		return nil
	}
	return &match[1]
}

func isCustomWriteCondition(r *http.Request, path, header string) bool {
	if _, _, ok := customPropertyPath(path); ok && isPropertyWriteMethod(r.Method) {
		return isPropertyWriteCondition(r, header)
	}
	source, ok := parseCustomRecordAddress(path)
	return ok && isRecordWriteCondition(r, source.Alternate != nil, header)
}

func isRecordWriteCondition(r *http.Request, alternate bool, header string) bool {
	if header != "If-Match" && header != "If-None-Match" {
		return false
	}
	if alternate {
		if r.Method != http.MethodPatch && r.Method != http.MethodDelete {
			return false
		}
		if r.Method == http.MethodPatch && header == "If-None-Match" && (wildcardCondition(r, header) || nullCondition(r)) && len(r.Header.Values("If-Match")) == 0 {
			return true
		}
		return (concreteVersion(r) != nil || wildcardCondition(r, "If-Match")) &&
			(len(r.Header.Values("If-None-Match")) == 0 || nullCondition(r))
	}
	if ((r.Method == http.MethodPatch || r.Method == http.MethodDelete) && concreteVersion(r) != nil ||
		(r.Method == http.MethodPatch && wildcardCondition(r, "If-Match"))) && (len(r.Header.Values("If-None-Match")) == 0 || nullCondition(r)) {
		return header == "If-Match" || header == "If-None-Match"
	}
	return r.Method == http.MethodPatch &&
		(wildcardCondition(r, header) || (header == "If-None-Match" && nullCondition(r))) &&
		(len(r.Header.Values("If-Match"))+len(r.Header.Values("If-None-Match")) == 1)
}

// Conditional retrieval is scoped to direct keyed custom reads. A null
// header is a Dataverse cache-bypass convention, not a version condition.
func isCustomReadCondition(r *http.Request, path, header string) bool {
	if r.Method != http.MethodGet || header != "If-None-Match" ||
		len(r.Header.Values("If-Match")) != 0 {
		return false
	}
	if _, _, ok := customRawPropertyPath(path); ok {
		return nullCondition(r)
	}
	if _, _, ok := customPropertyPath(path); ok {
		return nullCondition(r)
	}
	key := customKeyedPath.FindStringSubmatch(path)
	valid := key != nil && key[1] != entity && guid.MatchString(key[2])
	if !valid {
		set, _, ok := alternateKeyPath(path)
		valid = ok && set != entity
	}
	return valid && (weakHeaderVersion(r, header) != nil || nullCondition(r))
}

func prefersAnnotations(r *http.Request) bool {
	for _, header := range r.Header.Values("Prefer") {
		for _, pref := range strings.Split(header, ",") {
			name, _, _ := strings.Cut(pref, "=")
			if strings.EqualFold(strings.TrimSpace(name), "odata.include-annotations") {
				return true
			}
		}
	}
	return false
}

func wildcardCondition(r *http.Request, header string) bool {
	v := r.Header.Values(header)
	return len(v) == 1 && strings.TrimSpace(v[0]) == "*"
}

// Dataverse documents If-None-Match: null in its upsert examples.
// Other conditional values still fail closed in ServeHTTP.
func nullCondition(r *http.Request) bool {
	v := r.Header.Values("If-None-Match")
	return len(v) == 1 && strings.TrimSpace(v[0]) == "null"
}

func (s *server) updateCustomRecord(w http.ResponseWriter, r *http.Request, p security.Principal, entitySet, id string, alternate records.AlternateKey) {
	updater, ok := s.records.(records.CustomUpdater)
	upserter, canUpsert := s.records.(records.CustomUpserter)
	version := concreteVersion(r)
	updateOnly := wildcardCondition(r, "If-Match") || version != nil
	alternateWriter, canAlternate := s.records.(records.CustomAlternateWriter)
	alternateUpserter, canAlternateUpsert := s.records.(records.CustomAlternateUpserter)
	if (alternate != nil && ((updateOnly && !canAlternate) || (!updateOnly && !canAlternateUpsert))) || (alternate == nil && (id == "" || (updateOnly && !ok) || (!updateOnly && !canUpsert))) {
		problem(w, 404, "Resource not found.")
		return
	}
	changes, ok := decodeCustomPatch(w, r, updateOnly, parseBindReference)
	if !ok {
		return
	}
	if updateOnly {
		var err error
		if alternate != nil {
			id, err = alternateWriter.UpdateCustomRecordByAlternateKey(r.Context(), p, entitySet, alternate, changes, version)
		} else {
			err = updater.UpdateCustomRecord(r.Context(), p, entitySet, id, changes, version)
		}
		if err != nil {
			operationProblem(w, err)
			return
		}
		w.Header().Set("OData-EntityId", base+entitySet+"("+id+")")
	} else {
		var key string
		var err error
		if alternate != nil {
			key, err = alternateUpserter.UpsertCustomRecordByAlternateKey(r.Context(), p, entitySet, alternate, changes)
		} else {
			key, err = upserter.UpsertCustomRecord(r.Context(), p, entitySet, id, changes)
		}
		if err != nil {
			operationProblem(w, err)
			return
		}
		w.Header().Set("OData-EntityId", base+entitySet+"("+key+")")
	}
	w.WriteHeader(http.StatusNoContent)
}

func decodeCustomPatch(w http.ResponseWriter, r *http.Request, updateOnly bool, resolve referenceParser) (records.RecordUpdate, bool) {
	if len(r.Header.Values("Prefer")) > 0 {
		problem(w, 501, "Custom PATCH response preferences are not implemented.")
		return records.RecordUpdate{}, false
	}
	if r.URL.RawQuery != "" {
		problem(w, 400, "Update takes no query options.")
		return records.RecordUpdate{}, false
	}
	changes, ok := parseCustomMutation(w, r, false, updateOnly, resolve)
	if !ok {
		problem(w, 400, "Expected a non-empty JSON object of supported properties or lookup bindings.")
		return records.RecordUpdate{}, false
	}
	changes.ConditionalPatch = updateOnly
	return changes, true
}

func parseCustomMutation(w http.ResponseWriter, r *http.Request, allowEmpty, allowClear bool, resolve referenceParser) (records.RecordUpdate, bool) {
	raw, ok := parseCustomObject(w, r, allowEmpty)
	if !ok {
		return records.RecordUpdate{}, false
	}
	out := records.RecordUpdate{Fields: map[string]records.Scalar{}, References: map[string]*records.RecordReference{}}
	for name, value := range raw {
		nav, isBinding := strings.CutSuffix(name, "@odata.bind")
		if !isBinding {
			if !allowClear && !customProperty.MatchString(name) {
				return records.RecordUpdate{}, false
			}
			out.Fields[name] = value
			continue
		}
		if _, conflict := raw[nav]; conflict || len(out.References) >= records.MaxReferenceChanges {
			return records.RecordUpdate{}, false
		}
		if value.IsNull() {
			if !allowClear {
				return records.RecordUpdate{}, false
			}
			out.References[nav] = nil
			continue
		}
		text, isText := value.Text()
		if !isText {
			return records.RecordUpdate{}, false
		}
		ref := resolve(r, text)
		if ref == nil {
			return records.RecordUpdate{}, false
		}
		out.References[nav] = ref
	}
	return out, true
}

func readCustomJSON(w http.ResponseWriter, r *http.Request, limit int64) (*json.Decoder, bool, bool) {
	if len(r.Header.Values("Content-Type")) != 1 {
		return nil, false, false
	}
	typ, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || typ != "application/json" {
		return nil, false, false
	}
	flag := params["ieee754compatible"]
	if flag != "" && !strings.EqualFold(flag, "true") && !strings.EqualFold(flag, "false") {
		return nil, false, false
	}
	stringNumbers := strings.EqualFold(flag, "true")
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil || !utf8.Valid(raw) {
		return nil, false, false
	}
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.UseNumber()
	return d, stringNumbers, true
}

func parseCustomObject(w http.ResponseWriter, r *http.Request, allowEmpty bool) (map[string]records.Scalar, bool) {
	d, stringNumbers, ok := readCustomJSON(w, r, 64<<10)
	if !ok {
		return nil, false
	}
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, false
	}
	out := map[string]records.Scalar{}
	for d.More() {
		token, err := d.Token()
		field, ok := token.(string)
		nav, isBinding := strings.CutSuffix(field, "@odata.bind")
		if err != nil || !ok || (!customProperty.MatchString(field) &&
			!customNavigationName.MatchString(nav)) {
			return nil, false
		}
		if _, exists := out[field]; exists {
			return nil, false
		}
		var tokenValue any
		if err := d.Decode(&tokenValue); err != nil {
			return nil, false
		}
		value, valid := decodeCustomScalar(tokenValue, stringNumbers)
		if !valid {
			return nil, false
		}
		// A bare navigation may only carry null. Lowercase names can also
		// be structural properties, so store-side catalog resolution decides.
		if !isBinding && !customProperty.MatchString(field) && !value.IsNull() {
			return nil, false
		}
		out[field] = value
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') {
		return nil, false
	}
	_, err := d.Token()
	return out, (allowEmpty || len(out) > 0) && errors.Is(err, io.EOF)
}

// Both scalar record bodies and bounded bulk targets use the same exact
// JSON number and null representation before catalog-aware validation.
func decodeCustomScalar(tokenValue any, stringNumbers bool) (records.Scalar, bool) {
	var value records.Scalar
	switch v := tokenValue.(type) {
	case nil:
	case string:
		if strings.ContainsRune(v, 0) {
			return records.Scalar{}, false
		}
		value = records.TextValue(v)
	case bool:
		value = records.BooleanValue(v)
	case json.Number:
		parsed, err := strconv.ParseInt(string(v), 10, 64)
		if err != nil {
			d, ok := decimal.Parse(string(v))
			if ok && strings.Contains(string(v), ".") {
				value = records.DecimalValue(d)
			} else if len(v) <= 64 && strings.ContainsAny(string(v), "eE") {
				// JSON already validated the number grammar. Keep exponent
				// tokens exact until the catalog chooses Double; do not
				// widen Int32, Int64, or Decimal input representations.
				value = records.DoubleInput(string(v))
			} else {
				return records.Scalar{}, false
			}
			break
		}
		if parsed >= -2147483648 && parsed <= 2147483647 {
			value = records.IntegerValue(int32(parsed))
		} else {
			value = records.BigIntValue(parsed)
		}
	default:
		return records.Scalar{}, false
	}

	if stringNumbers {
		value = value.WithStringIntegerEncoding()
	}
	return value, true
}

func (s *server) createCustomRecord(w http.ResponseWriter, r *http.Request, p security.Principal, entitySet, id string, alternate records.AlternateKey) {
	creator, ok := s.records.(records.CustomCreator)
	conditional, canCreateIfAbsent := s.records.(records.CustomConditionalCreator)
	alternateCreator, canAlternateCreate := s.records.(records.CustomAlternateConditionalCreator)
	keyed := r.Method == http.MethodPatch
	if (alternate != nil && (!keyed || !canAlternateCreate)) || (alternate == nil && ((keyed && (id == "" || !canCreateIfAbsent)) || (!keyed && (id != "" || !ok)))) {
		problem(w, 404, "Resource not found.")
		return
	}
	if len(r.Header.Values("Prefer")) > 0 {
		problem(w, 501, "Custom create response preferences are not implemented.")
		return
	}
	if r.URL.RawQuery != "" {
		problem(w, 400, "Create takes no query options.")
		return
	}
	changes, ok := parseCustomMutation(w, r, true, false, parseBindReference)
	if !ok {
		problem(w, 400, "Expected a JSON object of supported properties or non-null lookup bindings.")
		return
	}
	var newID string
	var err error
	if alternate != nil {
		newID, err = alternateCreator.CreateCustomRecordByAlternateKeyIfAbsent(r.Context(), p, entitySet, alternate, changes)
	} else if keyed {
		newID, err = conditional.CreateCustomRecordIfAbsent(r.Context(), p, entitySet, id, changes)
	} else {
		newID, err = creator.CreateCustomRecord(r.Context(), p, entitySet, changes)
	}
	if err != nil {
		operationProblem(w, err)
		return
	}
	w.Header().Set("OData-EntityId", base+entitySet+"("+newID+")")
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) countCustomRecords(w http.ResponseWriter, r *http.Request, p security.Principal, entitySet string) {
	reader, ok := s.records.(records.CustomReader)
	if !ok {
		problem(w, 404, "Resource not found.")
		return
	}
	request, ok := parseCountRequest(w, r)
	if !ok {
		return
	}
	page, err := reader.CustomRecords(r.Context(), p, entitySet, nil, request)
	if errors.Is(err, records.ErrInvalidFilter) {
		problem(w, 400, "Invalid record filter.")
	} else if err != nil {
		operationProblem(w, err)
	} else {
		writeCustomCount(w, page.Count)
	}
}

func parseCountRequest(w http.ResponseWriter, r *http.Request) (records.PageRequest, bool) {
	// Check actual option keys so that options such as $count=false are
	// rejected rather than being interpreted as absent.
	if len(r.URL.RawQuery) > 8192 {
		problem(w, 400, "Invalid count query.")
		return records.PageRequest{}, false
	}
	options, err := url.ParseQuery(r.URL.RawQuery)
	onlyFilter := true
	for key := range options {
		if key != "$filter" && !customAliasName.MatchString(key) {
			onlyFilter = false
		}
	}
	if err != nil || !onlyFilter || (len(options) > 0 && !options.Has("$filter")) || len(r.Header.Values("Prefer")) != 0 {
		problem(w, 400, "Only $filter is supported on the count segment.")
		return records.PageRequest{}, false
	}
	query, ok := parseCustomReadOptions(r.URL.RawQuery, false)
	if !ok {
		problem(w, 400, "Invalid count query.")
		return records.PageRequest{}, false
	}
	return records.PageRequest{Top: 0, Count: true, Filter: query.filter}, true
}

func writeCustomCount(w http.ResponseWriter, count *int) {
	if count == nil {
		problem(w, 500, "Request could not be completed.")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, strconv.Itoa(*count))
}
