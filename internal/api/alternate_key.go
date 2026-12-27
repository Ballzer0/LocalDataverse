package api

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/decimal"
	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/temporal"
)

// Path has already been URL-decoded by net/http. Do not decode twice.
// Commas and parentheses inside quoted OData strings are literal data;
// doubled apostrophes escape a single apostrophe.
var namedKeyPrefix = regexp.MustCompile(`^([a-z][a-z0-9_]{0,62}|_[a-z][a-z0-9_]{0,62}_value) *= *('(?:[^']|'')*'|[0-9]{4}-[0-9]{2}-[0-9]{2}(?:T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,6})?(?:Z|[+-][0-9]{2}:[0-9]{2}))?|[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|[+-]?[0-9]+(?:\.[0-9]+)?)(?: *,|$)`)

func alternateKeyPath(path string) (string, records.AlternateKey, bool) {
	set, rest, found := strings.Cut(path, "(")
	if !found || !customProperty.MatchString(set) {
		return "", nil, false
	}
	key, ok := alternateKeyPredicate(rest)
	if !ok {
		return "", nil, false
	}
	return set, key, true
}

// rest contains the predicate after the opening parenthesis, including
// the closing parenthesis. It is shared by entity and navigation keys.
func alternateKeyPredicate(rest string) (records.AlternateKey, bool) {
	if !strings.HasSuffix(rest, ")") || len(rest) > 8192 {
		return nil, false
	}
	rest = strings.TrimSpace(rest[:len(rest)-1])
	key := make(records.AlternateKey)
	for rest != "" {
		match := namedKeyPrefix.FindStringSubmatch(rest)
		if match == nil || len(key) >= records.MaxAlternateKeyFields {
			return nil, false
		}
		name, literal := match[1], match[2]
		if _, duplicate := key[name]; duplicate {
			return nil, false
		}
		if lookupPropertyName.MatchString(name) {
			if !guid.MatchString(literal) {
				return nil, false
			}
			key[name] = records.GUIDValue(strings.ToLower(literal))
		} else if strings.HasPrefix(literal, "'") {
			value := strings.ReplaceAll(literal[1:len(literal)-1], "''", "'")
			if !records.ValidAlternateKeyValue(value) {
				return nil, false
			}
			key[name] = records.TextValue(value)
		} else if _, ok := temporal.ParseDate(literal); ok {
			key[name] = records.DateValue(literal)
		} else if _, ok := temporal.ParseOffset(literal); ok {
			// Preserve the original offset until the catalog identifies
			// instant vs wall-clock semantics.
			key[name] = records.DateTimeOffsetValue(literal)
		} else {
			// Keep the lexical numeric kind until the catalog identifies
			// the key member. Fractional syntax must not become Int32.
			if value, err := strconv.ParseInt(literal, 10, 32); err == nil {
				key[name] = records.IntegerValue(int32(value))
			} else if value, ok := decimal.Parse(literal); ok && value.FitsDataverse() {
				key[name] = records.DecimalValue(value)
			} else {
				return nil, false
			}
		}
		rest = strings.TrimLeft(rest[len(match[0]):], " ")
		if strings.HasSuffix(match[0], ",") && rest == "" {
			return nil, false
		}
	}
	return key, len(key) > 0
}

// parseCustomRecordAddress accepts an already decoded direct custom key.
// Legacy Accounts are routed separately and cannot be used here.
func parseCustomRecordAddress(path string) (records.RecordReference, bool) {
	if key := customKeyedPath.FindStringSubmatch(path); key != nil && key[1] != entity && guid.MatchString(key[2]) {
		return records.RecordReference{EntitySet: key[1], ID: strings.ToLower(key[2])}, true
	}
	set, key, ok := alternateKeyPath(path)
	if !ok || set == entity {
		return records.RecordReference{}, false
	}
	return records.RecordReference{EntitySet: set, Alternate: key}, true
}
