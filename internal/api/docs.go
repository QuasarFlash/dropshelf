package api

import (
	"bytes"
	"embed"
	"fmt"
	"net/http"
	"strings"
	"text/template"

	"github.com/dropshelf/dropshelf/internal/compat"
	"github.com/dropshelf/dropshelf/internal/release"
)

//go:embed docs/agents.md docs/scalar.html docs/llms.txt docs/platform.md docs/platform-patterns.md docs/platform-patterns.mcp.md docs/start.md docs/install.sh docs/install.ps1 docs/types/*.md
var docsFS embed.FS

// The Scalar bundle /docs loads is the one third-party script dropshelf serves, and /docs is on the
// control-plane origin: a browser attaches the session cookie to any same-origin request the page
// makes and sets Origin on it, so the CSRF check passes and a hijacked bundle could mint a token as
// whoever opened the documentation. Three things confine it.
//
// The version is exact. A bare .../npm/@scalar/api-reference URL serves whatever the CDN resolves the
// package to today, so an upstream compromise or a malicious release would reach every reader with no
// change here.
//
// scalarIntegrity is the base64 SHA-384 of the pinned file, which the browser checks before it runs
// the bytes. To bump the version, fetch the new file, verify it against the npm registry's own
// checksum, hash it, and replace both constants:
//
//	V=1.68.0; F=@scalar/api-reference@$V/dist/browser/standalone.js
//	curl -sSL -o s.js "https://cdn.jsdelivr.net/npm/$F"
//	curl -sSL "https://registry.npmjs.org/@scalar/api-reference/$V" | grep -o '"integrity":"[^"]*"'
//	tar -xzOf <(curl -sSL "https://registry.npmjs.org/@scalar/api-reference/-/api-reference-$V.tgz") \
//	  package/dist/browser/standalone.js | cmp - s.js
//	openssl dgst -sha384 -binary s.js | openssl base64 -A
//
// Vendoring the bundle into this embed FS is what would end the CDN dependency altogether, and until
// then /docs does not render on an intranet without egress. This comment used to say the next plan
// does it. That plan has now been written and shipped and did not, which is why the deferral is
// recorded under "Left for v1" in the Plan 3 record rather than pointed at a plan by name: a
// deferral addressed to whoever comes next is one nobody is holding.
const (
	// scalarOrigin is the only origin the docs page may load a script from, and the only one named in
	// docsCSP's script-src.
	scalarOrigin    = "https://cdn.jsdelivr.net"
	scalarScript    = scalarOrigin + "/npm/@scalar/api-reference@1.68.0/dist/browser/standalone.js"
	scalarIntegrity = "sha384-PhSzhE9ihf7z/cKeRSKAeP+oJMMzotyFv0EjvNYgL798a2ODBQVuJLTP4Klle6IB"
)

// docsCSP is served on GET /docs alone, replacing the frame-ancestors-only policy SecurityHeaders
// sets. It starts from default-src 'none' and opens only what the bundle was observed to need: the
// pinned origin for the script, inline styles because Scalar injects its stylesheet as a <style>
// element and styles elements inline, its own font host for the Inter faces the injected stylesheet
// names, data: images for the icons it inlines, and same-origin fetches for /openapi.json and for the
// try-it requests a reader sends against this instance. Everything else is closed, which is what
// makes the confinement worth having: with connect-src at 'self' there is nowhere off-origin for a
// compromised bundle to send a token, and no eval, no worker and no plugin content is admitted at all.
// frame-ancestors is repeated because this header replaces rather than joins the one above.
//
// The page was loaded against this policy to find out what it actually needs. It renders and operates
// fully; the only refusals are two fetches to api.scalar.com, Scalar's own public API registry, which
// this page has no use for. Do not widen connect-src to quiet those two console lines: they are the
// policy doing its job.
const docsCSP = "default-src 'none'; script-src " + scalarOrigin + "; style-src 'unsafe-inline'; " +
	"font-src https://fonts.scalar.com data:; img-src 'self' data:; connect-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// AgentsGuide is the agents guide GET /docs/agents.md serves, for the MCP server's
// dropshelf://docs/agents resource.
func AgentsGuide() []byte {
	b, err := docsFS.ReadFile("docs/agents.md")
	if err != nil {
		// The go:embed directive above names the file, so the build fails before this can.
		panic(err)
	}
	return b
}

