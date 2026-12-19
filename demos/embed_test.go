package demos

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io/fs"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func unpack(t *testing.T, b []byte) *zip.Reader {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	require.NoError(t, err)
	return z
}

func read(t *testing.T, site fs.FS, name string) string {
	t.Helper()
	b, err := fs.ReadFile(site, name)
	require.NoError(t, err)
	return string(b)
}

func TestCatalogueAndStarters(t *testing.T) {
	links := Links{Dashboard: "https://drop.example.com", Sites: make(map[string]string)}
	slug := regexp.MustCompile(`^demo-[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	crossLink := regexp.MustCompile(`\bdata-demo\s*=\s*["']([^"']+)["']`)
	for _, d := range All {
		require.Regexp(t, slug, d.Slug)
		require.NotContains(t, d.Slug, "--")
		require.LessOrEqual(t, len(d.Slug), 53)
		require.NotContains(t, links.Sites, d.ID())
		links.Sites[d.ID()] = "https://" + d.Slug + ".drop.example.com"
	}
	require.Len(t, links.Sites, 13)
	require.Equal(t, "demo-welcome", All[len(All)-1].Slug)
	for _, d := range All {
		t.Run(d.Slug, func(t *testing.T) {
			require.NotEmpty(t, d.Title)
			require.NotEmpty(t, d.Guide.Prompt)
			require.NotEmpty(t, d.Guide.TryIt)
			require.NotEmpty(t, d.Guide.Intro)
			b, err := Zip(d, links)
			require.NoError(t, err)
			again, err := Zip(d, links)
			require.NoError(t, err)
			require.True(t, bytes.Equal(b, again), "the archive must be reproducible")
			z := unpack(t, b)
			require.Contains(t, read(t, z, "index.html"), "./shelf.js")
			require.Contains(t, read(t, z, "shelf.js"), d.Guide.TryIt)

			starter := unpack(t, []byte(read(t, z, "starter.zip")))
			page := read(t, starter, "index.html")
			require.NotContains(t, page, "./shelf.js")
			require.Contains(t, page, "links.js")
			script := read(t, starter, "links.js")
			require.Contains(t, script, links.Dashboard)
			// Check the HTML before links.js removes any undeclared destinations.
			for _, match := range crossLink.FindAllStringSubmatch(page, -1) {
				id := match[1]
				require.Contains(t, links.Sites, id)
				require.Contains(t, script, links.Sites[id], "missing destination for %s", match[0])
			}
			for _, id := range d.Related {
				require.Contains(t, links.Sites, id)
				require.Contains(t, script, links.Sites[id])
			}
			for _, f := range z.File {
				require.False(t, f.FileInfo().IsDir(), f.Name)
				if strings.HasSuffix(f.Name, ".js") || strings.HasSuffix(f.Name, ".html") {
					source := read(t, z, f.Name)
					require.NotContains(t, source, "studio-")
					require.NotContains(t, source, "localhost:8080")
				}
			}
			for _, name := range []string{"starter.zip", "shelf.js"} {
				_, err := starter.Open(name)
				require.ErrorIs(t, err, fs.ErrNotExist)
			}
			for _, name := range append([]string{"fonts.txt", "fonts.css", "geist.woff2", "instrument.woff2"}, d.Shared...) {
				require.NotEmpty(t, read(t, starter, name))
			}
			if d.ID() == "welcome" {
				var prompts map[string]string
				require.NoError(t, json.Unmarshal([]byte(read(t, starter, "prompts.json")), &prompts))
				require.Len(t, prompts, len(All)-1)
				for id := range prompts {
					require.NotEmpty(t, read(t, starter, id+".webp"))
				}
			}
			if d.NeedsConnectors || d.NeedsTracker {
				queries := read(t, starter, "_dropshelf/queries.yaml")
				require.Equal(t, queries, read(t, z, "_dropshelf/queries.yaml"))
				if d.NeedsTracker {
					require.Contains(t, queries, "source: demo-tracker")
					require.Contains(t, queries, "tool: list_issues")
					require.Contains(t, queries, "tool: issue_summary")
				} else {
					require.Contains(t, queries, "source: demo-warehouse")
				}
			}
		})
	}
}

func TestGeneratedFromLinksMatchesWhatChangesInWelcome(t *testing.T) {
	welcome := All[len(All)-1]
	links := Links{Dashboard: "https://drop.example.com", Sites: map[string]string{}}
	before, err := Build(welcome, links)
	require.NoError(t, err)
	links.Sites["issues"] = "https://demo-issues.drop.example.com"
	after, err := Build(welcome, links)
	require.NoError(t, err)
	require.Len(t, after, len(before))
	for name, data := range before {
		require.Contains(t, after, name)
		require.Equal(t, !bytes.Equal(data, after[name]), GeneratedFromLinks(name), name)
	}
}

func TestWelcomeOnlyOffersAvailableDemos(t *testing.T) {
	links := Links{Dashboard: "https://example.com", Sites: map[string]string{
		"map": "https://demo-map.drop.example.com", "welcome": "https://demo-welcome.drop.example.com",
	}}
	welcome := All[len(All)-1]
	b, err := Zip(welcome, links)
	require.NoError(t, err)
	z := unpack(t, b)
	var prompts map[string]string
	require.NoError(t, json.Unmarshal([]byte(read(t, z, "prompts.json")), &prompts))
	require.Len(t, prompts, 1)
	require.NotEmpty(t, prompts["map"])
	require.NotContains(t, read(t, z, "links.js"), "demo-issues")
	page := read(t, z, "welcome.js")
	require.Contains(t, page, ".me()")
	require.NotContains(t, page, "dropshelf.db")
}

func TestDemoRequirements(t *testing.T) {
	var db, assets, warehouse, tracker []string
	for _, d := range All {
		if d.NeedsDB {
			db = append(db, d.ID())
		}
		if d.NeedsAssets {
			assets = append(assets, d.ID())
		}
		if d.NeedsConnectors {
			warehouse = append(warehouse, d.ID())
		}
		if d.NeedsTracker {
			tracker = append(tracker, d.ID())
		}
	}
	require.ElementsMatch(t, []string{"all-hands", "photo-wall", "quiz", "review", "incident", "lunch", "retro"}, db)
	require.Equal(t, []string{"photo-wall"}, assets)
	require.Equal(t, []string{"signups"}, warehouse)
	require.Equal(t, []string{"issues"}, tracker)
}

// Member names, questions, captions and MCP answers must be written as text.
func TestVisitorDataAsText(t *testing.T) {
	for _, path := range []string{"all-hands/index.html", "photo-wall/index.html", "issues/desk.js"} {
		page := read(t, files, "sites/"+path)
		for _, sink := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "srcdoc", "createContextualFragment"} {
			require.NotContains(t, page, sink, path)
		}
	}
	qa := read(t, files, "sites/all-hands/index.html")
	require.Contains(t, qa, "dropshelf.users(")
	require.Contains(t, qa, "upvotes.put(me.id,")
	wall := read(t, files, "sites/photo-wall/index.html")
	require.Contains(t, wall, "dropshelf.users(")
	require.Contains(t, wall, "dropshelf.assets.upload(")
	for _, collection := range []string{"board", "photos", "notes", "edits"} {
		require.Contains(t, wall, "dropshelf.db.collection('"+collection+"')")
	}
	seeds, err := fs.Glob(files, "sites/photo-wall/seed/*.jpg")
	require.NoError(t, err)
	require.Len(t, seeds, 12)
	require.Contains(t, read(t, files, "sites/issues/desk.js"), "dropshelf.connect('demo-tracker')")
	require.Contains(t, read(t, files, "sites/signups/growth.js"), "dropshelf.connect('demo-warehouse')")
}

// A demo whose page saves documents lists queries on them. Its guide keeps the page's own sample,
// and a build for an instance that cannot read such a query leaves the file out of the site and of
// the starter kit, so the kit still publishes there.
func TestDocumentQueriesAreLeftOutWhereTheyCannotRun(t *testing.T) {
	links := Links{Dashboard: "https://shelf.example", Sites: map[string]string{"welcome": "https://shelf.example/drops/demo-welcome"}}
	var got []string
	for _, d := range All {
		if !d.ListsDocuments() {
			continue
		}
		got = append(got, d.ID())
		require.True(t, d.NeedsDB, d.ID())
		site, err := Build(d, links)
		require.NoError(t, err)
		queries := string(site["_dropshelf/queries.yaml"])
		require.Contains(t, queries, "collection: ", d.ID())
		require.NotContains(t, queries, "source:", d.ID())
		require.Equal(t, queries, read(t, unpack(t, site["starter.zip"]), "_dropshelf/queries.yaml"))
		require.NotEmpty(t, d.Guide.Sample, d.ID())
		sample, err := json.Marshal(d.Guide.Sample)
		require.NoError(t, err)
		require.Contains(t, string(site["shelf.js"]), string(sample), "%s: the guide shows the page's own sample", d.ID())
		require.NotContains(t, string(site["shelf.js"]), "collection: ", d.ID())

		d.WithoutQueries = true
		bare, err := Build(d, links)
		require.NoError(t, err)
		require.NotContains(t, bare, "_dropshelf/queries.yaml")
		_, err = unpack(t, bare["starter.zip"]).Open("_dropshelf/queries.yaml")
		require.ErrorIs(t, err, fs.ErrNotExist, d.ID())
		require.Len(t, bare, len(site)-1)
	}
	require.ElementsMatch(t, []string{"all-hands", "review", "lunch", "retro"}, got)
	for _, d := range All {
		if d.NeedsConnectors || d.NeedsTracker {
			require.False(t, d.ListsDocuments(), d.ID())
		}
	}
}
