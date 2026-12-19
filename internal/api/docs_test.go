package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDocsRoutes(t *testing.T) {
	h, err := Docs("https://drop.example.com", InstanceRepr{})
	require.NoError(t, err)
	get := func(path string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest("GET", "https://drop.example.com"+path, nil))
		return rr
	}

	rr := get("/docs")
	require.Equal(t, 200, rr.Code)
	require.Equal(t, "text/html; charset=utf-8", rr.Header().Get("Content-Type"))
	require.Contains(t, rr.Body.String(), `data-url="/openapi.json"`)
	require.Equal(t, "DENY", rr.Header().Get("X-Frame-Options"), "security headers apply to public pages too")

	rr = get("/docs/agents.md")
	require.Equal(t, 200, rr.Code)
	require.Equal(t, "text/markdown; charset=utf-8", rr.Header().Get("Content-Type"))
	require.Contains(t, rr.Body.String(), "Authorization: Bearer $DROPSHELF_TOKEN")
	require.Contains(t, rr.Body.String(), "/api/v1/deploys/")

	rr = get("/openapi.json")
	require.Equal(t, 200, rr.Code)
	require.Equal(t, "application/json", rr.Header().Get("Content-Type"))
	var doc map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &doc))
	require.Equal(t, "https://drop.example.com", doc["servers"].([]any)[0].(map[string]any)["url"])

	rr = get("/llms.txt")
	require.Equal(t, 200, rr.Code)
	require.Equal(t, "text/plain; charset=utf-8", rr.Header().Get("Content-Type"))
	require.Contains(t, rr.Body.String(), "https://drop.example.com/docs/agents.md")
	require.Contains(t, rr.Body.String(), "https://drop.example.com/openapi.json")
	require.Contains(t, rr.Body.String(), "(https://drop.example.com/mcp)")
	require.Contains(t, rr.Body.String(), "https://drop.example.com/.well-known/oauth-protected-resource")
	require.NotContains(t, rr.Body.String(), "{{")
	require.Contains(t, rr.Body.String(), "https://drop.example.com/docs/platform.md")

	rr = get("/docs/platform.md")
	require.Equal(t, 200, rr.Code)
	require.Equal(t, "text/markdown; charset=utf-8", rr.Header().Get("Content-Type"))
	require.Contains(t, rr.Body.String(), "does not enable the drop database")

	require.Equal(t, 404, get("/docs/other").Code)
	require.Contains(t, get("/docs/other").Body.String(), "/docs/platform.md", "the 404 names every discovery route")
	require.Equal(t, http.StatusMethodNotAllowed, func() int {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest("POST", "https://drop.example.com/docs", nil))
		return rr.Code
	}())
}

// TestScalarScriptIsPinnedAndConfined covers the one third-party script dropshelf serves. /docs needs
// no credential, but a browser sends the control-plane session cookie on any same-origin request the
// page makes, so a hijacked bundle could mint a token as whoever opened the docs. The version is
// pinned exactly, the bytes are checked against a subresource-integrity hash, and the response
// carries a policy of its own that confines the page to that one origin.
func TestScalarScriptIsPinnedAndConfined(t *testing.T) {
	h, err := Docs("https://drop.example.com", InstanceRepr{})
	require.NoError(t, err)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", "https://drop.example.com/docs", nil))
	require.Equal(t, 200, rr.Code)
	body := rr.Body.String()

	// The script tag: an exact version, an sha384 integrity hash and the CORS attribute integrity
	// checking requires. A bare @scalar/api-reference URL would serve whatever the CDN has today.
	tag := regexp.MustCompile(`<script src="([^"]+)" integrity="([^"]+)" crossorigin="anonymous"></script>`).FindStringSubmatch(body)
	require.Len(t, tag, 3, "the docs page loads one pinned, integrity-checked script")
	src, integrity := tag[1], tag[2]
	require.Regexp(t, `^https://[^/]+/npm/@scalar/api-reference@\d+\.\d+\.\d+/`, src, "an exact version, not a floating tag")
	require.Regexp(t, `^sha384-[A-Za-z0-9+/]{64}$`, integrity)
	require.NotContains(t, body, "cdn.jsdelivr.net/npm/@scalar/api-reference\"", "no unpinned URL left behind")

	// The policy replaces the frame-ancestors-only default of SecurityHeaders on this route alone, and
	// script-src names exactly the origin the pinned script comes from.
	csp := rr.Header().Get("Content-Security-Policy")
	origin, err := url.Parse(src)
	require.NoError(t, err)
	require.Contains(t, csp, "script-src "+origin.Scheme+"://"+origin.Host+";")
	require.Contains(t, csp, "default-src 'none'")
	require.Contains(t, csp, "connect-src 'self'", "the page reads /openapi.json and nothing else")
	require.Contains(t, csp, "frame-ancestors 'none'", "the framing ban the security headers set must survive")
	require.NotContains(t, csp, "unsafe-eval")
	require.NotContains(t, csp, "script-src 'unsafe-inline'")

	// The policy is scoped to /docs: every other discovery route keeps the default headers, so a
	// future change to this one cannot silently loosen or tighten the rest.
	for _, path := range []string{"/docs/agents.md", "/openapi.json", "/llms.txt"} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest("GET", "https://drop.example.com"+path, nil))
		require.Equal(t, "frame-ancestors 'none'", rr.Header().Get("Content-Security-Policy"), path)
	}
}