// SkillDescription is the description in the frontmatter of skills/dropshelf/SKILL.md, held here
// because the binary embeds the guide without its frontmatter and the MCP server composes the
// served skill file from this constant plus the guide. TestSkillFileMatchesAgentsGuide holds the
// repository file to exactly this.
const SkillDescription = "Publish a static site or a build output folder as a drop on the organisation's dropshelf instance with one HTTP call, then poll, redeploy, change retention or delete it. Use when asked to publish, share or host a static site, a report, a prototype or a build output internally, or to build a site that knows who its visitor is or stores and syncs data."

// PlatformGuide is the embedded platform guide, unrendered: the twin of
// skills/dropshelf/references/platform.md, which TestPlatformGuideMatchesTheSkillReference holds
// equal to it. Serve RenderPlatformGuide, never this.
func PlatformGuide() []byte {
	b, err := docsFS.ReadFile("docs/platform.md")
	if err != nil {
		// The go:embed directive above names the file, so the build fails before this can.
		panic(err)
	}
	return b
}

// PlatformPatterns is the short start to the platform: five patterns and the rules that bite, for an
// agent about to build a page that knows its visitor, stores data or takes uploads. It is the same on
// every instance; the platform guide is the full reference, with the instance's limits. This is the
// text for work with the CLI, which the CLI's skill carries as a reference.
func PlatformPatterns() []byte { return mustDoc("docs/platform-patterns.md") }

// PlatformPatternsMCP is the short start for work with the MCP tools, which get_platform_guide
// answers and the dropshelf skill carries: the same patterns and page code, with every step outside
// the page in tools. The recipes are steps, so each reader has a file of its own.
func PlatformPatternsMCP() []byte { return mustDoc("docs/platform-patterns.mcp.md") }

func mustDoc(name string) []byte {
	b, err := docsFS.ReadFile(name)
	if err != nil {
		// The go:embed directive above names the file, so the build fails before this can.
		panic(err)
	}
	return b
}

const guideMarkerOpen, guideMarkerClose = "<!-- instance -->", "<!-- /instance -->"

// startTemplate is start.md's template: what an agent reads to install the dropshelf CLI and sign in
// (design 2026-11-12, agent onboarding). It is parsed once; a template that does not parse or render
// is a build error the tests catch, as the platform guide's markers are.
var startTemplate = template.Must(template.ParseFS(docsFS, "docs/start.md"))

// RenderStartGuide renders start.md for this instance: its address, its version and whether it signs
// the CLI in through OAuth. The same bytes go to every caller, so nothing here may depend on who asks.
func RenderStartGuide(inst InstanceRepr) []byte {
	var b bytes.Buffer
	if err := startTemplate.Execute(&b, setupData(inst)); err != nil {
		panic("start guide: " + err.Error())
	}
	return b.Bytes()
}

// setupData is what start.md and the install scripts are rendered from: this instance's address, its
// version and whether that version is a release, where releases are published, whether the CLI
// signs in through OAuth, and whether the instance connects company data. Nothing in it depends on
// who asks.
func setupData(inst InstanceRepr) any {
	return struct {
		BaseURL, Version, Downloads string
		Released, OAuth, Connectors bool
	}{printable(strings.TrimSuffix(inst.BaseURL, "/")), printable(inst.Version), release.DownloadURL, releasedVersion(inst.Version), inst.MCP.OAuth,
		inst.Platform.Connectors.Enabled}
}

// printable drops control characters, so a configured value cannot end a comment line in a script
// it is written into.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

// installFuncs quote a value for the script it goes into, so it is read as data there whatever it
// holds: sh in single quotes, where nothing expands and a quote is closed, escaped and reopened;
// PowerShell in single quotes, where a quote is doubled.
var installFuncs = template.FuncMap{
	"sh": func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" },
	"ps": func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" },
}

// installTemplates are /install.sh and /install.ps1: what a person pastes one line for to install the
// CLI for this instance by hand, and sign in. The binaries stay on the project's releases.
var installTemplates = template.Must(template.New("install").Funcs(installFuncs).ParseFS(docsFS, "docs/install.sh", "docs/install.ps1"))

