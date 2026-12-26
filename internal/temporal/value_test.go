package temporal

import (
	"testing"
	"time"
)

func TestCanonicalTemporalPredicates(t *testing.T) {
	for _, tc := range []struct {
		behavior, raw, want string
		valid               bool
	}{
		{DateOnly, "2026-10-25", "2026-10-25", true},
		{DateOnly, "2024-02-29", "2024-02-29", true},
		{DateOnly, "2026-02-29", "", false},
		{DateOnly, "1752-12-31", "", false},
		{DateOnly, "2026-10-25T00:00:00Z", "", false},
		{UserLocal, "2026-10-25T02:30:00+02:00", "2026-10-25T00:30:00Z", true},
		{UserLocal, "2026-10-25T02:30:00+01:00", "2026-10-25T01:30:00Z", true},
		{UserLocal, "2026-10-25T00:15:00+02:00", "2026-10-24T22:15:00Z", true},
		{UserLocal, "2026-10-25T02:30:00+14:01", "", false},
		{UserLocal, "2026-10-25T02:30:00", "", false},
		{UserLocal, "2026-10-25T02:30:00.0000001Z", "", false},
		{UserLocal, "1753-01-01T00:00:00+02:00", "", false},
		{TimeZoneIndependent, "2026-10-25T02:30:00.000100Z", "2026-10-25T02:30:00.0001", true},
		{TimeZoneIndependent, "2026-10-25T02:30:00+02:00", "", false},
	} {
		got, ok := Predicate(tc.behavior, tc.raw)
		if got != tc.want || ok != tc.valid {
			t.Errorf("%s %s: %q/%v want %q/%v", tc.behavior, tc.raw, got, ok, tc.want, tc.valid)
		}
	}
}

func TestTemporalWriteParameters(t *testing.T) {
	precision := int32(3)
	minimum, _ := time.Parse(time.RFC3339, "2026-10-25T00:00:00Z")
	maximum, _ := time.Parse(time.RFC3339, "2026-10-26T00:00:00Z")
	for _, tc := range []struct {
		behavior, raw, want string
		precision           *int32
		valid               bool
	}{
		{DateOnly, "2026-10-25", "2026-10-25", nil, true},
		{DateOnly, "2026-10-24", "", nil, false},
		{UserLocal, "2026-10-25T02:30:00.123000+02:00", "2026-10-25T00:30:00.123Z", &precision, true},
		{UserLocal, "2026-10-25T02:30:00.123001+02:00", "", &precision, false},
		{UserLocal, "2026-10-25T00:15:00+02:00", "", &precision, false},
		{UserLocal, "2026-10-25T02:30:00Z", "", nil, false},
		{TimeZoneIndependent, "2026-10-25T02:30:00.123000Z", "2026-10-25T02:30:00.123", &precision, true},
		{TimeZoneIndependent, "2026-10-25T02:30:00.123001Z", "", &precision, false},
		{TimeZoneIndependent, "2026-10-25T02:30:00+02:00", "", &precision, false},
	} {
		got, ok := WriteParameter(tc.behavior, tc.raw, tc.precision, &minimum, &maximum)
		if got != tc.want || ok != tc.valid {
			t.Errorf("%s %s got %q/%v want %q/%v", tc.behavior, tc.raw, got, ok, tc.want, tc.valid)
		}
	}
}
