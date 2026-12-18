package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/dropshelf/dropshelf/internal/client"
)

// dropshelf sources: the company data a drop may read, as the MCP server's list_sources,
// describe_source and run_query give it to an agent there. An agent building a page on live data
// finds the sources here, reads what one holds, tries a call, and declares it in
// _dropshelf/queries.yaml, rather than fetching the data itself and writing it into the page.

func init() {
	commands["sources"] = command{(*app).sources, "the company data a drop may read: sources [show|run] ..."}
}

const sourcesUsage = `dropshelf sources                                   the data sources you may read from a drop
dropshelf sources show <source>                     what a source holds: an MCP server's tools, a database's tables
dropshelf sources show <source> <tool | table>      one tool's arguments or one table's columns, and a queries.yaml entry for it
dropshelf sources run <source> <tool> [--args JSON] call a tool once with your own connection
dropshelf sources run <source> --sql SELECT [--param name=value]...  run one SELECT, at most 100 rows`

func (a *app) sources(args []string) error {
	sub, rest := a.subcommand(args)
	switch sub {
	case "":
		return a.sourcesList(args)
	case "show":
		return a.sourcesShow(rest)
	case "run":
		return a.sourcesRun(rest)
	}
	return usage("unknown sources command %q:\n%s", sub, sourcesUsage)
}

// sourceList reads the sources the caller may use. Connectors off is a 404 the caller reads as
// such (exit 6).
func (a *app) sourceList(c *client.Client) ([]client.MemberSource, error) {
	var out struct {
		Sources []client.MemberSource `json:"sources"`
	}
	if err := c.Do(a.ctx, "GET", "/api/v1/connectors", nil, "", &out); err != nil {
		return nil, err
	}
	return out.Sources, nil
}

func (a *app) sourcesList(args []string) error {
	fs := a.flags("sources")
	if pos, err := parse(fs, args); err != nil {
		return err
	} else if len(pos) > 0 {
		return usage("sources takes no argument here:\n%s", sourcesUsage)
	}
	c, _, err := a.client()
	if err != nil {
		return err
	}
	srcs, err := a.sourceList(c)
	if err != nil {
		return err
	}
	out := map[string]any{"sources": srcs}
	if len(srcs) == 0 {
		return a.out(out, "No data sources you may read from a drop. An admin adds them on the dashboard's Connectors page.")
	}
	rows := make([][]string, 0, len(srcs))
	var connect []string
	for _, s := range srcs {
		rows = append(rows, []string{s.Name, sourceKind(s), sourceAccess(s), sourceReach(s)})
		if s.Kind != "sql" && !client.Val(s.Connected) {
			connect = append(connect, s.Name)
		}
	}
	var b strings.Builder
	b.WriteString(table([]string{"SOURCE", "KIND", "ACCESS", "A DROP MAY READ"}, rows))
	for _, s := range srcs {
		if slices.Contains(connect, s.Name) {
			b.WriteString("\nNot connected to " + s.Name + ": " + connectStep(s.Name, client.Val(s.Auth)))
		}
	}
	if len(connect) > 0 {
		b.WriteString("\n")
	}
	b.WriteString("\ndropshelf sources show <source> lists what one holds; a page reads it through a query in _dropshelf/queries.yaml.")
	return a.out(out, b.String())
}

func sourceKind(s client.MemberSource) string {
	if s.Kind == "sql" {
		return "database (" + s.Driver + ")"
	}
	return "MCP server"
}

// sourceAccess is whether the caller can use the source now, in words.
func sourceAccess(s client.MemberSource) string {
	if s.Kind == "sql" {
		if len(s.Grants) == 0 && !s.Scope.All && len(s.Scope.Scope) == 0 {
			return "no grant names you"
		}
		return "granted"
	}
	switch {
	case client.Val(s.Auth) == "none":
		return "open, no sign-in"
	case client.Val(s.Connected):
		return "connected"
	case client.Val(s.Auth) == "token":
		return "not connected, takes a token"
	}
	return "not connected, signs in in a browser"
}

// connectStep is how a member connects to a server, by how it signs them in: a token pasted in
// their own terminal, or a sign-in in the browser. Both also work on the dashboard's Connections
// page, which the command without --token opens.
func connectStep(source, auth string) string {
	if auth == "token" {
		return fmt.Sprintf("it takes a token the server issued you. Run dropshelf connections connect %s --token in your own terminal and paste it there, or dropshelf connections connect %s to paste it on the Connections page", source, source)
	}
	return fmt.Sprintf("it signs you in in a browser. Run dropshelf connections connect %s, which opens the sign-in and prints its link", source)
}