// RenderInstallScript renders install.sh or install.ps1 for this instance, the same bytes for every
// caller.
func RenderInstallScript(name string, inst InstanceRepr) []byte {
	var b bytes.Buffer
	if err := installTemplates.ExecuteTemplate(&b, name, setupData(inst)); err != nil {
		panic("install script " + name + ": " + err.Error())
	}
	return b.Bytes()
}

// releasedVersion says whether a version names a published release: one compat.Parse accepts, other
// than a build with uncommitted changes (git describe's -dirty), which Parse reads as a pre-release.
func releasedVersion(v string) bool {
	p, ok := compat.Parse(v)
	return ok && p.Pre != "dirty" && !strings.HasSuffix(p.Pre, "-dirty")
}

// RenderPlatformGuide replaces the guide's marked paragraph with this instance's answer (identity
// spec 7.1): the repository copy tells an agent to check the switch, the served copy tells it the
// switch and the limits. The inputs are configuration, never a user's, so the wiring calls this once
// and every surface (this route, and the MCP resource, tool and skill of the identity plan) serves
// the result.
func RenderPlatformGuide(inst InstanceRepr) []byte {
	b := PlatformGuide()
	start := bytes.Index(b, []byte(guideMarkerOpen))
	end := bytes.Index(b, []byte(guideMarkerClose))
	if start < 0 || end < start {
		panic("platform guide: the instance markers are missing") // TestPlatformGuideMatchesTheSkillReference pins them
	}
	end += len(guideMarkerClose)
	var para string
	if inst.Platform.DB.Enabled && inst.Platform.DB.Limits != nil {
		l := inst.Platform.DB.Limits
		para = fmt.Sprintf("This instance enables the drop database. Limits: a document is at most %s, a drop holds at most %d documents and each member at most %d of them, a drop holds at most %s in all, and a member may make at most %d writes per minute. The other limits are the operator's.",
			humanBytes(l.MaxDocBytes), l.MaxDocsPerDrop, l.MaxDocsPerMemberPerDrop, humanBytes(l.MaxBytesPerDrop), l.WritesPerMinutePerMember)
		if l.MaxImportBytes > 0 {
			para += fmt.Sprintf(" An import through the API is at most %s.", humanBytes(l.MaxImportBytes))
		}
	} else {
		para = "This instance does not enable the drop database: skip the sections \"Store data in a drop\" and \"Keep tabs in sync\". `me` and `users` work regardless."
	}
	// Assets join the same paragraph, so the markers still enclose one.
	if inst.Platform.Assets.Enabled && inst.Platform.Assets.Limits != nil {
		l := inst.Platform.Assets.Limits
		para += fmt.Sprintf(" This instance enables uploaded assets. Limits: an asset is at most %s and a drop holds at most %s of assets, and `dropshelf.limits()` answers the drop's limits. A member may make at most %d asset uploads or deletes per minute.",
			humanBytes(l.MaxFileBytes), humanBytes(l.MaxBytesPerDrop), l.WritesPerMinutePerMember)
	} else {
		para += " This instance does not enable uploaded assets: skip the section \"Accept uploaded assets\"."
	}
	if inst.Platform.Connectors.Enabled {
		para += " This instance enables connectors: `list_sources` names the sources you may use."
	} else {
		para += " This instance does not enable connectors: skip the sections \"Read company data\" and \"A query on the drop's own documents\"."
	}
	out := make([]byte, 0, len(b)+len(para))
	out = append(out, b[:start]...)
	out = append(out, para...)
	return append(out, b[end:]...)
}

// humanBytes prints a limit the way the configuration reference writes it: whole MB or KB when the
// value is one, bytes otherwise.
func humanBytes(n int64) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MB", n>>20)
	case n >= 1<<10 && n%(1<<10) == 0:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}

// DiscoveryPaths are the public routes Docs serves beside the API. The server mounts exactly these,
// and the naming guard reads them, because they are public names that the OpenAPI document does
// not list.
var DiscoveryPaths = []string{"/docs", "/docs/agents.md", "/docs/platform.md", "/docs/platform-patterns.md", "/docs/platform-patterns.mcp.md", "/openapi.json", "/llms.txt", "/start.md", "/install.sh", "/install.ps1"}

