package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestOpenMigratesAndIsIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "parcel.db")

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.SchemaVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	migs, _ := loadMigrations()
	if want := migs[len(migs)-1].version; v != want {
		t.Fatalf("schema version = %d, want %d", v, want)
	}
	s.Close()

	// Re-opening must not re-apply migrations.
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != len(migs) {
		t.Fatalf("schema_migrations rows = %d, want %d", n, len(migs))
	}
}

func TestForeignKeysEnforced(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "parcel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	_, err = s.DB.Exec(`INSERT INTO deployments (id, project_id, environment) VALUES ('d1', 'missing', 'production')`)
	if err == nil {
		t.Fatal("expected foreign key violation inserting deployment for missing project")
	}
}
