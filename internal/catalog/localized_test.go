package catalog

import "testing"

func TestUserLabel(t *testing.T) {
	english := LocalizedLabel{"English", 1033}
	norwegian := LocalizedLabel{"Norsk", 1044}
	for _, tc := range []struct {
		name      string
		labels    []LocalizedLabel
		lang      int
		want      *LocalizedLabel
		ambiguous bool
	}{
		{"preferred", []LocalizedLabel{english, norwegian}, 1044, &norwegian, false},
		{"fallback", []LocalizedLabel{english}, 1044, &english, false},
		{"default", []LocalizedLabel{english, norwegian}, 0, &english, false},
		{"missing", []LocalizedLabel{norwegian}, 1033, nil, false},
		{"none", nil, 1044, nil, false},
		{"ambiguous preferred", []LocalizedLabel{english, norwegian, norwegian}, 1044, nil, true},
		{"ambiguous base", []LocalizedLabel{english, english}, 1044, nil, true},
		{"unrelated ambiguity", []LocalizedLabel{english, norwegian, norwegian}, 1033, &english, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := UserLabel(tc.labels, tc.lang)
			if (err != nil) != tc.ambiguous || (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("got %v, %v want %v ambiguity=%v", got, err, tc.want, tc.ambiguous)
			}
		})
	}
}
