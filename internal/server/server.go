// Package server routes by path first (ops), then by host (control plane or drop), per spec section 5.1.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dropshelf/dropshelf/internal/serve"
	slugName "github.com/dropshelf/dropshelf/internal/slug"
)

type Class string

const (
	ClassControl Class = "control"
	ClassDrop    Class = "drop"
	ClassNone    Class = ""
)

// parseVersionLabel reads the "v7" half of a preview label, or 0. It is deliberately strict: exactly
// "v" then one to seven digits, no leading zero, so each version has one spelling and one address.
// strconv alone would accept "+7", "v007" and an eight-digit number PreviewURL would refuse to
// build, and the two ends have to agree or an address the dashboard prints is one the router rejects.
func parseVersionLabel(s string) int {
	if len(s) < 2 || len(s) > 8 || s[0] != 'v' {
		return 0
	}
	digits := s[1:]
	if digits[0] == '0' {
		return 0
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0
		}
	}
	n, err := strconv.Atoi(digits)
	if err != nil {
		return 0
	}
	return n
}

// Classify strips any port and decides whether host is the control plane, a drop, or neither. For a
// drop it returns the slug, and the version number when the host is a version's own preview address.
//
// A preview address is "v<n>--<slug>.<baseDomain>", one label, which is what keeps it inside the
// single-label wildcard the certificate and the ingress already carry. The separator can be read
// unambiguously because internal/slug forbids "--" inside a slug and a version label holds no
// hyphen, so the cut can only fall between the two halves. Previewing a version is therefore a
// different address rather than a mode the drop's own address is put into: "<slug>.<baseDomain>" has
// no preview state to carry and always serves what is live, and it returns version 0.
func Classify(host, baseDomain string) (Class, string, int) {
	h := strings.ToLower(host)
	if hh, _, err := net.SplitHostPort(h); err == nil {
		h = hh
	}
	// A name may arrive fully qualified with the root label spelled out.
	h = strings.TrimSuffix(h, ".")
	base := strings.TrimSuffix(strings.ToLower(baseDomain), ".")
	// An unset base domain must not turn every host into the control plane.
	if h == "" || base == "" {
		return ClassNone, "", 0
	}
	if h == base {
		return ClassControl, "", 0
	}
	if strings.HasSuffix(h, "."+base) {
		label := strings.TrimSuffix(h, "."+base)
		if label == "" || strings.Contains(label, ".") {
			return ClassNone, "", 0
		}
		id, slug, cut := strings.Cut(label, "--")
		if !cut {
			return ClassDrop, label, 0
		}
		// The host names a version. Both halves have to be well formed: a label carrying "--" can
		// never be a slug, so anything that is not a version and a slug is not an address here.
		// The right half is held to the slug rule itself rather than merely to being non-empty,
		// because this branch is asserting that the label is an address of ours. A half that could
		// not be a drop's name never was one, and answering ClassNone says exactly that, where
		// passing it on would start a slug lookup for a name the store cannot hold.
		v := parseVersionLabel(id)
		if v == 0 && len(label) <= 63 {
			v = slugName.RestoredVersion(id)
		}
		if v > 0 && slugName.Validate(slug) == nil {
			return ClassDrop, slug, v
		}
	}
	return ClassNone, "", 0
}

// Router is the top-level http.Handler.
type Router struct {
	baseDomain string
	ops        http.Handler
	control    http.Handler
	drop       http.Handler
}

func NewRouter(baseDomain string, ops, control, drop http.Handler) *Router {
	return &Router{baseDomain: baseDomain, ops: ops, control: control, drop: drop}
}

func (rt *Router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Path first: kubelet probes carry the pod IP as the host, so they match on no host at all.
	if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
		rt.ops.ServeHTTP(w, r)
		return
	}
	switch cls, slug, version := Classify(r.Host, rt.baseDomain); cls {
	case ClassControl:
		rt.control.ServeHTTP(w, r)
	case ClassDrop:
		ctx := serve.WithSlug(r.Context(), slug)
		if version > 0 {
			ctx = serve.WithPreviewVersion(ctx, version)
		}
		rt.drop.ServeHTTP(w, r.WithContext(ctx))
	default:
		unknownHost(w, r)
	}
}

