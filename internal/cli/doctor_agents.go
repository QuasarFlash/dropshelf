package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/dropshelf/dropshelf/internal/doctor"
)

// The doctor's Agents group (doctor design section 10): for each agent found on this machine, the
// state of the CLI's skill and whether the agent's own user-level configuration names this
// instance's MCP address. Every file is read, never written, and no agent's own command runs.

// mcpRegistration is what an agent's configuration says about this instance's MCP server.
type mcpRegistration int

const (
	mcpAbsent     mcpRegistration = iota // the file is not there, or names no such server
	mcpRegistered                        // a server whose URL is the instance's MCP address
	mcpUnknown                           // the file is there but could not be read or understood
)

// maxAgentFile is the largest agent configuration the doctor reads.
const maxAgentFile = 1 << 20

// mcpConfig is the file an agent keeps its user-level MCP servers in.
func (a *app) mcpConfig(x agent) string {
	switch x.ID {
	case "claude-code":
		if d := a.env.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
			return filepath.Join(d, ".claude.json")
		}
		return filepath.Join(a.home(), ".claude.json")
	case "codex":
		if d := a.env.Getenv("CODEX_HOME"); d != "" {
			return filepath.Join(d, "config.toml")
		}
		return filepath.Join(a.home(), ".codex", "config.toml")
	case "cursor":
		return filepath.Join(a.home(), ".cursor", "mcp.json")
	case "opencode":
		if d := a.env.Getenv("XDG_CONFIG_HOME"); d != "" {
			return filepath.Join(d, "opencode", "opencode.json")
		}
		return filepath.Join(a.home(), ".config", "opencode", "opencode.json")
	}
	return ""
}

// mcpState says whether x's configuration names instance's MCP address, and the file it read.
func (a *app) mcpState(x agent, instance string) (mcpRegistration, string) {
	path := a.mcpConfig(x)
	if instance == "" {
		return mcpUnknown, path // no instance, so no address to look for
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return mcpAbsent, path
	}
	if err != nil {
		return mcpUnknown, path
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxAgentFile+1))
	if err != nil || len(b) > maxAgentFile {
		return mcpUnknown, path
	}
	var urls []string
	var ok bool
	switch x.ID {
	case "codex":
		urls, ok = codexMCPURLs(b)
	case "opencode":
		urls, ok = jsonMCPURLs(b, "mcp")
	default:
		urls, ok = jsonMCPURLs(b, "mcpServers")
	}
	if !ok {
		return mcpUnknown, path
	}
	want := normalInstance(instance + "/mcp")
	for _, raw := range urls {
		// Only a whole address counts: a scheme and a host, and no query, which would make it
		// another endpoint.
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			continue
		}
		if normalInstance(raw) == want {
			return mcpRegistered, path
		}
	}
	return mcpAbsent, path
}

// jsonMCPURLs are the url of each server in the map under key, and whether b could be read.
func jsonMCPURLs(b []byte, key string) ([]string, bool) {
	var top map[string]json.RawMessage
	if json.Unmarshal(b, &top) != nil {
		return nil, false
	}
	raw, ok := top[key]
	if !ok || string(raw) == "null" {
		return nil, true
	}
	var servers map[string]struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(raw, &servers) != nil {
		return nil, false
	}
	var out []string
	for _, s := range servers {
		if s.URL != "" {
			out = append(out, s.URL)
		}
	}
	return out, true
}

// codexMCPURLs are the url of each Codex MCP server, mcp_servers.<name>.url, and whether b could be
// read. A small scanner reads it rather than a TOML parser. It understands tables, dotted and quoted
// keys, inline tables on one line, and values that run over several lines in brackets, braces or
// triple quotes. Anything else is a file it cannot read.
func codexMCPURLs(b []byte) ([]string, bool) {
	var out []string
	var table []string
	depth := 0        // open brackets or braces of a value that runs over several lines
	inMultiline := "" // the triple quote a string that runs over several lines opened with
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64*1024), maxAgentFile+1)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if inMultiline != "" {
			if strings.Contains(line, inMultiline) {
				inMultiline = ""
			}
			continue
		}
		if depth > 0 {
			depth += bracketDepth(line)
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			var ok bool
			if table, ok = tableHeader(line); !ok {
				return nil, false
			}
			continue
		}
		rawKey, value, found := cutKey(line)
		if !found {
			return nil, false
		}
		key, ok := keyPath(rawKey)
		if !ok {
			return nil, false
		}
		for _, q := range []string{`"""`, `'''`} {
			if strings.HasPrefix(value, q) && !strings.Contains(value[len(q):], q) {
				inMultiline = q
			}
		}
		path := append(append([]string{}, table...), key...)
		if strings.HasPrefix(value, "[") || (strings.HasPrefix(value, "{") && !isServerPath(path)) {
			depth = bracketDepth(value)
			continue
		}
		if out, ok = serverURLs(path, value, out); !ok {
			return nil, false
		}
	}
	return out, sc.Err() == nil && depth <= 0 && inMultiline == ""
}

