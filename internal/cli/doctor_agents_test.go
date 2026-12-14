package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/doctor"
)

// The doctor's Agents group: each agent's skill, and whether its own configuration names the
// instance's MCP address.

const doctorInstance = "https://drop.example.com"

// mcpFile is where each agent keeps its user-level MCP servers under home, and a file that names
// url as one of them.
func mcpFile(t *testing.T, id, home, url string) (string, string) {
	t.Helper()
	switch id {
	case "claude-code":
		return filepath.Join(home, ".claude.json"), `{"numStartups": 3, "mcpServers": {"dropshelf": {"type": "http", "url": "` + url + `"}}}`
	case "codex":
		return filepath.Join(home, ".codex", "config.toml"), "model = \"o9\"\n\n[mcp_servers.other]\ncommand = \"x\"\nargs = [\n  \"a\",\n  \"b\",\n]\n\n[mcp_servers.dropshelf]\nurl = \"" + url + "\"\n\n[mcp_servers.dropshelf.env]\nurl = \"https://not-this.example.com/mcp\"\n"
	case "cursor":
		return filepath.Join(home, ".cursor", "mcp.json"), `{"mcpServers": {"dropshelf": {"url": "` + url + `"}}}`
	case "opencode":
		return filepath.Join(home, ".config", "opencode", "opencode.json"), `{"$schema": "https://opencode.ai/config.json", "mcp": {"dropshelf": {"type": "remote", "url": "` + url + `"}}}`
	}
	t.Fatalf("no agent %s", id)
	return "", ""
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
}

func TestDoctorReadsEachAgentsMCPServers(t *testing.T) {
	for _, x := range agents {
		t.Run(x.ID, func(t *testing.T) {
			a, home := doctorAgentEnv(t)
			path, body := mcpFile(t, x.ID, home, doctorInstance+"/mcp/")
			state, where := a.mcpState(x, doctorInstance)
			require.Equal(t, mcpAbsent, state, "no file is not registered")
			require.Equal(t, path, where)

			writeFile(t, path, body)
			state, _ = a.mcpState(x, doctorInstance)
			require.Equal(t, mcpRegistered, state, "the trailing slash does not matter")

			state, _ = a.mcpState(x, "https://another.example.com")
			require.Equal(t, mcpAbsent, state, "another instance's address is not this one's")

			writeFile(t, path, "{ this is not [ valid\n")
			state, _ = a.mcpState(x, doctorInstance)
			require.Equal(t, mcpUnknown, state, "a file that cannot be read is could not tell")

			writeFile(t, path, body+strings.Repeat(" ", 1<<20))
			state, _ = a.mcpState(x, doctorInstance)
			require.Equal(t, mcpUnknown, state, "a file over 1 MiB is not read")
		})
	}
}

func TestDoctorReadsOnlyWellFormedCodexURLs(t *testing.T) {
	a, home := doctorAgentEnv(t)
	x, _ := agentByID("codex")
	path := filepath.Join(home, ".codex", "config.toml")
	for body, want := range map[string]mcpRegistration{
		"[mcp_servers.d]\nurl = \"" + doctorInstance + "/mcp\" # ours\n":   mcpRegistered,
		"[mcp_servers.d]\nurl = '" + doctorInstance + "/mcp'\n":            mcpRegistered,
		"[mcp_servers.d]\nurl = " + doctorInstance + "/mcp\n":              mcpUnknown,
		"[mcp_servers.d]\nurl = \"" + doctorInstance + "/mcp\" and more\n": mcpUnknown,
		"[mcp_servers.d]\nurl = \"" + doctorInstance + "/mcp\n":            mcpUnknown,
		"[mcp_servers.d]\nurl = \"drop.example.com/mcp\"\n":                mcpAbsent,
		"[mcp_servers.d]\nurl = \"" + doctorInstance + "/mcp?other=1\"\n":  mcpAbsent,
	} {
		writeFile(t, path, body)
		got, _ := a.mcpState(x, doctorInstance)
		require.Equal(t, want, got, body)
	}
}

