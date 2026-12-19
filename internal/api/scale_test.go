package api

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"

	"github.com/Ballzer0/LocalDataverse/internal/identity"
	"github.com/Ballzer0/LocalDataverse/internal/store"
)

//go:embed testdata/scale_migrations/*.sql
var scaleMigrations embed.FS

const scaleRowID = "ab000003-0000-4000-8000-000000000001"

type scaleVerifier struct{}

func (scaleVerifier) Verify(_ context.Context, token string) (identity.Principal, error) {
	switch token {
	case "reader":
		return identity.Principal{ObjectID: "ab000001-0000-4000-8000-000000000002", Groups: []string{"ab000001-0000-4000-8000-000000000004"}}, nil
	case "admin":
		return identity.Principal{ObjectID: "ab000001-0000-4000-8000-000000000003"}, nil
	default:
		return identity.Principal{}, errors.New("invalid fixture token")
	}
}

func TestPostgresCustomReadConformance120(t *testing.T) {
	dsn := os.Getenv("LOCALDATAVERSE_STORE_TEST_DSN")
	if dsn == "" {
		t.Skip("disposable PostgreSQL DSN not set")
	}
	db, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	fixtures := openScaleMigrations(t, dsn)
	if err := fixtures.Steps(1); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := fixtures.Down(); err != nil {
			t.Errorf("remove fixture migrations: %v", err)
		}
	})
	handler := New(scaleVerifier{}, db, db)
	get := func(t *testing.T, path, token string, want int) []byte {
		t.Helper()
		rec := request(t, handler, http.MethodGet, path, token, "")
		if rec.Code != want {
			t.Fatalf("%s as %s returned %d, want %d: %s", path, token, rec.Code, want, rec.Body)
		}
		return rec.Body.Bytes()
	}
	var service struct {
		Value []struct{ Name, Kind, URL string }
	}
	decodeScaleJSON(t, get(t, "", "reader", 200), &service)
	serviceMap := map[string]int{}
	for _, entry := range service.Value {
		if strings.HasPrefix(entry.Name, "scale_") {
			if entry.Name != entry.URL || entry.Kind != "EntitySet" {
				t.Fatalf("invalid service entry: %+v", entry)
			}
			serviceMap[entry.Name]++
		}
	}
	var csdl struct {
		Sets  []csdlRecordSet  `xml:"DataServices>Schema>EntityContainer>EntitySet"`
		Types []csdlRecordType `xml:"DataServices>Schema>EntityType"`
	}
	if err := xml.Unmarshal(get(t, "$metadata", "reader", 200), &csdl); err != nil {
		t.Fatal(err)
	}
	csdlSets := map[string]string{}
	csdlTypes := map[string]csdlRecordType{}
	for _, set := range csdl.Sets {
		if strings.HasPrefix(set.Name, "scale_") {
			csdlSets[set.Name] = set.Type
		}
	}
	for _, typ := range csdl.Types {
		if strings.HasPrefix(typ.Name, "scale_") {
			csdlTypes[typ.Name] = typ
		}
	}
	if len(serviceMap) != 120 || len(csdlSets) != 120 || len(csdlTypes) != 120 {
		t.Fatalf("scale fixture advertised %d/%d/%d service sets/CSDL sets/types", len(serviceMap), len(csdlSets), len(csdlTypes))
	}
	for i := 1; i <= 120; i++ {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			logical := fmt.Sprintf("scale_item_%d", i)
			set := fmt.Sprintf("scale_records_%d", i)
			collection := fmt.Sprintf("scale_logical_%d", i)
			var meta struct{ MetadataId, LogicalName, LogicalCollectionName, EntitySetName string }
			decodeScaleJSON(t, get(t, "EntityDefinitions(LogicalName='"+logical+"')", "reader", 200), &meta)
			if meta.LogicalName != logical || meta.LogicalCollectionName != collection || meta.EntitySetName != set ||
				meta.MetadataId != fmt.Sprintf("ab000002-0000-4000-8000-%012d", i) {
				t.Fatalf("unexpected metadata: %+v", meta)
			}
			var attrs struct {
				Value []struct {
					LogicalName string
					IsSecured   bool
				}
			}
			decodeScaleJSON(t, get(t, "EntityDefinitions("+meta.MetadataId+")/Attributes", "reader", 200), &attrs)
			if len(attrs.Value) != 3 || attrs.Value[1].LogicalName != "private" || !attrs.Value[1].IsSecured {
				t.Fatalf("unexpected attributes: %+v", attrs.Value)
			}
			typ := csdlTypes[logical]
			if serviceMap[set] != 1 || csdlSets[set] != crmTypeNamespace+logical || typ.Key.PropertyRef.Name != "id" || len(typ.Properties) != 3 {
				t.Fatalf("advertisement disagrees with the %s record route", set)
			}
			path := set + "(" + scaleRowID + ")?$select=title,private"
			checkRecord := func(token string, readPrivate bool) {
				var record map[string]any
				decodeScaleJSON(t, get(t, path, token, 200), &record)
				private, hasPrivate := record["private"]
				if record["id"] != scaleRowID || record["title"] != fmt.Sprintf("row-%d", i) ||
					hasPrivate != readPrivate || (readPrivate && private != fmt.Sprintf("secured-%d", i)) {
					t.Fatalf("wrong record or protected field for %s: %v", token, record)
				}
			}
			if i%2 == 0 {
				checkRecord("reader", i%4 == 0)
			} else {
				denied := get(t, path, "reader", 403)
				if strings.Contains(string(denied), "secured-") || strings.Contains(string(denied), "row-") {
					t.Fatalf("denial contained record data: %s", denied)
				}
			}
			checkRecord("admin", true)
		})
	}
	if err := fixtures.Steps(1); err != nil {
		t.Fatal(err)
	}
	const table = "EntityDefinitions(ab000002-0000-4000-8000-000000000120)"
	var title struct{ MetadataId, LogicalName string }
	decodeScaleJSON(t, get(t, table+"/Attributes(LogicalName='title')", "reader", 200), &title)
	if title.MetadataId != "ab000004-0000-4000-8000-000000000361" {
		t.Fatalf("upgrade changed title metadata ID: %+v", title)
	}
	var after map[string]any
	decodeScaleJSON(t, get(t, "scale_records_120("+scaleRowID+")?$select=title,note", "reader", 200), &after)
	note, present := after["note"]
	if after["id"] != scaleRowID || after["title"] != "row-120" || !present || note != nil {
		t.Fatalf("upgrade changed data or failed to expose new column: %v", after)
	}
}

func decodeScaleJSON(t *testing.T, data []byte, target any) {
	t.Helper()
	if err := json.Unmarshal(data, target); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
}

func openScaleMigrations(t *testing.T, dsn string) *migrate.Migrate {
	t.Helper()
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	src, err := iofs.New(scaleMigrations, "testdata/scale_migrations")
	if err != nil {
		t.Fatal(err)
	}
	driver, err := postgres.WithInstance(sqlDB, &postgres.Config{MigrationsTable: "schema_migrations_api_scale_fixture"})
	if err != nil {
		t.Fatal(err)
	}
	fixtures, err := migrate.NewWithInstance("iofs", src, "postgres", driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s, d := fixtures.Close()
		if s != nil || d != nil {
			t.Errorf("close fixture migrations: %v, %v", s, d)
		}
	})
	return fixtures
}
