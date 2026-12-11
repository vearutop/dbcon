// Package app provides importable main.
package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/bool64/dev/version"
	"github.com/bool64/sqluct"
	_ "github.com/go-sql-driver/mysql" // DB driver.
	_ "github.com/lib/pq"              // DB driver.
	"github.com/swaggest/assertjson/json5"
	"github.com/swaggest/openapi-go/openapi31"
	"github.com/swaggest/rest/response/gzip"
	"github.com/swaggest/rest/web"
	swgui "github.com/swaggest/swgui/v5cdn"
	"github.com/swaggest/usecase"
	"github.com/vearutop/dbcon/dbcon"
	"github.com/vearutop/dbcon/internal/graceful"
	"github.com/vearutop/dbcon/sqliteguard"
	"github.com/vearutop/flatjsonl/flatjsonl"
	"gopkg.in/yaml.v3"
	_ "modernc.org/sqlite" // DB driver.
)

var (
	// DefaultListenAddress allows custom control.
	DefaultListenAddress = "127.0.0.1:0"

	// PrepareFlatJSONLConfig is a custom control over flatjsonl.
	PrepareFlatJSONLConfig func(cfg *flatjsonl.Config)

	// PrepareFlatJSONLFlags is a custom control over flatjsonl.
	PrepareFlatJSONLFlags func(flags *flatjsonl.Flags)
)

// Main is the main app function.
func Main() error { //nolint:funlen,cyclop
	var (
		listen      string
		prefix      string
		skipBrowser bool
		basicAuth   string
		tables      string
		flatconf    string
		ver         bool
		sqlFile     string
		decode      string
		tempDuck    bool
	)

	flag.StringVar(&listen, "listen", DefaultListenAddress, "listen address, port 0 picks a free random port")
	flag.StringVar(&prefix, "prefix", "", "URL path prefix, random by default so that the port alone does not give access, \"/\" to serve from the root")
	flag.BoolVar(&skipBrowser, "s", false, "skip browser opening")
	flag.StringVar(&basicAuth, "auth", "", "basic auth as user:password")
	flag.StringVar(&tables, "tables", "", "comma-separated list table names to use for completion and AI")
	flag.StringVar(&flatconf, "flatconf", "", "flatjsonl config file for JSONL import")
	flag.StringVar(&sqlFile, "sql", "", "SQL script file to open in the console and run on start")
	flag.StringVar(&decode, "decode-form", "", "print SQL statements of an encoded form (value of the form URL parameter, or a full URL) and exit")
	flag.BoolVar(&tempDuck, "temp-duck-db", false, "import CSV/JSONL files into a temporary DuckDB instead of SQLite (needs duckdb CLI for JSONL)")
	flag.BoolVar(&ver, "version", false, "show version")

	flag.Parse()

	if ver {
		println(version.Module("github.com/vearutop/dbcon").Version)

		return nil
	}

	if decode != "" {
		return printForm(decode)
	}

	if flag.NArg() == 0 {
		println("Usage of dbcon:")
		println("dbcon [OPTIONS] DB...")
		println("\tSupported DB drivers:", strings.Join(sql.Drivers(), ", "))
		println("\tDB can be a path to SQLite/DuckDB/CSV/JSONL file, or a URL with mysql:// or postgres:// scheme. Examples:")
		println("\t\tpostgres://user:password@localhost/dbname?sslmode=disable")
		println("\t\tmysql://user:password@localhost/dbname")
		println("\t\tsqlite:///my.db")
		println("\t\tmy.sqlite")
		println("\t\tmy.duckdb (needs duckdb CLI in PATH)")
		println("\t\tmy2.csv")
		println("\t\tmy3.jsonl")
		println("\t\tmy4.log")
		flag.PrintDefaults()

		return nil
	}

	var defaultSQL string

	if sqlFile != "" {
		b, err := os.ReadFile(sqlFile) //nolint:gosec // User-provided path is the point.
		if err != nil {
			return fmt.Errorf("read sql file: %w", err)
		}

		defaultSQL = string(b)
	}

	return Run(context.Background(), Options{
		DBs:         flag.Args(),
		SQL:         defaultSQL,
		FlatConfig:  flatconf,
		Listen:      listen,
		Prefix:      prefix,
		Auth:        basicAuth,
		Tables:      tables,
		SkipBrowser: skipBrowser,
		TempDuckDB:  tempDuck,
	})
}

