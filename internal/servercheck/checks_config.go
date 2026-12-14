package servercheck

import (
	"context"
	"strings"

	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/doctor"
)

func registerConfig() {
	Register(doctor.Check[*Env]{ID: loads, Group: "Config", Gives: "a configuration that loads", Run: checkLoads})
	Register(doctor.Check[*Env]{ID: "config.storage_driver", Group: "Config", Needs: needsConfig, Run: checkStorageDriver})
	Register(doctor.Check[*Env]{ID: "config.public_base_url", Group: "Config", Needs: needsConfig, Run: checkPublicBaseURL})
	Register(doctor.Check[*Env]{ID: "config.admins", Group: "Config", Needs: needsConfig, Run: checkAdmins})
}

// checkLoads reports a configuration that did not load. The public lines name settings and kinds
// of problem only: a problem's own text can quote the value that is wrong, so it is detail.
func checkLoads(_ context.Context, e *Env) doctor.Result {
	err := e.ConfigErr
	if err == nil && e.Cfg != nil {
		return ok("loads, no problems")
	}
	if err == nil {
		return fail("no configuration was loaded", "", nil)
	}
	switch config.KindOf(err) {
	case config.ProblemValidation:
		keys := config.ProblemKeys(err)
		r := fail(count(len(keys), "setting is wrong", "settings are wrong"), "run with --full to see each message", err)
		r.Items = keys
		// A message quotes the value that is wrong, and with the configuration unloaded there is no
		// knowing which values are secrets: the messages are for this terminal only.
		r.Sensitive = true
		return r
	case config.ProblemUnsetEnv:
		return fail("the file refers to environment variables that are not set",
			"set them, or give each a default as ${NAME:-value}", err)
	case config.ProblemRenamed:
		r := fail("a setting was renamed", "use the new name", err)
		// The names come from dropshelf's own list of renamed keys, never from the file.
		if from, to, found := strings.Cut(strings.TrimPrefix(err.Error(), "config: "), " was renamed to "); found {
			r.Items = []string{from + " is now " + to}
		}
		return r
	case config.ProblemEnvValue:
		r := fail("an environment variable holds a value its setting cannot take", "run with --full to see which", err)
		r.Sensitive = true // the message quotes the value, which may be a secret
		return r
	case config.ProblemRead:
		return fail("the file cannot be read", "check --config, or DROPSHELF_CONFIG", err)
	default:
		r := fail("the file does not parse", "run with --full to see where", err)
		r.Sensitive = true // the parser quotes the line, and a misplaced value may be a secret
		return r
	}
}

func checkStorageDriver(_ context.Context, e *Env) doctor.Result {
	d := e.Cfg.Storage.Driver
	if _, k8s := e.lookup("KUBERNETES_SERVICE_HOST"); d == "fs" && k8s {
		return doctor.Result{Status: doctor.Warn, Summary: "storage.driver is fs: on Kubernetes, files are lost with the pod",
			Fix: "use s3, gcs or azure, or a persistent volume for storage.fs.root"}
	}
	return ok("storage.driver is " + d)
}

func checkPublicBaseURL(_ context.Context, e *Env) doctor.Result {
	if e.Cfg.IsDev() {
		return note("plain http: development mode")
	}
	return ok("https")
}

func checkAdmins(_ context.Context, e *Env) doctor.Result {
	a := e.Cfg.Auth.Admins
	switch {
	case e.Cfg.Auth.Provider != "oidc":
		return ok("every request is the local admin")
	case len(a.Emails) > 0:
		return ok(count(len(a.Emails), "admin is named", "admins are named"))
	case a.Claim.Name != "" && len(a.Claim.Values) == 0:
		// Sign-in grants admin only for a claim value it is told to accept.
		return doctor.Result{Status: doctor.Warn, Summary: "auth.admins.claim names no value, so it makes nobody an admin", Fix: "set auth.admins.claim.values"}
	case a.Claim.Name != "":
		return ok("admins come from a claim")
	}
	return doctor.Result{Status: doctor.Warn, Summary: "no admin is named", Fix: "set auth.admins.emails, or auth.admins.claim"}
}
