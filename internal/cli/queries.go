package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/client"
)

// dropshelf queries: the listed queries of the drops a member may open, as the MCP server's
// find_queries and ask_query give them to an agent there. A drop's owner lists a query in
// _dropshelf/queries.yaml; anyone who may open the drop can then find it and get the answer the
// drop's page gets, with no access to the source of their own for a database.

func init() {
	commands["queries"] = command{(*app).queries, "the listed queries you may ask: queries [find|ask] ..."}
}

const queriesUsage = `dropshelf queries                                    the queries a drop lists, and what each takes: -d SLUG, or the folder's link
dropshelf queries find <question>                    search the listed queries of every drop you may open; -d SLUG searches one drop
dropshelf queries ask <query> [--param name=value]... ask one of the drop's listed queries, and get the answer its page gets`

func (a *app) queries(args []string) error {
	sub, rest := a.subcommand(args)
	switch sub {
	case "":
		return a.queriesOfDrop(args)
	case "find":
		return a.queriesFind(rest)
	case "ask":
		return a.queriesAsk(rest)
	}
	return usage("unknown queries command %q:\n%s", sub, queriesUsage)
}

// listed reads the listed queries that match a question, a drop's, or both.
func (a *app) listed(c *client.Client, question, drop string) (client.ListedQueryMatches, error) {
	q := url.Values{}
	if question != "" {
		q.Set("question", question)
	}
	if drop != "" {
		q.Set("drop", drop)
	}
	var out client.ListedQueryMatches
	err := c.Do(a.ctx, "GET", "/api/v1/listed-queries?"+q.Encode(), nil, "", &out)
	if out.Matches == nil {
		out.Matches = []client.ListedQuery{}
	}
	return out, err
}

func (a *app) queriesFind(args []string) error {
	fs := a.flags("queries find")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	question := strings.TrimSpace(strings.Join(pos, " "))
	if question == "" {
		return usage("give a question in a few plain words:\n%s", queriesUsage)
	}
	c, _, err := a.client()
	if err != nil {
		return err
	}
	// Only a drop named with -d narrows the search: the folder's link does not.
	found, err := a.listed(c, question, a.drop)
	if err != nil {
		return err
	}
	if len(found.Matches) == 0 {
		return a.out(found, client.Val(found.Hint))
	}
	rows := make([][]string, 0, len(found.Matches))
	for _, m := range found.Matches {
		rows = append(rows, []string{m.Drop.Slug, m.Query, askNow(m), m.Description})
	}
	var b strings.Builder
	b.WriteString(table([]string{"DROP", "QUERY", "ASK NOW", "WHAT IT ANSWERS"}, rows))
	b.WriteString(a.connectLines(c, found.Matches))
	b.WriteString("\nAsk one:\n")
	for _, m := range found.Matches {
		b.WriteString("  " + askCommand(m) + "\n")
	}
	return a.out(found, b.String())
}

func (a *app) queriesOfDrop(args []string) error {
	fs := a.flags("queries")
	if pos, err := parse(fs, args); err != nil {
		return err
	} else if len(pos) > 0 {
		return usage("queries takes no argument here:\n%s", queriesUsage)
	}
	slug, _, _, err := a.target()
	if err != nil {
		var xe *exitError
		if errors.As(err, &xe) && xe.code == ExitUsage {
			return usage("name a drop with -d <slug>, or search every drop you may open with dropshelf queries find <question>")
		}
		return err
	}
	c, _, err := a.client()
	if err != nil {
		return err
	}
	found, err := a.listed(c, "", slug)
	if err != nil {
		return err
	}
	if len(found.Matches) == 0 {
		return a.out(found, client.Val(found.Hint)+"\ndropshelf queries find <question> searches every drop you may open.")
	}
	var b strings.Builder
	for i, m := range found.Matches {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(m.Query + "\n")
		b.WriteString("  " + m.Description + "\n")
		b.WriteString("  reads " + m.Source + " (" + listedKind(m) + "), " + askNow(m) + "\n")
		if len(m.Inputs) > 0 {
			takes := make([]string, 0, len(m.Inputs))
			for _, in := range m.Inputs {
				takes = append(takes, inputText(in))
			}
			b.WriteString("  takes " + strings.Join(takes, ", ") + "\n")
		}
		b.WriteString("  " + askCommand(m) + "\n")
	}
	b.WriteString(a.connectLines(c, found.Matches))
	return a.out(found, b.String())
}

