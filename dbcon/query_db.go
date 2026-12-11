package dbcon

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/swaggest/usecase"
)

// QueryRequest is a script of SQL statements.
//
// Statements run on the first DB instance unless switched with an `-- instance:name` comment,
// which applies to its statement and the following ones, until the next such comment.
type QueryRequest struct {
	Statement string `json:"statement" description:"SQL statements to execute, separated with semicolon."`

	// Queries is the legacy (per-instance textareas) form state, folded into Statement on decoding.
	Queries []legacyQuery `json:"queries,omitempty" deprecated:"true"`
}

type legacyQuery struct {
	Instance  string `json:"instance"`
	Statement string `json:"statement"`
}

// fold converts legacy form state into a single script.
func (q *QueryRequest) fold() {
	for _, l := range q.Queries {
		if q.Statement != "" {
			q.Statement += "\n\n"
		}

		if l.Instance != "" {
			q.Statement += "-- instance:" + l.Instance + "\n"
		}

		q.Statement += l.Statement
	}

	q.Queries = nil
}

var instanceDirective = regexp.MustCompile(`(?m)^[ \t]*--[ \t]*instance:[ \t]*(\S.*?)[ \t]*$`)

// findInstance returns an instance by name, or the first one for empty name.
func findInstance(deps Deps, name string) *DBInstance {
	instances := deps.DBInstances()

	if name == "" && len(instances) > 0 {
		return &instances[0]
	}

	for i, v := range instances {
		if v.Name == name {
			return &instances[i]
		}
	}

	return nil
}

// Result is an SQL statement query result.
type Result struct {
	Statement string          `json:"statement"`
	Columns   []string        `json:"columns"`
	Values    [][]interface{} `json:"values"`
	Elapsed   string          `json:"elapsed"`
	Error     string          `json:"error,omitempty"`
	Instance  string          `json:"instance"`
	Histogram *Histogram      `json:"histogram,omitempty"`

	// Truncated is a message that explains why the result is incomplete, see Options.MaxCells.
	Truncated string `json:"truncated,omitempty"`
}

// Response is an envelope for Result items and extra shared information.
type Response struct {
	Results []Result `json:"results,omitempty"`
	Form    string   `json:"form,omitempty" description:"Base64 encoded brotli compressed incoming JSON request for a form param."`
}

// DBQuery queries SQL statements and returns results as JSON.
func DBQuery(deps Deps, options ...func(*Options)) usecase.Interactor {
	o := Options{}

	for _, option := range options {
		option(&o)
	}

	u := usecase.NewInteractor(func(ctx context.Context, input QueryRequest, output *Response) error {
		input.fold()
		output.Results = queryScript(ctx, deps, input.Statement, o)

		j, err := json.Marshal(input)
		if err != nil {
			return err
		}

		buf := bytes.NewBuffer(nil)
		w := brotli.NewWriter(buf)

		if _, err := w.Write(j); err != nil {
			return err
		}

		if err := w.Close(); err != nil {
			return err
		}

		output.Form = base64.StdEncoding.EncodeToString(buf.Bytes())

		return nil
	})

	return u
}

// queryScript runs statements of a script, switching instances with `-- instance:name` comments.
func queryScript(ctx context.Context, deps Deps, script string, o Options) (results []Result) {
	expanded, err := expandTemplateVariables(script)
	if err != nil {
		return []Result{{Statement: script, Error: err.Error()}}
	}

	name := ""

	for _, statement := range SplitStatements(expanded) {
		if m := instanceDirective.FindStringSubmatch(statement); m != nil {
			name = m[1]
		}

		inst := findInstance(deps, name)
		if inst == nil {
			results = append(results, Result{Instance: name, Statement: statement, Error: "unknown instance: " + name})

			continue
		}

		if result, ok := tryCSVImport(ctx, inst.Instance, inst.Dialect, inst.Name, statement, o); ok {
			results = append(results, result)

			continue
		}

		results = append(results, makeResult(ctx, inst.Instance, inst.Name, statement, o))
	}

	return results
}

