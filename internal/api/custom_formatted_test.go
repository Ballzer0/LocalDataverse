package api

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
)

func TestFormattedPreference(t *testing.T) {
	for _, tc := range []struct {
		header string
		want   bool
	}{
		{"", false},
		{`odata.include-annotations="*"`, true},
		{`odata.include-annotations="` + formattedTerm + `"`, true},
		{`odata.include-annotations="OData.Community.Display.V1.*"`, true},
		{`odata.include-annotations="*,-` + formattedTerm + `"`, false},
		{`odata.include-annotations="-*,` + formattedTerm + `"`, true},
		{`odata.include-annotations="` + formattedTerm + `,-` + formattedTerm + `"`, false},
		{`odata.include-annotations="Other.Term"`, false},
		{`other="foo,odata.include-annotations=*"`, false},
		{`odata.include-annotations="*",odata.include-annotations="*"`, false},
		{`odata.include-annotations="*`, false},
		{`odata.include-annotations="*,odata.maxpagesize=1"`, false},
		{`odata.maxpagesize=1,odata.include-annotations="Other.Term,` + formattedTerm + `"`, true},
	} {
		if got := requestedAnnotationOptions([]string{tc.header}).Formatted; got != tc.want {
			t.Fatalf("preference %q: %t; want %t", tc.header, got, tc.want)
		}
	}
	if size, requested, ok := customPagePreference([]string{`odata.include-annotations="*,odata.maxpagesize=1"`}); !ok || requested || size != 1000 {
		t.Fatalf("quoted annotation value became a paging preference: %d %t %t", size, requested, ok)
	}
}

func TestLookupAnnotationPreferences(t *testing.T) {
	for _, tc := range []struct {
		preference string
		want       records.AnnotationOptions
	}{
		{`odata.include-annotations="*"`, records.AnnotationOptions{Formatted: true, AssociatedNavigation: true, LookupLogicalName: true}},
		{`odata.include-annotations="` + lookupLogicalNameTerm + `"`, records.AnnotationOptions{LookupLogicalName: true}},
		{`odata.include-annotations="` + associatedNavigationTerm + `"`, records.AnnotationOptions{AssociatedNavigation: true}},
		{`odata.include-annotations="Microsoft.Dynamics.CRM.*,-` + lookupLogicalNameTerm + `"`, records.AnnotationOptions{AssociatedNavigation: true}},
		{`odata.include-annotations="*,-Microsoft.Dynamics.CRM.*,` + lookupLogicalNameTerm + `"`, records.AnnotationOptions{Formatted: true, LookupLogicalName: true}},
		{`odata.include-annotations="*,invalid=preference"`, records.AnnotationOptions{}},
	} {
		if got := requestedAnnotationOptions([]string{tc.preference}); got != tc.want {
			t.Fatalf("annotation selection %q: %+v want %+v", tc.preference, got, tc.want)
		}
	}
}

func TestLookupAnnotationPayloadBoundary(t *testing.T) {
	const wire = "_lookup_value"
	identity := records.LookupIdentity{Navigation: "lookupNav", LogicalName: "target"}
	row := records.Record{
		Values:           map[string]records.Scalar{wire: records.TextValue("guid"), "title": records.TextValue("title"), "_null_value": {}},
		LookupIdentities: map[string]records.LookupIdentity{wire: identity, "title": identity, "_null_value": identity, "_denied_value": identity},
		Formatted:        map[string]string{wire: "protected name"},
	}
	got := customRecordPayload(row, records.AnnotationOptions{LookupLogicalName: true})
	if got[wire+"@"+lookupLogicalNameTerm] != "target" || len(got) != 4 {
		t.Fatalf("unexpected identity payload: %v", got)
	}
	if _, exists := got[wire+"@"+formattedTerm]; exists {
		t.Fatal("identity preference implicitly enabled display names")
	}
	// Even if an outer batch context carried representation options, an
	// inner request without its own header receives none.
	r := httptest.NewRequest("GET", "http://localhost/api/data/v9.2/rows", nil)
	r = r.WithContext(records.WithAnnotations(context.Background(), records.AnnotationOptions{Formatted: true, AssociatedNavigation: true}))
	r, options := annotationRead(r)
	if options != (records.AnnotationOptions{}) || records.RequestedAnnotations(r.Context()) != (records.AnnotationOptions{}) {
		t.Fatal("annotation preference leaked into inner request")
	}
}
