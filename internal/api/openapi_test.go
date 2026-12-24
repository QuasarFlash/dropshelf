package api

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/dropshelf/dropshelf/internal/auth"
)

var refPattern = regexp.MustCompile(`"\$ref":"#/components/schemas/([A-Za-z]+)"`)

func TestOpenAPICoversEveryRouteAndNothingElse(t *testing.T) {
	doc, err := OpenAPI("https://drop.example.com")
	require.NoError(t, err)
	require.Equal(t, "3.1.0", doc["openapi"])
	paths := doc["paths"].(map[string]any)
	routes := (&handlers{}).routes()
	total := 0
	for _, rt := range routes {
		item, ok := paths[docPath(rt.path)].(map[string]any)
		require.True(t, ok, "no path item for %s", rt.path)
		op, ok := item[strings.ToLower(rt.method)].(map[string]any)
		require.True(t, ok, "no operation for %s %s", rt.method, rt.path)
		require.Equal(t, rt.operationID, op["operationId"])
		require.NotEmpty(t, op["summary"])
		require.NotEmpty(t, op["responses"])
	}
	for _, item := range paths {
		total += len(item.(map[string]any))
	}
	require.Equal(t, len(routes), total, "every operation in the document is a route")

	// Everything referenced exists.
	b, err := json.Marshal(doc)
	require.NoError(t, err)
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	found := refPattern.FindAllStringSubmatch(string(b), -1)
	require.NotEmpty(t, found, "the document uses $ref, so the check below is not vacuous")
	for _, m := range found {
		require.Contains(t, schemas, m[1], "dangling $ref")
	}
}

func TestReviewedDeletesRequireRevision(t *testing.T) {
	doc, err := OpenAPI("https://drop.example.com")
	require.NoError(t, err)
	paths := doc["paths"].(map[string]any)
	for _, path := range []string{"/api/v1/drops/{slug}/archive", "/api/v1/admin/drops/{slug}"} {
		op := paths[docPath(path)].(map[string]any)["delete"].(map[string]any)
		var required bool
		for _, p := range op["parameters"].([]object) {
			if p["in"] == "query" && p["name"] == "revision" {
				required = p["required"] == true
			}
		}
		require.True(t, required, path)
	}
}

func TestOpenAPIJSONAndYAMLAgree(t *testing.T) {
	j, err := OpenAPIJSON("https://drop.example.com")
	require.NoError(t, err)
	require.True(t, json.Valid(j))
	require.True(t, strings.HasSuffix(string(j), "\n"))
	y, err := OpenAPIYAML("https://drop.example.com")
	require.NoError(t, err)
	require.Contains(t, string(y), "url: https://drop.example.com")
	require.Contains(t, string(j), `"url": "https://drop.example.com"`)

	// Both forms are the same document. The YAML is what people read and what a generator consumes,
	// so a description long enough for the emitter to fold, or a value it has to quote, must still
	// parse back to what the JSON says.
	var fromYAML, fromJSON map[string]any
	require.NoError(t, yaml.Unmarshal(y, &fromYAML))
	require.NoError(t, json.Unmarshal(j, &fromJSON))
	a, err := json.Marshal(fromYAML)
	require.NoError(t, err)
	bb, err := json.Marshal(fromJSON)
	require.NoError(t, err)
	require.JSONEq(t, string(bb), string(a))
}

// The checked-in copy is what people read on GitHub and what the CLI in v1 will be generated from,
// so it has to match the code that serves /openapi.json.
func TestCheckedInOpenAPIIsCurrent(t *testing.T) {
	want := checkedInDocument
	got, err := os.ReadFile("../../api/openapi.yaml")
	require.NoError(t, err, "api/openapi.yaml is missing; run make openapi")
	require.Equal(t, string(want), string(got), "api/openapi.yaml is stale; run make openapi")
}

