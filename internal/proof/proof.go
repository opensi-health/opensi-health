// Package proof tells whether somebody controls a domain. They put a value we
// gave them where only the owner of the domain can: in its DNS, or in a file
// at a fixed address of its website. It knows nothing of accounts or
// services, so any feature that has to know whose a domain is can use it.
package proof

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/netguard"
)

// Where the value is looked for.
const (
	recordPrefix = "_opensi."
	filePath     = "/.well-known/opensi-health.txt"
	valuePrefix  = "opensi-verify="
)

// Bounds of one look.
const (
	lookTime = 8 * time.Second
	fileMax  = 4 << 10
	atOnce   = 4 // looks that run side by side, whoever asks
)

const userAgent = "opensi-health/1.0 (+domain proof)"

// NewToken is the random part of a value. It is given to one person for one
// domain, so a value that is left in place proves nothing for anyone else.
func NewToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}

	return hex.EncodeToString(b), nil
}

// Value is what the owner puts in place.
func Value(token string) string { return valuePrefix + token }

// Record is the name of the DNS record of type TXT.
func Record(domain string) string { return recordPrefix + domain }

// File is the address of the file.
func File(domain string) string { return "https://" + domain + filePath }

// Way is where a value was found. The strings are stored.
type Way string

// The ways.
const (
	None Way = ""
	DNS  Way = "dns"
	Site Way = "file"
)

// Result is what one look saw.
type Result struct {
	Found Way
	// Record and File say, in words for a person, what stood in each place
	// when the value was in neither.
	Record, File string
}

// TXTResolver is the part of net.Resolver a look uses.
type TXTResolver interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

// Checker looks for values.
type Checker struct {
	txt    TXTResolver
	client *http.Client
	slots  chan struct{}
}

// New builds a Checker. client reads the file: it must refuse an address that
// is not public and must follow no redirect, since one may lead to a page that
// anyone can write. A nil resolver is the system's.
func New(client *http.Client, txt TXTResolver) *Checker {
	if txt == nil {
		txt = net.DefaultResolver
	}

	return &Checker{txt: txt, client: client, slots: make(chan struct{}, atOnce)}
}

// ErrBusy is returned when too many looks run already.
var ErrBusy = errors.New("proof: too many checks at once")

// Look reads the record and the file, side by side, for the value of token.
func (c *Checker) Look(ctx context.Context, domain, token string) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, lookTime)
	defer cancel()

	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return Result{}, ErrBusy
	}

	want := []byte(Value(token))

	var out Result

	record := make(chan string, 1)
	go func() { record <- c.record(ctx, domain, want) }()

	out.File = c.file(ctx, domain, want)
	// Many a site answers only at www.
	if www := netguard.WWW(domain); out.File != "" && www != "" && !strings.HasPrefix(domain, "www.") {
		if c.file(ctx, www, want) == "" {
			out.File = ""
		}
	}

	out.Record = <-record

	switch {
	case out.Record == "":
		out.Found = DNS
	case out.File == "":
		out.Found = Site
	}

	return out, nil
}

// record is "" when the value is in the DNS, or else what is there.
func (c *Checker) record(ctx context.Context, domain string, want []byte) string {
	list, err := c.txt.LookupTXT(ctx, Record(domain))

	for _, v := range list {
		if hmac.Equal([]byte(strings.TrimSpace(v)), want) {
			return ""
		}
	}

	var dns *net.DNSError

	switch {
	case len(list) > 0:
		return "The record is there, with another value."
	case errors.As(err, &dns) && dns.IsNotFound, err == nil:
		return "We found no such record yet. A new one can take up to an hour to reach us, sometimes longer."
	}

	return "We couldn’t read the record just now."
}

// file is "" when the value stands on a line of the file, or else what is
// there.
func (c *Checker) file(ctx context.Context, domain string, want []byte) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, File(domain), nil)
	if err != nil {
		return "We couldn’t read the file just now."
	}

	// One read of one site: nothing asks it again soon, so the connection is
	// not kept.
	req.Close = true
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/plain")

	resp, err := c.client.Do(req)
	if err != nil {
		return "The website didn’t answer us."
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return "There is no file at that address yet."
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return "That address leads to another one. We read only the address itself."
	case resp.StatusCode != http.StatusOK:
		return "The website answered with an error (" + strconv.Itoa(resp.StatusCode) + ")."
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, fileMax))
	if err != nil {
		return "We couldn’t read the file just now."
	}

	for _, line := range bytes.Split(body, []byte("\n")) {
		if hmac.Equal(bytes.TrimSpace(line), want) {
			return ""
		}
	}

	return "The file is there, without the value."
}