// Options configure Run, they mirror command line flags.
type Options struct {
	DBs         []string // Paths to SQLite/CSV/JSONL files or DSNs.
	SQL         string   // SQL script text to open in the console and run on start.
	FlatConfig  string   // Flatjsonl config (JSON text or file path) for JSONL import.
	Listen      string   // Listen address, DefaultListenAddress if empty.
	Prefix      string   // URL path prefix, random if empty.
	Auth        string   // Basic auth as user:password.
	Tables      string   // Comma-separated table names for completion and AI.
	SkipBrowser bool
	TempDuckDB  bool // Import CSV/JSONL into a temporary DuckDB instead of SQLite.
}

// Run serves the console for the given databases, it blocks until the console is exited or ctx is done.
func Run(ctx context.Context, o Options) error { //nolint:funlen,cyclop,maintidx
	sqliteDriver := sqliteguard.Driver

	var (
		prefix      = o.Prefix
		listen      = o.Listen
		defaultSQL  = o.SQL
		flatconf    = o.FlatConfig
		basicAuth   = o.Auth
		tables      = o.Tables
		skipBrowser = o.SkipBrowser
	)

	if listen == "" {
		listen = DefaultListenAddress
	}

	prefix, err := urlPrefix(prefix)
	if err != nil {
		return err
	}

	sh := graceful.NewSwitch(time.Second)

	go func() {
		<-ctx.Done()
		sh.Shutdown()
	}()

	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return fmt.Errorf("failed to start server: %w", err)
	}

	var (
		instances    []dbcon.DBInstance
		tempInstance *dbcon.DBInstance
		tempName     string
		tempCSVs     []string
		tempDialect  = sqluct.DialectSQLite3
		tempDriver   = sqliteDriver
		tempExt      = ".sqlite"
	)

	if o.TempDuckDB {
		tempDialect, tempDriver, tempExt = dbcon.DialectDuckDB, "duckdb", ".duckdb"
	}

	openTemp := func() error {
		var (
			db  *sql.DB
			err error
		)

		if o.TempDuckDB {
			db, err = openDuckDB(tempName)
		} else {
			db, err = sql.Open(tempDriver, tempName)
		}

		if err != nil {
			return err
		}

		tempInstance = &dbcon.DBInstance{Name: "temp", Dialect: tempDialect, Instance: db}
		instances = append(instances, *tempInstance)

		return nil
	}

	// DuckDB allows a single process on the file, so it is opened after the DuckDB CLI import is done.
	ensureTempInstance := func() error {
		if tempName != "" {
			return nil
		}

		tempName = path.Join(os.TempDir(), "dbcon-"+time.Now().Format("2006-01-02-15-04-05")+tempExt)

		log.Println("using temp db instance:", tempName)

		if o.TempDuckDB {
			return nil
		}

		return openTemp()
	}

	for _, dsn := range o.DBs {
		if strings.HasSuffix(dsn, ".csv") {
			if err := ensureTempInstance(); err != nil {
				return err
			}

			if o.TempDuckDB {
				tempCSVs = append(tempCSVs, dsn)

				continue
			}

			if err := importTempCSV(tempInstance, dsn); err != nil {
				return err
			}

			continue
		}

		fn := strings.TrimSuffix(dsn, ".zst")
		fn = strings.TrimSuffix(fn, ".gz")

		if strings.HasSuffix(fn, ".jsonl") ||
			strings.HasSuffix(fn, ".log") {
			println("importing", dsn, "as jsonl...")

			if err := ensureTempInstance(); err != nil {
				return err
			}

			f := flatjsonl.Flags{}
			if o.TempDuckDB {
				f.DuckDB = tempName
			} else {
				f.SQLite = tempName
			}

			f.SQLTable = strings.TrimSuffix(strings.TrimSuffix(path.Base(fn), ".jsonl"), ".log")
			f.ProgressInterval = 5 * time.Second
			f.ChildrenLimitObject = 100
			f.SQLMaxCols = 2000
			f.Verbosity = 2
			f.Concurrency = 2 * runtime.NumCPU()
			f.MemLimit = 1000
			f.BufSize = 1e7

			if PrepareFlatJSONLFlags != nil {
				PrepareFlatJSONLFlags(&f)
			}

			cfg := flatjsonl.Config{}
			if flatconf != "" {
				if err := loadConfig(flatconf, &cfg); err != nil {
					return err
				}
			}

			if PrepareFlatJSONLConfig != nil {
				PrepareFlatJSONLConfig(&cfg)
			}

			if _, err := exec.LookPath("sqlite3"); err == nil && !o.TempDuckDB {
				println("importing with sqlite3 CLI")

				f.SQLiteCLI = true
			}

			proc, err := flatjsonl.NewProcessor(f, cfg, flatjsonl.Input{FileName: dsn})
			if err != nil {
				return fmt.Errorf("failed to import jsonl: %w", err)
			}

			st := time.Now()

			if err := proc.Process(); err != nil {
				return fmt.Errorf("failed to process jsonl: %w", err)
			}

			println("import completed in", time.Since(st).String())

			continue
		}

		u, err := url.Parse(dsn)
		if err != nil {
			return fmt.Errorf("failed to parse dsn: %w", err)
		}

		switch {
		case strings.HasSuffix(u.Path, ".duckdb"):
			u.Scheme = "duckdb"
		case strings.HasSuffix(u.Path, ".sqlite"), strings.HasSuffix(u.Path, ".db"):
			u.Scheme = "sqlite"
		}

		switch u.Scheme {
		case "":
		case "sqlite":
			db, err := sql.Open(sqliteDriver, dsn)
			if err != nil {
				return fmt.Errorf("failed to open db: %w", err)
			}

			instances = append(instances, dbcon.DBInstance{
				Name:     dsn,
				Dialect:  sqluct.DialectSQLite3,
				Instance: db,
			})
		case "duckdb":
			p := u.Path
			if p == "" {
				p = u.Host
			}

			db, err := openDuckDB(p)
			if err != nil {
				return err
			}

			instances = append(instances, dbcon.DBInstance{
				Name:     filterDsn(dsn),
				Dialect:  dbcon.DialectDuckDB,
				Instance: db,
			})
		case "postgres":
			db, err := sql.Open("postgres", dsn)
			if err != nil {
				return fmt.Errorf("failed to open db: %w", err)
			}

			instances = append(instances, dbcon.DBInstance{
				Name:     filterDsn(dsn),
				Dialect:  sqluct.DialectPostgres,
				Instance: db,
			})
		case "mysql":
			u.Host = "tcp(" + u.Host + ")"
			d2 := strings.TrimPrefix(u.String(), "mysql://")

			db, err := sql.Open("mysql", d2)
			if err != nil {
				return fmt.Errorf("failed to open db: %w", err)
			}

			instances = append(instances, dbcon.DBInstance{
				Name:     filterDsn(dsn),
				Dialect:  sqluct.DialectMySQL,
				Instance: db,
			})
		}
	}

	if o.TempDuckDB && tempName != "" {
		if err := openTemp(); err != nil {
			return err
		}

		for _, dsn := range tempCSVs {
			if err := importTempCSV(tempInstance, dsn); err != nil {
				return err
			}
		}
	}

	sh.OnShutdown("close_db", func() {
		for dsn, db := range instances {
			if err := db.Instance.Close(); err != nil {
				log.Println("failed to close db:", dsn, err.Error())
			}
		}

		if tempName != "" {
			log.Println("removing ", tempName)

			if err := os.RemoveAll(tempName); err != nil {
				log.Println(err.Error())
			}
		}
	})

	s := web.NewService(openapi31.NewReflector())

	// Init API documentation schema.
	s.OpenAPISchema().SetTitle("DB Console")
	s.OpenAPISchema().SetDescription("Database console REST API.")
	s.OpenAPISchema().SetVersion(version.Module("github.com/vearutop/dbcon").Version)

	s.Wrap(gzip.Middleware)

	if basicAuth != "" {
		s.Wrap(basicAuthMW("restricted access", basicAuth))
	}

	s.Get(prefix+"exit", usecase.NewInteractor(func(ctx context.Context, input struct{}, output *struct{}) error {
		sh.Shutdown()

		return nil
	}))

	dbcon.PrepareInstances(instances, func(o *dbcon.Options) {
		if tables != "" {
			o.TableNames = strings.Split(tables, ",")
		}
	})
	dbcon.Mount(s, prefix, dbcon.DefaultDeps(instances), func(options *dbcon.Options) {
		options.AddValueProcessor("img", func(v any) any {
			if b, ok := v.([]byte); ok {
				ct := http.DetectContentType(b)

				return `<img src="data:` + ct + `;base64,` + base64.StdEncoding.EncodeToString(b) + `" />`
			}

			if s, ok := v.(string); ok {
				b, err := base64.StdEncoding.DecodeString(s)
				if err != nil {
					return err.Error()
				}

				ct := http.DetectContentType(b)

				return `<img src="data:` + ct + `;base64,` + s + `" />`
			}

			return v
		})

		options.AddValueProcessor("base36", func(v any) any {
			if b, ok := v.(int64); ok {
				return strconv.FormatInt(b, 36)
			}

			if b, ok := v.(string); ok {
				i, err := strconv.ParseInt(b, 36, 64)
				if err == nil {
					return i
				}

				return err.Error()
			}

			return v
		})
	})

	// Swagger UI endpoint at /docs.
	s.Docs(prefix+"docs", swgui.New)

	// Start server.
	srv := &http.Server{Handler: s, ReadHeaderTimeout: time.Second}

	sh.OnShutdown("http_server", func() {
		if err := srv.Shutdown(context.Background()); err != nil {
			log.Println("shutdown http server: ", err.Error())
		}
	})

	go func() {
		if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Println("failed to listen ans serve: ", err.Error())
		}
	}()

	addr := listener.Addr().String()
	port := listener.Addr().(*net.TCPAddr).Port //nolint:errcheck

	if strings.HasPrefix(listen, ":") {
		m, err := interfaces(false)
		if err != nil {
			log.Println("find network interfaces:", err)
		} else {
			for _, v := range m {
				addr = v + ":" + strconv.Itoa(port)
			}
		}
	}

	consoleURL := "http://" + addr + prefix

	log.Println("Console available at " + consoleURL)

	if defaultSQL != "" {
		if consoleURL, err = withSQL(consoleURL, defaultSQL); err != nil {
			return err
		}
	}

	opened := false

	if !skipBrowser {
		if reason := browserUnavailable(); reason != "" {
			log.Println("not opening browser:", reason)
		} else if err := openBrowser(consoleURL); err != nil {
			log.Println("failed to open browser:", err.Error())
		} else {
			opened = true
		}
	}

	// Without a browser the full link is the only way to see the script result.
	if defaultSQL != "" && !opened {
		log.Println("Console with SQL script: " + consoleURL)
	}

	sh.Wait()

	return nil
}

