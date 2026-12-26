package doublenum

import "testing"

func TestParseWrite(t *testing.T) {
	p := int32(3)
	lo, hi := -2.5, 2.5
	for _, tc := range []struct {
		raw       string
		precision *int32
		lo, hi    *float64
		want      float64
		ok        bool
	}{
		{"1.2300e-1", &p, &lo, &hi, 0.123, true},
		{"123e-3", &p, &lo, &hi, 0.123, true},
		{"1.23001e-1", &p, &lo, &hi, 0, false},
		{"2.5", &p, &lo, &hi, 2.5, true},
		{"2.501", &p, &lo, &hi, 0, false},
		{"-2.501", &p, &lo, &hi, 0, false},
		{"0.00001", nil, nil, nil, 0.00001, true},
		{"0.000001", nil, nil, nil, 0, false},
		{"100000000000.00001", nil, nil, nil, 0, false},
		{"-100000000000", nil, nil, nil, -1e11, true},
		{"1e999999999999", nil, nil, nil, 0, false},
		{"1e-400", nil, nil, nil, 0, false},
		{"-0.000000", nil, nil, nil, 0, true},
		{"NaN", nil, nil, nil, 0, false},
		{"0x1p0", nil, nil, nil, 0, false},
		{"01", nil, nil, nil, 0, false},
	} {
		v, ok := ParseWrite(tc.raw, tc.precision, tc.lo, tc.hi)
		if ok != tc.ok || v != tc.want {
			t.Errorf("%q: got %v/%v want %v/%v", tc.raw, v, ok, tc.want, tc.ok)
		}
	}
}
