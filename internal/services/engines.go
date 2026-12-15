// Package services runs managed databases: each service is one container
// on Parcel's network with a named volume, a generated password, and
// backups made by throwaway containers of the same image (so the dump
// tools always match the server version).
package services

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/sandeep-selvaraj/parcel/internal/store"
)

// Database and user names inside every service.
const (
	dbName = "app"
	dbUser = "app"
)

// engine describes how to run, probe, dump and restore one kind.
type engine struct {
	image          string // repository; the service version is the tag
	defaultVersion string
	port           int
	envVar         string // what a link injects, e.g. DATABASE_URL
	backupExt      string

	dataPath func(version string) string
	env      func(pw string) []string
	cmd      func(pw string) []string
	url      func(host, pw string) string
	// probe runs in a one-shot container and succeeds once the server
	// accepts authenticated connections.
	probe probe
	// dump writes a backup to file (a path inside the one-shot container).
	dump func(host, pw, file string) ([]string, []string)
	// restore loads file into the running server; nil means the engine
	// restores by replacing data files (Redis).
	restore func(host, pw, file string) ([]string, []string)
}

type probe struct {
	cmd      func(host, pw string) ([]string, []string) // argv, env
	expected string                                     // substring the output must contain, if any
}

var engines = map[string]engine{
	store.KindPostgres: {
		image: "postgres", defaultVersion: "17-alpine", port: 5432, envVar: "DATABASE_URL", backupExt: "dump",
		dataPath: func(version string) string {
			// Postgres 18+ images keep data under a versioned directory.
			if major(version) >= 18 {
				return "/var/lib/postgresql"
			}
			return "/var/lib/postgresql/data"
		},
		env: func(pw string) []string {
			return []string{"POSTGRES_USER=" + dbUser, "POSTGRES_PASSWORD=" + pw, "POSTGRES_DB=" + dbName}
		},
		url: func(host, pw string) string {
			return fmt.Sprintf("postgres://%s:%s@%s:5432/%s?sslmode=disable", dbUser, url.QueryEscape(pw), host, dbName)
		},
		probe: probe{cmd: func(host, pw string) ([]string, []string) {
			return []string{"psql", "-h", host, "-U", dbUser, "-d", dbName, "-tAc", "SELECT 1"}, []string{"PGPASSWORD=" + pw}
		}, expected: "1"},
		dump: func(host, pw, file string) ([]string, []string) {
			return []string{"pg_dump", "-h", host, "-U", dbUser, "-d", dbName, "--format=custom", "--no-owner", "-f", file},
				[]string{"PGPASSWORD=" + pw}
		},
		restore: func(host, pw, file string) ([]string, []string) {
			return []string{"pg_restore", "-h", host, "-U", dbUser, "-d", dbName,
					"--clean", "--if-exists", "--no-owner", "--exit-on-error", "--single-transaction", file},
				[]string{"PGPASSWORD=" + pw}
		},
	},
	store.KindMySQL: {
		image: "mysql", defaultVersion: "8.4", port: 3306, envVar: "DATABASE_URL", backupExt: "sql.gz",
		dataPath: func(string) string { return "/var/lib/mysql" },
		env: func(pw string) []string {
			return []string{"MYSQL_ROOT_PASSWORD=" + pw, "MYSQL_DATABASE=" + dbName, "MYSQL_USER=" + dbUser, "MYSQL_PASSWORD=" + pw}
		},
		url: func(host, pw string) string {
			return fmt.Sprintf("mysql://%s:%s@%s:3306/%s", dbUser, url.QueryEscape(pw), host, dbName)
		},
		// Querying as the app user proves first-start initialization
		// (which runs with networking disabled) has finished.
		probe: probe{cmd: func(host, pw string) ([]string, []string) {
			return []string{"mysql", "-h", host, "-u", dbUser, "-N", "-e", "SELECT 1", dbName}, []string{"MYSQL_PWD=" + pw}
		}, expected: "1"},
		dump: func(host, pw, file string) ([]string, []string) {
			return []string{"bash", "-c", `set -euo pipefail; mysqldump -h "$H" -u root --single-transaction ` +
					`--routines --triggers --events --set-gtid-purged=OFF --databases ` + dbName + ` | gzip > "$F"`},
				[]string{"MYSQL_PWD=" + pw, "H=" + host, "F=" + file}
		},
		restore: func(host, pw, file string) ([]string, []string) {
			return []string{"bash", "-c", `set -euo pipefail; gunzip -c "$F" | mysql -h "$H" -u root`},
				[]string{"MYSQL_PWD=" + pw, "H=" + host, "F=" + file}
		},
	},
	store.KindRedis: {
		image: "redis", defaultVersion: "7-alpine", port: 6379, envVar: "REDIS_URL", backupExt: "rdb",
		dataPath: func(string) string { return "/data" },
		env:      func(string) []string { return nil },
		// RDB snapshots (at most ~60s of writes lost on a crash); simple to
		// back up and restore, unlike AOF directories.
		cmd: func(pw string) []string {
			return []string{"redis-server", "--requirepass", pw, "--appendonly", "no", "--save", "60 1 300 10"}
		},
		url: func(host, pw string) string {
			return fmt.Sprintf("redis://:%s@%s:6379/0", url.QueryEscape(pw), host)
		},
		probe: probe{cmd: func(host, pw string) ([]string, []string) {
			return []string{"redis-cli", "-h", host, "--no-auth-warning", "ping"}, []string{"REDISCLI_AUTH=" + pw}
		}, expected: "PONG"},
		dump: func(host, pw, file string) ([]string, []string) {
			return []string{"redis-cli", "-h", host, "--no-auth-warning", "--rdb", file}, []string{"REDISCLI_AUTH=" + pw}
		},
	},
}

