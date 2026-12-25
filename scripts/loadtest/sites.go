package main

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// What a fake site does, by its number. Of every 100: 1 never answers, 4 take
// 2 seconds, 1 answers 500, 1 refuses our checker, 3 redirect, 5 send 2 MB;
// the rest answer in about 40 ms with a page of 60 KB.
const (
	sitesTLS  = "127.0.0.1:8443"
	sitesDNS  = "127.0.0.1:8053"
	sitesCtl  = "127.0.0.1:8081"
	answerIP  = "93.184.216.34"
	pageBytes = 60 << 10
	bigBytes  = 2 << 20
)

// issuer is one kind of certificate chain in wide use.
type issuer struct {
	chain [][]byte // the intermediate
	cert  *x509.Certificate
	key   crypto.Signer
	leaf  crypto.Signer // shared by the leaves: only its kind matters here
	ahead sync.Map      // host -> *tls.Certificate
}

func must[T any](v T, err error) T {
	if err != nil {
		log.Fatal(err)
	}

	return v
}

func ec(c elliptic.Curve) crypto.Signer { return must(ecdsa.GenerateKey(c, rand.Reader)) }
func rsaKey(bits int) crypto.Signer     { return must(rsa.GenerateKey(rand.Reader, bits)) }

func sign(name string, ca bool, hosts []string, pub crypto.PublicKey, parent *x509.Certificate, by crypto.Signer) (*x509.Certificate, []byte) {
	t := &x509.Certificate{
		SerialNumber: must(rand.Int(rand.Reader, big.NewInt(1<<62))), Subject: pkix.Name{CommonName: name, Organization: []string{"Load test"}},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(60 * 24 * time.Hour), DNSNames: hosts,
		IsCA: ca, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		OCSPServer: []string{"http://o.example.com"}, IssuingCertificateURL: []string{"http://i.example.com/x.crt"},
	}
	if ca {
		t.KeyUsage = x509.KeyUsageCertSign
	}

	if parent == nil {
		parent = t
	}

	der := must(x509.CreateCertificate(rand.Reader, t, parent, pub, by))

	return must(x509.ParseCertificate(der)), der
}

// The three kinds are a third of the sites each: Let's Encrypt with an EC key
// (P-256, signed by P-384, signed by RSA 4096), Google (P-256, P-256, P-384)
// and Let's Encrypt with an RSA key (2048, 2048, 4096).
func issuers() ([]*issuer, []byte) {
	var (
		out   []*issuer
		roots []byte
	)

	for i, k := range []struct{ root, mid, leaf crypto.Signer }{
		{rsaKey(4096), ec(elliptic.P384()), ec(elliptic.P256())},
		{ec(elliptic.P384()), ec(elliptic.P256()), ec(elliptic.P256())},
		{rsaKey(4096), rsaKey(2048), rsaKey(2048)},
	} {
		root, der := sign(fmt.Sprintf("Load root %d", i), true, nil, k.root.Public(), nil, k.root)
		roots = append(roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
		mid, midDER := sign(fmt.Sprintf("Load intermediate %d", i), true, nil, k.mid.Public(), root, k.root)
		out = append(out, &issuer{chain: [][]byte{midDER}, cert: mid, key: k.mid, leaf: k.leaf})
	}

	return out, roots
}

func (i *issuer) of(host string) *tls.Certificate {
	if c, ok := i.ahead.Load(host); ok {
		return c.(*tls.Certificate)
	}

	_, der := sign(host, false, []string{host, "www." + host}, i.leaf.Public(), i.cert, i.key)
	c := &tls.Certificate{Certificate: append([][]byte{der}, i.chain...), PrivateKey: i.leaf}
	i.ahead.Store(host, c)

	return c
}

// number is the N of "sN.com" or "www.sN.com".
func number(host string) int {
	host = strings.TrimPrefix(host, "www.")
	n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(host, "s"), ".com"))

	return n
}

// kind is what a site does, spread evenly over the numbers.
func kind(n int) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strconv.Itoa(n)))

	return int(h.Sum32() % 100)
}