// tableHeader is the key path of a [table] or [[table]] line, which may end in a comment.
func tableHeader(line string) ([]string, bool) {
	open := 1
	if strings.HasPrefix(line, "[[") {
		open = 2
	}
	quote := rune(0)
	for i, r := range line[open:] {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
		case r == ']':
			end := open + i
			rest := line[end:]
			if !strings.HasPrefix(rest, strings.Repeat("]", open)) {
				return nil, false
			}
			rest = strings.TrimSpace(rest[open:])
			if rest != "" && !strings.HasPrefix(rest, "#") {
				return nil, false
			}
			return keyPath(line[open:end])
		}
	}
	return nil, false
}

// isServerPath says whether a value at path can hold a server's url: mcp_servers, one server
// under it, or that server's url.
func isServerPath(path []string) bool {
	return len(path) >= 1 && len(path) <= 3 && path[0] == "mcp_servers"
}

// serverURLs adds to out the server urls that value, set at path, holds: a quoted string at
// mcp_servers.<name>.url, or an inline table above it. It says false when such a value cannot be
// read.
func serverURLs(path []string, value string, out []string) ([]string, bool) {
	if !isServerPath(path) {
		return out, true
	}
	if strings.HasPrefix(value, "{") {
		entries, ok := inlineTable(value)
		if !ok {
			return nil, false
		}
		for _, e := range entries {
			if out, ok = serverURLs(append(append([]string{}, path...), e.key...), e.value, out); !ok {
				return nil, false
			}
		}
		return out, true
	}
	if len(path) != 3 || path[2] != "url" {
		return out, true
	}
	u, ok := quotedValue(value)
	if !ok {
		return nil, false
	}
	return append(out, u), true
}

type inlineEntry struct {
	key   []string
	value string
}

// inlineTable is the entries of an inline table on one line, such as { url = "x", env = { a = 1 } },
// followed by nothing but a comment.
func inlineTable(v string) ([]inlineEntry, bool) {
	var parts []string
	depth, quote, start, end := 0, rune(0), 1, -1
	for i, r := range v {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
		case r == '{' || r == '[':
			depth++
		case r == '}' || r == ']':
			depth--
			if depth == 0 {
				end = i
			}
		case r == ',' && depth == 1:
			parts = append(parts, v[start:i])
			start = i + 1
		}
		if end >= 0 {
			break
		}
	}
	if end < 0 {
		return nil, false
	}
	if rest := strings.TrimSpace(v[end+1:]); rest != "" && !strings.HasPrefix(rest, "#") {
		return nil, false
	}
	parts = append(parts, v[start:end])
	var out []inlineEntry
	for _, p := range parts {
		if strings.TrimSpace(p) == "" {
			continue
		}
		rawKey, value, found := cutKey(strings.TrimSpace(p))
		if !found {
			return nil, false
		}
		key, ok := keyPath(rawKey)
		if !ok {
			return nil, false
		}
		out = append(out, inlineEntry{key, value})
	}
	return out, true
}

// cutKey splits a key = value line at its first = outside quotes, trimming both sides.
func cutKey(line string) (key, value string, found bool) {
	quote := rune(0)
	for i, r := range line {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
		case r == '=':
			return strings.TrimSpace(line[:i]), strings.TrimSpace(line[i+1:]), true
		}
	}
	return "", "", false
}

// keyPath is a dotted key, such as mcp_servers."drop.shelf".url, as its parts without quotes.
func keyPath(s string) ([]string, bool) {
	var out []string
	for s = strings.TrimSpace(s); ; {
		var part string
		if s != "" && (s[0] == '"' || s[0] == '\'') {
			end := strings.IndexByte(s[1:], s[0])
			if end < 0 {
				return nil, false
			}
			part, s = s[1:end+1], strings.TrimSpace(s[end+2:])
		} else {
			end := strings.IndexByte(s, '.')
			if end < 0 {
				end = len(s)
			}
			part, s = strings.TrimSpace(s[:end]), strings.TrimSpace(s[end:])
			if part == "" || strings.ContainsAny(part, " \t\"'=#[]{}") {
				return nil, false
			}
		}
		out = append(out, part)
		if s == "" {
			return out, true
		}
		if s[0] != '.' {
			return nil, false
		}
		s = strings.TrimSpace(s[1:])
	}
}

