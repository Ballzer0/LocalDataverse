package store

import (
	"context"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestParseMultiSelectWrite(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want []int32
	}{
		{" 2, 1 , -2147483648,2147483647,0", []int32{2, 1, -2147483648, 2147483647, 0}},
		{"", nil}, {" ", nil}, {"1,1", nil}, {"1,01", nil}, {"1, 1", nil}, {"-0", nil},
		{"1\t,2", nil}, {"1\x00", nil}, {"1,2,", nil}, {"1,,2", nil}, {"+1", nil},
	} {
		got, ok := parseMultiSelectWrite(tc.raw)
		if ok != (tc.want != nil) || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%q: got %v %t, want %v", tc.raw, got, ok, tc.want)
		}
	}
}

func TestMultiSelectOptionsLockedUntilTransactionEnds(t *testing.T) {
	dsn := os.Getenv("LOCALDATAVERSE_STORE_TEST_DSN")
	if dsn == "" {
		t.Skip("disposable PostgreSQL DSN not set")
	}
	ctx := context.Background()
	s, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Migrate(); err != nil {
		t.Fatal(err)
	}
	const choice = "623cbaf9-5a0e-4f4a-a732-74f3a1aa6199"
	if _, err = s.pool.Exec(ctx, `INSERT INTO catalog_choices(id,name) VALUES($1,'lock_multi_write')`, choice); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := s.pool.Exec(ctx, `DELETE FROM catalog_choices WHERE id=$1`, choice); err != nil {
			t.Error(err)
		}
	}()
	if _, err = s.pool.Exec(ctx, `INSERT INTO catalog_choice_options(choice_id,value,position) VALUES($1,1,0),($1,2,1),($1,3,2)`, choice); err != nil {
		t.Fatal(err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err = requireMultiSelectOptions(ctx, tx, choice, []int32{2, 1}); err != nil {
		t.Fatal(err)
	}
	for _, v := range []int32{1, 2, 3} {
		// FOR UPDATE conflicts with the writer's key-share lock. NOWAIT makes
		// this deterministic without relying on timing or lengthy test sleeps.
		other, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var value int32
		err = other.QueryRow(ctx, `SELECT value FROM catalog_choice_options WHERE choice_id=$1 AND value=$2 FOR UPDATE NOWAIT`, choice, v).Scan(&value)
		_ = other.Rollback(ctx)
		var pgErr *pgconn.PgError
		if v == 3 {
			if err != nil || value != v {
				t.Fatalf("unselected option locked: %v", err)
			}
		} else if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Fatalf("selected option %d not locked: %v", v, err)
		}
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = s.pool.Exec(ctx, `DELETE FROM catalog_choice_options WHERE choice_id=$1 AND value=2`, choice); err != nil {
		t.Fatal(err)
	}
	after, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer after.Rollback(ctx)
	if err = requireMultiSelectOptions(ctx, after, choice, []int32{1, 2}); !errors.Is(err, records.ErrInvalidUpdate) {
		t.Fatalf("retired option accepted: %v", err)
	}
}
