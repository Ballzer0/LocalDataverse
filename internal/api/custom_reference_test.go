package api

import (
	"reflect"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
)

func TestCustomReferencePath(t *testing.T) {
	const id = "01234567-89ab-cdef-0123-456789abcdef"
	guidSource := records.RecordReference{EntitySet: "fixtures", ID: id}
	numericSource := records.RecordReference{EntitySet: "fixtures", Alternate: records.AlternateKey{"number": records.IntegerValue(-5)}}
	numericChild := &records.RecordReference{Alternate: records.AlternateKey{"number": records.IntegerValue(0), "region": records.TextValue("north")}}
	aliasSource := records.RecordReference{EntitySet: "fixtures", Alternate: records.AlternateKey{"code": records.TextValue("a')"), "region": records.TextValue("north")}}
	aliasChild := &records.RecordReference{Alternate: records.AlternateKey{"name": records.TextValue("D'Angelo, (nord)"), "region": records.TextValue("north")}}
	for _, tt := range []struct {
		path   string
		source records.RecordReference
		nav    string
		child  *records.RecordReference
		ok     bool
	}{
		{"fixtures(" + id + ")/parentAccount/$ref", guidSource, "parentAccount", nil, true},
		{"fixtures(number=-5)/manyChildren(number=0,region='north')/$ref", numericSource, "manyChildren", numericChild, true},
		{"fixtures(code='a'')',region='north')/parentAccount/$ref", aliasSource, "parentAccount", nil, true},
		{"fixtures(code='a'')',region='north')/manyChildren(name='D''Angelo, (nord)',region='north')/$ref", aliasSource, "manyChildren", aliasChild, true},
		{"fixtures(" + id + ")/manyChildren(" + id + ")/$ref", guidSource, "manyChildren", &records.RecordReference{ID: id}, true},
		{"fixtures(code='a'')',region='north')/manyChildren(" + id + ")/$ref", aliasSource, "manyChildren", &records.RecordReference{ID: id}, true},
		{"fixtures(" + id + ")/manyChildren(name='D''Angelo, (nord)',region='north')/$ref", guidSource, "manyChildren", aliasChild, true},
		{path: "accounts(code='a')/parentAccount/$ref"},
		{path: "fixtures(code='a/b')/parentAccount/$ref"},
		{path: "fixtures(code='a',code='b')/parentAccount/$ref"},
		{path: "fixtures(code='a')/manyChildren(code='a',code='b')/$ref"},
		{path: "fixtures(code='a')/manyChildren(code='a/b')/$ref"},
		{path: "fixtures(code='a')/manyChildren(code='a%2Fb')/$ref"},
		{path: "fixtures(code='a')/manyChildren(code='a')/other/$ref"},
		{path: "fixtures(code='a')/manyChildren(code='a')/$ref/other"},
		{path: "fixtures(code='a')/manyChildren()/$ref"},
		{path: "fixtures(code='a')/manyChildren(code=null)/$ref"},
		{path: "fixtures(code='a')/manyChildren(code=@p)/$ref"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			source, nav, child, ok := customReferencePath(tt.path)
			if ok != tt.ok || ok && (!reflect.DeepEqual(source, tt.source) || nav != tt.nav || !reflect.DeepEqual(child, tt.child)) {
				t.Fatalf("got %+v %s %+v %v", source, nav, child, ok)
			}
		})
	}
}