// sourceErrFor is sourceErr with the source's sign-in looked up when the refusal is about a
// connection, so the next step names the right one.
func (a *app) sourceErrFor(c *client.Client, name string, err error) error {
	auth := ""
	var p *client.Problem
	var code string
	if errors.As(err, &p) && p.Field("code", &code) && (code == "connect_required" || code == "reconnect_required") {
		if srcs, lerr := a.sourceList(c); lerr == nil {
			for _, s := range srcs {
				if s.Name == name {
					auth = client.Val(s.Auth)
				}
			}
		}
	}
	return sourceErr(name, err, auth)
}

// sourceReach is what a drop's query may read on the source: the tools it may call, or the tables
// the caller's scope admits.
func sourceReach(s client.MemberSource) string {
	if s.Kind == "sql" {
		if s.Scope.All {
			return "everything the source's role reads"
		}
		var parts []string
		for _, e := range s.Scope.Scope {
			p := e.Schema
			if e.Table != nil {
				p += "." + *e.Table
			}
			if e.Database != nil {
				p = *e.Database + "." + p
			}
			parts = append(parts, p)
		}
		if len(parts) == 0 {
			return "nothing"
		}
		return strings.Join(parts, ", ")
	}
	switch client.Val(s.Allow) {
	case "listed":
		return "tools " + strings.Join(s.Tools, ", ")
	case "all":
		return "every tool, writes included"
	}
	return "every read-only tool"
}

// sourceDetail is GET /api/v1/connectors/{name}: an MCP server's tools, or a database's tables.
type sourceDetail struct {
	Name      string                   `json:"name"`
	Kind      string                   `json:"kind,omitempty"`
	Driver    string                   `json:"driver"`
	Tools     []client.SourceTool      `json:"tools,omitempty"`
	Relations []client.CatalogRelation `json:"relations,omitempty"`
	// Blocked are the tools listed that a drop's query may not call. The route answers them only to
	// an admin, who sees every tool the server has; the source's allow rule refuses them.
	Blocked []string `json:"blocked,omitempty"`
	// Limits are the source's rules a query is held to, from the list.
	Limits *sourceLimits `json:"limits,omitempty"`
}

// sourceLimits are how long a source caches an answer and how many rows one may have.
type sourceLimits struct {
	CacheDefault string `json:"cacheDefault"`
	CacheMin     string `json:"cacheMin"`
	MaxRows      int    `json:"maxRows,omitempty"`
}

// limitsLine says the limits a query on the source is held to, or nothing when they are not known.
func (d sourceDetail) limitsLine() string {
	if d.Limits == nil || d.Limits.CacheDefault == "" {
		return ""
	}
	s := fmt.Sprintf("Answers are cached for %s unless a query's cache: says otherwise, and a query may ask for no less than %s.", d.Limits.CacheDefault, d.Limits.CacheMin)
	if !d.mcp() && d.Limits.MaxRows > 0 {
		s += fmt.Sprintf(" An answer has at most %d rows; a query answering more is refused, never cut.", d.Limits.MaxRows)
	}
	return s + "\n"
}

func (d sourceDetail) mcp() bool { return d.Kind != "" && d.Kind != "sql" }

func (d sourceDetail) blocked(tool string) bool { return slices.Contains(d.Blocked, tool) }

// callable is whether a drop's query may call t on s, as the server's allow rule decides it: every
// tool on allow all, the listed ones on listed, and on readonly those that say they only read. An
// allow left out is listed when the source names tools and readonly when it names none.
func callable(s client.MemberSource, t client.SourceTool) bool {
	allow := client.Val(s.Allow)
	if allow == "" {
		allow = "readonly"
		if len(s.Tools) > 0 {
			allow = "listed"
		}
	}
	switch allow {
	case "all":
		return true
	case "listed":
		return slices.Contains(s.Tools, t.Name)
	}
	return t.ReadOnly
}

