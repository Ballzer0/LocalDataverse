package api

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecodePropertyWriteScalarContract(t *testing.T) {
	for _, tc := range []struct {
		method, body string
		ok           bool
	}{
		{"PUT", `{"value":null}`, true},
		{"PUT", `{"value":false}`, true},
		{"PUT", `{"value":-2147483648}`, true},
		{"PUT", `{"value":"text"}`, true},
		{"PUT", `{"value":2147483648}`, false},
		{"PUT", `{"value":1.25}`, false},
		{"PUT", `{"value":[]}`, false},
		{"PUT", `{"value":{}}`, false},
		{"PUT", `{"value":null,"value":true}`, false},
		{"PUT", `{"notValue":null}`, false},
		{"PUT", `{"value":"text","other":"x"}`, false},
		{"DELETE", "", true},
		{"DELETE", `{}`, false},
	} {
		req := httptest.NewRequest(tc.method, "http://example.com/records(id)/name", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		changes, ok := decodeCustomPropertyWrite(w, req, "name")
		if ok != tc.ok || (ok && (!changes.StructuralOnly || len(changes.Fields) != 1 || len(changes.References) != 0)) {
			t.Fatalf("%s %s: %t %+v %s", tc.method, tc.body, ok, changes, w.Body.String())
		}
	}
}
