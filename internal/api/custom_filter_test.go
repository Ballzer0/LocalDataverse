package api

import (
	"net/url"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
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

func TestChoiceFunctionParameterAliases(t *testing.T) {
	const both = "Microsoft.Dynamics.CRM.ContainValues(PropertyName=@field,PropertyValues=@values)"
	const mixed = "Microsoft.Dynamics.CRM.DoesNotContainValues(PropertyValues=@values,PropertyName='choices')"
	for _, tc := range []struct {
		name, filter string
		aliases      url.Values
		valid        bool
	}{
		{"both", both, url.Values{"@field": {"'choices'"}, "@values": {"['2']"}}, true},
		{"mixed", mixed, url.Values{"@values": {"[ '-2147483648' ]"}}, true},
		{"repeated", both + " and not " + both, url.Values{"@field": {"'choices'"}, "@values": {"['2']"}}, true},
		{"undefined", both, url.Values{"@field": {"'choices'"}}, false},
		{"unused", both, url.Values{"@field": {"'choices'"}, "@values": {"['2']"}, "@extra": {"'foo'"}}, false},
		{"duplicate", both, url.Values{"@field": {"'choices'", "'secured_choices'"}, "@values": {"['2']"}}, false},
		{"wrong type", both, url.Values{"@field": {"['2']"}, "@values": {"'choices'"}}, false},
		{"chain", both, url.Values{"@field": {"@other"}, "@values": {"['2']"}, "@other": {"'choices'"}}, false},
		{"multiple", both, url.Values{"@field": {"'choices'"}, "@values": {"['1','2']"}}, false},
		{"overflow", both, url.Values{"@field": {"'choices'"}, "@values": {"['2147483648']"}}, false},
		{"unquoted", both, url.Values{"@field": {"choices"}, "@values": {"[2]"}}, false},
		{"null", both, url.Values{"@field": {"'choices'"}, "@values": {"null"}}, false},
		{"expression injection", both, url.Values{"@field": {"'choices'"}, "@values": {"['2']) or title ne null"}}, false},
		{"field injection", both, url.Values{"@field": {"'choices' or title ne null"}, "@values": {"['2']"}}, false},
		{"literal at sign", "title eq '@field'", url.Values{"@field": {"'choices'"}}, false},
		{"other operator", "title eq @field", url.Values{"@field": {"'choices'"}}, false},
		{"same alias wrong type", "Microsoft.Dynamics.CRM.ContainValues(PropertyName=@field,PropertyValues=@field)", url.Values{"@field": {"'choices'"}}, false},
		{"case sensitive", both, url.Values{"@Field": {"'choices'"}, "@values": {"['2']"}}, false},
		{"bad alias name", both, url.Values{"@field": {"'choices'"}, "@values": {"['2']"}, "@x.y": {"'title'"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.aliases.Set("$filter", tc.filter)
			q, ok := parseCustomReadOptions(tc.aliases.Encode(), false)
			if ok != tc.valid {
				t.Fatalf("parsed %s: %v, want %v", tc.aliases.Encode(), ok, tc.valid)
			}
			if !ok {
				return
			}
			q2, ok := parseCustomReadOptions(q.linkOptions().Encode(), false)
			if !ok || q.fingerprint("") != q2.fingerprint("") {
				t.Fatal("alias query failed continuation roundtrip")
			}
		})
	}
	v := url.Values{"$filter": {both}, "@field": {"'choices'"}, "@values": {"['2']"}}
	q, ok := parseCustomReadOptions(v.Encode(), false)
	if !ok || q.filter.Op != records.FilterContainValues || q.filter.Comparison.Field != "choices" || q.filter.Comparison.Value != "2" || q.filter.Comparison.Kind != records.IntegerLiteral {
		t.Fatalf("incorrectly typed alias expression: %+v", q.filter)
	}
	v.Set("@values", "['3']")
	changed, ok := parseCustomReadOptions(v.Encode(), false)
	if !ok || q.fingerprint("") == changed.fingerprint("") {
		t.Fatal("alias mutation not reflected in fingerprint")
	}
	if _, ok := parseCustomReadOptions(v.Encode()+"&@field=%27other%27", false); ok {
		t.Fatal("duplicate decoded alias accepted")
	}
	if _, ok := parseCustomReadOptions(v.Encode()+"&$orderby=@field", false); ok {
		t.Fatal("unsupported alias order accepted")
	}
	for _, raw := range []string{
		url.Values{"@field": {"'choices'"}}.Encode(),
		url.Values{"$orderby": {"@field"}, "@field": {"choices"}}.Encode(),
		url.Values{"$expand": {"children($filter=" + both + ")"}, "@field": {"'choices'"}, "@values": {"['2']"}}.Encode(),
	} {
		if _, ok := parseCustomReadOptionsMode(raw, true, true); ok {
			t.Fatalf("unexpected alias in unsupported query: %s", raw)
		}
	}
}
