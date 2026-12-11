package dbcon_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bool64/sqluct"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vearutop/dbcon/dbcon"
	_ "modernc.org/sqlite" // DB driver.
)

func TestBuildReport(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)

	db.SetMaxOpenConns(1)

	t.Cleanup(func() { _ = db.Close() }) //nolint:errcheck

	_, err = db.Exec(`CREATE TABLE t(os TEXT, n INT); INSERT INTO t VALUES('android',10),('ios</script>',7)`)
	require.NoError(t, err)

	instances := []dbcon.DBInstance{{Name: "test", Dialect: sqluct.DialectSQLite3, Instance: db}}
	dbcon.PrepareInstances(instances)

	b, err := dbcon.BuildReport(context.Background(), dbcon.DefaultDeps(instances), "By <OS>",
		"-- By OS\nSELECT os, n FROM t ORDER BY n DESC; -- Broken\nSELECT * FROM nope")
	require.NoError(t, err)

	s := string(b)

	assert.Contains(t, s, "<title>By &lt;OS&gt;</title>")
	assert.Contains(t, s, "isPortableReport = true;")
	assert.Contains(t, s, "renderResults();")
	assert.Contains(t, s, `"values":[["android","10"],["ios`+"\\u003c/script\\u003e"+`","7"]]`, "data must not close the script tag")
	assert.Contains(t, s, "no such table: nope", "failed statements are reported")
	assert.Contains(t, s, "function renderResults()", "script.js is bundled")
	assert.Contains(t, s, "var Plot", "plot.js is bundled")
	assert.Equal(t, 1, strings.Count(s, "isPortableReport = true;"))

	_, err = dbcon.BuildReport(context.Background(), dbcon.DefaultDeps(instances), "", "  ")
	assert.Error(t, err)
}

func TestMaxCells(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)

	db.SetMaxOpenConns(1)

	t.Cleanup(func() { _ = db.Close() }) //nolint:errcheck

	_, err = db.Exec(`CREATE TABLE t(a INT, b INT, c INT); INSERT INTO t VALUES(1,1,1),(2,2,2),(3,3,3),(4,4,4),(5,5,5)`)
	require.NoError(t, err)

	instances := []dbcon.DBInstance{{Name: "test", Dialect: sqluct.DialectSQLite3, Instance: db}}
	dbcon.PrepareInstances(instances)

	deps := dbcon.DefaultDeps(instances)

	// 3 columns, 7 cells allow 2 rows.
	b, err := dbcon.BuildReport(context.Background(), deps, "t", "SELECT * FROM t; SELECT a FROM t", func(o *dbcon.Options) { o.MaxCells = 7 })
	require.NoError(t, err)

	s := string(b)
	assert.Contains(t, s, `"values":[["1","1","1"],["2","2","2"]]`)
	assert.Contains(t, s, "Result is truncated to 2 rows: the limit is 7 cells")
	assert.Contains(t, s, `"values":[["1"],["2"],["3"],["4"],["5"]]`, "each statement is limited on its own, a small one is complete")

	// No limit by default.
	b, err = dbcon.BuildReport(context.Background(), deps, "t", "SELECT * FROM t")
	require.NoError(t, err)
	assert.NotContains(t, string(b), `"truncated":`)
	assert.Contains(t, string(b), `["5","5","5"]`)

	// At least one row is returned even if a row is wider than the limit.
	b, err = dbcon.BuildReport(context.Background(), deps, "t", "SELECT * FROM t", func(o *dbcon.Options) { o.MaxCells = 1 })
	require.NoError(t, err)
	assert.Contains(t, string(b), `"values":[["1","1","1"]]`)
}

func TestMaxCells_csvExportIsNotLimited(t *testing.T) {
	t.Chdir(t.TempDir()) // CSV export writes into the working directory.

	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)

	db.SetMaxOpenConns(1)

	t.Cleanup(func() { _ = db.Close() }) //nolint:errcheck

	_, err = db.Exec(`CREATE TABLE t(a INT, b INT); INSERT INTO t VALUES(1,1),(2,2),(3,3),(4,4),(5,5)`)
	require.NoError(t, err)

	instances := []dbcon.DBInstance{{Name: "test", Dialect: sqluct.DialectSQLite3, Instance: db}}
	dbcon.PrepareInstances(instances)

	b, err := dbcon.BuildReport(context.Background(), dbcon.DefaultDeps(instances), "t",
		"-- csv:export=out.csv\nSELECT * FROM t", func(o *dbcon.Options) { o.MaxCells = 2 })
	require.NoError(t, err)

	assert.Contains(t, string(b), "streamed 5 rows to out.csv")
	assert.NotContains(t, string(b), `"truncated":`)

	data, err := os.ReadFile("out.csv")
	require.NoError(t, err)
	assert.Equal(t, 6, strings.Count(string(data), "\n"), "header and all 5 rows")
}

func TestWorkDir(t *testing.T) {
	cwd := t.TempDir()
	work := t.TempDir()

	t.Chdir(cwd)

	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)

	db.SetMaxOpenConns(1)

	t.Cleanup(func() { _ = db.Close() }) //nolint:errcheck

	_, err = db.Exec(`CREATE TABLE t(a INT); INSERT INTO t VALUES(1),(2)`)
	require.NoError(t, err)

	instances := []dbcon.DBInstance{{Name: "test", Dialect: sqluct.DialectSQLite3, Instance: db}}
	dbcon.PrepareInstances(instances)

	b, err := dbcon.BuildReport(context.Background(), dbcon.DefaultDeps(instances), "t",
		"-- csv:export=out.csv\nSELECT * FROM t;\n-- csv:export=../escape.csv\nSELECT * FROM t", func(o *dbcon.Options) { o.WorkDir = work })
	require.NoError(t, err)

	assert.Contains(t, string(b), "streamed 2 rows to out.csv")
	assert.Contains(t, string(b), "path escapes working directory")

	_, err = os.Stat(filepath.Join(work, "out.csv"))
	require.NoError(t, err, "export goes to the work dir")

	_, err = os.Stat(filepath.Join(cwd, "out.csv"))
	assert.True(t, os.IsNotExist(err), "nothing is written to the process working directory")
}

func TestCheckPath(t *testing.T) {
	work := t.TempDir()

	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)

	db.SetMaxOpenConns(1)

	t.Cleanup(func() { _ = db.Close() }) //nolint:errcheck

	_, err = db.Exec(`CREATE TABLE t(a INT); INSERT INTO t VALUES(1)`)
	require.NoError(t, err)

	instances := []dbcon.DBInstance{{Name: "test", Dialect: sqluct.DialectSQLite3, Instance: db}}
	dbcon.PrepareInstances(instances)

	b, err := dbcon.BuildReport(context.Background(), dbcon.DefaultDeps(instances), "t",
		"-- csv:export=ok.csv\nSELECT * FROM t;\n-- csv:export=db.sqlite\nSELECT * FROM t", func(o *dbcon.Options) {
			o.WorkDir = work
			o.CheckPath = func(rel string) error {
				if !strings.HasSuffix(rel, ".csv") {
					return errors.New("only .csv files are allowed")
				}

				return nil
			}
		})
	require.NoError(t, err)

	assert.Contains(t, string(b), "streamed 1 rows to ok.csv")
	assert.Contains(t, string(b), "only .csv files are allowed")

	_, err = os.Stat(filepath.Join(work, "db.sqlite"))
	assert.True(t, os.IsNotExist(err))
}