func (a *app) sourcesShow(args []string) error {
	fs := a.flags("sources show")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || len(pos) > 2 {
		return usage("name a source, and optionally one of its tools or tables:\n%s", sourcesUsage)
	}
	c, _, err := a.client()
	if err != nil {
		return err
	}
	name := pos[0]
	var d sourceDetail
	if err := c.Do(a.ctx, "GET", "/api/v1/connectors/"+url.PathEscape(name), nil, "", &d); err != nil {
		return a.sourceErrFor(c, name, err)
	}
	// The source's allow rule and limits are on the list, not on what it holds. Without the list every
	// tool is taken as callable, which is what a member's answer holds anyway, and no limits are said.
	if srcs, err := a.sourceList(c); err == nil {
		for _, s := range srcs {
			if s.Name != d.Name {
				continue
			}
			d.Limits = &sourceLimits{CacheDefault: s.CacheDefault, CacheMin: s.CacheMin, MaxRows: s.MaxRows}
			if d.mcp() {
				for _, t := range d.Tools {
					if !callable(s, t) {
						d.Blocked = append(d.Blocked, t.Name)
					}
				}
			}
		}
	}
	if len(pos) == 2 {
		if d.mcp() {
			return a.showTool(d, pos[1])
		}
		return a.showTable(d, pos[1])
	}
	if d.mcp() {
		return a.out(d, toolsText(d))
	}
	return a.out(d, tablesText(d))
}

func toolsText(d sourceDetail) string {
	var b strings.Builder
	switch len(d.Tools) {
	case 0:
		fmt.Fprintf(&b, "%s is an MCP server with no tool a drop may call.\n", d.Name)
		return b.String()
	case 1:
		fmt.Fprintf(&b, "%s is an MCP server. 1 tool, read with your own connection:\n", d.Name)
	default:
		fmt.Fprintf(&b, "%s is an MCP server. %d tools, read with your own connection:\n", d.Name, len(d.Tools))
	}
	for _, t := range d.Tools {
		fmt.Fprintf(&b, "\n%s", t.Name)
		switch {
		case d.blocked(t.Name):
			b.WriteString("  (a drop may not call it)")
		case t.Writes:
			b.WriteString("  (writes)")
		}
		b.WriteString("\n")
		if desc := firstLine(t.Description); desc != "" {
			fmt.Fprintf(&b, "  %s\n", desc)
		}
		fmt.Fprintf(&b, "  args: %s\n", argsSummary(t.InputSchema))
	}
	if len(d.Blocked) > 0 {
		b.WriteString("\nYou see the tools a drop may not call because you are an admin: the source's allow rule refuses them, and the Connectors page changes it.\n")
	}
	if l := d.limitsLine(); l != "" {
		b.WriteString("\n" + l)
	}
	fmt.Fprintf(&b, "\ndropshelf sources show %s <tool> prints a tool's full arguments and a queries.yaml entry for it.\n", d.Name)
	fmt.Fprintf(&b, "dropshelf sources run %s <tool> --args '{...}' calls it once, to see what it answers.", d.Name)
	return b.String()
}

func tablesText(d sourceDetail) string {
	var b strings.Builder
	if len(d.Relations) == 0 {
		fmt.Fprintf(&b, "%s is a %s database with no table or view your grants admit.", d.Name, d.Driver)
		return b.String()
	}
	fmt.Fprintf(&b, "%s is a %s database. The tables and views your grants admit:\n\n", d.Name, d.Driver)
	rows := make([][]string, 0, len(d.Relations))
	for _, r := range d.Relations {
		what := "table"
		if r.View {
			what = "view"
		}
		cols := make([]string, 0, len(r.Columns))
		for _, col := range r.Columns {
			cols = append(cols, col.Name+" "+col.Type)
		}
		rows = append(rows, []string{relationName(r), what, strings.Join(cols, ", ")})
	}
	b.WriteString(table([]string{"NAME", "KIND", "COLUMNS"}, rows))
	if l := d.limitsLine(); l != "" {
		b.WriteString("\n" + l)
	}
	fmt.Fprintf(&b, "\ndropshelf sources show %s <table> prints a queries.yaml entry for one.\n", d.Name)
	fmt.Fprintf(&b, "dropshelf sources run %s --sql 'SELECT ...' tries a statement.", d.Name)
	return b.String()
}

func relationName(r client.CatalogRelation) string {
	n := r.Schema + "." + r.Name
	if r.Database != nil && *r.Database != "" {
		n = *r.Database + "." + n
	}
	return n
}