func engineFor(kind string) (engine, error) {
	e, ok := engines[kind]
	if !ok {
		return engine{}, fmt.Errorf("unknown service kind %q", kind)
	}
	return e, nil
}

// DefaultVersion is the image tag used when none is given.
func DefaultVersion(kind string) string { return engines[kind].defaultVersion }

// major parses the leading number of a version tag ("17-alpine" → 17).
func major(version string) int {
	end := strings.IndexFunc(version, func(r rune) bool { return r < '0' || r > '9' })
	if end == -1 {
		end = len(version)
	}
	n, _ := strconv.Atoi(version[:end])
	return n
}

// ContainerName is the service's container name, which is also its
// hostname on Parcel's network.
func ContainerName(serviceName string) string { return "parcel-svc-" + serviceName }

// VolumeName is the named volume holding the service's data.
func VolumeName(serviceName string) string { return "parcel-svc-" + serviceName + "-data" }

// Image returns the image reference for a service.
func Image(sv store.Service) string { return engines[sv.Kind].image + ":" + sv.Version }

// URL is the connection URL apps use (reachable on Parcel's network).
func URL(sv store.Service) string {
	return engines[sv.Kind].url(ContainerName(sv.Name), sv.Password)
}

// EnvVar is the variable a link sets, without its prefix.
func EnvVar(kind string) string { return engines[kind].envVar }

// Port is the port the service listens on inside Parcel's network.
func Port(kind string) int { return engines[kind].port }

// Credentials are the parts of a service's connection URL.
type Credentials struct {
	URL      string `json:"url"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user,omitempty"`
	Password string `json:"password"`
	Database string `json:"database"`
}

// CredentialsFor returns sv's connection details (sv must carry its
// password, from store.GetServiceSecret).
func CredentialsFor(sv store.Service) Credentials {
	c := Credentials{URL: URL(sv), Host: ContainerName(sv.Name), Port: Port(sv.Kind), Password: sv.Password,
		User: dbUser, Database: dbName}
	if sv.Kind == store.KindRedis {
		c.User, c.Database = "", "0"
	}
	return c
}
