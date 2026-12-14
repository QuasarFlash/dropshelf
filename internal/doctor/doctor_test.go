package doctor

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type env struct{ ran []string }

func check(id string, st Status, needs ...string) Check[*env] {
	return Check[*env]{ID: id, Group: "G", Needs: needs, Run: func(_ context.Context, e *env) Result {
		e.ran = append(e.ran, id)
		return Result{Status: st, Summary: id + " says " + string(st)}
	}}
}

func waiting(id string) Check[*env] {
	return Check[*env]{ID: id, Group: "G", Run: func(ctx context.Context, e *env) Result {
		<-ctx.Done()
		return Result{Status: OK, Summary: "should not be seen"}
	}}
}

func ids(out []Outcome) []string {
	var s []string
	for _, o := range out {
		s = append(s, o.ID)
	}
	return s
}

func TestRunRunsEveryCheckAfterAFailure(t *testing.T) {
	e := &env{}
	out := Run(context.Background(), []Check[*env]{check("a", Fail), check("b", OK), check("c", Warn)}, e, Options{})
	require.Equal(t, []string{"a", "b", "c"}, ids(out))
	require.Equal(t, []string{"a", "b", "c"}, e.ran)
	require.Equal(t, Fail, out[0].Status)
	require.Equal(t, OK, out[1].Status)
	require.Equal(t, Warn, out[2].Status)
	require.Equal(t, "G", out[0].Group)
}

func TestRunSkipsWhatNeedsAFailedCheck(t *testing.T) {
	e := &env{}
	out := Run(context.Background(), []Check[*env]{check("a", Fail), check("b", OK, "a"), check("c", OK, "b")}, e, Options{})
	require.Equal(t, []string{"a"}, e.ran)
	require.Equal(t, Skip, out[1].Status)
	require.Equal(t, "needs a", out[1].Summary)
	require.Equal(t, Skip, out[2].Status, "a check needing a skipped check is skipped too")
	require.Equal(t, "needs b", out[2].Summary)

	a := check("a", Fail)
	a.Gives = "the database"
	out = Run(context.Background(), []Check[*env]{a, check("b", OK, "a")}, &env{}, Options{})
	require.Equal(t, "needs the database", out[1].Summary)

	for _, st := range []Status{Warn, Note, OK} {
		e := &env{}
		out := Run(context.Background(), []Check[*env]{check("a", st), check("b", OK, "a")}, e, Options{})
		require.Equal(t, OK, out[1].Status, "a check after a %s runs", st)
		require.Equal(t, []string{"a", "b"}, e.ran)
	}
}

func TestRunNamesTheFirstNeedThatDidNotPass(t *testing.T) {
	out := Run(context.Background(), []Check[*env]{check("a", OK), check("b", Fail), check("c", OK, "a", "b")}, &env{}, Options{})
	require.Equal(t, "needs b", out[2].Summary)
}

func TestRunFailsACheckThatTimesOut(t *testing.T) {
	out := Run(context.Background(), []Check[*env]{waiting("slow"), check("next", OK)}, &env{}, Options{CheckTimeout: 20 * time.Millisecond})
	require.Equal(t, Fail, out[0].Status)
	require.Equal(t, "no answer in 20ms", out[0].Summary)
	require.Equal(t, OK, out[1].Status)
}

func TestRunFailsACheckThatIgnoresItsContext(t *testing.T) {
	stuck := Check[*env]{ID: "stuck", Group: "G", Run: func(context.Context, *env) Result {
		time.Sleep(time.Second)
		return Result{Status: OK}
	}}
	start := time.Now()
	out := Run(context.Background(), []Check[*env]{stuck}, &env{}, Options{CheckTimeout: 20 * time.Millisecond})
	require.Less(t, time.Since(start), 500*time.Millisecond)
	require.Equal(t, Fail, out[0].Status)
	require.Equal(t, "no answer in 20ms", out[0].Summary)
}

func TestRunStopsAtTheRunTimeout(t *testing.T) {
	start := time.Now()
	out := Run(context.Background(), []Check[*env]{waiting("a"), waiting("b"), waiting("c")}, &env{},
		Options{CheckTimeout: time.Second, RunTimeout: 30 * time.Millisecond})
	require.Less(t, time.Since(start), 200*time.Millisecond)
	require.Len(t, out, 3)
	for _, o := range out {
		require.Equal(t, Fail, o.Status, o.ID)
		require.Contains(t, o.Summary, "no answer")
	}
}