func (a *app) showTool(d sourceDetail, name string) error {
	var tool *client.SourceTool
	for i := range d.Tools {
		if d.Tools[i].Name == name {
			tool = &d.Tools[i]
		}
	}
	if tool == nil {
		names := make([]string, 0, len(d.Tools))
		for _, t := range d.Tools {
			names = append(names, t.Name)
		}
		return detailed(failure("%s has no tool %s that a drop may call; it has: %s", d.Name, name, strings.Join(names, ", ")),
			map[string]any{"source": d.Name, "tools": names})
	}
	if d.blocked(tool.Name) {
		// No entry: a query that calls it is blocked for every visitor.
		return detailed(failure("%s does not let a drop call %s, so a query that calls it is blocked. An admin decides which tools a drop may call, on the dashboard's Connectors page", d.Name, tool.Name),
			map[string]any{"source": d.Name, "tool": tool.Name, "blocked": true})
	}
	entry := toolEntry(d.Name, *tool)
	var b strings.Builder
	b.WriteString(tool.Name)
	if tool.Writes {
		b.WriteString("  (writes: it changes data on the server)")
	}
	b.WriteString("\n")
	if tool.Description != "" {
		fmt.Fprintf(&b, "\n%s\n", strings.TrimSpace(tool.Description))
	}
	b.WriteString("\nArguments:\n")
	if lines := argLines(tool.InputSchema); len(lines) > 0 {
		for _, l := range lines {
			b.WriteString("  " + l + "\n")
		}
	} else {
		b.WriteString("  none\n")
	}
	if l := d.limitsLine(); l != "" {
		b.WriteString("\n" + l)
	}
	b.WriteString("\nIn _dropshelf/queries.yaml (replace the example values; a value a visitor picks is a {{param}} under params):\n\n")
	b.WriteString(entry)
	js := pageCall(d.Name, queryName(tool.Name), toolParams, "res.result is what the tool returned; res.fetchedAt says when it was read.")
	b.WriteString("\nIn the page:\n\n" + indent(js, "  ") + "\n")
	fmt.Fprintf(&b, "\nTry it first: dropshelf sources run %s %s --args %s", shellQuote(d.Name), shellQuote(tool.Name), shellQuote(exampleArgsJSON(tool.InputSchema)))
	return a.out(map[string]any{"source": d.Name, "tool": tool, "queriesYAML": entry, "pageJS": js}, b.String())
}

func (a *app) showTable(d sourceDetail, name string) error {
	var rel *client.CatalogRelation
	for i := range d.Relations {
		r := &d.Relations[i]
		if relationName(*r) == name || r.Schema+"."+r.Name == name || r.Name == name {
			if rel != nil && relationName(*rel) != relationName(*r) {
				return usage("%s names more than one table on %s: give it as schema.table", name, d.Name)
			}
			rel = r
		}
	}
	if rel == nil {
		return failure("%s has no table or view %s that your grants admit: dropshelf sources show %s lists them", d.Name, name, d.Name)
	}
	selectList, from := selectSQL(d.Driver, *rel)
	// No LIMIT: one would cut the answer short with nothing on the page to say so. A query that
	// answers more rows than the source allows is refused instead, so the comment says to bound it
	// with a WHERE on parameters a visitor picks.
	entry := fmt.Sprintf("queries:\n  %s:\n    source: %s\n"+
		"    # Every row of the table. Bound it with a WHERE on params, such as a date range\n"+
		"    # (dropshelf guide platform, Read company data): an answer over the source's row limit is refused.\n"+
		"    sql: |\n      SELECT %s\n      FROM %s\n",
		queryName(rel.Name), yamlKey(d.Name), selectList, from)
	var b strings.Builder
	fmt.Fprintf(&b, "%s on %s\n\n", relationName(*rel), d.Name)
	rows := make([][]string, 0, len(rel.Columns))
	for _, col := range rel.Columns {
		rows = append(rows, []string{col.Name, col.Type})
	}
	b.WriteString(table([]string{"COLUMN", "TYPE"}, rows))
	if l := d.limitsLine(); l != "" {
		b.WriteString("\n" + l)
	}
	b.WriteString("\nIn _dropshelf/queries.yaml:\n\n")
	b.WriteString(entry)
	names := make([]string, 0, len(rel.Columns))
	for _, col := range rel.Columns {
		n := col.Name
		if d.Driver == "snowflake" {
			n = strings.ToLower(n) // the alias selectSQL gives it
		}
		names = append(names, n)
	}
	js := pageCall(d.Name, queryName(rel.Name), sqlParams, "res.objects() is the rows as objects: [{ "+strings.Join(names, ", ")+" }, ...]; res.fetchedAt says when it was read.")
	b.WriteString("\nIn the page:\n\n" + indent(js, "  ") + "\n")
	fmt.Fprintf(&b, "\nTry it first: dropshelf sources run %s --sql %s", shellQuote(d.Name), shellQuote("SELECT "+selectList+" FROM "+from+" LIMIT 10"))
	return a.out(map[string]any{"source": d.Name, "relation": rel, "queriesYAML": entry, "pageJS": js}, b.String())
}

