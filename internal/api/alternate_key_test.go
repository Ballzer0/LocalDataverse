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
		{"fixtures(code='a')", records.AlternateKey{"code": "a"}},
		{"fixtures(code='D''Angelo, (nord)', other = 'æøå')", records.AlternateKey{"code": "D'Angelo, (nord)", "other": "æøå"}},
		{"fixtures(code='')", records.AlternateKey{"code": ""}},
		{"fixtures(code='a=b')", records.AlternateKey{"code": "a=b"}},
		{"fixtures(code='a',code='b')", nil},
		{"fixtures(code='a',)", nil},
		{"fixtures(code='a' garbage)", nil},
		{"fixtures(code=@p)", nil},
		{"fixtures(code=null)", nil},
		{"fixtures(code=123)", nil},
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