func TestRunCountsItsTimeFromStart(t *testing.T) {
	out := Run(context.Background(), []Check[*env]{waiting("a")}, &env{},
		Options{CheckTimeout: time.Second, RunTimeout: time.Second, Start: time.Now().Add(-time.Second)})
	require.Equal(t, Fail, out[0].Status)
	require.Equal(t, "no answer: the whole run is limited to 1s", out[0].Summary)
}

func TestRunSurvivesACheckThatPanics(t *testing.T) {
	boom := Check[*env]{ID: "boom", Group: "G", Run: func(context.Context, *env) Result { panic("kaboom") }}
	e := &env{}
	out := Run(context.Background(), []Check[*env]{boom, check("next", OK)}, e, Options{})
	require.Equal(t, Fail, out[0].Status)
	require.Equal(t, "the check crashed", out[0].Summary)
	require.Contains(t, out[0].Detail, "kaboom")
	require.Equal(t, OK, out[1].Status)
	require.Equal(t, []string{"next"}, e.ran)
}

func TestRunRefusesAnUnknownNeed(t *testing.T) {
	e := &env{}
	out := Run(context.Background(), []Check[*env]{check("a", OK, "x")}, e, Options{})
	require.Equal(t, Fail, out[0].Status)
	require.Equal(t, "needs unknown check x", out[0].Summary)
	require.Empty(t, e.ran)
}

func TestRunGivesAnEmptyStatusAFailure(t *testing.T) {
	blank := Check[*env]{ID: "blank", Group: "G", Run: func(context.Context, *env) Result { return Result{} }}
	out := Run(context.Background(), []Check[*env]{blank}, &env{}, Options{})
	require.Equal(t, Fail, out[0].Status)
}

func TestRunNeverTakesAResultGivenAfterTheTimeout(t *testing.T) {
	// The check sees its context end and answers ok at once: that answer is not a pass.
	for range 50 {
		out := Run(context.Background(), []Check[*env]{waiting("slow"), check("after", OK, "slow")}, &env{},
			Options{CheckTimeout: time.Millisecond})
		require.Equal(t, Fail, out[0].Status)
		require.Equal(t, Skip, out[1].Status)
	}
}

func TestRunMarksPanicDetailSensitive(t *testing.T) {
	boom := Check[*env]{ID: "boom", Group: "G", Run: func(context.Context, *env) Result { panic("postgres://u:mark-secret@h/db") }}
	r := NewReport(Header{}, Run(context.Background(), []Check[*env]{boom}, &env{}, Options{}), nil, nil)
	for _, full := range []bool{false, true} {
		var b bytes.Buffer
		require.NoError(t, r.WriteJSON(&b, full))
		require.NotContains(t, b.String(), "mark-secret")
	}
	require.NotContains(t, text(t, r, false), "mark-secret")
}

func TestRunFailsAnUnknownStatus(t *testing.T) {
	odd := Check[*env]{ID: "odd", Group: "G", Run: func(context.Context, *env) Result { return Result{Status: "FAIL", Summary: "x"} }}
	out := Run(context.Background(), []Check[*env]{odd}, &env{}, Options{})
	require.Equal(t, Fail, out[0].Status)
	require.Equal(t, "the check returned an unknown status", out[0].Summary)
}

func TestRunReportsAnUnknownNeedBeforeAFailedOne(t *testing.T) {
	out := Run(context.Background(), []Check[*env]{check("a", Fail), check("b", OK, "a", "x")}, &env{}, Options{})
	require.Equal(t, "needs unknown check x", out[1].Summary)
}

func TestRunFailsWhatTheRunHadNoTimeFor(t *testing.T) {
	out := Run(context.Background(), []Check[*env]{waiting("a"), check("b", OK, "a"), check("c", OK)}, &env{},
		Options{CheckTimeout: time.Second, RunTimeout: 20 * time.Millisecond})
	for _, o := range out {
		require.Equal(t, Fail, o.Status, o.ID)
		require.Contains(t, o.Summary, "no answer", o.ID)
	}
}

func TestRunSaysWhenItWasStopped(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out := Run(ctx, []Check[*env]{check("a", OK)}, &env{}, Options{})
	require.Equal(t, Fail, out[0].Status)
	require.Equal(t, "not run: the run was stopped", out[0].Summary)
}