// pageCall is the page's side of a query: the module that loads the platform's script and runs the
// query by its name, with what its answer holds and how a parameter reaches it.
func pageCall(source, query, params, answer string) string {
	s, _ := json.Marshal(source)
	q, _ := json.Marshal(query)
	return "<script type=\"module\">\n" +
		"  import dropshelf from '/_dropshelf/dropshelf.js'\n" +
		"  const res = await dropshelf.connect(" + string(s) + ").run(" + string(q) + ")\n" +
		"  // " + answer + "\n" +
		"  // " + params + "\n" +
		"</script>\n"
}

// How a visitor's choice reaches each kind of query. A tool's arguments are fixed in queries.yaml,
// so a value the page passes goes through a {{param}} there; a statement's :placeholders are params
// the page passes by name.
const (
	toolParams = "To let a visitor pick an argument, write it as \"{{team}}\" in args, declare team under params, and pass run(name, { team: 'web' })."
	sqlParams  = "To let a visitor pick a value, write :from in the SQL, declare from under params, and pass run(name, { from: '2026-11-01' })."
)

// quoteIdent is a name as SQL reads it back exactly, case and spaces kept: in double quotes, a
// double quote in it doubled. Postgres and Snowflake both read a quoted name so, and a reserved
// word such as order is a plain name inside the quotes.
func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// selectSQL is a relation's select list and FROM target, every name quoted. Snowflake answers a
// column under its stored name, upper case for one made unquoted, so each such column is aliased to
// its lower-case name, the name the page reads (platform guide, "Read company data").
func selectSQL(driver string, r client.CatalogRelation) (selectList, from string) {
	cols := make([]string, 0, len(r.Columns))
	for _, col := range r.Columns {
		q := quoteIdent(col.Name)
		if driver == "snowflake" && col.Name != strings.ToLower(col.Name) {
			q += " AS " + quoteIdent(strings.ToLower(col.Name))
		}
		cols = append(cols, q)
	}
	selectList = strings.Join(cols, ", ")
	if selectList == "" {
		selectList = "*"
	}
	from = quoteIdent(r.Schema) + "." + quoteIdent(r.Name)
	if r.Database != nil && *r.Database != "" {
		from = quoteIdent(*r.Database) + "." + from
	}
	return selectList, from
}

