package api

import (
	"maps"
	"strings"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
)

func TestAlternateKeyPath(t *testing.T) {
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
		{"fixtures(code=123)", records.AlternateKey{"code": records.IntegerValue(123)}},
		{"fixtures(code=-2147483648,region='north')", records.AlternateKey{"code": records.IntegerValue(-2147483648), "region": records.TextValue("north")}},
		{"fixtures(code=+2147483647)", records.AlternateKey{"code": records.IntegerValue(2147483647)}},
		{"fixtures(code=0)", records.AlternateKey{"code": records.IntegerValue(0)}},
		{"fixtures(code=2147483648)", nil},
		{"fixtures(code=-2147483649)", nil},
		{"fixtures(code=1.0)", nil},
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
