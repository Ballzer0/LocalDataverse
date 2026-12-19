package architecture

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestProductionImportBoundaries(t *testing.T) {
	const module = "github.com/Ballzer0/LocalDataverse/"
	storage := []string{"database/sql", "github.com/jackc/pgx", "github.com/golang-migrate"}
	for _, tc := range []struct {
		dir       string
		forbidden []string
	}{
		{"../../cmd/localdataverse", storage},
		{"../api", append(append([]string{}, storage...), module+"internal/store")},
		{"../records", append(append([]string{}, storage...), module+"internal/store", module+"internal/api", "net/http")},
		{"../store", []string{module + "internal/api", "net/http"}},
		{"../identity", append(append([]string{}, storage...), module)},
		{"../security", append(append([]string{}, storage...), module, "net", "os")},
	} {
		files, err := filepath.Glob(filepath.Join(tc.dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("read package %s: %v", tc.dir, err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			src, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, spec := range src.Imports {
				path, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					t.Fatal(err)
				}
				for _, bad := range tc.forbidden {
					prefix := strings.TrimSuffix(bad, "/")
					if path == prefix || strings.HasPrefix(path, prefix+"/") {
						t.Errorf("%s imports %s across a trust boundary", file, path)
					}
				}
			}
		}
	}
}