// shellQuote is s as one word for a POSIX shell, so a suggested command runs as printed whatever
// the names and values hold: in single quotes, a single quote in it closed, escaped and reopened.
func shellQuote(s string) string {
	if plainWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

var plainWord = regexp.MustCompile(`^[A-Za-z0-9_./:=@-]+$`)

func (a *app) sourcesRun(args []string) error {
	fs := a.flags("sources run")
	argsJSON := fs.String("args", "", "for an MCP server: the tool's arguments as a JSON object")
	sql := fs.String("sql", "", "for a database: one SELECT in the source's dialect")
	var params multi
	fs.Var(&params, "param", "for --sql: a :name placeholder's value, as name=value; repeat for each")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || len(pos) > 2 {
		return usage("name a source, then a tool or --sql:\n%s", sourcesUsage)
	}
	name := pos[0]
	body := map[string]any{}
	switch {
	case len(pos) == 2 && *sql != "":
		return usage("give a tool for an MCP server or --sql for a database, not both")
	case len(pos) == 2:
		if len(params) > 0 {
			return usage("--param is for --sql; a tool takes its arguments in --args, as a JSON object")
		}
		toolArgs := map[string]any{}
		if *argsJSON != "" {
			var v any
			if err := json.Unmarshal([]byte(*argsJSON), &v); err != nil {
				return usage("--args is a JSON object, such as '{\"status\": \"open\"}': %v", err)
			}
			m, isObject := v.(map[string]any)
			if !isObject {
				return usage("--args is a JSON object, such as '{\"status\": \"open\"}', not %s", *argsJSON)
			}
			toolArgs = m
		}
		body["tool"], body["args"] = pos[1], toolArgs
	case *sql != "":
		if *argsJSON != "" {
			return usage("--args is for a tool; a statement takes --param name=value")
		}
		ps := map[string]string{}
		for _, p := range params {
			k, v, ok := strings.Cut(p, "=")
			if !ok || k == "" {
				return usage("--param is name=value, not %q", p)
			}
			ps[k] = v
		}
		body["sql"], body["params"] = *sql, ps
	default:
		return usage("name the tool to call, or give --sql for a database:\n%s", sourcesUsage)
	}
	c, _, err := a.client()
	if err != nil {
		return err
	}
	var ans client.QueryAnswer
	if err := c.JSON(a.ctx, "POST", "/api/v1/connectors/"+url.PathEscape(name)+"/run", body, &ans); err != nil {
		return a.sourceErrFor(c, name, err)
	}
	if _, isTool := body["tool"]; isTool {
		return a.out(ans, toolResultText(ans.Result))
	}
	return a.out(ans, rowsText(ans))
}

// toolResultText is a tool's answer as indented JSON, or its text when it is a string.
func toolResultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "The tool answered nothing."
	}
	var s string
	if t := bytes.TrimSpace(raw); len(t) > 0 && t[0] == '"' && json.Unmarshal(raw, &s) == nil {
		return s
	}
	// Indented as it was sent: decoding it would round a number wider than a float holds.
	var b bytes.Buffer
	if json.Indent(&b, raw, "", "  ") != nil {
		return string(raw)
	}
	return b.String()
}

func rowsText(ans client.QueryAnswer) string {
	header := make([]string, 0, len(ans.Columns))
	for _, col := range ans.Columns {
		header = append(header, col.Name)
	}
	rows := make([][]string, 0, len(ans.Rows))
	for _, r := range ans.Rows {
		cells := make([]string, 0, len(r))
		for _, cell := range r {
			var s string
			if json.Unmarshal(cell, &s) != nil {
				s = string(cell)
			}
			cells = append(cells, strings.ReplaceAll(s, "\n", " "))
		}
		rows = append(rows, cells)
	}
	noun := "rows"
	if len(rows) == 1 {
		noun = "row"
	}
	return table(header, rows) + fmt.Sprintf("%d %s", len(rows), noun)
}

// sourceErr says what to do about a refusal from a source route: connect, sign in again, or pick a
// source that exists. A 409 here is a connection, never a publish conflict, so it does not exit 4.
func sourceErr(name string, err error, auth string) error {
	var p *client.Problem
	if !errors.As(err, &p) {
		return err
	}
	var code string
	p.Field("code", &code)
	details := map[string]any{"code": code, "source": name}
	if auth != "" {
		details["auth"] = auth
	}
	switch {
	case code == "connect_required":
		// Its tools are read with the member's own connection, so nothing about them shows before it.
		msg := fmt.Sprintf("you are not connected to %s, so its tools cannot be listed or called yet", name)
		if auth != "" {
			msg += ": " + connectStep(name, auth) + ". Then try again"
		} else {
			msg += ": run dropshelf connections connect " + name + " (add --token for a server that takes a token), then try again"
		}
		return detailed(failure("%s", msg), details)
	case code == "reconnect_required":
		msg := fmt.Sprintf("%s no longer accepts your sign-in", name)
		if auth != "" {
			msg += ": " + connectStep(name, auth) + ". Then try again"
		} else {
			msg += ": run dropshelf connections connect " + name + " to sign in again, then try again"
		}
		return detailed(failure("%s", msg), details)
	case p.Status == http.StatusNotFound && !featureOff(p):
		return detailed(failure("no source %s that you may use: dropshelf sources lists them", name), map[string]any{"source": name})
	case p.Title == "Tool not allowed":
		return detailed(failure("%s. An admin decides which tools a drop may call, on the dashboard's Connectors page", strings.TrimSuffix(p.Detail, ".")),
			map[string]any{"source": name})
	}
	return err
}

// schema is the part of a tool's JSON Schema the CLI reads.
type schema struct {
	Type        any                `json:"type"`
	Description string             `json:"description"`
	Enum        []any              `json:"enum"`
	Default     any                `json:"default"`
	Properties  map[string]*schema `json:"properties"`
	Required    []string           `json:"required"`
	Items       *schema            `json:"items"`
}

