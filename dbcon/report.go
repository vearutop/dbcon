package dbcon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"sync"

	"github.com/swaggest/usecase"
	"github.com/swaggest/usecase/status"
	"github.com/vearutop/plot-go"
)

// reportAssets are the stylesheets and scripts that a portable report bundles, in the order of the console page.
var reportAssets = struct {
	once sync.Once
	css  []byte
	js   []byte
	err  error
}{}

func asset(h http.Handler, name string) ([]byte, error) {
	rw := httptest.NewRecorder()
	// No Accept-Encoding, so the file server serves decompressed content.
	h.ServeHTTP(rw, httptest.NewRequest(http.MethodGet, "/"+name, nil))

	if rw.Code != http.StatusOK {
		return nil, fmt.Errorf("report asset %s: status %d", name, rw.Code)
	}

	return rw.Body.Bytes(), nil
}

func loadReportAssets() {
	a := &reportAssets

	var (
		css, js bytes.Buffer
		plotH   = plot.Handler()
	)

	// The same stylesheets and scripts that the browser bundles in downloadHTMLReport (script_extra.js).
	for _, f := range []struct {
		h    http.Handler
		name string
		dst  *bytes.Buffer
	}{
		{staticServer, "bootstrap.css", &css},
		{staticServer, "pure.css", &css},
		{staticServer, "style.css", &css},
		{plotH, "uPlot.min.css", &css},
		{staticServer, "theme.js", &js},
		{staticServer, "jquery-3.7.1.min.js", &js},
		{plotH, "uPlot.iife.min.js", &js},
		{staticServer, "uFuzzy.iife.js", &js},
		{plotH, "plot.js", &js},
		{staticServer, "fancytable.js", &js},
		{staticServer, "script.js", &js},
	} {
		b, err := asset(f.h, f.name)
		if err != nil {
			a.err = err

			return
		}

		f.dst.Write(b)
		f.dst.WriteByte('\n')
	}

	a.css, a.js = css.Bytes(), js.Bytes()
}

// StaticHandler serves the embedded static assets of the console (jquery, uFuzzy, fancytable.js, theme.js and so on),
// so a host app can reuse the table renderer and the theme in its own pages. Mount it with http.StripPrefix.
func StaticHandler() http.Handler { return staticServer }

// BuildReport runs the SQL script and returns a self-contained HTML report with the results, the same document
// that the console produces with "Download results as HTML report", but built on the server.
//
// The script has the same syntax as in the console: statements separated with semicolons, `-- instance:name`
// comments to switch DB instance, query template variables. Comments before a statement are shown with it, so
// a leading `-- Title` line works as a section title. Statements that fail are rendered with their error.
func BuildReport(ctx context.Context, deps Deps, title, script string, options ...func(*Options)) ([]byte, error) {
	reportAssets.once.Do(loadReportAssets)

	if reportAssets.err != nil {
		return nil, reportAssets.err
	}

	o := Options{}

	for _, option := range options {
		option(&o)
	}

	results := queryScript(ctx, deps, script, o)
	if len(results) == 0 {
		return nil, fmt.Errorf("no statements in the script")
	}

	// json.Marshal escapes <, > and &, so the data can not close the script tag.
	rr, err := json.Marshal(results)
	if err != nil {
		return nil, err
	}

	if title == "" {
		title = "Report"
	}

	var b bytes.Buffer

	b.WriteString("<!DOCTYPE html>\n<html lang=\"en\">\n<head>\n    <meta charset=\"utf-8\"/>\n    <title>")
	b.WriteString(html.EscapeString(title))
	b.WriteString("</title>\n    <meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<style>")
	b.Write(reportAssets.css)
	b.WriteString("</style>\n<script>")
	b.Write(reportAssets.js)
	b.WriteString("</script>\n</head>\n<body><div style=\"margin: 2em\"><h1>")
	b.WriteString(html.EscapeString(title))
	b.WriteString("</h1><div id=\"query-results\"></div>\n<script>\nisPortableReport = true;\nresults = ")
	b.Write(rr)
	b.WriteString(";\nrenderResults();\n</script>\n</div></body></html>")

	return b.Bytes(), nil
}

// SaveReportRequest asks to build a report of the script and hand it to Options.SaveReport.
type SaveReportRequest struct {
	Name      string `json:"name" description:"Report name chosen by the user."`
	Title     string `json:"title,omitempty" description:"Report title, defaults to the name."`
	Statement string `json:"statement" description:"SQL script, same as for query-db."`
}

// SaveReportResponse is the result of saving a report.
type SaveReportResponse struct {
	Link string `json:"link" description:"Where to find the saved report, as returned by Options.SaveReport."`
}

// DBSaveReport builds a report on the server and passes it to Options.SaveReport.
func DBSaveReport(deps Deps, options ...func(*Options)) usecase.Interactor {
	o := Options{}

	for _, option := range options {
		option(&o)
	}

	u := usecase.NewInteractor(func(ctx context.Context, in SaveReportRequest, out *SaveReportResponse) error {
		if o.SaveReport == nil {
			return status.Wrap(errors.New("saving reports is not enabled"), status.FailedPrecondition)
		}

		if in.Title == "" {
			in.Title = in.Name
		}

		b, err := BuildReport(ctx, deps, in.Title, in.Statement, options...)
		if err != nil {
			return status.Wrap(err, status.InvalidArgument)
		}

		out.Link, err = o.SaveReport(ctx, in.Name, in.Statement, b)
		if err != nil {
			return status.Wrap(err, status.InvalidArgument)
		}

		return nil
	})

	u.SetExpectedErrors(status.InvalidArgument, status.FailedPrecondition)

	return u
}