func TestDoctorReadsCodexServersInEveryTOMLForm(t *testing.T) {
	a, home := doctorAgentEnv(t)
	x, _ := agentByID("codex")
	path := filepath.Join(home, ".codex", "config.toml")
	ours := doctorInstance + "/mcp"
	for body, want := range map[string]mcpRegistration{
		"[mcp_servers]\nd = { url = \"" + ours + "\" }\n":                          mcpRegistered,
		"[mcp_servers]\nd = { command = \"x, y\", url = '" + ours + "' } # ours\n": mcpRegistered,
		"[mcp_servers]\nd.url = \"" + ours + "\"\n":                                mcpRegistered,
		"mcp_servers.d.url = \"" + ours + "\"\n":                                   mcpRegistered,
		"mcp_servers . \"d.x\" . url = \"" + ours + "\"\n":                         mcpRegistered,
		"mcp_servers = { d = { url = \"" + ours + "\" } }\n":                       mcpRegistered,
		"[mcp_servers]\nd = { env = { url = \"" + ours + "\" } }\n":                mcpAbsent,
		"[mcp_servers.d]\nenv.url = \"" + ours + "\"\n":                            mcpAbsent,
		"[other]\nmcp_servers.d.url = \"" + ours + "\"\n":                          mcpAbsent,
		"[mcp_servers]\nd = { url = " + ours + " }\n":                              mcpUnknown,
		"[mcp_servers]\nd = { url = \"" + ours + "\"\n":                            mcpUnknown,
		"[mcp_servers]\nd = { url = \"" + ours + "\" } and more\n":                 mcpUnknown,
		"[mcp_servers.d] # see [docs]\nurl = \"" + ours + "\"\n":                   mcpRegistered,
		"[other]\nx = {\n  a = 1,\n}\n[mcp_servers.d]\nurl = \"" + ours + "\"\n":   mcpRegistered,
	} {
		writeFile(t, path, body)
		got, _ := a.mcpState(x, doctorInstance)
		require.Equal(t, want, got, body)
	}
}

func TestDoctorSaysCouldNotTellBesideASkillWarning(t *testing.T) {
	a, home := doctorAgentEnv(t)
	x, _ := agentByID("codex")
	old := []byte("---\nname: dropshelf-cli\ndescription: an older one\n---\nold\n")
	placeCopy(t, x.folder(a), old, "v0.1.0", old)
	writeFile(t, filepath.Join(home, ".codex", "config.toml"), "not = [toml\n")
	r := a.agentResult(x, doctorInstance)
	require.Equal(t, doctor.Warn, r.Status)
	require.Equal(t, []string{"could not tell whether the MCP server is registered"}, r.Items)
}

func TestDoctorFindsCodexAndOpenCodeWhereTheirVariablesSay(t *testing.T) {
	e, _, home := skillEnv(t)
	codexHome, xdg := filepath.Join(home, "codex-home"), filepath.Join(home, "xdg")
	e.vars["CODEX_HOME"], e.vars["XDG_CONFIG_HOME"] = codexHome, xdg
	a := &app{env: e.envFor()}
	writeFile(t, filepath.Join(codexHome, "config.toml"), "[mcp_servers.d]\nurl = '"+doctorInstance+"/mcp'\n")
	writeFile(t, filepath.Join(xdg, "opencode", "opencode.json"), `{"mcp": {"d": {"url": "`+doctorInstance+`/mcp"}}}`)
	for _, id := range []string{"codex", "opencode"} {
		x, _ := agentByID(id)
		state, _ := a.mcpState(x, doctorInstance)
		require.Equal(t, mcpRegistered, state, id)
	}
}