func readSchema(raw json.RawMessage) *schema {
	var s schema
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return nil
	}
	return &s
}

// typeName is a schema's type in a word: "string", or "string or null" for a list of them.
func (s *schema) typeName() string {
	switch t := s.Type.(type) {
	case string:
		if t == "array" && s.Items != nil {
			if it := s.Items.typeName(); it != "" {
				return "array of " + it
			}
		}
		return t
	case []any:
		var parts []string
		for _, x := range t {
			if str, ok := x.(string); ok {
				parts = append(parts, str)
			}
		}
		return strings.Join(parts, " or ")
	}
	if len(s.Enum) > 0 {
		return "one of"
	}
	return ""
}

// propNames are a schema's properties, required ones first, each group in name order.
func (s *schema) propNames() []string {
	req := map[string]bool{}
	for _, r := range s.Required {
		req[r] = true
	}
	names := make([]string, 0, len(s.Properties))
	for n := range s.Properties {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		if req[names[i]] != req[names[j]] {
			return req[names[i]]
		}
		return names[i] < names[j]
	})
	return names
}

func (s *schema) required(name string) bool {
	for _, r := range s.Required {
		if r == name {
			return true
		}
	}
	return false
}

// argsSummary is a tool's arguments on one line: required ones by name, optional ones with a "?".
func argsSummary(raw json.RawMessage) string {
	s := readSchema(raw)
	if s == nil || len(s.Properties) == 0 {
		return "none"
	}
	var parts []string
	for _, n := range s.propNames() {
		p := s.Properties[n]
		label := n
		if !s.required(n) {
			label += "?"
		}
		if p != nil {
			if t := p.typeName(); t != "" {
				label += " " + t
			}
			if len(p.Enum) > 0 {
				label += " (" + enumWords(p.Enum) + ")"
			}
		}
		parts = append(parts, label)
	}
	return strings.Join(parts, ", ")
}

// argLines are a tool's arguments, one a line, with whether each is required and what it says.
func argLines(raw json.RawMessage) []string {
	s := readSchema(raw)
	if s == nil {
		return nil
	}
	var out []string
	for _, n := range s.propNames() {
		p := s.Properties[n]
		line := n
		if s.required(n) {
			line += " (required)"
		}
		if p != nil {
			if t := p.typeName(); t != "" {
				line += ": " + t
			}
			if len(p.Enum) > 0 {
				line += ", one of " + enumWords(p.Enum)
			}
			if p.Default != nil {
				if b, err := json.Marshal(p.Default); err == nil {
					line += ", default " + string(b)
				}
			}
			if d := firstLine(p.Description); d != "" {
				line += ". " + strings.TrimSuffix(d, ".") + "."
			}
		}
		out = append(out, line)
	}
	return out
}

func enumWords(vals []any) string {
	words := make([]string, 0, len(vals))
	for _, v := range vals {
		words = append(words, fmt.Sprint(v))
	}
	return strings.Join(words, "|")
}

// exampleValue is a value of a schema's type for an example: its default, its first allowed
// value, or an empty one of its type.
func exampleValue(p *schema) any {
	if p == nil {
		return ""
	}
	if p.Default != nil {
		return p.Default
	}
	if len(p.Enum) > 0 {
		return p.Enum[0]
	}
	t := p.typeName()
	t, _, _ = strings.Cut(t, " or ")
	switch {
	case t == "integer", t == "number":
		return 0
	case t == "boolean":
		return false
	case strings.HasPrefix(t, "array"):
		return []any{}
	case t == "object":
		return map[string]any{}
	}
	return ""
}

// exampleArgs are a tool's required arguments with example values, for a first try.
func exampleArgs(raw json.RawMessage) map[string]any {
	out := map[string]any{}
	s := readSchema(raw)
	if s == nil {
		return out
	}
	for _, n := range s.propNames() {
		if s.required(n) {
			out[n] = exampleValue(s.Properties[n])
		}
	}
	return out
}

func exampleArgsJSON(raw json.RawMessage) string {
	b, err := json.Marshal(exampleArgs(raw))
	if err != nil {
		return "{}"
	}
	return string(b)
}

var plainKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// yamlKey is a key as YAML reads it back: plain when it can be, else quoted. JSON's quoting is
// YAML's.
func yamlKey(k string) string {
	if plainKey.MatchString(k) {
		return k
	}
	b, _ := json.Marshal(k)
	return string(b)
}