// urlPrefix returns a path prefix with leading and trailing slashes: the value if set, otherwise a random one.
func urlPrefix(value string) (string, error) {
	if value == "" {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", fmt.Errorf("random url prefix: %w", err)
		}

		// 64 bits are up to 13 base36 digits, padded to keep the length fixed.
		return "/" + fmt.Sprintf("%013s", strconv.FormatUint(binary.BigEndian.Uint64(b[:]), 36)) + "/", nil
	}

	value = strings.Trim(value, "/")
	if value == "" {
		return "/", nil
	}

	return "/" + value + "/", nil
}

// openBrowser opens the specified URL in the default browser of the user.
// browserUnavailable returns a reason why a browser can not be opened for the user, or empty string if it can.
func browserUnavailable() string {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return "remote (ssh) session"
	}

	switch runtime.GOOS {
	case "windows", "darwin":
		return ""
	}

	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return "no display"
	}

	if _, err := exec.LookPath("xdg-open"); err != nil {
		return "xdg-open is not found"
	}

	return ""
}

func openBrowser(url string) error {
	var (
		cmd  string
		args []string
	)

	switch runtime.GOOS {
	case "windows":
		cmd = "cmd"
		args = []string{"/c", "start"}
	case "darwin":
		cmd = "open"
	default: // "linux", "freebsd", "openbsd", "netbsd"
		cmd = "xdg-open"
	}

	args = append(args, url)

	return exec.Command(cmd, args...).Start() //nolint:gosec
}

