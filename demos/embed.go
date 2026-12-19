// Package demos builds the example drops shipped with dropshelf-server.
// Each site has its own source directory. The installer adds shared files,
// links for this instance and a downloadable copy of the site.
package demos

import (
	"archive/zip"
	"bytes"
	"embed"
	"encoding/json"
	"io/fs"
	"maps"
	"slices"
	"strings"
)

// Name _dropshelf explicitly so embedding includes query files but skips hidden files.
//
//go:embed catalogue.json sites sites/*/_dropshelf shared
var files embed.FS

// The system user that owns the demos is disabled from the moment it is created.
// Its identity row is also the install marker.
const (
	Subject = "demo|system"
	Email   = "demo@dropshelf.invalid"
	Name    = "dropshelf demo"
)

// Demo describes a site, its prerequisites and its guide in the gallery.
type Demo struct {
	Slug            string
	Title           string
	NeedsDB         bool
	NeedsAssets     bool
	NeedsConnectors bool // requires the demo warehouse
	NeedsTracker    bool // requires the demo MCP tracker
	Docs            []Doc
	Shared          []string
	Related         []string // links to other examples, besides the shared link to Welcome
	Guide           guide
	// WithoutQueries builds a demo that ListsDocuments without its queries file, for an instance
	// that cannot read such a query. The installer sets it; the catalogue does not.
	WithoutQueries bool `json:"-"`
}

const queriesFile = "_dropshelf/queries.yaml"

// ListsDocuments reports whether the demo lists queries on the documents its own page saves. Such
// a demo needs no source an admin sets up, and works without its queries.
func (d Demo) ListsDocuments() bool {
	if d.NeedsConnectors || d.NeedsTracker {
		return false
	}
	_, err := fs.Stat(files, "sites/"+d.ID()+"/"+queriesFile)
	return err == nil
}

type guide struct {
	TryIt  string `json:"tryit"`
	Prompt string `json:"prompt"`
	Intro  string `json:"intro"`
	Sample string `json:"sample"`
}

// ID is the site's directory name and its key in the gallery.
func (d Demo) ID() string { return strings.TrimPrefix(d.Slug, "demo-") }

// Doc is a starting document written as the demo owner.
type Doc struct {
	Collection, ID string
	Data           json.RawMessage
}

// All is the catalogue in install order.
var All []Demo

func init() {
	b, err := files.ReadFile("catalogue.json")
	if err != nil {
		panic(err)
	}
	if err := json.Unmarshal(b, &All); err != nil {
		panic(err)
	}
}

// Links holds the dashboard origin and the URLs of the available demos, keyed by ID.
type Links struct {
	Dashboard string            `json:"dashboard"`
	Sites     map[string]string `json:"sites"`
}

// Site holds the files that will be published at the root of one drop.
type Site map[string][]byte

const (
	linksFile   = "links.js"
	promptsFile = "prompts.json"
	starterFile = "starter.zip"
)

// GeneratedFromLinks reports which files can change when a demo becomes
// available. The starter contains the links and, for Welcome, the prompts.
func GeneratedFromLinks(name string) bool {
	return name == linksFile || name == promptsFile || name == starterFile
}

// Zip packages the site for the deploy service.
func (s Site) Zip() ([]byte, error) { return archive(s) }

// Zip builds and packages one demo.
func Zip(d Demo, links Links) ([]byte, error) {
	site, err := Build(d, links)
	if err != nil {
		return nil, err
	}
	return site.Zip()
}

// Build creates the standalone starter before adding the guide. Only Welcome
// needs the whole gallery. Adding a connector should not change unrelated sites.
func Build(d Demo, links Links) (Site, error) {
	if d.ID() != "welcome" {
		sites := make(map[string]string)
		for _, id := range append([]string{"welcome"}, d.Related...) {
			if url := links.Sites[id]; url != "" {
				sites[id] = url
			}
		}
		links.Sites = sites
	}
	site := make(Site)
	root := "sites/" + d.ID()
	err := fs.WalkDir(files, root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		name := strings.TrimPrefix(p, root+"/")
		if name == queriesFile && d.WithoutQueries && d.ListsDocuments() {
			return nil
		}
		site[name], err = files.ReadFile(p)
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, name := range append([]string{"fonts.css", "fonts.txt", "geist.woff2", "instrument.woff2", linksFile}, d.Shared...) {
		site[name], err = files.ReadFile("shared/" + name)
		if err != nil {
			return nil, err
		}
	}
	urls, err := json.Marshal(links)
	if err != nil {
		return nil, err
	}
	site[linksFile] = append([]byte("const demo = "+string(urls)+"\n"), site[linksFile]...)
	if d.ID() == "welcome" {
		prompts := make(map[string]string)
		for _, other := range All {
			if other.ID() != d.ID() && links.Sites[other.ID()] != "" {
				prompts[other.ID()] = other.Guide.Prompt
			}
		}
		site[promptsFile], err = json.Marshal(prompts)
		if err != nil {
			return nil, err
		}
	}
	starter, err := archive(site)
	if err != nil {
		return nil, err
	}
	site[starterFile] = starter
	// A demo on a source shows its queries in the guide. One that lists its own documents keeps
	// the page's sample.
	if queries, ok := site[queriesFile]; ok && !d.ListsDocuments() {
		d.Guide.Sample = string(queries)
	}
	meta, err := json.Marshal(struct {
		guide
		ID   string `json:"id"`
		Name string `json:"name"`
	}{d.Guide, d.ID(), d.Title})
	if err != nil {
		return nil, err
	}
	shelf, err := files.ReadFile("shared/shelf.js")
	if err != nil {
		return nil, err
	}
	site["shelf.js"] = append([]byte("const demoGuide = "+string(meta)+";\n"), shelf...)
	site["index.html"] = bytes.Replace(site["index.html"], []byte("<title>"), []byte("<script defer src=\"./shelf.js\"></script>\n<title>"), 1)
	return site, nil
}

// Sort the entries so repeated installs produce the same archive.
func archive(site map[string][]byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range slices.Sorted(maps.Keys(site)) {
		w, err := zw.Create(name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(site[name]); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