// toolEntry is a queries.yaml entry that calls a tool: every argument with an example value, the
// optional ones commented out.
func toolEntry(source string, t client.SourceTool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "queries:\n  %s:\n    source: %s\n    tool: %s\n", queryName(t.Name), yamlKey(source), yamlKey(t.Name))
	s := readSchema(t.InputSchema)
	if s == nil || len(s.Properties) == 0 {
		return b.String()
	}
	// args is a block mapping with the optional arguments commented out under it, so uncommenting one
	// keeps it valid. With every line commented out it is null, which a queries file reads as no
	// arguments.
	b.WriteString("    args:\n")
	for _, n := range s.propNames() {
		v, _ := json.Marshal(exampleValue(s.Properties[n]))
		line := yamlKey(n) + ": " + string(v)
		if !s.required(n) {
			line = "# " + line + "   # optional"
		}
		b.WriteString("      " + line + "\n")
	}
	return b.String()
}

var notQueryChar = regexp.MustCompile(`[^a-z0-9_]+`)

// queryName is a name a queries file takes, made from a tool's or a table's: lower case, letters,
// digits and underscores, starting with a letter or digit, at most 64 characters.
func queryName(s string) string {
	n := strings.Trim(notQueryChar.ReplaceAllString(strings.ToLower(s), "_"), "_")
	if len(n) > 64 {
		n = strings.TrimRight(n[:64], "_")
	}
	if n == "" {
		return "data"
	}
	return n
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}

// sourcesHint is the line login, whoami and status end with when the instance has data sources the
// member may use, so an agent learns they exist without being told to look: how many, and which MCP
// servers still need the member to connect. It is empty, and v nil, when there are none, when
// connectors are off, or when the request fails; a hint never fails the command it rides on.
func (a *app) sourcesHint(c *client.Client) (line string, v map[string]any, srcs []client.MemberSource) {
	srcs, err := a.sourceList(c)
	if err != nil || len(srcs) == 0 {
		return "", nil, nil
	}
	unconnected := []string{}
	for _, s := range srcs {
		if s.Kind != "sql" && !client.Val(s.Connected) {
			unconnected = append(unconnected, s.Name)
		}
	}
	return hintLine(len(srcs), unconnected), map[string]any{"count": len(srcs), "notConnected": unconnected}, srcs
}

// hintLine is the hint's words for count sources, unconnected being the servers the member still
// has to connect to. The line rides on every whoami and status, so it stays short: one or two
// servers by name, so the next command needs no lookup, and more as a count. dropshelf sources
// names them all.
func hintLine(count int, unconnected []string) string {
	noun := "data sources"
	if count == 1 {
		noun = "data source"
	}
	line := fmt.Sprintf("%d %s a drop may read here", count, noun)
	switch n := len(unconnected); {
	case n == 1:
		line += fmt.Sprintf(", %s needs you to connect", unconnected[0])
	case n == 2:
		line += fmt.Sprintf(", %s and %s need you to connect", unconnected[0], unconnected[1])
	case n > 2:
		line += fmt.Sprintf(", %d need you to connect", n)
	}
	return line + ": dropshelf sources lists them."
}

// folderSources are the sources the folder's _dropshelf/queries.yaml calls, by name; nil when it
// has none or cannot be read, since a push reports a broken file better.
func folderSources(dir string) []string {
	b, err := os.ReadFile(filepath.Join(dir, "_dropshelf", "queries.yaml"))
	if err != nil {
		return nil
	}
	var f struct {
		Queries map[string]struct {
			Source string `yaml:"source"`
		} `yaml:"queries"`
	}
	if yaml.Unmarshal(b, &f) != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, q := range f.Queries {
		if q.Source != "" && !seen[q.Source] {
			seen[q.Source] = true
			out = append(out, q.Source)
		}
	}
	sort.Strings(out)
	return out
}

// unconnectedCalls are the MCP servers the folder's queries call that the member is not connected
// to: the page cannot show them that data, and sources run cannot try it.
func unconnectedCalls(dir string, srcs []client.MemberSource) []string {
	byName := map[string]client.MemberSource{}
	for _, s := range srcs {
		byName[s.Name] = s
	}
	var out []string
	for _, name := range folderSources(dir) {
		if s, ok := byName[name]; ok && s.Kind != "sql" && !client.Val(s.Connected) {
			out = append(out, name)
		}
	}
	return out
}
