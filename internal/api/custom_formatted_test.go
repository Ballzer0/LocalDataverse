package api

import "testing"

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
		if got := includesFormattedValues([]string{tc.header}); got != tc.want {
			t.Fatalf("preference %q: %t; want %t", tc.header, got, tc.want)
		}
	}
	if size, requested, ok := customPagePreference([]string{`odata.include-annotations="*,odata.maxpagesize=1"`}); !ok || requested || size != 1000 {
		t.Fatalf("quoted annotation value became a paging preference: %d %t %t", size, requested, ok)
	}
}
