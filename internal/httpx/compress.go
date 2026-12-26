package httpx

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"gofr.dev/pkg/gofr/http/response"
)

// Pages are server-rendered HTML and the live region refetches a whole page
// every 30 seconds, so the same bytes go out again and again: the home page
// is over 100 KB of markup. Nothing in front of this program is guaranteed
// to compress it — the intended shape is Cloudflare, but a plain VM, a
// private network or a direct hit on the origin has nothing — so the program
// compresses what it serves itself.
//
// gzip, not brotli: every client that asks for br also asks for gzip, it is
// in the standard library, and the win over an HTML page is almost all of
// brotli's for none of the dependency.

// compressMin is the smallest body worth compressing. Below about a packet
// the header and the CPU cost more than the saving.
const compressMin = 1024

// compressible reports whether a content type is worth compressing. Images,
// fonts and anything already compressed are not: gzip makes them bigger.
func compressible(ct string) bool {
	ct, _, _ = strings.Cut(ct, ";")

	switch ct = strings.TrimSpace(strings.ToLower(ct)); {
	case strings.HasPrefix(ct, "text/"):
		return true
	case ct == "application/json", ct == "application/xml", ct == "application/rss+xml",
		ct == "application/atom+xml", ct == "image/svg+xml", ct == "application/javascript":
		return true
	}

	return false
}

var gzipPool = sync.Pool{New: func() any { w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed); return w }}

// Compress gzips a response when the client asked for it, the body is worth
// it and the type is text. It goes outside every middleware that writes a
// page, so everything below it writes plain bytes and knows nothing about this.
func Compress() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !acceptsGzip(r) {
				next.ServeHTTP(w, r)

				return
			}

			cw := &gzipWriter{ResponseWriter: w}
			defer cw.close()

			// A compressed answer is not the only one this URL can give, so
			// a cache must key on the header that chose it.
			w.Header().Add("Vary", "Accept-Encoding")

			next.ServeHTTP(cw, r)
		})
	}
}

func acceptsGzip(r *http.Request) bool { return takesGzip(r.Header) }

func takesGzip(h http.Header) bool {
	for _, part := range strings.Split(h.Get("Accept-Encoding"), ",") {
		name, rest, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}

		// "gzip;q=0" is a refusal.
		if q, ok := strings.CutPrefix(strings.TrimSpace(rest), "q="); ok {
			if v, err := strconv.ParseFloat(q, 64); err == nil && v == 0 {
				return false
			}
		}

		return true
	}

	return false
}

// Packed is a page kept the way it goes out: compressed once, however many
// visitors ask for it, and about a sixth of its size while it is kept.
type Packed []byte

// Pack compresses a page.
func Pack(page []byte) Packed {
	var b bytes.Buffer

	gz, _ := gzipPool.Get().(*gzip.Writer)
	gz.Reset(&b)
	_, _ = gz.Write(page) // a buffer takes every write
	_ = gz.Close()
	gz.Reset(io.Discard)
	gzipPool.Put(gz)

	return bytes.Clone(b.Bytes()) // without the room the buffer grew
}

// Plain is the page as it was before Pack.
func (p Packed) Plain() ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(p))
	if err != nil {
		return nil, err
	}

	return io.ReadAll(gz)
}

// Page answers with a kept page: as it is to a client that takes gzip, and
// unpacked to any other. Compress lets a body through that says how it is
// encoded, and has named the header a cache must key on.
func (e *Exchange) Page(p Packed) (response.File, error) {
	if takesGzip(e.Header) {
		e.SetHeader("Content-Encoding", "gzip")

		return HTML(p), nil
	}

	b, err := p.Plain()

	return HTML(b), err
}

// gzipWriter decides on the first write, when the status and the headers are
// known, whether this response is one to compress. Until then it buffers, so
// that a body under compressMin is never compressed and a handler that sets
// its headers late is not cut off.
type gzipWriter struct {
	http.ResponseWriter

	status  int
	head    bool // WriteHeader has been called by the handler
	decided bool
	buf     []byte
	gz      *gzip.Writer
}

func (g *gzipWriter) WriteHeader(code int) {
	if g.head {
		return
	}

	g.status, g.head = code, true
}

func (g *gzipWriter) Write(b []byte) (int, error) {
	if !g.head {
		g.WriteHeader(http.StatusOK)
	}

	if g.gz != nil {
		return g.gz.Write(b)
	}

	if !g.decided {
		g.buf = append(g.buf, b...)
		if len(g.buf) < compressMin {
			return len(b), nil
		}

		g.decide()

		return len(b), nil
	}

	return g.ResponseWriter.Write(b)
}

// decide commits to compressing or not, writes the header and flushes what
// was buffered.
func (g *gzipWriter) decide() {
	g.decided = true

	h := g.Header()

	// Never touch a body someone else already encoded, a range response, or
	// one that has no body at all.
	already := h.Get("Content-Encoding") != ""
	bodiless := g.status == http.StatusNoContent || g.status == http.StatusNotModified
	// Content-Range counts the bytes of the plain body; a compressed part of
	// it would not be those bytes.
	ranged := g.status == http.StatusPartialContent || h.Get("Content-Range") != ""

	if already || bodiless || ranged || !compressible(h.Get("Content-Type")) || len(g.buf) < compressMin {
		g.ResponseWriter.WriteHeader(g.status)
		g.flushPlain()

		return
	}

	h.Set("Content-Encoding", "gzip")
	// The length of the body that is actually sent is not known yet, and the
	// one the handler set is the uncompressed length.
	h.Del("Content-Length")
	// A byte range of a gzipped body is not a byte range of the resource.
	h.Del("Accept-Ranges")

	g.ResponseWriter.WriteHeader(g.status)

	gz, _ := gzipPool.Get().(*gzip.Writer)
	gz.Reset(g.ResponseWriter)
	g.gz = gz

	if len(g.buf) > 0 {
		_, _ = gz.Write(g.buf)
		g.buf = nil
	}
}

func (g *gzipWriter) flushPlain() {
	if len(g.buf) > 0 {
		_, _ = g.ResponseWriter.Write(g.buf)
		g.buf = nil
	}
}

// close finishes the response: a body that stayed under compressMin goes out
// as it is, and a compressed one is flushed and the writer returned.
func (g *gzipWriter) close() {
	if !g.head {
		// The handler wrote nothing at all; let the server answer as it would.
		return
	}

	if g.gz != nil {
		_ = g.gz.Close()
		g.gz.Reset(io.Discard)
		gzipPool.Put(g.gz)
		g.gz = nil

		return
	}

	if !g.decided {
		g.decide()
	}
}

// Hijack hands the connection over untouched. Nothing here hijacks today,
// but GoFr's WebSocket upgrade does, and a wrapper that swallows the
// interface turns that into a confusing failure rather than a working
// upgrade.
func (g *gzipWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := g.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}

	// Whatever was buffered belongs to a response that is not happening.
	g.buf, g.decided, g.head = nil, true, true

	return h.Hijack()
}

// Flush lets a streaming handler through. Anything buffered is committed
// first, so the bytes reach the client in the order they were written.
func (g *gzipWriter) Flush() {
	if g.head && !g.decided {
		g.decide()
	}

	if g.gz != nil {
		_ = g.gz.Flush()
	}

	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
