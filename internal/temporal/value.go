// Package temporal isolates Dataverse date semantics from PostgreSQL and HTTP.
package temporal

import (
	"regexp"
	"time"
)

const (
	DateOnly            = "DateOnly"
	UserLocal           = "UserLocal"
	TimeZoneIndependent = "TimeZoneIndependent"
)

var dateSyntax = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
var offsetSyntax = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,6})?(?:Z|[+-](?:0[0-9]|1[0-3]):[0-5][0-9]|[+-]14:00)$`)

func valid(t time.Time) bool {
	return t.Year() >= 1753 && t.Year() <= 9999 && t.Nanosecond()%1000 == 0
}

func ParseDate(raw string) (time.Time, bool) {
	if !dateSyntax.MatchString(raw) {
		return time.Time{}, false
	}
	t, err := time.Parse(time.DateOnly, raw)
	return t, err == nil && valid(t)
}

func ParseOffset(raw string) (time.Time, bool) {
	if !offsetSyntax.MatchString(raw) {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	return t, err == nil && valid(t) && valid(t.UTC())
}

// Canonical returns the raw Web API representation. UserLocal is an
// instant; independent wall time uses a literal Z carrier without any
// timezone shift. DateOnly never contains or acquires a time component.
func Canonical(behavior string, t time.Time) (string, bool) {
	switch behavior {
	case DateOnly:
		if !valid(t) || t.Hour() != 0 || t.Minute() != 0 || t.Second() != 0 || t.Nanosecond() != 0 {
			return "", false
		}
		return t.Format(time.DateOnly), true
	case UserLocal:
		t = t.UTC()
		if !valid(t) {
			return "", false
		}
		return t.Format(time.RFC3339Nano), true
	case TimeZoneIndependent:
		if !valid(t) {
			return "", false
		}
		return t.Format("2006-01-02T15:04:05.999999Z"), true
	default:
		return "", false
	}
}

// Predicate resolves a typed lexical operand for the configured behavior.
// Wall time accepts only the unambiguous Z carrier until differential
// testing settles the meaning of nonzero offsets on independent fields.
func Predicate(behavior, raw string) (string, bool) {
	switch behavior {
	case DateOnly:
		t, ok := ParseDate(raw)
		if !ok {
			return "", false
		}
		return Canonical(behavior, t)
	case UserLocal:
		t, ok := ParseOffset(raw)
		if !ok {
			return "", false
		}
		return Canonical(behavior, t)
	case TimeZoneIndependent:
		if len(raw) == 0 || raw[len(raw)-1] != 'Z' {
			return "", false
		}
		t, ok := ParseOffset(raw)
		if !ok {
			return "", false
		}
		// The SQL target is timestamp WITHOUT time zone.
		canonical, ok := Canonical(behavior, t)
		if !ok {
			return "", false
		}
		return canonical[:len(canonical)-1], true
	default:
		return "", false
	}
}

// WriteParameter validates the same lexical subset used by predicates and
// additionally excludes values that would be rounded by PostgreSQL column
// precision. Bounds are compared as instants for UserLocal and as UTC
// carriers of plain calendar/wall values for the other behaviors.
func WriteParameter(behavior, raw string, precision *int32, minimum, maximum *time.Time) (string, bool) {
	parameter, ok := Predicate(behavior, raw)
	if !ok {
		return "", false
	}
	var t time.Time
	if behavior == DateOnly {
		t, ok = ParseDate(parameter)
	} else {
		canonical := parameter
		if behavior == TimeZoneIndependent {
			canonical += "Z"
		}
		t, ok = ParseOffset(canonical)
		if precision == nil || *precision < 0 || *precision > 6 {
			return "", false
		}
		// Native PostgreSQL timestamps store up to six decimal digits.
		// A smaller typmod would round and potentially change identity.
		step := 1
		for i := int32(0); i < 9-*precision; i++ {
			step *= 10
		}
		if t.Nanosecond()%step != 0 {
			return "", false
		}
	}
	if !ok || minimum != nil && t.Before(*minimum) || maximum != nil && t.After(*maximum) {
		return "", false
	}
	return parameter, true
}