// The global constraint of spec section 10 admits one HTML exception and no plain-text one, so the
// two error paths of the discovery handler answer problem+json like every other route. A bare status
// assertion is what lets net/http's plain-text body survive, hence the fields.
func TestDocsErrorsAreProblemJSON(t *testing.T) {
	h, err := Docs("https://drop.example.com", InstanceRepr{})
	require.NoError(t, err)
	do := func(method, path string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(method, "https://drop.example.com"+path, nil))
		return rr
	}
	problemOf := func(t *testing.T, rr *httptest.ResponseRecorder) Problem {
		t.Helper()
		require.Equal(t, "application/problem+json", rr.Header().Get("Content-Type"))
		var p Problem
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &p))
		require.Equal(t, "about:blank", p.Type)
		require.NotEmpty(t, p.Title)
		require.NotEmpty(t, p.Detail)
		require.Equal(t, rr.Code, p.Status, "the body's status matches the response's")
		return p
	}

	// An unknown path is a 404 whatever the method, and carries no Allow: the path, not the method,
	// is what is wrong.
	for _, tc := range []struct{ method, path string }{
		{"GET", "/docs/other"}, {"POST", "/docs/other"}, {"GET", "/docs/"}, {"GET", "/nope"},
	} {
		rr := do(tc.method, tc.path)
		require.Equal(t, http.StatusNotFound, rr.Code, "%s %s", tc.method, tc.path)
		p := problemOf(t, rr)
		require.Equal(t, tc.path, p.Instance)
		require.Empty(t, rr.Header().Get("Allow"), "%s %s", tc.method, tc.path)
	}

	// A wrong method on a known path is a 405 that says what is allowed.
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		for _, path := range []string{"/docs", "/docs/agents.md", "/openapi.json", "/llms.txt"} {
			rr := do(method, path)
			require.Equal(t, http.StatusMethodNotAllowed, rr.Code, "%s %s", method, path)
			p := problemOf(t, rr)
			require.Equal(t, path, p.Instance)
			require.Equal(t, "GET, HEAD", rr.Header().Get("Allow"), "%s %s", method, path)
		}
	}

	// HEAD is the read method net/http pairs with GET, so it keeps the headers of the GET.
	rr := do("HEAD", "/llms.txt")
	require.Equal(t, http.StatusOK, rr.Code)
	require.Equal(t, "text/plain; charset=utf-8", rr.Header().Get("Content-Type"))

	// The security headers wrap the error paths too, which is the reason SecurityHeaders is outermost.
	require.Equal(t, "DENY", do("POST", "/docs").Header().Get("X-Frame-Options"))
	require.Equal(t, "DENY", do("GET", "/docs/other").Header().Get("X-Frame-Options"))
}

// Spec 10.1: the served guide and the skill file are the same text. The skill adds frontmatter only.
func TestSkillFileMatchesAgentsGuide(t *testing.T) {
	served, err := os.ReadFile("docs/agents.md")
	require.NoError(t, err)
	require.Contains(t, string(served), "anchor.additional")
	skill, err := os.ReadFile("../../skills/dropshelf/SKILL.md")
	require.NoError(t, err)
	body := string(skill)
	require.True(t, strings.HasPrefix(body, "---\n"), "SKILL.md starts with frontmatter")
	rest := body[4:]
	end := strings.Index(rest, "\n---\n")
	require.Greater(t, end, 0, "frontmatter is closed")
	front := rest[:end]
	require.Equal(t, "name: dropshelf\ndescription: "+SkillDescription, front,
		"the frontmatter is exactly name and description, because the MCP server composes the served copy from SkillDescription")
	require.Equal(t, strings.TrimSpace(string(served)), strings.TrimSpace(rest[end+len("\n---\n"):]))
}

