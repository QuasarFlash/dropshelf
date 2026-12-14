package servercheck

import (
	"context"
	"fmt"
	"strings"

	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/doctor"
)

func registerConnectors() {
	Register(doctor.Check[*Env]{ID: "connectors.sealed", Group: "Connectors", Needs: needsDatabase, Run: checkSealed})
	Register(doctor.Check[*Env]{ID: "connectors.env", Group: "Connectors", Needs: needsDatabase, Run: checkEnvCredentials})
}

// checkSealed opens every sealed credential, of a source and of a member's connection, with the
// configured secrets. It counts and never names: a source's name is the admin's word for a system
// of the customer's, so names go to detail.
func checkSealed(ctx context.Context, e *Env) doctor.Result {
	if !e.Cfg.Connectors.Enabled {
		return skip("connectors are off")
	}
	sealer, err := connector.NewSealer(e.Cfg.Connectors.Secrets)
	if err != nil {
		return fail("connectors.secrets cannot seal or open anything", "set connectors.secrets", err)
	}
	repo := e.Store.Connectors()
	sources, err := repo.ListSources(ctx)
	if err != nil {
		return fail("the sources could not be read", "", err)
	}
	conns, err := repo.AllConnections(ctx)
	if err != nil {
		return fail("the connections could not be read", "", err)
	}
	names := map[string]string{}
	total := 0
	var bad []string
	for _, s := range sources {
		names[s.ID] = s.Name
		if s.SecretSealed == nil {
			continue
		}
		total++
		if _, err := sealer.Open(s.SecretSealed); err != nil {
			bad = append(bad, "source "+s.Name)
		}
	}
	for _, c := range conns {
		if c.SecretSealed == nil {
			continue
		}
		total++
		if _, err := sealer.Open(c.SecretSealed); err != nil {
			bad = append(bad, "a member's connection to "+names[c.SourceID])
		}
	}
	switch {
	case len(bad) > 0:
		// connectors reseal stops at the first credential that does not open, so it is not the
		// whole fix on its own.
		return doctor.Result{Status: doctor.Fail,
			Summary: fmt.Sprintf("%d of %d sealed credentials cannot be opened with the current secrets", len(bad), total),
			Fix:     "put the retired secret back in connectors.secrets and run\ndropshelf-server connectors reseal, or enter the credential again",
			Detail:  strings.Join(bad, "\n")}
	case total == 0:
		return ok("no sealed credentials")
	}
	return ok(count(total, "sealed credential opens", "sealed credentials open"))
}

// checkEnvCredentials checks that each source whose credential is an environment variable can read
// it here. It says whether the variable is set and never what it holds.
func checkEnvCredentials(ctx context.Context, e *Env) doctor.Result {
	if !e.Cfg.Connectors.Enabled {
		return skip("connectors are off")
	}
	sources, err := e.Store.Connectors().ListSources(ctx)
	if err != nil {
		return fail("the sources could not be read", "", err)
	}
	getenv := func(k string) string { v, _ := e.lookup(k); return v }
	n := 0
	var bad []string
	for i := range sources {
		s := &sources[i]
		if s.SecretRef == "" {
			continue
		}
		n++
		if _, err := connector.ResolveSecret(s, nil, getenv); err != nil {
			bad = append(bad, "source "+s.Name+": "+err.Error())
		}
	}
	switch {
	case len(bad) > 0:
		return doctor.Result{Status: doctor.Fail,
			Summary: count(len(bad), "source names an environment variable that is not set", "sources name an environment variable that is not set"),
			Fix:     "set each variable in the server's environment, or enter the credential again",
			Detail:  strings.Join(bad, "\n")}
	case n == 0:
		return ok("no source names an environment variable")
	}
	return ok(count(n, "environment credential is set", "environment credentials are set"))
}