func TestDoctorAgentLines(t *testing.T) {
	old := []byte("---\nname: dropshelf-cli\ndescription: an older one\n---\nold\n")
	for _, c := range []struct {
		name     string
		agent    string
		skill    func(t *testing.T, a *app, folder string)
		mcp      bool
		status   doctor.Status
		summary  string
		fix      string
		contains string
	}{
		{name: "current and registered", agent: "claude-code", skill: current, mcp: true,
			status: doctor.OK, summary: "Claude Code: skill current, MCP server registered"},
		{name: "current, not registered", agent: "cursor", skill: current,
			status: doctor.Note, summary: "Cursor: MCP server not registered (not needed while the skill is installed)"},
		{name: "older", agent: "codex", skill: placed(old, "v0.1.0", old), mcp: true,
			status: doctor.Warn, summary: "Codex: skill is older than this CLI", fix: "dropshelf skills upgrade"},
		{name: "newer", agent: "codex", skill: placed(old, "v99.0.0", old),
			status: doctor.Note, summary: "Codex: skill was written by a newer CLI"},
		{name: "edited", agent: "codex", skill: placed([]byte("mine now"), "v0.1.0", old),
			status: doctor.Note, summary: "Codex: skill was edited since it was installed"},
		{name: "not ours", agent: "codex", skill: placed(old, "", nil),
			status: doctor.Note, summary: "Codex: a skill folder is there that this CLI did not write"},
		{name: "MCP only", agent: "opencode", mcp: true,
			status: doctor.OK, summary: "OpenCode: MCP server registered"},
		{name: "neither", agent: "opencode",
			status: doctor.Warn, summary: "OpenCode: neither the skill nor the MCP server is set up", fix: "dropshelf skills install"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, home := doctorAgentEnv(t)
			x, _ := agentByID(c.agent)
			if c.skill != nil {
				c.skill(t, a, x.folder(a))
			}
			if c.mcp {
				path, body := mcpFileOf(t, x.ID, home)
				writeFile(t, path, body)
			}
			r := a.agentResult(x, doctorInstance)
			require.Equal(t, c.status, r.Status)
			require.Equal(t, c.summary, r.Summary)
			require.Equal(t, c.fix, r.Fix)
			require.NotContains(t, r.Summary, home, "paths stay in the detail")
			require.Contains(t, r.Detail, "~/", "paths are shown from the home folder")
		})
	}
}

func TestDoctorAgentThatCannotBeRead(t *testing.T) {
	a, home := doctorAgentEnv(t)
	x, _ := agentByID("cursor")
	path, _ := mcpFile(t, x.ID, home, doctorInstance+"/mcp")
	writeFile(t, path, "not json")
	r := a.agentResult(x, doctorInstance)
	require.Equal(t, doctor.Note, r.Status)
	require.Contains(t, r.Summary, "could not tell")

	current(t, a, x.folder(a))
	r = a.agentResult(x, doctorInstance)
	require.Equal(t, doctor.Note, r.Status)
	require.Contains(t, r.Summary, "could not tell")
}

func TestDoctorWithNoAgent(t *testing.T) {
	e := newTEnv(t)
	s := doctorServer(t, e)
	e.run("doctor", "--instance", s.URL, "--json")
	rep := readReport(t, e.out.Bytes())
	c := rep.check("agents.none")
	require.Equal(t, "note", c.Status)
	require.Equal(t, "no coding agent found on this machine", c.Summary)
}

// doctorAgentEnv is skillEnv with the configuration folder in the home folder, where OpenCode's
// file is when XDG_CONFIG_HOME names no other.
func doctorAgentEnv(t *testing.T) (*app, string) {
	t.Helper()
	e, a, home := skillEnv(t)
	e.vars["XDG_CONFIG_HOME"] = filepath.Join(home, ".config")
	return a, home
}

func current(t *testing.T, a *app, folder string) {
	t.Helper()
	require.NoError(t, a.writeCopy(folder))
}

func placed(body []byte, version string, marked []byte) func(t *testing.T, a *app, folder string) {
	return func(t *testing.T, _ *app, folder string) { placeCopy(t, folder, body, version, marked) }
}

func mcpFileOf(t *testing.T, id, home string) (string, string) {
	return mcpFile(t, id, home, doctorInstance+"/mcp")
}