// A generated client sends the cookie the document names, so the name has to be the one this
// instance's codec sets: auth.CookieName drops the __Host- prefix over plain http, because browsers
// refuse prefixed cookies there. A document that always said __Host- would break every client of a
// development or Compose instance.
func TestOpenAPISessionCookieFollowsTheScheme(t *testing.T) {
	name := func(t *testing.T, serverURL string) string {
		t.Helper()
		doc, err := OpenAPI(serverURL)
		require.NoError(t, err)
		scheme := doc["components"].(map[string]any)["securitySchemes"].(map[string]any)["session"].(map[string]any)
		require.Equal(t, "apiKey", scheme["type"])
		require.Equal(t, "cookie", scheme["in"])
		return scheme["name"].(string)
	}
	codec := func(t *testing.T, secure bool) string {
		t.Helper()
		c, err := auth.NewCodec([]string{strings.Repeat("k", 32)}, secure, "drop.example.com")
		require.NoError(t, err)
		return c.Name(auth.CookieSession)
	}

	require.Equal(t, "__Host-dropshelf_session", name(t, "https://drop.example.com"))
	require.Equal(t, "dropshelf_session", name(t, "http://drop.localhost:8080"))
	// Not two spellings of one rule: the document's name is the codec's own.
	require.Equal(t, codec(t, true), name(t, "https://drop.example.com"))
	require.Equal(t, codec(t, false), name(t, "http://drop.localhost:8080"))

	// The CSRF rule the scheme describes is the one auth.SameOrigin enforces, including the fallback
	// for a client that sends no Origin at all.
	doc, err := OpenAPI("https://drop.example.com")
	require.NoError(t, err)
	desc := doc["components"].(map[string]any)["securitySchemes"].(map[string]any)["session"].(map[string]any)["description"].(string)
	require.Contains(t, desc, "Origin header equal to the")
	require.Contains(t, desc, "Sec-Fetch-Site: same-origin")
}

// auth.Require answers 503 with a problem document when the credential store cannot answer, as
// distinct from the 401 for a refused credential. A document that described only the 401 would tell
// a generated client, and the agent guide's reader, to discard a token that was never the problem,
// so every operation has to describe the outage. The two upload operations already answer 503 for a
// cause of their own and a status can only be described once, so theirs name both causes.
func TestOpenAPIDescribesTheAuthenticationOutage(t *testing.T) {
	doc, err := OpenAPI("https://drop.example.com")
	require.NoError(t, err)
	paths := doc["paths"].(map[string]any)
	uploads := map[string]bool{"createDrop": true, "redeployDrop": true}
	for _, rt := range (&handlers{}).routes() {
		op := paths[docPath(rt.path)].(map[string]any)[strings.ToLower(rt.method)].(map[string]any)
		if sec, ok := op["security"].([]object); ok && len(sec) == 0 {
			continue // public: no credential is checked
		}
		unavailable, ok := op["responses"].(map[string]any)["503"].(map[string]any)
		require.True(t, ok, "%s describes no 503, so an outage reads as a rejected credential", rt.operationID)
		desc := unavailable["description"].(string)
		require.Contains(t, desc, "credential could not be checked", rt.operationID)
		schema := unavailable["content"].(map[string]any)["application/problem+json"].(map[string]any)["schema"].(map[string]any)
		require.Equal(t, "#/components/schemas/Problem", schema["$ref"], rt.operationID)
		if uploads[rt.operationID] {
			require.Contains(t, desc, "deploys in flight", rt.operationID)
			require.Contains(t, desc, "Retry-After", rt.operationID)
		}
	}
}

// redocly's info-license rule, and a fact about the server: the repository ships Apache-2.0.
func TestOpenAPIDeclaresTheLicense(t *testing.T) {
	doc, err := OpenAPI("https://drop.example.com")
	require.NoError(t, err)
	info := doc["info"].(map[string]any)
	require.Contains(t, info, "license", "redocly reports info-license when this is missing")
	license := info["license"].(map[string]any)
	require.Equal(t, "Apache-2.0", license["name"])
	require.Equal(t, "Apache-2.0", license["identifier"], "3.1 takes an SPDX identifier")
	require.NotContains(t, license, "url", "identifier and url are mutually exclusive")
}

