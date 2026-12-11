// Package sqliteguard registers a SQLite driver that refuses to reach files other than the one it was opened on.
//
// SQL typed in a console must not ATTACH other databases (any file the process can access) or VACUUM INTO files.
package sqliteguard

import (
	"database/sql"
	"errors"

	"modernc.org/sqlite"
)

// Driver is the name of the guarded driver for sql.Open, it behaves as "sqlite" otherwise.
const Driver = "sqlite-guarded"

func init() {
	d := &sqlite.Driver{}
	d.RegisterConnectionHook(func(c sqlite.ExecQuerierContext, _ string) error {
		r, ok := c.(sqlite.AuthorizerRegisterer)
		if !ok {
			return errors.New("sqlite driver does not support an authorizer")
		}

		return r.RegisterAuthorizer(authorize)
	})
	sql.Register(Driver, d)
}

func authorize(action sqlite.AuthorizerActionCode, arg1, _, _, _ string) sqlite.AuthorizerReturnCode {
	switch action { //nolint:exhaustive // Everything else is allowed.
	case sqlite.AuthAttach, sqlite.AuthDetach:
		return sqlite.AuthorizerDeny
	case sqlite.AuthPragma:
		switch arg1 {
		case "writable_schema", "trusted_schema", "query_only", "journal_mode", "locking_mode":
			return sqlite.AuthorizerDeny
		}
	}

	return sqlite.AuthorizerOK
}
