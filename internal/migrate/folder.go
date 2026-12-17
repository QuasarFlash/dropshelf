package migrate

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

// An Artifact is artifact.json: what the platform says about the exported page.
type Artifact struct {
	Source       string          `json:"source"`
	Slug         string          `json:"slug,omitempty"`
	Title        string          `json:"title,omitempty"`
	Version      string          `json:"version,omitempty"`
	Contract     string          `json:"contract,omitempty"`
	Type         string          `json:"type,omitempty"`
	Read         string          `json:"read,omitempty"`
	ExportedBy   string          `json:"exported_by,omitempty"`
	Capabilities json.RawMessage `json:"capabilities,omitempty"`
	Assets       []ArtifactAsset `json:"assets,omitempty"`
}

// An ArtifactAsset is one uploaded file of the page: File is where the export saved it.
type ArtifactAsset struct {
	ID          string `json:"id"`
	File        string `json:"file"`
	ContentType string `json:"content_type,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
}

// typeDashboard is the one typed artifact that can be converted. Its page is kept as documents,
// which the export saves under files/.
const typeDashboard = "Data"

// A Folder is an export on disk.
type Folder struct {
	Dir      string
	Artifact Artifact
}

// A FolderError is something wrong with the export: which file of the folder, the line when it has
// one, and what is wrong with it.
type FolderError struct {
	File string
	Line int
	Msg  string
}

func (e *FolderError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("%s:%d: %s", e.File, e.Line, e.Msg)
	}
	return e.File + ": " + e.Msg
}

// Open reads the export in dir.
func Open(dir string) (*Folder, error) {
	const name = "artifact.json"
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return nil, &FolderError{File: name, Msg: dir + " is not a folder"}
	}
	b, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, &FolderError{File: name, Msg: "not found in " + dir + ": this is not an exported page"}
	}
	if err != nil {
		return nil, err
	}
	f := &Folder{Dir: dir}
	if err := json.Unmarshal(bytes.TrimPrefix(b, byteOrderMark), &f.Artifact); err != nil {
		return nil, &FolderError{File: name, Msg: "not a JSON object this command can read: " + err.Error()}
	}
	if f.Artifact.Source == "" {
		return nil, &FolderError{File: name, Msg: "it names no source, the platform the page was exported from"}
	}
	if err := f.checkAssets(); err != nil {
		return nil, err
	}
	// An artifact of a type that is not converted is only named, so its files need not be here.
	if f.Artifact.Type == "" || f.Artifact.Type == typeDashboard {
		st, err := os.Lstat(filepath.Join(dir, f.Root()))
		switch {
		case err == nil && st.Mode()&fs.ModeSymlink != 0:
			return nil, linkError(f.Root())
		case err != nil || !st.IsDir():
			return nil, &FolderError{File: f.Root(), Msg: "no such directory in the export: it holds the page's files"}
		}
	}
	return f, nil
}

// byteOrderMark is what some editors put before a file's text.
var byteOrderMark = []byte("\ufeff")

// linkError refuses a symbolic link. A link would hide a page's code from the scan, or bring in a
// file from outside the folder.
func linkError(name string) error {
	return &FolderError{File: name, Msg: "is a symbolic link: an export holds its own files"}
}

// checkAssets refuses an upload whose file is not a file of the folder, or that another one's id
// names: the ids are what the documents are rewritten by.
func (f *Folder) checkAssets() error {
	const name = "artifact.json"
	seen := map[string]bool{}
	for _, x := range f.Artifact.Assets {
		switch {
		case x.ID == "":
			return &FolderError{File: name, Msg: fmt.Sprintf("the asset with the file %q has no id", x.File)}
		case seen[x.ID]:
			return &FolderError{File: name, Msg: "two assets have the id " + x.ID}
		case !filepath.IsLocal(filepath.FromSlash(x.File)) || path.Clean(x.File) == ".":
			return &FolderError{File: name, Msg: fmt.Sprintf("the asset %s names the file %q, which is not a file inside the folder", x.ID, x.File)}
		case !strings.HasPrefix(path.Clean(x.File), "assets/"):
			return &FolderError{File: name, Msg: fmt.Sprintf("the asset %s names the file %q: an upload is under assets/, and nothing else of the folder is sent", x.ID, x.File)}
		}
		seen[x.ID] = true
		at := f.Dir
		for _, part := range strings.Split(path.Clean(x.File), "/") {
			at = filepath.Join(at, part)
			if st, err := os.Lstat(at); err == nil && st.Mode()&fs.ModeSymlink != 0 {
				return linkError(x.File)
			}
		}
	}
	return nil
}

// Root is the directory of the page's own files, inside the folder.
func (f *Folder) Root() string {
	if f.Artifact.Type == typeDashboard {
		return "files"
	}
	return "site"
}

// codeExts are the files that can hold a call, and stylesheets, which can name an upload.
var codeExts = []string{".html", ".htm", ".js", ".mjs", ".jsx", ".ts", ".tsx", ".css", ".cjs", ".mts", ".cts", ".xhtml", ".svg"}

// notPushed are directories a push never sends, the CLI's own among them.
var notPushed = []string{".dropshelf", ".git", "node_modules"}

// Files are the pages, scripts and stylesheets under Root, relative to it, with forward slashes, sorted.
func (f *Folder) Files() ([]string, error) { return CodeFiles(filepath.Join(f.Dir, f.Root())) }

// CodeFiles are the pages, scripts and stylesheets under root, relative to it, with forward slashes,
// sorted. A root that does not exist has none. What a push leaves out is not looked in.
func CodeFiles(root string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && slices.Contains(notPushed, d.Name()) {
			return fs.SkipDir
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.Type()&fs.ModeSymlink != 0 {
			return linkError(path.Join(filepath.Base(root), rel))
		}
		if !d.IsDir() && slices.Contains(codeExts, strings.ToLower(filepath.Ext(p))) {
			files = append(files, rel)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	slices.Sort(files)
	return files, err
}

// A Doc is one exported document: its fields, and the full path the platform kept it at. Private is
// a document only its own person could read there.
type Doc struct {
	ID      string
	Data    map[string]any
	Path    string
	Private bool
}

// privateRoot is where the platform keeps each person's private documents.
const privateRoot = "data/users"

// PrivatePath says whether a document or collection at p was private to one person.
func PrivatePath(p string) bool { return p == privateRoot || strings.HasPrefix(p, privateRoot+"/") }

// privateFile holds the exporting person's own private documents, each line with its path.
const privateFile = "data/_private.jsonl"

// Docs are the exported documents by the path of their collection. data/votes.jsonl is the
// collection votes, and a file deeper under data/ the collection of its path. Anything else there is
// refused, since a file passed over would be documents lost without a word.
func (f *Folder) Docs() (map[string][]Doc, error) {
	docs := map[string][]Doc{}
	root := filepath.Join(f.Dir, "data")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			return err
		}
		rel, err := filepath.Rel(f.Dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			return linkError(rel)
		case d.IsDir() || strings.HasPrefix(d.Name(), "."):
			return nil
		case !strings.EqualFold(filepath.Ext(p), ".jsonl"):
			return &FolderError{File: rel, Msg: "is not a .jsonl file: a collection is saved as data/<collection>.jsonl, one document a line"}
		}
		if coll := strings.TrimPrefix(rel, "data/"); rel != privateFile && strings.Count(coll, "/")%2 == 1 {
			msg := "a collection's path has an odd number of parts, and this one is a document's"
			if strings.HasPrefix(coll, "users/") {
				msg = "a person's private documents go in " + privateFile + ", each with its path"
			}
			return &FolderError{File: rel, Msg: msg}
		}
		return readDocs(p, rel, docs)
	})
	if err != nil {
		return nil, err
	}
	return docs, nil
}

// readDocs reads one .jsonl file into docs. name is its path in the folder.
func readDocs(file, name string, docs map[string][]Doc) error {
	in, err := os.Open(file)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	coll := strings.TrimPrefix(name[:len(name)-len(".jsonl")], "data/")
	r := bufio.NewReader(in)
	had := map[string]Doc{}
	for n := 1; ; n++ {
		line, err := r.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if n == 1 {
			line = bytes.TrimPrefix(line, byteOrderMark)
		}
		if len(bytes.TrimSpace(line)) > 0 {
			d, msg := parseDoc(line)
			at := coll
			if msg == "" && name == privateFile {
				at, msg = privateCollection(d)
			}
			if msg != "" {
				return &FolderError{File: name, Line: n, Msg: msg}
			}
			d.Path = at + "/" + d.ID
			d.Private = PrivatePath(at)
			before, repeated := had[d.Path]
			if repeated && !reflect.DeepEqual(before.Data, d.Data) {
				return &FolderError{File: name, Line: n, Msg: "a second document with the id " + d.ID + ", and it differs from the first"}
			}
			if !repeated {
				had[d.Path] = d
				docs[at] = append(docs[at], d)
			}
		}
		if err != nil {
			return nil
		}
	}
}

// parseDoc reads one line, {"id", "data", ...}, and says what is wrong with it otherwise. Numbers
// stay as they were written: a large one would lose digits as a float.
func parseDoc(line []byte) (Doc, string) {
	var v struct {
		ID   string         `json:"id"`
		Path string         `json:"path"`
		Data map[string]any `json:"data"`
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return Doc{}, "not a JSON document as the platform gives it: " + err.Error()
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Doc{}, "not a JSON document alone on its line"
	}
	if v.ID == "" {
		return Doc{}, "the document has no id"
	}
	if v.Data == nil {
		return Doc{}, "the document has no data"
	}
	return Doc{ID: v.ID, Data: v.Data, Path: v.Path}, ""
}

// privateCollection is the collection a private line belongs to. Its path is the document's own, which
// ends in its id, or its collection's: the first has an even number of segments and the second an
// odd number. A path that is not plainly one of them is refused, since what is private is decided by
// it.
func privateCollection(d Doc) (string, string) {
	if d.Path == "" {
		return "", "the private document has no path"
	}
	segments := strings.Split(d.Path, "/")
	ok := len(segments) >= 3 && PrivatePath(d.Path)
	for _, s := range segments {
		ok = ok && s != "" && s != "." && s != ".."
	}
	named := segments[len(segments)-1] == d.ID
	switch {
	case ok && named && len(segments)%2 == 0:
		return strings.Join(segments[:len(segments)-1], "/"), ""
	case ok && !named && len(segments)%2 == 1:
		return d.Path, ""
	}
	return "", fmt.Sprintf("the path %q is not a private document's: it is data/users/<person>/..., ending in the document's id", d.Path)
}

// A Person is who an id there is, as the platform's tools or the page's owner say.
type Person struct {
	Email string `json:"email"`
	Name  string `json:"name"`
}

// People are people.json: the people the export knows by email, by their ids there. It may be missing.
func (f *Folder) People() (map[string]Person, error) {
	const name = "people.json"
	at := filepath.Join(f.Dir, name)
	if st, err := os.Lstat(at); err == nil && st.Mode()&fs.ModeSymlink != 0 {
		return nil, linkError(name)
	}
	b, err := os.ReadFile(at)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var people map[string]Person
	if err := json.Unmarshal(bytes.TrimPrefix(b, byteOrderMark), &people); err != nil {
		return nil, &FolderError{File: name, Msg: `is not {"<id>": {"email": "...", "name": "..."}}: ` + err.Error()}
	}
	return people, nil
}