// interfaces returns a `name:ip` map of the suitable interfaces found.
func interfaces(listAll bool) ([]string, error) {
	names := make([]string, 0)

	ifaces, err := net.Interfaces()
	if err != nil {
		return names, err
	}

	re := regexp.MustCompile(`^(veth|br\-|docker|lo|EHC|XHC|bridge|gif|stf|p2p|awdl|utun|tun|tap)`)

	for _, iface := range ifaces {
		if !listAll && re.MatchString(iface.Name) {
			continue
		}

		if iface.Flags&net.FlagUp == 0 {
			continue
		}

		ip, err := findIP(iface)
		if err != nil {
			continue
		}

		names = append(names, ip)
	}

	return names, nil
}

// FindIP returns the IP address of the passed interface, and an error.
func findIP(iface net.Interface) (string, error) {
	var ip string

	addrs, err := iface.Addrs()
	if err != nil {
		return "", err
	}

	for _, addr := range addrs {
		if ipnet, ok := addr.(*net.IPNet); ok {
			if ipnet.IP.IsLinkLocalUnicast() {
				continue
			}

			if ipnet.IP.To4() != nil {
				ip = ipnet.IP.String()

				continue
			}
			// Use IPv6 only if an IPv4 hasn't been found yet.
			// This is eventually overwritten with an IPv4, if found (see above)
			if ip == "" {
				ip = "[" + ipnet.IP.String() + "]"
			}
		}
	}

	if ip == "" {
		return "", errors.New("unable to find an IP for this interface")
	}

	return ip, nil
}

