package records

import (
	"encoding/json"
	"testing"
)

func TestScalarNativeRepresentation(t *testing.T) {
	for _, tc := range []struct {
		value Scalar
		json  string
	}{
		{Scalar{}, "null"},
		{TextValue(""), `""`},
		{TextValue("0"), `"0"`},
		{TextValue("false"), `"false"`},
		{BooleanValue(false), "false"},
		{BooleanValue(true), "true"},
		{IntegerValue(0), "0"},
		{IntegerValue(-2147483648), "-2147483648"},
		{IntegerValue(2147483647), "2147483647"},
	} {
		got, err := json.Marshal(tc.value.Value())
		if err != nil || string(got) != tc.json {
			t.Errorf("native representation: %s, want %s (%v)", got, tc.json, err)
		}
		_, str := tc.value.Text()
		_, flag := tc.value.Boolean()
		_, num := tc.value.Integer()
		count := 0
		for _, v := range []bool{tc.value.IsNull(), str, flag, num} {
			if v {
				count++
			}
		}
		if count != 1 {
			t.Errorf("scalar types must be mutually exclusive: %#v", tc.value)
		}
	}
}
