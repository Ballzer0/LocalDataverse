package api

import (
	"strings"
	"testing"
)

func TestCustomFilterLimitsAndSyntax(t *testing.T) {
	for _, tc := range []struct {
		filter string
		valid  bool
	}{
		{"title eq 'a and b (c)' and (title eq 'd''or e')", true},
		{"title eq 'a''b'", true},
		{"title eq 'a' or title eq ''", true},
		{"  (title eq null) ", true},
		{"(title ne null and id ne 28596acc-1c8f-441f-b1e6-c90233888710) or title ne 'don''t'", true},
		{"title ne nullx", false},
		{"title ne", false},
		{"contains(title,'a,b; (x)') and (startswith(title, 'A') or endswith(title,'it''s'))", true},
		{"contains(title,'a')or startswith(title,'b')", false},
		{"contains(title,null)", false},
		{"contains(title,other)", false},
		{"contains(title,'x','y')", false},
		{"contains(title,'a')" + strings.Repeat(" or startswith(title,'b')", 16), false},
		{"title eq 'a' extra", false},
		{"title eq 'a' and (title eq 'b'", false},
		{"title eq 'a' and ()", false},
		{"(title eq 'a')or title eq 'b'", false},
		{"title eq 'a' and or title eq 'b'", false},
		{"title eq 'a\\'b'", false},
		{"title eq 'a\x00b'", false},
		{"title eq 'a'" + strings.Repeat(" or title eq 'b'", 15), true},
		{"title eq 'a'" + strings.Repeat(" or title eq 'b'", 16), false},
		{strings.Repeat("(", 8) + "title eq null" + strings.Repeat(")", 8), true},
		{strings.Repeat("(", 9) + "title eq null" + strings.Repeat(")", 9), false},
	} {
		expr, ok := parseCustomFilter(tc.filter)
		if ok != tc.valid || (ok && expr == nil) {
			t.Errorf("parseCustomFilter(%q) = %v, want %v", tc.filter, ok, tc.valid)
		}
	}
}