func filterDsn(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		log.Printf("filterDsn failed for %s: %s", s, err.Error())

		return s
	}

	u.User = nil

	return u.String()
}

// basicAuthMW implements a simple middleware handler for adding basic http auth to a route.
func basicAuthMW(realm string, userPass string) func(next http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, pass, ok := r.BasicAuth()
			if !ok {
				basicAuthFailed(w, realm)

				return
			}

			if user+":"+pass != userPass {
				basicAuthFailed(w, realm)

				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

func basicAuthFailed(w http.ResponseWriter, realm string) {
	w.Header().Add("WWW-Authenticate", fmt.Sprintf(`Basic realm="%s"`, realm))
	w.WriteHeader(http.StatusUnauthorized)
}

func loadConfig(value string, cfg *flatjsonl.Config) error {
	if value == "" {
		return nil
	}

	if err := json.Unmarshal([]byte(value), cfg); err == nil {
		return nil
	}

	b, err := os.ReadFile(value)
	if err != nil {
		return fmt.Errorf("read config file: %w", err)
	}

	yerr := yaml.Unmarshal(b, cfg)
	if yerr != nil {
		err = json5.Unmarshal(b, cfg)
		if err != nil {
			return fmt.Errorf("decode config file: json5: %w, yaml: %s", err, yerr) //nolint
		}
	}

	return nil
}

// withSQL appends a console form with the statement to the URL, the form is executed on open.
func withSQL(consoleURL, statement string) (string, error) {
	j, err := json.Marshal(map[string]string{"statement": statement})
	if err != nil {
		return "", err
	}

	var buf bytes.Buffer

	w := brotli.NewWriter(&buf)

	if _, err := w.Write(j); err != nil {
		return "", err
	}

	if err := w.Close(); err != nil {
		return "", err
	}

	return consoleURL + "?form=" + url.QueryEscape(base64.StdEncoding.EncodeToString(buf.Bytes())), nil
}

// printForm prints statements of an encoded form, accepts a form value or a URL containing it.
func printForm(encoded string) error {
	if u, err := url.Parse(encoded); err == nil && u.Query().Get("form") != "" {
		encoded = u.Query().Get("form")
	}

	qr, err := dbcon.DecodeForm(encoded)
	if err != nil {
		return fmt.Errorf("decode form: %w", err)
	}

	fmt.Println(qr.Statement)

	return nil
}

func importTempCSV(inst *dbcon.DBInstance, file string) error {
	table := strings.TrimSuffix(path.Base(file), ".csv")

	if inst.Dialect == dbcon.DialectDuckDB { // CLI has no query arguments, so there is no row-wise import.
		_, err := inst.Instance.ExecContext(context.Background(),
			"CREATE TABLE "+sqluct.QuoteANSI(table)+" AS SELECT * FROM read_csv_auto("+"'"+strings.ReplaceAll(file, "'", "''")+"', all_varchar=true)") //nolint:unqueryvet // All columns of the file are wanted.
		if err != nil {
			return fmt.Errorf("failed to import CSV: %w", err)
		}

		return nil
	}

	if _, err := dbcon.ImportCSV(context.Background(), inst.Instance, inst.Dialect, file, table, true, nil, true); err != nil {
		return fmt.Errorf("failed to import CSV: %w", err)
	}

	return nil
}

// openDuckDB uses the duckdb CLI.
func openDuckDB(file string) (*sql.DB, error) {
	db, err := dbcon.OpenDuckDBCLI(file)
	if err != nil {
		return nil, fmt.Errorf("failed to open duckdb (is duckdb CLI installed?): %w", err)
	}

	return db, nil
}