func listedKind(m client.ListedQuery) string {
	if m.Kind == "sql" {
		return "database"
	}
	return "MCP server"
}

// askNow is a query's availability in words.
func askNow(m client.ListedQuery) string {
	switch m.Availability {
	case "connect_required":
		return "connect first"
	case "reconnect_required":
		return "sign in again first"
	}
	return "ready"
}

// inputText is one parameter as the listing names it: day (date), status (open|closed, default open).
func inputText(in client.ListedQueryInput) string {
	kind := in.Type
	if len(in.Values) > 0 {
		kind = strings.Join(in.Values, "|")
	}
	if in.Default != nil {
		kind += ", default " + *in.Default
	}
	return in.Name + " (" + kind + ")"
}

// askCommand is the command that asks a query, with a place for each parameter: one with a
// default is in brackets, since it may be left out.
func askCommand(m client.ListedQuery) string {
	cmd := "dropshelf queries ask " + m.Query + " -d " + m.Drop.Slug
	for _, in := range m.Inputs {
		value := "<" + in.Type + ">"
		if len(in.Values) > 0 {
			value = "<" + strings.Join(in.Values, "|") + ">"
		}
		p := "--param " + in.Name + "=" + value
		if in.Default != nil {
			p = "[" + p + "]"
		}
		cmd += " " + p
	}
	return cmd
}

// connectLines says how to connect to each server a match needs the member's own connection to,
// once per server.
func (a *app) connectLines(c *client.Client, matches []client.ListedQuery) string {
	need := map[string]string{}
	var names []string
	for _, m := range matches {
		if m.Availability == "ready" || m.Availability == "" {
			continue
		}
		if _, seen := need[m.Source]; !seen {
			names = append(names, m.Source)
		}
		need[m.Source] = m.Availability
	}
	if len(names) == 0 {
		return ""
	}
	auths := map[string]string{}
	if srcs, err := a.sourceList(c); err == nil {
		for _, s := range srcs {
			auths[s.Name] = client.Val(s.Auth)
		}
	}
	var b strings.Builder
	for _, name := range names {
		lead := "Not connected to " + name
		if need[name] == "reconnect_required" {
			lead = name + " no longer accepts your sign-in"
		}
		b.WriteString("\n" + lead + ": " + connectStep(name, auths[name]) + ".")
	}
	b.WriteString("\n")
	return b.String()
}

func (a *app) queriesAsk(args []string) error {
	fs := a.flags("queries ask")
	var params multi
	fs.Var(&params, "param", "a parameter's value, as name=value; repeat for each")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usage("name one query to ask:\n%s", queriesUsage)
	}
	name := pos[0]
	values := map[string]string{}
	for _, p := range params {
		k, v, ok := strings.Cut(p, "=")
		if !ok || k == "" {
			return usage("--param is name=value, not %q", p)
		}
		if _, twice := values[k]; twice {
			return usage("--param %s is given twice; a parameter takes one value", k)
		}
		values[k] = v
	}
	slug, _, _, err := a.target()
	if err != nil {
		return err
	}
	c, _, err := a.client()
	if err != nil {
		return err
	}
	var ans client.AskAnswer
	path := "/api/v1/drops/" + url.PathEscape(slug) + "/queries/" + url.PathEscape(name) + "/ask"
	if err := c.JSON(a.ctx, "POST", path, map[string]any{"params": values}, &ans); err != nil {
		return a.askErr(c, slug, name, err)
	}
	return a.out(ans, askText(ans))
}