type farm struct {
	page, big []byte
	asked     atomic.Int64
	sent      atomic.Int64
	// all makes every site do the same: "down" refuses, "slow" hangs,
	// "500" fails; empty is the mix.
	all atomic.Value
}

func (f *farm) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.asked.Add(1)

	k := kind(number(r.Host))

	switch f.all.Load().(string) {
	case "slow":
		k = 0
	case "500":
		k = 5
	case "ok":
		k = 50
	}

	switch {
	case k == 0:
		<-r.Context().Done()

		return
	case k < 5:
		time.Sleep(2 * time.Second)
	case k == 5:
		w.WriteHeader(http.StatusInternalServerError)

		return
	case k == 6:
		w.WriteHeader(http.StatusForbidden)

		return
	case k < 10:
		http.Redirect(w, r, "https://"+r.Host+"/home", http.StatusFound)

		return
	default:
		time.Sleep(40 * time.Millisecond)
	}

	body := f.page
	if k >= 10 && k < 15 {
		body = f.big
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Set-Cookie", "session="+strings.Repeat("x", 120)+"; Secure; HttpOnly")
	w.Header().Set("Content-Security-Policy", strings.Repeat("https://cdn.example.com ", 20))

	if r.Method == http.MethodHead {
		return
	}

	n, _ := w.Write(body)
	f.sent.Add(int64(n))
}

// dns answers every A question with one public address and every other one
// with nothing, like a resolver nearby.
func dns(c net.PacketConn) {
	buf := make([]byte, 1500)

	for {
		n, from, err := c.ReadFrom(buf)
		if err != nil {
			return
		}

		q := buf[:n]
		if n < 17 {
			continue
		}

		end := 12
		for end < n && q[end] != 0 {
			end += int(q[end]) + 1
		}

		end += 5
		if end > n {
			continue
		}

		out := append([]byte{}, q[:end]...)
		out[2], out[3] = 0x81, 0x80
		binary.BigEndian.PutUint16(out[8:], 0)
		binary.BigEndian.PutUint16(out[10:], 0)

		a := binary.BigEndian.Uint16(q[end-4:]) == 1
		if a {
			binary.BigEndian.PutUint16(out[6:], 1)
			out = append(out, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4)
			out = append(out, net.ParseIP(answerIP).To4()...)
		}

		_, _ = c.WriteTo(out, from)
	}
}

// sites runs the fake internet until it is told to stop. It writes the roots
// its certificates lead to into rootsFile.
func sites(rootsFile string) {
	kinds, roots := issuers()
	if err := os.WriteFile(rootsFile, roots, 0o600); err != nil {
		log.Fatal(err)
	}

	f := &farm{page: []byte(strings.Repeat("<p>hello</p>\n", pageBytes/13)), big: make([]byte, bigBytes)}
	f.all.Store("")

	srv := &http.Server{
		Handler: f, ErrorLog: log.New(io.Discard, "", 0), ReadHeaderTimeout: 20 * time.Second,
		TLSConfig: &tls.Config{GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			return kinds[number(h.ServerName)%len(kinds)].of(h.ServerName), nil
		}},
	}

	l := must(net.Listen("tcp", sitesTLS))

	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}

			if f.all.Load().(string) == "down" {
				_ = c.(*net.TCPConn).SetLinger(0)
				_ = c.Close()

				continue
			}

			feed <- c
		}
	}()

	go func() { log.Print(srv.ServeTLS(queue{l}, "", "")) }()
	go dns(must(net.ListenPacket("udp", sitesDNS)))

	go func() {
		log.Print(http.ListenAndServe(sitesCtl, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/all" {
				f.all.Store(r.URL.Query().Get("do"))
			}

			fmt.Fprintf(w, "%d %d\n", f.asked.Load(), f.sent.Load())
		})))
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	fmt.Println("sites: ready")
	<-stop
}

// feed carries accepted connections, so that a farm that is "down" can drop
// them before TLS.
var feed = make(chan net.Conn, 4096)

type queue struct{ net.Listener }

func (queue) Accept() (net.Conn, error) { return <-feed, nil }
