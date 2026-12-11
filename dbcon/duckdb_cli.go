package dbcon

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"sync"
)

// OpenDuckDBCLI opens a DuckDB database file through the `duckdb` command line tool,
// for binaries built without the cgo DuckDB driver.
//
// Every statement runs in its own process, so there is no session state (temporary tables, ATTACH, transactions)
// and no query arguments. Results are read as JSON: nested values arrive as text, and queries with no rows have no
// column names.
func OpenDuckDBCLI(path string) (*sql.DB, error) {
	bin, err := exec.LookPath("duckdb")
	if err != nil {
		return nil, errors.New("duckdb CLI is not found in PATH: " + err.Error())
	}

	return sql.OpenDB(&duckCLI{bin: bin, path: path}), nil
}

// duckCLI is a driver.Connector and a driver.Conn at once, the file is only used by one process at a time.
type duckCLI struct {
	bin, path string
	mu        sync.Mutex
}

func (d *duckCLI) Connect(context.Context) (driver.Conn, error) { return d, nil }
func (d *duckCLI) Driver() driver.Driver                        { return nil }
func (d *duckCLI) Close() error                                 { return nil }

func (d *duckCLI) Begin() (driver.Tx, error) {
	return nil, errors.New("duckdb CLI: transactions are not supported")
}

func (d *duckCLI) Prepare(query string) (driver.Stmt, error) { return &duckStmt{d, query}, nil }

func (d *duckCLI) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if len(args) > 0 {
		return nil, errors.New("duckdb CLI: query arguments are not supported")
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	cmd := exec.CommandContext(ctx, d.bin, "-json", d.path) //nolint:gosec // The binary is resolved from PATH on purpose.
	cmd.Stdin = strings.NewReader(query)

	var stdout, stderr bytes.Buffer

	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		if msg := strings.TrimSpace(stderr.String() + stdout.String()); msg != "" {
			return nil, errors.New(msg)
		}

		return nil, err
	}

	return parseDuckJSON(stdout.Bytes())
}

func (d *duckCLI) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if _, err := d.QueryContext(ctx, query, args); err != nil {
		return nil, err
	}

	return driver.ResultNoRows, nil
}

type duckStmt struct {
	c *duckCLI
	q string
}

func (s *duckStmt) Close() error  { return nil }
func (s *duckStmt) NumInput() int { return -1 }

func (s *duckStmt) Exec(args []driver.Value) (driver.Result, error) {
	return s.c.ExecContext(context.Background(), s.q, named(args))
}

func (s *duckStmt) Query(args []driver.Value) (driver.Rows, error) {
	return s.c.QueryContext(context.Background(), s.q, named(args))
}

func named(args []driver.Value) []driver.NamedValue {
	res := make([]driver.NamedValue, len(args))
	for i, a := range args {
		res[i] = driver.NamedValue{Ordinal: i + 1, Value: a}
	}

	return res
}

type duckRows struct {
	cols []string
	rows [][]driver.Value
	i    int
}

func (r *duckRows) Columns() []string { return r.cols }
func (r *duckRows) Close() error      { return nil }

func (r *duckRows) Next(dest []driver.Value) error {
	if r.i >= len(r.rows) {
		return io.EOF
	}

	copy(dest, r.rows[r.i])

	r.i++

	return nil
}

// parseDuckJSON reads the result of the last statement: DuckDB prints one JSON array of objects per statement.
func parseDuckJSON(out []byte) (*duckRows, error) {
	res := &duckRows{}
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.UseNumber()

	for {
		cur := &duckRows{}

		if err := readDuckArray(dec, cur); err != nil {
			if errors.Is(err, io.EOF) {
				return res, nil
			}

			return nil, err
		}

		res = cur
	}
}

func readDuckArray(dec *json.Decoder, res *duckRows) error {
	if _, err := dec.Token(); err != nil { // [
		return err
	}

	for dec.More() {
		if _, err := dec.Token(); err != nil { // {
			return err
		}

		var row []driver.Value

		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return err
			}

			var v any
			if err := dec.Decode(&v); err != nil {
				return err
			}

			if len(res.rows) == 0 { // Keys of the first row make columns, duplicates are kept.
				res.cols = append(res.cols, fmt.Sprint(k))
			}

			row = append(row, duckValue(v))
		}

		if _, err := dec.Token(); err != nil { // }
			return err
		}

		res.rows = append(res.rows, row)
	}

	_, err := dec.Token() // ]

	return err
}

func duckValue(v any) driver.Value {
	switch x := v.(type) {
	case json.Number:
		if i, err := strconv.ParseInt(string(x), 10, 64); err == nil {
			return i
		}

		if f, err := strconv.ParseFloat(string(x), 64); err == nil && !math.IsInf(f, 0) && strings.Contains(string(x), ".") && !strings.ContainsAny(string(x), "eE") {
			return f
		}

		return string(x) // HUGEINT, huge decimals and exponents keep all digits.
	case map[string]any, []any:
		b, _ := json.Marshal(x) //nolint:errcheck,errchkjson // Marshaling of decoded JSON can not fail.

		return string(b)
	}

	return v
}
