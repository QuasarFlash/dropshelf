package servercheck

import (
	"context"
	"fmt"
	"time"

	"github.com/dropshelf/dropshelf/internal/doctor"
)

func registerDatabase() {
	Register(doctor.Check[*Env]{ID: reachable, Group: "Database", Gives: "the database", Needs: needsConfig, Run: checkReachable})
	Register(doctor.Check[*Env]{ID: "database.schema", Group: "Database", Needs: needsDatabase, Run: checkSchema})
}

func registerClock() {
	Register(doctor.Check[*Env]{ID: "clock.database", Group: "Clock", Needs: needsDatabase, Run: checkClock})
}

func checkReachable(ctx context.Context, e *Env) doctor.Result {
	const fix = "check database.url and that this host reaches the database; --full shows the error"
	if e.Store == nil {
		return fail("no answer", fix, e.StoreErr)
	}
	info, err := e.Store.ServerInfo(ctx)
	if err != nil {
		return fail("no answer", fix, err)
	}
	e.dbInfo.Store(&info)
	return ok("reachable")
}

func checkSchema(ctx context.Context, e *Env) doctor.Result {
	applied, known, err := e.Store.SchemaVersion(ctx)
	if err != nil {
		return fail("the schema could not be read", "", err)
	}
	detail := fmt.Sprintf("applied %d, this binary knows %d", applied, known)
	r := doctor.Result{Detail: detail}
	switch {
	case applied == 0:
		r.Status, r.Summary = doctor.Fail, "no dropshelf tables"
	case applied < known:
		r.Status, r.Summary = doctor.Fail, "schema is behind this binary"
	case applied > known:
		// A replica one release behind runs against the newer schema: that is how upgrades roll.
		r.Status, r.Summary = doctor.Note, "schema is newer than this binary"
		return r
	default:
		r.Status, r.Summary = doctor.OK, "schema is current"
		return r
	}
	r.Fix = "dropshelf-server migrate"
	if e.ConfigPath != "" {
		r.Detail += "; run dropshelf-server migrate --config " + e.ConfigPath
	}
	return r
}

func checkClock(ctx context.Context, e *Env) doctor.Result {
	info, err := e.Store.ServerInfo(ctx)
	if err != nil {
		return fail("the database's clock could not be read", "", err)
	}
	skew := e.now().Sub(info.Now)
	if skew < 0 {
		skew = -skew
	}
	secs := int(skew.Round(time.Second) / time.Second)
	fix := "fix the clock on this host or on the database"
	switch {
	case skew > 60*time.Second:
		return doctor.Result{Status: doctor.Fail, Summary: fmt.Sprintf("%ds from the database", secs), Fix: fix}
	case skew > 10*time.Second:
		return doctor.Result{Status: doctor.Warn, Summary: fmt.Sprintf("%ds from the database", secs), Fix: fix}
	}
	return ok(fmt.Sprintf("within %ds of the database", max(secs, 1)))
}
