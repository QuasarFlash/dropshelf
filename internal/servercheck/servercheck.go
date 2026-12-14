// Package servercheck holds the checks dropshelf-server doctor runs, from inside the instance: its
// configuration, database, bucket, identity provider and local directories.
package servercheck

import (
	"context"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/dropshelf/dropshelf/internal/doctor"
	"github.com/dropshelf/dropshelf/internal/version"
)

var (
	mu       sync.Mutex
	registry []doctor.Check[*Env]
)

// The built-in checks go through Register like any other, in the order they run and print.
func init() {
	registerConfig()
	registerDatabase()
	registerStorage()
	registerSignIn()
	registerConnectors()
	registerClock()
}

// Register adds a check to the ones Report runs, after those registered before it. Other code may
// register a check; it is held to doctor.Result's rules on what is public.
func Register(c doctor.Check[*Env]) {
	mu.Lock()
	defer mu.Unlock()
	registry = append(registry, c)
}

// Checks is every registered check, in the order they run.
func Checks() []doctor.Check[*Env] {
	mu.Lock()
	defer mu.Unlock()
	return append([]doctor.Check[*Env](nil), registry...)
}

// groupOrder is the order the built-in groups print in; a registered check's own group follows.
var groupOrder = []string{"Config", "Database", "Storage", "Sign-in", "Connectors", "Clock"}

// Footer is the report's last line in text: what the doctor cannot see from where it runs.
const Footer = "Not checked here (replicas, ingress limits, backups): https://dropshelf.ai/docs/self-host/install/production-checklist"

// Report runs every check against e and makes the report.
func Report(ctx context.Context, e *Env) doctor.Report {
	// Opening the database and the bucket is part of the run, so its 30s count from there.
	out := doctor.Run(ctx, Checks(), e, doctor.Options{Start: e.opened})
	redactOutcomes(out, secretValues(e))
	labels := map[string]string{}
	if info := e.dbInfo.Load(); info != nil {
		major, _, _ := strings.Cut(info.Version, ".")
		labels["Database"] = "postgres " + major
	}
	if c := e.Cfg; c != nil {
		labels["Storage"] = c.Storage.Driver
		labels["Sign-in"] = c.Auth.Provider
		labels["Connectors"] = "off"
		if c.Connectors.Enabled {
			labels["Connectors"] = "on"
		}
	}
	r := doctor.NewReport(doctor.Header{Name: "dropshelf", Version: version.Version, OS: runtime.GOOS, Arch: runtime.GOARCH},
		out, groupOrder, labels)
	r.Footer = []string{Footer}
	return r
}

const (
	loads     = "config.loads"
	reachable = "database.reachable"
	bucket    = "storage.bucket"
)

var (
	needsConfig   = []string{loads}
	needsDatabase = []string{loads, reachable}
	needsBucket   = []string{loads, bucket}
)

func ok(summary string) doctor.Result   { return doctor.Result{Status: doctor.OK, Summary: summary} }
func note(summary string) doctor.Result { return doctor.Result{Status: doctor.Note, Summary: summary} }
func skip(summary string) doctor.Result { return doctor.Result{Status: doctor.Skip, Summary: summary} }

func fail(summary, fix string, detail error) doctor.Result {
	r := doctor.Result{Status: doctor.Fail, Summary: summary, Fix: fix}
	if detail != nil {
		r.Detail = detail.Error()
	}
	return r
}

// count is "1 thing" or "n things", with the verb that agrees with it.
func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}