// dropHosts is the drop branch of the router on its own, for a caller inside the process: the MCP
// server's fetch_from_drop sends a request to a drop's address without going through the listener.
// The host is classified exactly as the router does, so anything that is not a drop's address is
// refused here too, and the slug and preview version reach the drop handler the same way.
func dropHosts(baseDomain string, drop http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cls, slug, version := Classify(r.Host, baseDomain)
		if cls != ClassDrop {
			unknownHost(w, r)
			return
		}
		ctx := serve.WithSlug(r.Context(), slug)
		if version > 0 {
			ctx = serve.WithPreviewVersion(ctx, version)
		}
		drop.ServeHTTP(w, r.WithContext(ctx))
	})
}

// unknownHost writes the RFC 9457 body for a host that is neither the control plane nor a drop.
// internal/api owns the shared problem helpers, but it sits above the router, so this one document
// is spelled out here.
func unknownHost(w http.ResponseWriter, r *http.Request) {
	body, _ := json.Marshal(struct {
		Type     string `json:"type"`
		Title    string `json:"title"`
		Status   int    `json:"status"`
		Detail   string `json:"detail"`
		Instance string `json:"instance,omitempty"`
	}{
		Type:     "about:blank",
		Title:    "Not Found",
		Status:   http.StatusNotFound,
		Detail:   "no drop is served on this host",
		Instance: r.URL.Path,
	})
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write(body)
}

// NewHTTPServer applies the process-wide timeouts. Per-request deadlines are set via
// http.ResponseController, by BodyDeadline for every request body and by the handlers that need a
// budget of their own, so ReadTimeout and WriteTimeout stay zero.
//
// base is the parent of every request context the server creates. Cancelling it is how a drain that
// has run out of time tells the handlers still running to stop: http.Server.Shutdown reports its
// deadline and leaves them alone, so without this there is nothing to tell them anything.
func NewHTTPServer(base context.Context, addr string, h http.Handler, readHeader, idle time.Duration) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		BaseContext:       func(net.Listener) context.Context { return base },
		ReadHeaderTimeout: readHeader,
		IdleTimeout:       idle,
		MaxHeaderBytes:    64 << 10,
	}
}

// BodyDeadline bounds how long a request body may take to arrive. NewHTTPServer leaves ReadTimeout
// at zero because uploads, long polls and streams each need a budget of their own, and that left
// every other route reading its body with no deadline at all: a client that sent its headers and then
// a byte now and then held a goroutine and a connection for as long as it liked, the unauthenticated
// OAuth token endpoint included. This puts d on the read side of every request that has a body.
//
// The deadline is lifted when the body reaches EOF. Left on the connection, it would trip net/http's
// background read once the body is in and cancel the request, which is what would cut short a
// handler that legitimately runs on after reading, a deploy or a long poll. A request with no body
// gets none: its headers are already bounded by ReadHeaderTimeout and there is nothing to trickle.
// A handler with a budget of its own (an upload) sets its own deadline after this one, which wins.
//
// A handler that stops before EOF (a JSON decoder stops at the end of its value) leaves the deadline
// set for the rest of the request. That is harmless while such handlers answer at once: net/http
// starts its background read only at EOF, and resets the connection's deadline before the next
// request. A JSON-bodied handler that streams its answer for longer than d has to lift it itself.
func BodyDeadline(d time.Duration, next http.Handler) http.Handler {
	if d <= 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
			next.ServeHTTP(w, r)
			return
		}
		rc := http.NewResponseController(w)
		if rc.SetReadDeadline(time.Now().Add(d)) != nil {
			next.ServeHTTP(w, r) // not a connection this server owns, as in a test's recorder
			return
		}
		r.Body = &deadlineBody{ReadCloser: r.Body, lift: func() { _ = rc.SetReadDeadline(time.Time{}) }}
		next.ServeHTTP(w, r)
	})
}

// deadlineBody lifts the read deadline the first time the body reports EOF.
type deadlineBody struct {
	io.ReadCloser
	once sync.Once
	lift func()
}

func (b *deadlineBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		b.once.Do(b.lift)
	}
	return n, err
}