// askErr says what to do about a refused ask, in the CLI's own commands. A 409 here is a
// connection, never a publish conflict, so it does not exit 4.
func (a *app) askErr(c *client.Client, slug, name string, err error) error {
	var p *client.Problem
	if !errors.As(err, &p) {
		return err
	}
	var code string
	p.Field("code", &code)
	switch {
	case code == "connect_required" || code == "reconnect_required":
		// The refusal does not name the source as a field; the drop's listing does.
		source, auth := "", ""
		if found, lerr := a.listed(c, "", slug); lerr == nil {
			for _, m := range found.Matches {
				if m.Query == name {
					source = m.Source
				}
			}
		}
		if source == "" {
			return detailed(failure("%s", strings.TrimSuffix(p.Detail, ".")), map[string]any{"code": code})
		}
		if srcs, serr := a.sourceList(c); serr == nil {
			for _, s := range srcs {
				if s.Name == source {
					auth = client.Val(s.Auth)
				}
			}
		}
		details := map[string]any{"code": code, "source": source}
		if auth != "" {
			details["auth"] = auth
		}
		lead := fmt.Sprintf("query %s runs with your own access to %s, and you are not connected to it", name, source)
		if code == "reconnect_required" {
			lead = fmt.Sprintf("query %s runs with your own access to %s, which no longer accepts your sign-in", name, source)
		}
		return detailed(failure("%s: %s. Then ask again", lead, connectStep(source, auth)), details)
	case p.Status == http.StatusNotFound && !featureOff(p):
		return detailed(failure("no listed query %s on %s, or no such drop that you may open: dropshelf queries find <question> searches what you may ask", name, slug),
			map[string]any{"drop": slug, "query": name})
	case code == "bad_parameter":
		return detailed(failure("%s: dropshelf queries -d %s shows what each query takes", strings.TrimSuffix(p.Detail, "."), slug), map[string]any{"code": code, "drop": slug, "query": name})
	}
	return err
}

// askText is an answer for a person: a statement's rows as a table and a call's answer as the tool
// gave it, then the writer's note, what was left out of a cut answer, and where it came from.
func askText(ans client.AskAnswer) string {
	var b strings.Builder
	var rows struct {
		Columns *[]client.QueryAnswerColumns `json:"columns"`
		Rows    *[][]json.RawMessage         `json:"rows"`
	}
	var keys map[string]json.RawMessage
	if json.Unmarshal(ans.Result, &keys) == nil && len(keys) == 2 && json.Unmarshal(ans.Result, &rows) == nil && rows.Columns != nil && rows.Rows != nil {
		b.WriteString(rowsText(client.QueryAnswer{Columns: *rows.Columns, Rows: *rows.Rows}))
	} else {
		b.WriteString(toolResultText(ans.Result))
	}
	b.WriteString("\n")
	if note := strings.TrimSpace(ans.Note); note != "" {
		b.WriteString("\nNote: " + note + "\n")
	}
	if !ans.Complete && len(ans.LeftOut) > 0 {
		units := make([]string, 0, len(ans.LeftOut))
		for unit := range ans.LeftOut {
			units = append(units, unit)
		}
		sort.Strings(units)
		parts := make([]string, 0, len(units))
		verb := "were"
		for _, unit := range units {
			n := ans.LeftOut[unit]
			if n == 1 {
				unit = strings.TrimSuffix(unit, "s")
				if len(units) == 1 {
					verb = "was"
				}
			}
			parts = append(parts, fmt.Sprintf("%d %s", n, unit))
		}
		b.WriteString("\nCut: " + strings.Join(parts, " and ") + " " + verb + " left out. Ask with narrower parameters to get the rest.\n")
	}
	from := fmt.Sprintf("\nFrom %s, version %d", ans.Drop.Slug, ans.Drop.Version)
	if !ans.FetchedAt.IsZero() {
		from += ", read " + ans.FetchedAt.UTC().Format(time.RFC3339)
	}
	b.WriteString(from)
	return b.String()
}