func makeResult(ctx context.Context, db *sql.DB, instance, statement string, o Options) (result Result) {
	result = Result{
		Instance: instance,
	}

	statement = strings.TrimSpace(statement)
	result.Statement = statement

	start := time.Now()

	rows, err := db.QueryContext(ctx, statement)
	if err != nil {
		result.Error = err.Error()

		return result
	}

	result.Elapsed = time.Since(start).String()

	defer func() {
		if err := rows.Err(); err != nil {
			result.Error += fmt.Sprint(" rows error:", err.Error())
		}

		if err := rows.Close(); err != nil {
			result.Error += fmt.Sprint(" rows close:", err.Error())
		}
	}()

	cols, err := rows.Columns()
	if err != nil {
		result.Error = err.Error()

		return result
	}

	colProcessor, err := makeColProcessor(statement, cols, o)
	if err != nil {
		result.Error = err.Error()

		return result
	}

	histogram, err := newHistogram(statement, cols)
	if err != nil {
		result.Error = err.Error()

		return result
	}

	if histogram != nil {
		histogram.collect(rows, cols, colProcessor, &result)

		if file, ok := parseCSVExport(statement); ok && result.Error == "" && rows.Err() == nil {
			if err := exportHistogram(&result, file, o); err != nil {
				result.Error = err.Error()
			}
		}

		return result
	}

	// A `-- csv:export=` statement streams rows straight to a file instead of buffering them
	// into the result, so a selection too large to hold in memory (or to ship back as JSON)
	// can still be exported.
	exportFile, exporting := parseCSVExport(statement)

	var csvW *csv.Writer

	if exporting {
		path, err := o.workPath(exportFile)
		if err != nil {
			result.Error = err.Error()

			return result
		}

		f, err := os.Create(path) //nolint:gosec
		if err != nil {
			result.Error = err.Error()

			return result
		}

		defer func() {
			_ = f.Close() //nolint:errcheck
		}()

		csvW = csv.NewWriter(f)

		if err := csvW.Write(cols); err != nil {
			result.Error = err.Error()

			return result
		}
	} else {
		result.Columns = cols
	}

	colTypes := dbTypeNames(rows, len(cols))
	rowCount := 0

	// Streaming to CSV is not limited, only results kept in memory (and sent to the browser) are.
	maxRows := 0
	if o.MaxCells > 0 && !exporting {
		maxRows = max(o.MaxCells/max(len(cols), 1), 1)
	}

	for rows.Next() {
		if maxRows > 0 && len(result.Values) >= maxRows {
			result.Truncated = fmt.Sprintf("Result is truncated to %d rows: the limit is %d cells (columns × rows), "+
				"narrow the query or add LIMIT.", len(result.Values), o.MaxCells)

			break
		}

		values, err := scanProcessedRow(rows, cols, colProcessor)
		if err != nil {
			result.Error = "scan rows: " + err.Error()

			return result
		}

		for i, v := range values {
			values[i] = displayValue(v, colTypes[i])
		}

		rowCount++

		if exporting {
			rec := make([]string, len(cols))

			for i, v := range values {
				c, err := csvCell(v)
				if err != nil {
					result.Error = err.Error()

					return result
				}

				rec[i] = c
			}

			if err := csvW.Write(rec); err != nil {
				result.Error = err.Error()

				return result
			}

			continue
		}

		result.Values = append(result.Values, values)
	}

	if exporting {
		csvW.Flush()

		if err := csvW.Error(); err != nil {
			result.Error = err.Error()

			return result
		}

		result.Columns = []string{"csv_export"}
		result.Values = [][]any{{fmt.Sprintf("streamed %d rows to %s", rowCount, exportFile)}}
	}

	return result
}

// dbTypeNames returns database type names of columns, empty names if the driver does not provide them.
func dbTypeNames(rows *sql.Rows, n int) []string {
	names := make([]string, n)

	types, err := rows.ColumnTypes()
	if err != nil {
		return names
	}

	for i, t := range types {
		if i < n {
			names[i] = t.DatabaseTypeName()
		}
	}

	return names
}

// displayValue prepares a driver value for JSON and the browser.
//
// JS numbers are float64, so 64 bit integers and bigger go as strings to keep every digit.
// Values with a text form of their own (decimals) go as that text, instead of a struct.
func displayValue(v any, dbType string) any {
	switch x := v.(type) {
	case int64:
		return strconv.FormatInt(x, 10)
	case uint64:
		if x > 1<<53 {
			return strconv.FormatUint(x, 10)
		}
	case *big.Int:
		return x.String()
	case []byte:
		if len(x) == 16 && dbType == "UUID" {
			return fmt.Sprintf("%x-%x-%x-%x-%x", x[:4], x[4:6], x[6:8], x[8:10], x[10:])
		}

		return string(x)
	case json.Marshaler:
		return v // Times and the likes encode themselves.
	case fmt.Stringer:
		return x.String()
	}

	return v
}

func scanProcessedRow(rows *sql.Rows, cols []string, processors map[int][]func(any) any) ([]any, error) {
	values := make([]any, len(cols))
	pointers := make([]any, len(cols))

	for i := range values {
		pointers[i] = &values[i]
	}

	if err := rows.Scan(pointers...); err != nil {
		return nil, err
	}

	for i, functions := range processors {
		for _, fn := range functions {
			values[i] = fn(values[i])
		}
	}

	return values, nil
}

func makeColProcessor(statement string, cols []string, o Options) (map[int][]func(any) any, error) {
	if len(o.valueProcessor) == 0 {
		return nil, nil //nolint:nilnil
	}

	colProcessor := make(map[int][]func(any) any)

	for _, l := range strings.Split(statement, "\n") {
		l = strings.TrimSpace(l)

		if !strings.HasPrefix(l, "-- ") {
			continue
		}

		for name, f := range o.valueProcessor {
			pref := "-- " + name + ":"
			if strings.HasPrefix(l, pref) {
				colName := strings.TrimPrefix(l, pref)

				found := false

				for i, c := range cols {
					if colName == c {
						found = true

						colProcessor[i] = append(colProcessor[i], f)

						break
					}
				}

				if !found {
					return nil, fmt.Errorf("unknown column %s in %s", colName, l)
				}

				break
			}
		}
	}

	return colProcessor, nil
}
