package cli

import (
	"bytes"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/dropshelf/dropshelf/internal/client"
)

// dropshelf fetch: one request to the drop's own address, signed in as the member the CLI is signed
// in as. It is how an agent without a browser session reads a page as the drop serves it and calls
// the routes the page's script calls, /_dropshelf/me, the documents and the assets, on the live drop
// or on a draft's preview. It runs no JavaScript: it shows what the page is sent, not what it draws.

func init() {
	commands["fetch"] = command{(*app).fetchCmd, "request a path on the drop's own address, signed in as you: fetch [path] [-X METHOD] [--data TEXT | --file PATH] [--version N] [-i]"}
}

// dropHost is the address that serves a version of the drop. With no version it is the live one's, and
// on a drop that has only drafts the newest one's that has an address: every address of a drop has the
// same data behind it.
func (a *app) dropHost(c *client.Client, d *client.Drop, version string) (string, error) {
	if version == "" && d.CurrentDeploy != nil {
		return d.URL, nil
	}
	versions, err := c.Versions(a.ctx, d.Slug)
	if err != nil {
		return "", err
	}
	if version == "" {
		for _, v := range versions {
			if u := client.Val(v.PreviewURL); u != "" {
				return u, nil
			}
		}
		return "", failure("%s has no version with an address yet: push it first", d.Slug)
	}
	v, err := findVersion(versions, version)
	if err != nil {
		return "", err
	}
	switch {
	case v.Live:
		return d.URL, nil
	case client.Val(v.PreviewURL) == "":
		return "", failure("v%d of %s has no preview address: dropshelf versions lists the versions that are kept", v.Version, d.Slug)
	}
	return *v.PreviewURL, nil
}

