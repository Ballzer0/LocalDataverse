package records

import (
	"encoding/json"
	"slices"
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

func TestBigIntScalarExactness(t *testing.T) {
	for _, want := range []int64{-9223372036854775808, -2147483649, 0, 2147483648, 9007199254740993, 9223372036854775807} {
		scalar := BigIntValue(want)
		got, ok := scalar.BigInt()
		if !ok || got != want || scalar.Value() != want {
			t.Fatalf("lost Int64 precision: %v", scalar)
		}
		if _, ok := scalar.Integer(); ok {
			t.Fatal("BigInt tag coerced to Int32")
		}
	}
	if got, ok := IntegerValue(-42).BigInt(); !ok || got != -42 {
		t.Fatal("Int32 must widen exactly")
	}
	if _, ok := TextValue("42").BigInt(); ok {
		t.Fatal("text coerced into integer")
	}
}

func TestStringIntegerEncodingResolvesAgainstType(t *testing.T) {
	value := TextValue("9007199254740993").WithStringIntegerEncoding()
	if got, ok := value.BigInt(); !ok || got != 9007199254740993 {
		t.Fatal("negotiated integer string lost precision")
	}
	if text, ok := value.Text(); !ok || text != "9007199254740993" {
		t.Fatal("cataloged string must retain text")
	}
	if !value.SameLiteral(TextValue("9007199254740993")) || value.SameLiteral(BigIntValue(9007199254740993)) {
		t.Fatal("primitive equality must ignore format but preserve type")
	}
	if _, ok := value.Integer(); ok {
		t.Fatal("negotiated Int64 string must not be an Int32")
	}
	numeric := IntegerValue(42).WithStringIntegerEncoding()
	if _, ok := numeric.BigInt(); ok {
		t.Fatal("numeric token accepted as string-encoded Int64")
	}
	if got, ok := numeric.Integer(); !ok || got != 42 {
		t.Fatal("Int32 remains a numeric token")
	}
	for _, text := range []string{"", " 1", "1.0", "1e1", "9223372036854775808", "-9223372036854775809"} {
		if _, ok := TextValue(text).WithStringIntegerEncoding().BigInt(); ok {
			t.Fatalf("invalid numeric string: %q", text)
		}
	}
}

func TestMultiSelectScalarWireTag(t *testing.T) {
	v, ok := MultiSelectValue([]int32{2, 1, -2147483648, 2147483647})
	if !ok || v.IsNull() || v.Value() != "2,1,-2147483648,2147483647" {
		t.Fatalf("multi-select wire value: %v", v.Value())
	}
	values, ok := v.MultiSelectOptions()
	if !ok || !slices.Equal(values, []int32{2, 1, -2147483648, 2147483647}) {
		t.Fatalf("typed selections: %v %t", values, ok)
	}
	values[0] = 9
	if fresh, _ := v.MultiSelectOptions(); fresh[0] != 2 {
		t.Fatal("selection changed after mutating returned slice")
	}
	for _, other := range []Scalar{TextValue("2,1"), {}, IntegerValue(2)} {
		if _, ok := other.MultiSelectOptions(); ok {
			t.Fatal("non-multiselect scalar coerced")
		}
	}
	if _, text := v.Text(); text {
		t.Fatal("multi-select value accepted as ordinary text")
	}
	if v.SameLiteral(TextValue("2,1,-2147483648,2147483647")) {
		t.Fatal("multi-select value confused with text")
	}
	if empty, ok := MultiSelectValue(nil); !ok || empty.IsNull() || empty.Value() != "" {
		t.Fatalf("empty selection: %v %t", empty.Value(), ok)
	}
	if _, ok := MultiSelectValue([]int32{1, 1}); ok {
		t.Fatal("duplicate selections accepted")
	}
	if _, ok := MultiSelectValue(make([]int32, MaxMultiSelectValues+1)); ok {
		t.Fatal("oversized selection accepted")
	}
}
