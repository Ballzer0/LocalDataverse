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
		{"active eq true and (active ne false)", true},
		{"active eq truex", false},
		{"active eq 1", true}, // type compatibility is resolved against the catalog
		{"amount eq -2147483648", true},
		{"amount eq 2147483647", true},
		{"amount ge -2147483648 and amount le +2147483647", true},
		{"not (amount gt 10 or amount lt null)", true},
		{"amount gt 2147483648", true},
		{"amount le 1.2", true},
		{"amount ge 2e2", true},
		{"amount ge 3;DROP TABLE accounts", false},
		{"amount gt 1or amount lt 2", false},
		{"amount eq 2147483648", true},
		{"amount eq -9223372036854775808", true},
		{"amount eq 9223372036854775807", true},
		{"amount eq 9223372036854775808", false},
		{"amount eq -9223372036854775809", false},
		{"amount eq 1.0", true},
		{"amount eq 1e2", true},
		{"title ne", false},
		{"contains(title,'a,b; (x)') and (startswith(title, 'A') or endswith(title,'it''s'))", true},
		{"contains(title,'a')or startswith(title,'b')", false},
		{"contains(title,null)", false},
		{"not contains(title,'a') and not (title eq 'b' or title eq null)", true},
		{"not not endswith(title,'a')", true},
		{"not title eq 'a'", false},
		{"not ()", false},
		{"not (title eq 'a')and title eq 'b'", false},
		{strings.Repeat("not ", 8) + "contains(title,'a')", true},
		{strings.Repeat("not ", 9) + "contains(title,'a')", false},
		{"not not contains(title,'a')" + strings.Repeat(" or not not contains(title,'b')", 8), false},
		{"contains(title,other)", false},
		{"contains(title,'x','y')", false},
		{"contains(title,'a')" + strings.Repeat(" or startswith(title,'b')", 16), false},
		{"Microsoft.Dynamics.CRM.ContainValues(PropertyName='choices',PropertyValues=['2'])", true},
		{"not Microsoft.Dynamics.CRM.DoesNotContainValues(PropertyValues=['-2147483648'], PropertyName='choices')", true},
		{"Microsoft.Dynamics.CRM.ContainValues(PropertyName='choices',PropertyValues=['2147483648'])", false},
		{"Microsoft.Dynamics.CRM.ContainValues(PropertyName='choices',PropertyValues=['-2147483649'])", false},
		{"Microsoft.Dynamics.CRM.ContainValues(PropertyName='choices',PropertyValues=['02'])", false},
		{"Microsoft.Dynamics.CRM.ContainValues(PropertyName='choices',PropertyValues=['-0'])", false},
		{"Microsoft.Dynamics.CRM.ContainValues(PropertyName='choices',PropertyValues=['1','2'])", false},
		{"Microsoft.Dynamics.CRM.ContainValues(PropertyName='choices',PropertyValues=[])", false},
		{"Microsoft.Dynamics.CRM.ContainValues(PropertyName='choices',PropertyValues=[2])", false},
		{"Microsoft.Dynamics.CRM.ContainValues(PropertyName='choices',PropertyValues=['2'' OR 1=1'])", false},
		{"Microsoft.Dynamics.CRM.ContainValues(PropertyName='choices',PropertyValues=['2'],PropertyName='private')", false},
		{"ContainValues(PropertyName='choices',PropertyValues=['2'])", false},
		{"Microsoft.Dynamics.CRM.ContainValues(PropertyName='choices',PropertyValues=['2'])" + strings.Repeat(" or title eq 'b'", 16), false},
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
