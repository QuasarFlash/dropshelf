package servercheck

import (
	"context"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/doctor"
)

func registerSignIn() {
	Register(doctor.Check[*Env]{ID: "signin.discovery", Group: "Sign-in", Needs: needsConfig, Run: checkDiscovery})
	Register(doctor.Check[*Env]{ID: "signin.none", Group: "Sign-in", Needs: needsConfig, Run: checkNoSignIn})
}

// checkDiscovery sets sign-in up the way the server does at start, which loads the identity
// provider's discovery document from the issuer and holds it to what sign-in needs.
func checkDiscovery(ctx context.Context, e *Env) doctor.Result {
	if e.Cfg.Auth.Provider != "oidc" {
		return skip("auth.provider is " + e.Cfg.Auth.Provider)
	}
	_, err := auth.NewOIDC(oidc.ClientContext(ctx, e.httpClient()), e.Cfg.Auth.OIDC, "")
	switch {
	case err == nil:
		return ok("discovery document loads from <issuer>")
	case strings.Contains(err.Error(), "did not match the issuer"):
		return fail("the discovery document from <issuer> names another issuer",
			"set auth.oidc.issuer to the issuer the document names", err)
	}
	return fail("discovery document does not load from <issuer>", "check auth.oidc.issuer, and that this host can reach it", err)
}

func checkNoSignIn(_ context.Context, e *Env) doctor.Result {
	if p := e.Cfg.Auth.Provider; p != "none" {
		return skip("auth.provider is " + p)
	}
	const summary = "no sign-in: every request is the local admin"
	if e.Cfg.IsDev() {
		return note(summary)
	}
	// An https address is one other people reach, and every one of them would be an admin.
	return doctor.Result{Status: doctor.Warn, Summary: summary, Fix: "set auth.provider to oidc"}
}