// The platform guide's repository copy and its embedded twin are one text (identity spec 7.1), and
// the markers the rendering replaces are there exactly once.
func TestPlatformGuideMatchesTheSkillReference(t *testing.T) {
	served, err := os.ReadFile("docs/platform.md")
	require.NoError(t, err)
	repo, err := os.ReadFile("../../skills/dropshelf/references/platform.md")
	require.NoError(t, err)
	require.Equal(t, string(repo), string(served))
	require.Equal(t, 1, strings.Count(string(served), "<!-- instance -->"))
	require.Equal(t, 1, strings.Count(string(served), "<!-- /instance -->"))
}

// TestThePlatformGuideListsTheRoutes: an agent that checks a drop with one request at a time needs
// the route behind each call, and guessed them before (MCP loop run two: /users?ids= for ?id=).
func TestThePlatformGuideListsTheRoutes(t *testing.T) {
	guide, err := os.ReadFile("docs/platform.md")
	require.NoError(t, err)
	_, routes, found := strings.Cut(string(guide), "\n## Routes behind the calls\n")
	require.True(t, found)
	routes, _, _ = strings.Cut(routes, "\n## ")
	for _, want := range []string{"GET /_dropshelf/me", "GET /_dropshelf/users?id=", "POST /_dropshelf/db/<c>", "PUT /_dropshelf/db/<c>/<id>",
		"PATCH /_dropshelf/db/<c>/<id>", "DELETE /_dropshelf/db/<c>/<id>", "POST /_dropshelf/assets", "DELETE /_dropshelf/assets/<id>"} {
		require.Contains(t, routes, want)
	}
}

func TestThePlatformGuideIsRenderedForTheInstance(t *testing.T) {
	on := InstanceRepr{Platform: PlatformRepr{DB: PlatformDBRepr{Enabled: true, Limits: &PlatformDBLimitsRepr{
		MaxDocBytes: 64 << 10, MaxDocsPerDrop: 20000, MaxDocsPerMemberPerDrop: 5000, MaxBytesPerDrop: 64 << 20, WritesPerMinutePerMember: 300, MaxImportBytes: 16 << 20}}}}
	got := string(RenderPlatformGuide(on))
	require.Contains(t, got, "This instance enables the drop database. Limits: a document is at most 64 KB, a drop holds at most 20000 documents and each member at most 5000 of them, a drop holds at most 64 MB in all, and a member may make at most 300 writes per minute.")
	require.Contains(t, got, "An import through the API is at most 16 MB.")
	require.NotContains(t, got, "<!-- instance -->")
	require.NotContains(t, got, "<!-- /instance -->")
	require.NotContains(t, got, "Check `platform.db.enabled`")
	off := string(RenderPlatformGuide(InstanceRepr{}))
	require.Contains(t, off, "This instance does not enable the drop database: skip the sections")
	require.Contains(t, off, "`me` and `users` work regardless.")
	require.NotContains(t, off, "<!--")
	// Everything around the paragraph is untouched.
	require.Contains(t, off, "## Who the visitor is")
	require.Contains(t, off, "$DROPSHELF_URL/docs/agents.md")

	on.Platform.Assets = PlatformAssetsRepr{Enabled: true, Limits: &PlatformAssetsLimitsRepr{MaxFileBytes: 25 << 20, MaxBytesPerDrop: 500 << 20, WritesPerMinutePerMember: 30}}
	got = string(RenderPlatformGuide(on))
	require.Contains(t, got, "This instance enables uploaded assets. Limits: an asset is at most 25 MB and a drop holds at most 500 MB of assets, and `dropshelf.limits()` answers the drop's limits. A member may make at most 30 asset uploads or deletes per minute.")
	require.Contains(t, got, "This instance enables the drop database.", "one paragraph carries both")
	require.Contains(t, off, "This instance does not enable uploaded assets: skip the section \"Accept uploaded assets\".")
	require.Equal(t, 1, strings.Count(string(PlatformGuide()), "<!-- instance -->"))

	require.Contains(t, off, "This instance does not enable connectors: skip the sections \"Read company data\" and \"A query on the drop's own documents\".")
	on.Platform.Connectors = PlatformConnectorsRepr{Enabled: true}
	got = string(RenderPlatformGuide(on))
	require.Contains(t, got, "This instance enables connectors: `list_sources` names the sources you may use.")
	require.Contains(t, got, "## Read company data")
}

