package sqliteguard_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/vearutop/dbcon/sqliteguard"
)

func TestDriver(t *testing.T) {
	d := t.TempDir()
	other := filepath.Join(d, "other.sqlite")

	o, err := sql.Open("sqlite", other)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := o.Exec("create table x(a int)"); err != nil {
		t.Fatal(err)
	}

	if err := o.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open(sqliteguard.Driver, filepath.Join(d, "main.sqlite"))
	if err != nil {
		t.Fatal(err)
	}

	defer db.Close() //nolint:errcheck

	for _, q := range []string{"create table t(a int)", "insert into t values(1)", "select * from t", "pragma table_info(t)", "drop table t"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s must work: %v", q, err)
		}
	}

	for _, q := range []string{"attach '" + other + "' as m", "vacuum into '" + filepath.Join(d, "copy.sqlite") + "'", "pragma writable_schema=1"} {
		if _, err := db.Exec(q); err == nil {
			t.Fatalf("%s must be denied", q)
		}
	}

	if _, err := os.Stat(filepath.Join(d, "copy.sqlite")); err == nil {
		t.Fatal("vacuum into wrote a file")
	}
}
