package dbcon

import (
	"context"
	"database/sql"
	"strings"

	"github.com/bool64/sqluct"
)

// DialectDuckDB is the DuckDB dialect, not known to sqluct.
const DialectDuckDB = sqluct.Dialect("duckdb")

// DuckDBCompletions returns keywords, functions, tables and columns as code completions.
//
// Tables and columns are those of the current schema of the current database, keywords and functions
// are the ones of the connected DuckDB version.
func DuckDBCompletions(db *sql.DB, options ...func(o *Options)) (_ []SQLCompletion, promptBase string) {
	var completions []SQLCompletion //nolint:prealloc

	opt := &Options{}
	for _, option := range options {
		option(opt)
	}

	tableNames := make(map[string]bool, len(opt.TableNames))
	for _, table := range opt.TableNames {
		tableNames[strings.TrimSpace(table)] = true
	}

	ctx := context.Background()

	res := makeResult(ctx, db, "",
		"SELECT table_name, column_name FROM information_schema.columns "+
			"WHERE table_catalog = current_database() AND table_schema = current_schema() "+
			"ORDER BY table_name, ordinal_position", Options{})

	lastName := ""

	for _, row := range res.Values {
		if len(row) < 2 {
			continue
		}

		table, column := sqlString(row[0]), sqlString(row[1])
		if table == "" || column == "" || (len(tableNames) > 0 && !tableNames[table]) {
			continue
		}

		qTable := sqluct.QuoteRequiredANSI(table)

		if table != lastName {
			lastName = table

			completions = append(completions, SQLCompletion{Value: qTable, Score: 10000, Meta: "table", Table: qTable})
		}

		qColumn := sqluct.QuoteRequiredANSI(column)

		completions = append(completions, SQLCompletion{
			Value: qColumn, Score: 20000, Meta: qTable, Table: qTable, Column: qColumn,
		})
	}

	// Keywords of the DuckDB parser.
	res = makeResult(ctx, db, "", "SELECT keyword_name FROM duckdb_keywords()", Options{})

	for _, row := range res.Values {
		if len(row) > 0 {
			completions = append(completions, SQLCompletion{Value: strings.ToUpper(sqlString(row[0])), Score: 1000, Meta: "keyword"})
		}
	}

	// Functions, without operators and internal helpers.
	res = makeResult(ctx, db, "",
		"SELECT DISTINCT function_name, function_type FROM duckdb_functions() "+
			"WHERE regexp_matches(function_name, '^[a-z][a-z0-9_]*$') ORDER BY 1", Options{})

	for _, row := range res.Values {
		if len(row) > 1 {
			completions = append(completions, SQLCompletion{
				Value: sqlString(row[0]) + "(", Score: 1000, Meta: sqlString(row[1]) + "-func",
			})
		}
	}

	promptBase = "Given the following DuckDB database schema, answer my next question with SQL statement, " +
		"only use columns defined in the schema:\n " + duckDBSchemaSQL(ctx, db, tableNames) + "\n\n"

	return completions, promptBase
}

// duckDBSchemaSQL returns CREATE statements of tables and views of the current schema.
func duckDBSchemaSQL(ctx context.Context, db *sql.DB, tableNames map[string]bool) string {
	var schema strings.Builder

	for _, q := range []string{
		"SELECT table_name, sql FROM duckdb_tables() WHERE database_name = current_database() AND schema_name = current_schema()",
		"SELECT view_name, sql FROM duckdb_views() WHERE NOT internal AND database_name = current_database() AND schema_name = current_schema()",
	} {
		for _, row := range makeResult(ctx, db, "", q, Options{}).Values {
			if len(row) < 2 || (len(tableNames) > 0 && !tableNames[sqlString(row[0])]) {
				continue
			}

			schema.WriteString(strings.TrimSpace(sqlString(row[1])) + "\n")
		}
	}

	return schema.String()
}
