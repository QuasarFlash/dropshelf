// Package doctor runs checks and reports what they found. It holds no check itself: each program
// that diagnoses something registers its own checks and runs them here, so that every doctor
// behaves and prints the same way.
package doctor

import (
	"context"
	"fmt"
	"time"
)

// Status is how a check ended.
type Status string

const (
	OK   Status = "ok"
	Warn Status = "warn"
	Fail Status = "fail"
	Note Status = "note" // something worth saying that is not a problem
	Skip Status = "skip" // not run, because a check it needs did not pass
)

// Result is what one check found.
//
// Summary, Items and Fix are public: they are printed by default, and people paste that output into
// public issues. They never hold a hostname, an address, a path outside the install, an email
// address, a drop's name or a secret; the placeholders <issuer>, <base domain>, <instance> and
// <bucket> stand in. Detail is private, shown only on request, and never holds a secret either.
type Result struct {
	Status  Status
	Summary string
	Items   []string // one line each under the summary
	Fix     string   // may hold a line break
	Detail  string
	// Sensitive says Detail may quote a value from a file the check could not understand, which
	// may be a secret. Such detail is printed only in text output with full, never in JSON.
	Sensitive bool
}

// Check is one thing a doctor checks. E is what the checks of one doctor share: the configuration,
// the database and so on.
type Check[E any] struct {
	// ID is stable: scripts and issue readers refer to it, so renaming one is a breaking change.
	ID    string
	Group string
	// Gives is what this check establishes, as a check that needs it says it when it is skipped:
	// "the database" prints "needs the database". Empty prints the id.
	Gives string
	// Needs are the ids of checks this one is skipped without: each must end ok, warn or note.
	Needs []string
	// Run must return once ctx is done. Run does not wait for a check that overstays: the next check
	// starts and the check is abandoned, still running, so what E holds must be safe to use from
	// more than one goroutine.
	Run func(ctx context.Context, env E) Result
}

// Options bound a run.
type Options struct {
	CheckTimeout time.Duration // 5s when zero
	RunTimeout   time.Duration // 30s when zero
	// Start is when the run's time began, for a caller whose setup is part of the run; now when
	// zero.
	Start time.Time
}

// Outcome is a check's result with the check's id and group.
type Outcome struct {
	ID    string
	Group string
	Result
}

// Run runs every check, in the order given, which is also the order a check's needs must come
// in. Nothing stops at a failure. A check that panics, returns no status or takes longer than its
// time fails; once the whole run is out of time the checks not yet run fail too.
func Run[E any](ctx context.Context, checks []Check[E], env E, o Options) []Outcome {
	if o.CheckTimeout <= 0 {
		o.CheckTimeout = 5 * time.Second
	}
	if o.RunTimeout <= 0 {
		o.RunTimeout = 30 * time.Second
	}
	if o.Start.IsZero() {
		o.Start = time.Now()
	}
	runCtx, cancel := context.WithDeadline(ctx, o.Start.Add(o.RunTimeout))
	defer cancel()

	known := make(map[string]Check[E], len(checks))
	for _, c := range checks {
		known[c.ID] = c
	}
	status := make(map[string]Status, len(checks))
	out := make([]Outcome, 0, len(checks))
	for _, c := range checks {
		r := runOne(ctx, runCtx, c, env, known, status, o)
		status[c.ID] = r.Status
		out = append(out, Outcome{ID: c.ID, Group: c.Group, Result: r})
	}
	return out
}

func runOne[E any](ctx context.Context, runCtx context.Context, c Check[E], env E, known map[string]Check[E], status map[string]Status, o Options) Result {
	for _, n := range c.Needs {
		if _, ok := known[n]; !ok {
			return Result{Status: Fail, Summary: "needs unknown check " + n}
		}
	}
	if r, over := stopped(ctx, runCtx, o); over {
		return r
	}
	for _, n := range c.Needs {
		switch status[n] {
		case OK, Warn, Note:
		default:
			what := known[n].Gives
			if what == "" {
				what = n
			}
			return Result{Status: Skip, Summary: "needs " + what}
		}
	}
	checkCtx, cancel := context.WithTimeout(runCtx, o.CheckTimeout)
	defer cancel()
	done := make(chan Result, 1) // buffered: a check that overstays still finishes into it
	go func() {
		defer func() {
			if p := recover(); p != nil {
				// A panic's value is whatever the code had to hand, which may be a secret.
				done <- Result{Status: Fail, Summary: "the check crashed", Detail: fmt.Sprint(p), Sensitive: true}
			}
		}()
		done <- c.Run(checkCtx, env)
	}()
	var r Result
	select {
	case r = <-done:
	case <-checkCtx.Done():
	}
	// A check that answered after its time ran out may have answered because it ran out, so its
	// answer is not taken, whichever case the select happened to pick.
	if checkCtx.Err() != nil {
		if r, over := stopped(ctx, runCtx, o); over {
			return r
		}
		return Result{Status: Fail, Summary: "no answer in " + o.CheckTimeout.String()}
	}
	switch r.Status {
	case OK, Warn, Fail, Note, Skip:
		return r
	case "":
		return Result{Status: Fail, Summary: "the check returned no status"}
	default:
		return Result{Status: Fail, Summary: "the check returned an unknown status", Detail: string(r.Status)}
	}
}

// stopped answers the result of a check the run has no time left for, and whether that is so.
func stopped(ctx, runCtx context.Context, o Options) (Result, bool) {
	switch {
	case ctx.Err() != nil:
		return Result{Status: Fail, Summary: "not run: the run was stopped"}, true
	case runCtx.Err() != nil:
		return Result{Status: Fail, Summary: "no answer: the whole run is limited to " + o.RunTimeout.String()}, true
	}
	return Result{}, false
}
