package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// pagesProxy is where the site's own reads of status pages are answered: set
// HTTPS_PROXY to it and SSL_CERT_FILE to the roots file. It stands for every
// host, so nothing leaves this machine.
const pagesProxy = "127.0.0.1:8445"

// summary is a status page of the most common kind, with parts components
// and no trouble: 300 of them are about 125 KB, and 15 KB on the way. The
// site takes in about 32 KB a second for some 200 pages every two minutes,
// which is 20 KB a page with its certificates.
func summary(parts int) string {
	var b strings.Builder

	b.WriteString(`{"page":{"id":"abc123","name":"Example","url":"https://status.example.com","time_zone":"Etc/UTC","updated_at":"2026-12-25T08:00:00.000Z"},"components":[`)

	for i := range parts {
		if i > 0 {
			b.WriteByte(',')
		}

		fmt.Fprintf(&b, `{"id":"%012d","name":"Component number %d","status":"operational","created_at":"2024-01-01T00:00:00.000Z","updated_at":"2026-12-01T00:00:00.000Z","position":%d,"description":"What this part of the product does, in a line or two of text. %x","showcase":false,"start_date":"2024-01-01","group_id":null,"page_id":"abc123","group":false,"only_show_if_degraded":false}`, i, i, i, sha256.Sum256([]byte{byte(i), byte(i >> 8)}))
	}

	b.WriteString(`],"incidents":[],"scheduled_maintenances":[],"status":{"indicator":"none","description":"All Systems Operational"}}`)

	return b.String()
}

func packed(s string) []byte {
	var b bytes.Buffer

	z := gzip.NewWriter(&b)
	_, _ = io.WriteString(z, s)
	_ = z.Close()

	return b.Bytes()
}

type hijacked struct {
	net.Conn
	r *bufio.Reader
}

func (h hijacked) Read(p []byte) (int, error) { return h.r.Read(p) }

type conns chan net.Conn

func (c conns) Accept() (net.Conn, error) { return <-c, nil }
func (conns) Close() error                { return nil }
func (conns) Addr() net.Addr              { return &net.TCPAddr{} }

// pages runs that proxy and prints, every minute, how many reads came in.
func pages(rootsFile string) {
	kinds, roots := issuers()
	if err := os.WriteFile(rootsFile, roots, 0o600); err != nil {
		log.Fatal(err)
	}

	var (
		reads atomic.Int64
		hosts sync.Map
		q     = make(conns, 256)
		sum   = packed(summary(300))
	)

	srv := &http.Server{
		ErrorLog: log.New(io.Discard, "", 0), ReadHeaderTimeout: 10 * time.Second,
		TLSConfig: &tls.Config{GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			return kinds[len(h.ServerName)%len(kinds)].of(h.ServerName), nil
		}},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reads.Add(1)
			hosts.Store(r.Host, true)
			time.Sleep(60 * time.Millisecond)

			if strings.Contains(r.URL.Path, "incidents.json") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"page":{"id":"abc123","name":"Example","url":"https://status.example.com"},"incidents":[]}`)

				return
			}

			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(sum)
		}),
	}

	go func() { log.Print(srv.ServeTLS(q, "", "")) }()

	go func() {
		for range time.Tick(time.Minute) {
			n := 0

			hosts.Range(func(any, any) bool { n++; return true })
			fmt.Printf("pages: %d reads so far, %d hosts\n", reads.Load(), n)
		}
	}()

	log.Print(http.ListenAndServe(pagesProxy, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)

			return
		}

		c, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}

		_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
		q <- hijacked{c, buf.Reader}
	})))
}