func (a *app) fetchCmd(args []string) error {
	fs := a.flags("fetch")
	method := fs.String("X", "", "the method; GET when omitted, POST with --data or --file")
	data := fs.String("data", "", "the request body, sent as application/json; - reads it from stdin")
	file := fs.String("file", "", "a file to send as the body, as an upload to /_dropshelf/assets takes it")
	ctype := fs.String("type", "", "the body's content type, when it is not JSON or not what the file's name says")
	version := fs.String("version", "", "request a version's preview address instead of the live drop")
	out := fs.String("o", "", "write the answer's body to this file instead of the terminal")
	include := fs.Bool("i", false, "print the answer's status line and headers before its body")
	var headers multi
	fs.Var(&headers, "H", "a request header, as Name: value; may be repeated")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return usage("fetch takes one path: dropshelf fetch /_dropshelf/me")
	}
	if *data != "" && *file != "" {
		return usage("fetch takes --data or --file, not both")
	}
	reqPath := "/"
	if len(pos) == 1 {
		reqPath = pos[0]
	}
	if !strings.HasPrefix(reqPath, "/") || strings.HasPrefix(reqPath, "//") {
		return usage("fetch takes a path on the drop's own address, such as / or /_dropshelf/me, not %q", reqPath)
	}
	header := http.Header{}
	for _, h := range headers {
		name, value, ok := strings.Cut(h, ":")
		if !ok || strings.TrimSpace(name) == "" {
			return usage("-H takes a header as Name: value, not %q", h)
		}
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "authorization":
			return usage("fetch signs in as you; it takes no Authorization header")
		case "host", "user-agent":
			return usage("fetch sets the %s header itself", strings.TrimSpace(name))
		}
		header.Add(strings.TrimSpace(name), strings.TrimSpace(value))
	}
	var body io.Reader
	size := int64(-1)
	switch {
	case *data != "":
		text := *data
		if text == "-" {
			b, err := io.ReadAll(a.input())
			if err != nil {
				return err
			}
			text = string(b)
		}
		body, size = strings.NewReader(text), int64(len(text))
		if header.Get("Content-Type") == "" {
			header.Set("Content-Type", "application/json")
		}
	case *file != "":
		path := *file
		if !filepath.IsAbs(path) {
			path = filepath.Join(a.env.Dir, path)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		body, size = bytes.NewReader(b), int64(len(b))
		if header.Get("Content-Type") == "" {
			t := mime.TypeByExtension(filepath.Ext(path))
			if t == "" {
				t = "application/octet-stream"
			}
			header.Set("Content-Type", t)
		}
		if header.Get("X-Dropshelf-Filename") == "" {
			header.Set("X-Dropshelf-Filename", url.PathEscape(filepath.Base(path)))
		}
	}
	if *ctype != "" {
		header.Set("Content-Type", *ctype)
	}
	m := strings.ToUpper(*method)
	if m == "" {
		m = http.MethodGet
		if body != nil {
			m = http.MethodPost
		}
	}
	c, slug, err := a.dbClient()
	if err != nil {
		return err
	}
	d, err := c.Drop(a.ctx, slug)
	if err != nil {
		return err
	}
	if *version == "" && d.CurrentDeploy == nil {
		// A draft is never read for the live drop unasked.
		return failure("%s has no live version yet: dropshelf fetch %s --version N reads a draft's preview, and dropshelf versions lists them", slug, reqPath)
	}
	host, err := a.dropHost(c, d, *version)
	if err != nil {
		return err
	}
	res, err := c.DropRequest(a.ctx, host, m, reqPath, body, size, header)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	answer, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(res.Header))
	shown := map[string]string{}
	for name, values := range res.Header {
		names = append(names, name)
		shown[name] = strings.Join(values, ", ")
	}
	sort.Strings(names)
	doc := map[string]any{"status": res.StatusCode, "contentType": res.Header.Get("Content-Type"), "url": host + reqPath, "headers": shown}
	loc := res.Header.Get("Location")
	if loc != "" {
		doc["location"] = loc
	}
	var fail error
	switch {
	case res.StatusCode == http.StatusUnauthorized:
		fail = &exitError{code: ExitSignIn, msg: fmt.Sprintf("%s %s answered %s: the drop's address did not accept your sign-in; run dropshelf login, or check DROPSHELF_TOKEN", m, reqPath, res.Status)}
	case res.StatusCode >= 300 && res.StatusCode < 400 && loc != "":
		fail = failure("%s %s answered %s to %s; a redirect is not followed", m, reqPath, res.Status, loc)
	case res.StatusCode >= 400:
		fail = failure("%s %s answered %s", m, reqPath, res.Status)
	}
	// A refusal never replaces the file: -o is written when the answer is the thing asked for.
	saved := *out != "" && fail == nil
	if saved {
		path := *out
		if !filepath.IsAbs(path) {
			path = filepath.Join(a.env.Dir, path)
		}
		if err := os.WriteFile(path, answer, 0o644); err != nil {
			return err
		}
		doc["savedTo"] = path
	}
	switch {
	case saved:
	case utf8.Valid(answer):
		doc["body"] = string(answer)
	default:
		// JSON would mangle bytes that are not text.
		doc["bodyOmitted"] = "the body is not text: write it to a file with -o"
	}
	if a.json {
		if fail != nil {
			return detailed(fail, doc)
		}
		return a.out(doc, "")
	}
	if *include {
		var head strings.Builder
		fmt.Fprintf(&head, "%s %s\n", res.Proto, res.Status)
		for _, name := range names {
			fmt.Fprintf(&head, "%s: %s\n", name, shown[name])
		}
		head.WriteString("\n")
		if _, err := io.WriteString(a.env.Stdout, head.String()); err != nil {
			return err
		}
	} else if fail == nil && len(answer) == 0 {
		// A write that answers nothing, a delete for one, is said to have worked.
		a.note("%s %s answered %s.", m, reqPath, res.Status)
	}
	// The body as it came, binary included, and nothing else on stdout: it may be piped.
	if !saved {
		if _, err := a.env.Stdout.Write(answer); err != nil {
			return err
		}
		if len(answer) > 0 && !bytes.HasSuffix(answer, []byte("\n")) && a.env.IsTerminal {
			_, _ = fmt.Fprintln(a.env.Stdout)
		}
	}
	return fail
}
