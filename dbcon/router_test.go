package dbcon_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bool64/sqluct"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vearutop/dbcon/dbcon"
	_ "modernc.org/sqlite" // DB driver.
)

func TestHandler_prefix(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() }) //nolint:errcheck

	instances := []dbcon.DBInstance{{Name: "test", Dialect: sqluct.DialectSQLite3, Instance: db}}
	dbcon.PrepareInstances(instances)

	h := dbcon.Handler("/secret/", dbcon.DefaultDeps(instances))

	do := func(method, path string) int {
		rw := httptest.NewRecorder()
		h.ServeHTTP(rw, httptest.NewRequest(method, path, strings.NewReader("")))

		return rw.Code
	}

	// Everything is served under the prefix.
	for _, path := range []string{"/secret/", "/secret/db.html", "/secret/script.js", "/secret/plot/plot.js", "/secret/jquery-3.7.1.min.js"} {
		assert.Equal(t, http.StatusOK, do(http.MethodGet, path), path)
	}

	// And nothing without it.
	for _, path := range []string{"/", "/db.html", "/script.js", "/plot/plot.js", "/jquery-3.7.1.min.js"} {
		assert.Equal(t, http.StatusNotFound, do(http.MethodGet, path), path)
	}

	for _, path := range []string{"/query-db", "/prompt", "/refresh-schema"} {
		assert.Equal(t, http.StatusNotFound, do(http.MethodPost, path), path)
	}

	assert.Equal(t, http.StatusOK, do(http.MethodPost, "/secret/refresh-schema"))
}

func TestHandler_titleAndLinks(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() }) //nolint:errcheck

	instances := []dbcon.DBInstance{{Name: "test", Dialect: sqluct.DialectSQLite3, Instance: db}}
	dbcon.PrepareInstances(instances)

	h := dbcon.Handler("/", dbcon.DefaultDeps(instances), func(o *dbcon.Options) {
		o.Title = "Case ES-1"
		o.Links = []dbcon.Link{{Title: "Back to case", URL: "/c/1"}, {Title: "Bad", URL: "javascript:alert(1)"}}
	})

	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, httptest.NewRequest(http.MethodGet, "/", nil))

	body := rw.Body.String()
	assert.Contains(t, body, "<title>Case ES-1</title>")
	assert.Contains(t, body, `<a class="btn btn-info" href="/c/1">Back to case</a>`)
	assert.NotContains(t, body, `href="javascript:`, "unsafe URLs are neutralized by html/template")

	rw = httptest.NewRecorder()
	dbcon.Handler("/", dbcon.DefaultDeps(instances)).ServeHTTP(rw, httptest.NewRequest(http.MethodGet, "/", nil))
	assert.Contains(t, rw.Body.String(), "<title>DB Console</title>", "defaults are unchanged")
}

func TestHandler_saveReport(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() }) //nolint:errcheck

	instances := []dbcon.DBInstance{{Name: "test", Dialect: sqluct.DialectSQLite3, Instance: db}}
	dbcon.PrepareInstances(instances)

	var (
		savedName string
		savedHTML []byte
		savedSQL  string
	)

	h := dbcon.Handler("/", dbcon.DefaultDeps(instances), func(o *dbcon.Options) {
		o.SaveReport = func(_ context.Context, name, script string, html []byte) (string, error) {
			if name == "bad" {
				return "", errors.New("bad name")
			}

			savedName, savedHTML, savedSQL = name, html, script

			return "/reports/" + name + ".html", nil
		}
	})

	post := func(h http.Handler, body string) *httptest.ResponseRecorder {
		rw := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/save-report", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rw, req)

		return rw
	}

	rw := post(h, `{"name":"r1","statement":"-- Sum\nselect 1+1 as two"}`)
	require.Equal(t, http.StatusOK, rw.Code, rw.Body.String())
	assert.JSONEq(t, `{"link":"/reports/r1.html"}`, rw.Body.String())
	assert.Equal(t, "r1", savedName)
	assert.Equal(t, "-- Sum\nselect 1+1 as two", savedSQL)
	assert.Contains(t, string(savedHTML), "<title>r1</title>")
	assert.Contains(t, string(savedHTML), `"values":[["2"]]`)

	assert.Equal(t, http.StatusBadRequest, post(h, `{"name":"bad","statement":"select 1"}`).Code, "host errors are reported")
	assert.Equal(t, http.StatusBadRequest, post(h, `{"name":"x","statement":"  "}`).Code, "empty script")

	// The button is only offered when saving is enabled, and so is the route.
	page := httptest.NewRecorder()
	h.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	assert.Contains(t, page.Body.String(), `id="save-report"`)

	plain := dbcon.Handler("/", dbcon.DefaultDeps(instances))
	page = httptest.NewRecorder()
	plain.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	assert.NotContains(t, page.Body.String(), `id="save-report"`)
	assert.GreaterOrEqual(t, post(plain, `{"name":"x","statement":"select 1"}`).Code, 400, "route is not mounted")
}