// The platform patterns are two texts, one per reader, each with one copy: the CLI's skill carries
// the one in commands, and the repository's dropshelf skill, which the MCP server serves, the one in
// tools (design 2026-11-20 part 3).
func TestEachPlatformPatternsHasOneCopy(t *testing.T) {
	for file, c := range map[string]struct {
		embedded []byte
		twin     string
	}{
		"docs/platform-patterns.md":     {PlatformPatterns(), "../cli/skill/dropshelf-cli/references/platform-patterns.md"},
		"docs/platform-patterns.mcp.md": {PlatformPatternsMCP(), "../../skills/dropshelf/references/platform-patterns.md"},
	} {
		served, err := os.ReadFile(file)
		require.NoError(t, err)
		require.Equal(t, string(served), string(c.embedded), file)
		b, err := os.ReadFile(c.twin)
		require.NoError(t, err)
		require.Equal(t, string(served), string(b), c.twin)
	}
}

// A text that is mostly steps has a file per reader, and each speaks only its reader's way: an agent
// with tools and no shell was handed `dropshelf push --draft` and had to translate (MCP loop run
// three). Apart from those steps the two short starts are one text: the same patterns and page code.
func TestEachReadersGuideSpeaksItsOwnWay(t *testing.T) {
	command := regexp.MustCompile("`dropshelf (push|pull|publish|db|assets|fetch|sources|guide|link|status|comments|share|skills|connections)\\b")
	tool := regexp.MustCompile("`(write_drop_files|create_upload|publish_version|share_collection|fetch_from_drop|list_documents|import_collection|delete_documents|wipe_collection|list_sources|describe_source|run_query|get_platform_guide|read_drop_files|list_drop_files)`")
	mcpGuide, err := TypeGuideMCP("site", InstanceRepr{})
	require.NoError(t, err)
	cliGuide, err := TypeGuide("site", InstanceRepr{})
	require.NoError(t, err)
	for name, b := range map[string][]byte{"the MCP type guide": mcpGuide, "the MCP short start": PlatformPatternsMCP()} {
		require.Empty(t, command.FindAllString(string(b), -1), "%s names a command", name)
		require.Regexp(t, tool, string(b), name)
	}
	for name, b := range map[string][]byte{"the CLI type guide": cliGuide, "the CLI short start": PlatformPatterns()} {
		require.Empty(t, tool.FindAllString(string(b), -1), "%s names a tool", name)
		require.Regexp(t, command, string(b), name)
	}
	// The page's side is the same for both readers: every code block of one is in the other.
	js := regexp.MustCompile("(?s)```(?:js|yaml|json)\n.*?```")
	require.Equal(t, js.FindAllString(string(PlatformPatterns()), -1), js.FindAllString(string(PlatformPatternsMCP()), -1))
	// The platform guide is mostly facts about the page, so it stays one text and names both.
	guide := string(PlatformGuide())
	require.Regexp(t, command, guide)
	require.Regexp(t, tool, guide)
}

// The patterns are the short start and the guide is the reference: every call the patterns name is
// one the guide documents on the same thing, and one the module a page imports defines, so the short
// form cannot teach what the full one does not hold or what does not exist.
func TestThePlatformGuideCoversEveryCallThePatternsName(t *testing.T) {
	for name, b := range map[string][]byte{"cli": PlatformPatterns(), "mcp": PlatformPatternsMCP()} {
		t.Run(name, func(t *testing.T) { thePlatformGuideCoversEveryCall(t, string(b)) })
	}
}

