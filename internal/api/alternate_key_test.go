package api

import (
	"maps"
	"strings"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/decimal"
	"github.com/Ballzer0/LocalDataverse/internal/records"
)

func TestAlternateKeyPath(t *testing.T) {
	dec := func(raw string) records.Scalar {
		d, ok := decimal.Parse(raw)
		if !ok {
			t.Fatal(raw)
		}
		return records.DecimalValue(d)
	}
	for _, tt := range []struct {
		path string
		want records.AlternateKey
	}{
		{"fixtures(code='a')", records.AlternateKey{"code": records.TextValue("a")}},
		{"fixtures(code='D''Angelo, (nord)', other = 'æøå')", records.AlternateKey{"code": records.TextValue("D'Angelo, (nord)"), "other": records.TextValue("æøå")}},
		{"fixtures(code='')", records.AlternateKey{"code": records.TextValue("")}},
		{"fixtures(code='a=b')", records.AlternateKey{"code": records.TextValue("a=b")}},
		{"fixtures(code='a',code='b')", nil},
		{"fixtures(code='a',)", nil},
		{"fixtures(code='a' garbage)", nil},
		{"fixtures(code=@p)", nil},
		{"fixtures(code=null)", nil},
		{"fixtures(_parent_value=28596ACC-1C8F-441F-B1E6-C90233888902,code='north')", records.AlternateKey{"_parent_value": records.GUIDValue("28596acc-1c8f-441f-b1e6-c90233888902"), "code": records.TextValue("north")}},
		{"fixtures(_parent_value='28596acc-1c8f-441f-b1e6-c90233888902')", nil},
		{"fixtures(_parent_value=123)", nil},
		{"fixtures(parent=28596acc-1c8f-441f-b1e6-c90233888902)", nil},
		{"fixtures(code=123)", records.AlternateKey{"code": records.IntegerValue(123)}},
		{"fixtures(code=-2147483648,region='north')", records.AlternateKey{"code": records.IntegerValue(-2147483648), "region": records.TextValue("north")}},
		{"fixtures(code=+2147483647)", records.AlternateKey{"code": records.IntegerValue(2147483647)}},
		{"fixtures(code=0)", records.AlternateKey{"code": records.IntegerValue(0)}},
		{"fixtures(code=2147483648)", records.AlternateKey{"code": dec("2147483648")}},
		{"fixtures(code=-2147483649)", records.AlternateKey{"code": dec("-2147483649")}},
		{"fixtures(code=1.0)", records.AlternateKey{"code": dec("1.0")}},
		{"fixtures(code=99999999999.0000000001)", records.AlternateKey{"code": dec("99999999999.0000000001")}},
		{"fixtures(code=100000000001)", nil},
		{"fixtures(code=0.00000000001)", nil},
		{"fixtures(code=2026-10-25)", records.AlternateKey{"code": records.DateValue("2026-10-25")}},
		{"fixtures(code=2026-10-25T02:30:00+02:00)", records.AlternateKey{"code": records.DateTimeOffsetValue("2026-10-25T02:30:00+02:00")}},
		{"fixtures(code=2026-10-25T00:30:00.123456Z,region='north')", records.AlternateKey{"code": records.DateTimeOffsetValue("2026-10-25T00:30:00.123456Z"), "region": records.TextValue("north")}},
		{"fixtures(code=2026-02-30)", nil},
		{"fixtures(code=2026-10-25T02:30:00+15:00)", nil},
		{"fixtures(code=2026-10-25T02:30:00.1234567Z)", nil},
		{"fixtures(code=1e2)", nil},
		{"fixtures(code=true)", nil},
		{"fixtures(code=1,code='1')", nil},
		{"fixtures(code='a')/other", nil},
		{"fixtures(code='a/b')", nil},
		{"fixtures(code='a%2fb')", nil},
		{"fixtures(code='a+b')", nil},
		{"fixtures(code='a\x00b')", nil},
		{"fixtures(code='" + strings.Repeat("x", 4097) + "')", nil},
		{"fixtures(_private='a')", nil},
	} {
		set, got, ok := alternateKeyPath(tt.path)
		if ok != (tt.want != nil) || (ok && (set != "fixtures" || !maps.Equal(got, tt.want))) {
			t.Errorf("%s: %s %+v %v", tt.path, set, got, ok)
		}
	}
}