// Docs serves the public discovery routes of spec 10.1: GET /docs (Scalar), GET /docs/agents.md,
// GET /docs/platform.md (the platform guide rendered for this instance), GET
// /docs/platform-patterns.md (its short start), GET /openapi.json and
// GET /llms.txt. None needs a credential; the caller mounts it outside auth. The bodies are fixed at
// construction, so a request costs a header write and a copy.
func Docs(publicBaseURL string, inst InstanceRepr) (http.Handler, error) {
	spec, err := OpenAPIJSON(publicBaseURL)
	if err != nil {
		return nil, err
	}
	agents, err := docsFS.ReadFile("docs/agents.md")
	if err != nil {
		return nil, err
	}
	scalar, err := docsFS.ReadFile("docs/scalar.html")
	if err != nil {
		return nil, err
	}
	llms, err := docsFS.ReadFile("docs/llms.txt")
	if err != nil {
		return nil, err
	}
	// llms.txt is the one file that has to name absolute URLs: it is read by crawlers and agents that
	// have only the file, not the request that fetched it.
	llms = bytes.ReplaceAll(llms, []byte("{{baseURL}}"), []byte(strings.TrimSuffix(publicBaseURL, "/")))
	// The pinned URL and its hash are substituted rather than written into the HTML, so the page, the
	// policy it is served with and the bump instructions above have one source of truth.
	scalar = bytes.ReplaceAll(scalar, []byte("{{scalarScript}}"), []byte(scalarScript))
	scalar = bytes.ReplaceAll(scalar, []byte("{{scalarIntegrity}}"), []byte(scalarIntegrity))

	files := map[string]docFile{
		"/docs":                          {contentType: "text/html; charset=utf-8", body: scalar, csp: docsCSP},
		"/docs/agents.md":                {contentType: "text/markdown; charset=utf-8", body: agents},
		"/docs/platform.md":              {contentType: "text/markdown; charset=utf-8", body: RenderPlatformGuide(inst)},
		"/docs/platform-patterns.md":     {contentType: "text/markdown; charset=utf-8", body: PlatformPatterns()},
		"/docs/platform-patterns.mcp.md": {contentType: "text/markdown; charset=utf-8", body: PlatformPatternsMCP()},
		"/openapi.json":                  {contentType: "application/json", body: spec},
		"/llms.txt":                      {contentType: "text/plain; charset=utf-8", body: llms},
		"/start.md":                      {contentType: "text/markdown; charset=utf-8", body: RenderStartGuide(inst)},
		// Plain text, so a person who opens one in a browser reads it before piping it to a shell.
		"/install.sh":  {contentType: "text/plain; charset=utf-8", body: RenderInstallScript("install.sh", inst)},
		"/install.ps1": {contentType: "text/plain; charset=utf-8", body: RenderInstallScript("install.ps1", inst)},
	}
	// The four paths are matched here rather than by a ServeMux because ServeMux answers an unmatched
	// path or method in plain text, and spec section 10 allows no error body but problem+json.
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, ok := files[r.URL.Path]
		if !ok {
			WriteProblem(w, r, http.StatusNotFound, "Not found", "The discovery routes are /docs, /docs/agents.md, /docs/platform.md, /docs/platform-patterns.md, /docs/platform-patterns.mcp.md, /openapi.json, /llms.txt, /start.md, /install.sh and /install.ps1.")
			return
		}
		// GET and HEAD only, which is what the ServeMux patterns used to allow: net/http treats a HEAD
		// as a GET whose body it discards.
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", docsAllow)
			WriteProblem(w, r, http.StatusMethodNotAllowed, "Method not allowed", "The discovery routes are read-only.")
			return
		}
		w.Header().Set("Content-Type", f.contentType)
		w.Header().Set("Cache-Control", "public, max-age=300")
		if f.csp != "" {
			w.Header().Set("Content-Security-Policy", f.csp)
		}
		_, _ = w.Write(f.body)
	})
	return SecurityHeaders(h), nil
}

// docsAllow is the Allow header of the discovery routes, and the set the handler admits.
const docsAllow = "GET, HEAD"

// docFile is one discovery response, built once at construction. csp is empty for every file that
// needs no policy beyond the one SecurityHeaders sets, which is all of them but the Scalar page.
type docFile struct {
	contentType string
	body        []byte
	csp         string
}