func thePlatformGuideCoversEveryCall(t *testing.T, patterns string) {
	guide := string(PlatformGuide())
	module, err := os.ReadFile("../serve/platform_runtime/dropshelf.js")
	require.NoError(t, err)

	// The last section lists every call, grouped by what it is called on.
	_, list, ok := strings.Cut(patterns, "## The calls\n")
	require.True(t, ok, "the patterns end with the list of calls")
	list, _, _ = strings.Cut(list, "\nTo check a page's calls")
	groups := map[string][]string{} // "dropshelf", "collection" or "assets" -> method names
	on := ""
	call := regexp.MustCompile("`(?:dropshelf\\.)?([a-zA-Z]+)\\(")
	for _, line := range strings.Split(list, "\n") {
		switch {
		case strings.HasPrefix(line, "- `dropshelf.me()`"):
			on = "dropshelf"
		case strings.HasPrefix(line, "- A collection"):
			on = "collection"
			line = strings.SplitN(line, ":", 2)[1]
		case strings.HasPrefix(line, "- `dropshelf.assets`"):
			on = "assets"
			line = strings.SplitN(line, ":", 2)[1]
		case strings.HasPrefix(line, "- A source"):
			on = "source"
		}
		for _, m := range call.FindAllStringSubmatch(line, -1) {
			groups[on] = append(groups[on], m[1])
		}
	}
	require.ElementsMatch(t, []string{"me", "users", "limits"}, groups["dropshelf"])
	require.Subset(t, groups["collection"], []string{"create", "get", "put", "patch", "delete", "list", "sync", "subscribe"})
	require.Subset(t, groups["assets"], []string{"upload", "delete", "url"})
	require.ElementsMatch(t, []string{"connect", "run", "objects"}, groups["source"])

	// How the guide writes a call on each: dropshelf.me(, votes.put( and the like, assets.upload(.
	inGuide := map[string]func(name string) *regexp.Regexp{
		"dropshelf":  func(n string) *regexp.Regexp { return regexp.MustCompile(`dropshelf\.` + n + `\(`) },
		"collection": func(n string) *regexp.Regexp { return regexp.MustCompile(`(?:votes|photos|items)\.` + n + `\(`) },
		"assets":     func(n string) *regexp.Regexp { return regexp.MustCompile(`assets\.` + n + `\(`) },
		// dropshelf.connect('sales').run('daily_signups', ...) and res.objects().
		"source": func(n string) *regexp.Regexp { return regexp.MustCompile(`[a-z)]\.` + n + `\(`) },
	}
	// How the module defines one: name( in a class or an object, name: for a function value, or
	// .prototype.name = for the two added to a collection.
	defined := func(n string) bool {
		return regexp.MustCompile(`(?m)^\s*(?:async\s+)?` + n + `\(|\b` + n + `:\s*(?:async\s*)?\(|\.prototype\.` + n + `\s*=|\b` + n + `,\s*$|^\s*` + n + `,`).Match(module)
	}
	for on, names := range groups {
		for _, n := range names {
			require.Regexp(t, inGuide[on](n), guide, "the patterns list %s on %s, which the platform guide does not show", n, on)
			require.True(t, defined(n), "the patterns list %s, which /_dropshelf/dropshelf.js does not define", n)
		}
	}
	// Every call the patterns' code makes is one of the listed ones.
	listed := map[string]bool{}
	for _, names := range groups {
		for _, n := range names {
			listed[n] = true
		}
	}
	// The list names how a collection is opened in the line that introduces its calls.
	require.Contains(t, list, "`dropshelf.db.collection(name)`")
	require.Contains(t, guide, "dropshelf.db.collection(")
	listed["collection"] = true
	code := regexp.MustCompile("(?s)```js\n(.*?)```").FindAllStringSubmatch(patterns, -1)
	require.NotEmpty(t, code)
	used := regexp.MustCompile(`(?:dropshelf(?:\.[a-z]+)*|votes|items|photos)\.([a-zA-Z]+)\(`)
	for _, block := range code {
		for _, m := range used.FindAllStringSubmatch(block[1], -1) {
			require.True(t, listed[m[1]], "the patterns' code calls %s, which their own list of calls leaves out", m[1])
		}
	}
	for _, field := range []string{"canEdit", "createdBy", "updatedBy", "avatarUrl", "onProgress", "onChange", "onError", "onReady", "onReset", "onDelete", "orderBy"} {
		require.Contains(t, patterns, field)
		require.Contains(t, guide, field, "the patterns name %s, which the platform guide does not", field)
	}
}

// TestEveryDiscoveryPathIsServed keeps DiscoveryPaths, which the server mounts and the naming guard
// reads, the same list as the files the handler serves.
func TestEveryDiscoveryPathIsServed(t *testing.T) {
	h, err := Docs("https://drop.example.com", InstanceRepr{})
	require.NoError(t, err)
	for _, p := range DiscoveryPaths {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest("GET", "https://drop.example.com"+p, nil))
		require.Equal(t, 200, rr.Code, p)
	}
}

// The agents guide is the guide to the HTTP API. For the CLI it shows the three commands and hands
// over to the CLI's own skill and the type guide, which teach the pull and the backup before a risky
// publish (design 2026-11-11 sections 6.12 and 7); for MCP it hands over to the tools' descriptions.
func TestTheAgentsGuideHandsTheCLIAndMCPOver(t *testing.T) {
	b, err := os.ReadFile("docs/agents.md")
	require.NoError(t, err)
	for _, want := range []string{"dropshelf push", "--note", "dropshelf publish", "dropshelf skills install", "dropshelf guide site", "base=", "each tool's description"} {
		require.Contains(t, string(b), want)
	}
	site, err := TypeGuide("site", InstanceRepr{})
	require.NoError(t, err)
	for _, want := range []string{"dropshelf pull", "dropshelf db export --all"} {
		require.Contains(t, string(site), want, "the type guide the agents guide points to")
	}
	require.NotContains(t, string(b), "-o backup/", "a backup inside the site's folder would be published by the next push")
}
