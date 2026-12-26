package decimal

import (
	"encoding/json"
	"testing"
)

func TestDecimalCanonicalExact(t *testing.T) {
	for _, tc := range []struct {
		text, want string
		scale      int
		fits       bool
	}{
		{"0001.2000", "1.2", 1, true},
		{"-0.000", "0", 0, true},
		{"99999999999.1234567890", "99999999999.123456789", 9, true},
		{"-100000000000", "-100000000000", 0, true},
		{"100000000000.0000000001", "100000000000.0000000001", 10, false},
		{"0.00000000001", "0.00000000001", 11, false},
	} {
		v, ok := Parse(tc.text)
		raw, err := json.Marshal(v)
		if !ok || v.String() != tc.want || v.Scale() != tc.scale || v.FitsDataverse() != tc.fits || err != nil || string(raw) != tc.want {
			t.Fatalf("%v: %s %v", tc, v.String(), err)
		}
	}
	for _, bad := range []string{"NaN", "Infinity", "1e1", "1.", "1.2.3", " 1", "--1", ""} {
		if _, ok := Parse(bad); ok {
			t.Errorf("parsed %q", bad)
		}
	}
	a, _ := Parse("99999999999.0000000001")
	b, _ := Parse("99999999999.0000000002")
	if a.Compare(b) >= 0 {
		t.Fatal("decimal comparison lost precision")
	}
}
