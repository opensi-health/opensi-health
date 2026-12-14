// Package indexnow tells search engines which pages changed, by the IndexNow
// protocol (https://www.indexnow.org/documentation, read 2026-10-09): one
// POST of up to 10,000 addresses to an endpoint, signed with a key that the
// site also serves as a text file, so the engine can check that the sender
// owns the site. Bing, Yandex and others share what they receive. Nothing is
// sent unless INDEXNOW_KEY is set.
package indexnow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"time"
)

// Endpoint is the shared endpoint of the protocol.
const Endpoint = "https://api.indexnow.org/indexnow"

// Max is the most addresses one POST may carry.
const Max = 10000

var keyRE = regexp.MustCompile(`^[0-9a-fA-F]{8,128}$`)

// Valid reports whether key is one the protocol accepts: 8 to 128
// hexadecimal characters.
func Valid(key string) bool { return keyRE.MatchString(key) }

// Client submits addresses of one site.
type Client struct {
	Key      string
	BaseURL  string // the site, "https://opensi.health"
	Endpoint string // empty for the shared endpoint
	HTTP     *http.Client
}

// On reports whether the client may send: a valid key and an https site.
func (c *Client) On() bool {
	u, err := url.Parse(c.BaseURL)

	return c != nil && Valid(c.Key) && err == nil && u.Scheme == "https" && u.Host != ""
}

// KeyPath is where the site serves the key.
func (c *Client) KeyPath() string { return "/" + c.Key + ".txt" }

type body struct {
	Host        string   `json:"host"`
	Key         string   `json:"key"`
	KeyLocation string   `json:"keyLocation"`
	URLList     []string `json:"urlList"`
}

// Submit sends the paths, as addresses of the site. The protocol answers 200
// or 202 for a submission it took; anything else is an error that names the
// status. It reports how many addresses it sent.
func (c *Client) Submit(ctx context.Context, paths []string) (int, error) {
	if !c.On() || len(paths) == 0 {
		return 0, nil
	}

	if len(paths) > Max {
		paths = paths[:Max]
	}

	u, _ := url.Parse(c.BaseURL)
	b := body{Host: u.Host, Key: c.Key, KeyLocation: c.BaseURL + c.KeyPath()}

	for _, p := range paths {
		b.URLList = append(b.URLList, c.BaseURL+p)
	}

	raw, err := json.Marshal(b)
	if err != nil {
		return 0, err
	}

	endpoint := c.Endpoint
	if endpoint == "" {
		endpoint = Endpoint
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return 0, err
	}

	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}

	res, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusAccepted {
		return 0, fmt.Errorf("indexnow: the endpoint answered %d", res.StatusCode)
	}

	return len(b.URLList), nil
}