// bracketDepth is the opening brackets and braces in s less the closing ones, outside quotes.
func bracketDepth(s string) int {
	n, quote := 0, rune(0)
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
		case r == '#':
			return n
		case r == '[' || r == '{':
			n++
		case r == ']' || r == '}':
			n--
		}
	}
	return n
}

// quotedValue is a TOML string on one line without its quotes, and whether v is one: a quoted
// string followed by nothing but a comment.
func quotedValue(v string) (string, bool) {
	if len(v) < 2 || (v[0] != '"' && v[0] != '\'') {
		return "", false
	}
	end := strings.IndexByte(v[1:], v[0])
	if end < 0 {
		return "", false
	}
	rest := strings.TrimSpace(v[end+2:])
	if rest != "" && !strings.HasPrefix(rest, "#") {
		return "", false
	}
	return v[1 : end+1], true
}

// tilde is p with the home folder written as ~.
func (a *app) tilde(p string) string {
	home := a.home()
	if home != "" && (p == home || strings.HasPrefix(p, home+string(filepath.Separator))) {
		return "~" + filepath.ToSlash(strings.TrimPrefix(p, home))
	}
	return p
}

// agentResult is the doctor's line for one agent.
func (a *app) agentResult(x agent, instance string) doctor.Result {
	folder := x.folder(a)
	skill, version := a.copyState(folder)
	mcp, config := a.mcpState(x, instance)
	detail := "skill: " + string(skill)
	if version != "" {
		detail += " (" + version + ")"
	}
	detail += " in " + a.tilde(filepath.Join(folder, skillName)) + "\nMCP server: "
	switch mcp {
	case mcpRegistered:
		detail += "registered"
	case mcpAbsent:
		detail += "not registered"
	default:
		detail += "could not tell"
	}
	detail += " in " + a.tilde(config)
	r := func(status doctor.Status, summary, fix string) doctor.Result {
		return doctor.Result{Status: status, Summary: x.Name + ": " + summary, Fix: fix, Detail: detail}
	}
	// A skill's state comes first; when the configuration could not be read either, it says so too.
	unread := func(res doctor.Result) doctor.Result {
		if mcp == mcpUnknown {
			res.Items = []string{"could not tell whether the MCP server is registered"}
		}
		return res
	}
	switch skill {
	case stateOlder:
		return unread(r(doctor.Warn, "skill is older than this CLI", "dropshelf skills upgrade"))
	case stateNewer:
		return unread(r(doctor.Note, "skill was written by a newer CLI", ""))
	case stateEdited:
		return unread(r(doctor.Note, "skill was edited since it was installed", ""))
	case stateNotOurs:
		return unread(r(doctor.Note, "a skill folder is there that this CLI did not write", ""))
	case stateCurrent:
		switch mcp {
		case mcpRegistered:
			return r(doctor.OK, "skill current, MCP server registered", "")
		case mcpAbsent:
			return r(doctor.Note, "MCP server not registered (not needed while the skill is installed)", "")
		}
		return r(doctor.Note, "skill current, could not tell whether the MCP server is registered", "")
	}
	switch mcp {
	case mcpRegistered:
		return r(doctor.OK, "MCP server registered", "")
	case mcpAbsent:
		return r(doctor.Warn, "neither the skill nor the MCP server is set up", "dropshelf skills install")
	}
	return r(doctor.Note, "no skill, and could not tell whether the MCP server is registered", "")
}

// agentChecks are one check per agent found, or one that says none was.
func (a *app) agentChecks() []doctor.Check[*doctorEnv] {
	found := a.foundAgents()
	if len(found) == 0 {
		return []doctor.Check[*doctorEnv]{{ID: "agents.none", Group: groupAgents, Run: func(_ context.Context, _ *doctorEnv) doctor.Result {
			return doctor.Result{Status: doctor.Note, Summary: "no coding agent found on this machine"}
		}}}
	}
	var out []doctor.Check[*doctorEnv]
	for _, x := range found {
		out = append(out, doctor.Check[*doctorEnv]{ID: "agents." + x.ID, Group: groupAgents, Run: func(_ context.Context, d *doctorEnv) doctor.Result {
			return a.agentResult(x, d.instance)
		}})
	}
	return out
}