// An operation the route table does not mount, or a route with no description, is a document that
// lies about the server. OpenAPI refuses to build one rather than emitting the gap.
func TestOpenAPIRefusesADocumentThatDisagreesWithTheRoutes(t *testing.T) {
	_, err := buildOpenAPI("https://drop.example.com",
		[]route{{"GET", "/api/v1/me", "getMe", nil}, {"GET", "/api/v1/nope", "getNope", nil}},
		map[string]operation{"getMe": {summary: "Current user", responses: object{"200": response("The caller.", nil)}}})
	require.ErrorContains(t, err, "getNope")

	_, err = buildOpenAPI("https://drop.example.com", nil,
		map[string]operation{"getMe": {summary: "Current user"}, "getDrop": {summary: "Drop"}})
	require.ErrorContains(t, err, "getDrop, getMe")
}

func TestResolvedSchemaInlinesReferences(t *testing.T) {
	s := ResolvedSchema("Drop")
	owner := s["properties"].(map[string]any)["owner"].(map[string]any)
	_, hasRef := owner["$ref"]
	require.False(t, hasRef)
	require.Equal(t, "object", owner["type"])
	require.Panics(t, func() { ResolvedSchema("Nope") })

	b, err := json.Marshal(s)
	require.NoError(t, err)
	require.NotContains(t, string(b), "$ref", "no reference is left at any depth")

	// Drop.currentDeploy is a Deploy, and Deploy.drop is a Drop again. The inlined Deploy under a
	// Drop drops that property, which the API never fills on a drop's own current deploy.
	cur := s["properties"].(map[string]any)["currentDeploy"].(map[string]any)
	var dep map[string]any
	for _, alt := range cur["oneOf"].([]any) {
		if alt.(map[string]any)["type"] == "object" {
			dep = alt.(map[string]any)
		}
	}
	require.NotNil(t, dep, "currentDeploy's Deploy branch is inlined")
	props := dep["properties"].(map[string]any)
	require.Contains(t, props, "version")
	require.NotContains(t, props, "drop")

	// A Deploy on its own keeps its drop, and there the cycle breaks the other way round: the
	// inlined Drop drops currentDeploy, the property whose schema names the Deploy again.
	d := ResolvedSchema("Deploy")
	drop := d["properties"].(map[string]any)["drop"].(map[string]any)
	require.Equal(t, "object", drop["type"])
	require.Contains(t, drop["properties"], "owner")
	require.NotContains(t, drop["properties"], "currentDeploy")
	require.NotContains(t, drop["required"], "currentDeploy", "a dropped property is not required either")
}

// TestTheDropTypeInAnswersIsAPlainString pins the response field as a string; the accepted values are
// declared on the request parameters (design 2026-10-02 section 4.4).
func TestTheDropTypeInAnswersIsAPlainString(t *testing.T) {
	b, err := OpenAPIYAML("https://drop.example.com")
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal(b, &doc))
	drop := doc["components"].(map[string]any)["schemas"].(map[string]any)["Drop"].(map[string]any)
	typ := drop["properties"].(map[string]any)["type"].(map[string]any)
	require.Equal(t, "string", typ["type"])
	require.NotContains(t, typ, "enum", "the enum belongs to the request parameters")
}

// A path template names its parameters as the parameters list does: the ServeMux's {path...}
// wildcard is written {path} in the document.
func TestOpenAPIPathTemplatesHaveNoWildcards(t *testing.T) {
	doc, err := OpenAPI("https://drop.example.com")
	require.NoError(t, err)
	for p := range doc["paths"].(map[string]any) {
		require.NotContains(t, p, "...", p)
	}
}
