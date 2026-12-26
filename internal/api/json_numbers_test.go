package api

import (
	"encoding/json"
	"testing"
)

func TestStringNumberNegotiation(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{
		{"application/json", false},
		{"application/json;IEEE754Compatible=TRUE", true},
		{"application/json;IEEE754Compatible=\"true\"", true},
		{"application/json;IEEE754Compatible=false", false},
		{"application/json;IEEE754Compatible=true;q=0", false},
		{"application/json;IEEE754Compatible=true;q=0.5,application/json;q=0.9", false},
		{"application/json;q=0.5,application/json;IEEE754Compatible=true;q=0.9", true},
		{"application/json;IEEE754Compatible=true;q=NaN", false},
		{"text/plain,*/*", false},
	} {
		if got := wantsStringNumbers([]string{tc.value}); got != tc.want {
			t.Errorf("%s: %t", tc.value, got)
		}
	}
}
func TestStringNumbersNestedPayload(t *testing.T) {
	max := int64(9223372036854775807)
	var absent *int64
	payload := map[string]any{"@odata.count": int64(2), "missing": map[string]any(nil), "value": []map[string]any{
		{"name": "123", "large": max, "small": int32(9), "related": map[string]any{"MinValue": &max, "MaxValue": absent}},
		{"large": int64(-9223372036854775808), "boolean": false},
	}}
	converted, err := json.Marshal(stringNumberPayload(payload))
	want := `{"@odata.count":"2","missing":null,"value":[{"large":"9223372036854775807","name":"123","related":{"MaxValue":null,"MinValue":"9223372036854775807"},"small":9},{"boolean":false,"large":"-9223372036854775808"}]}`
	if err != nil || string(converted) != want {
		t.Fatalf("%s %v", converted, err)
	}
	if payload["@odata.count"] != int64(2) || payload["value"].([]map[string]any)[0]["large"] != max {
		t.Fatal("serialization mutated source")
	}
}
