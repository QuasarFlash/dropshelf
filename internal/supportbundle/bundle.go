// Package supportbundle writes the archive an operator sends a maintainer when the doctor's report
// is not enough. Only the files registered here go in, each made for the bundle from what the
// instance records about itself: nothing is collected and then filtered.
package supportbundle

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dropshelf/dropshelf/internal/servercheck"
	"github.com/dropshelf/dropshelf/internal/version"
)

// Section is one file of the bundle.
type Section struct {
	Name  string // the file's name in the archive, "database.json"
	About string // one line for MANIFEST.txt
	Fill  func(ctx context.Context, e *servercheck.Env) ([]byte, error)
}

// sectionTimeout is the longest one file may take to fill.
const sectionTimeout = 30 * time.Second

var (
	mu       sync.Mutex
	sections []Section
)

// Register adds a file to the bundle. Other code may register one. A name that is not a plain file
// name, or that is already registered, is a mistake in the program, and panics.
func Register(s Section) {
	mu.Lock()
	defer mu.Unlock()
	if s.Name == "" || s.Name == "." || s.Name == ".." || strings.ContainsAny(s.Name, `/\`) {
		panic(fmt.Sprintf("supportbundle: %q is not a file name", s.Name))
	}
	if s.Name == "MANIFEST.txt" || slices.ContainsFunc(sections, func(o Section) bool { return o.Name == s.Name }) {
		panic("supportbundle: " + s.Name + " is registered twice")
	}
	sections = append(sections, s)
}

// Sections is every registered file, in the order they are written.
func Sections() []Section {
	mu.Lock()
	defer mu.Unlock()
	return slices.Clone(sections)
}

// unregister takes a file out again, for a test that registered one.
func unregister(name string) {
	mu.Lock()
	defer mu.Unlock()
	sections = slices.DeleteFunc(sections, func(s Section) bool { return s.Name == name })
}

// Summary is what Write wrote: how many files, the archive's size, and each file it could not fill
// with the reason.
type Summary struct {
	Files   int
	Bytes   int64
	Missing map[string]string
}

type filled struct {
	name string
	body []byte
}

// Write writes a gzipped tar of every registered file under one folder,
// dropshelf-support-<UTC time>/, with MANIFEST.txt first. A file that cannot be filled is left out
// and the manifest says why, with every secret the instance is configured with taken out of the
// reason; only a failure to write the archive is an error.
func Write(ctx context.Context, w io.Writer, e *servercheck.Env, now time.Time) (Summary, error) {
	s := Summary{Missing: map[string]string{}}
	ctx = context.WithValue(ctx, diagnosticsKey{}, &diagnosticsMemo{})
	var files []filled
	all := Sections()
	for _, sec := range all {
		body, err := fill(ctx, sec, e)
		if err != nil {
			s.Missing[sec.Name] = oneLine(e.Redact(err.Error()))
			continue
		}
		files = append(files, filled{sec.Name, body})
	}
	manifest := manifestText(now, all, s.Missing)
	files = append([]filled{{"MANIFEST.txt", []byte(manifest)}}, files...)

	cw := &countingWriter{w: w}
	zw := gzip.NewWriter(cw)
	tw := tar.NewWriter(zw)
	folder := "dropshelf-support-" + now.UTC().Format("20060102T150405Z") + "/"
	for _, f := range files {
		h := &tar.Header{Name: folder + f.name, Mode: 0o644, Size: int64(len(f.body)), ModTime: now.UTC(), Typeflag: tar.TypeReg, Format: tar.FormatPAX}
		if err := tw.WriteHeader(h); err != nil {
			return s, err
		}
		if _, err := tw.Write(f.body); err != nil {
			return s, err
		}
	}
	if err := tw.Close(); err != nil {
		return s, err
	}
	if err := zw.Close(); err != nil {
		return s, err
	}
	s.Files, s.Bytes = len(files), cw.n
	return s, nil
}

// fill makes one file in its own time, and turns a panic into a reason.
func fill(ctx context.Context, sec Section, e *servercheck.Env) (body []byte, err error) {
	ctx, cancel := context.WithTimeout(ctx, sectionTimeout)
	defer cancel()
	defer func() {
		if recover() != nil {
			body, err = nil, fmt.Errorf("the file could not be made")
		}
	}()
	return sec.Fill(ctx, e)
}

// never is what no bundle holds, as the manifest lists it.
var never = []string{
	"drop files",
	"document data",
	"query text",
	"member emails",
	"drop names and addresses",
	"tokens",
	"secrets",
	"logs",
}

func manifestText(now time.Time, all []Section, missing map[string]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "dropshelf support bundle, made %s by dropshelf %s.\n", now.UTC().Format(time.RFC3339), version.Version)
	b.WriteString("It holds this instance's real hostnames, in config.yaml, doctor.json and metrics.txt,\n")
	b.WriteString("and the names admins gave its connector sources, in doctor.json, env.txt and metrics.txt.\n")
	b.WriteString("Read every file before you send it: each is plain text you can edit or delete.\n")
	b.WriteString("Send it only where a maintainer asks you to, never to a public issue.\n\n")
	width := 0
	for _, s := range all {
		width = max(width, len(s.Name))
	}
	b.WriteString("Files:\n")
	for _, s := range all {
		if _, gone := missing[s.Name]; !gone {
			fmt.Fprintf(&b, "  %-*s  %s\n", width, s.Name, s.About)
		}
	}
	if len(missing) > 0 {
		b.WriteString("\nLeft out:\n")
		for _, s := range all {
			if why, gone := missing[s.Name]; gone {
				fmt.Fprintf(&b, "  %s could not be filled: %s\n", s.Name, why)
				fmt.Fprintf(&b, "  %-*s  (%s)\n", width, "", s.About)
			}
		}
	}
	b.WriteString("\nNever included:\n")
	for _, n := range never {
		b.WriteString("  " + n + "\n")
	}
	return b.String()
}

// oneLine keeps a reason on one line of the manifest.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
