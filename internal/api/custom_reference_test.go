package api

import (
	"reflect"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
)

func TestCustomReferencePath(t *testing.T) {
	const id = "01234567-89ab-cdef-0123-456789abcdef"
	guidSource := records.RecordReference{EntitySet: "fixtures", ID: id}
	aliasSource := records.RecordReference{EntitySet: "fixtures", Alternate: records.AlternateKey{"code": "a')", "region": "north"}}
	aliasChild := &records.RecordReference{Alternate: records.AlternateKey{"name": "D'Angelo, (nord)", "region": "north"}}
	for _, tt := range []struct {
		path   string
		source records.RecordReference
		nav    string
		child  *records.RecordReference
		ok     bool
	}{
		{"fixtures(" + id + ")/parentAccount/$ref", guidSource, "parentAccount", nil, true},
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
