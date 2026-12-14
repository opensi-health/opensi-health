package sched

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// A ROLE=probe instance runs only the scheduler and the probers and posts
// what it measures to the main instance. That is how a region is added: the
// same binary, three environment variables.

// Wire is a probe result as it travels to /internal/ingest.
type Wire struct {
	MonitorID uint32               `json:"monitor_id"`
	At        time.Time            `json:"at"`
	Region    string               `json:"region"`
	Class     uint8                `json:"class"`
	TTFTms    int64                `json:"ttft_ms,omitempty"`
	Totalms   int64                `json:"total_ms"`
	HTTP      uint16               `json:"http"`
	Official  *probe.OfficialState `json:"official,omitempty"`
}

// Batch is the body of an ingest request.
type Batch struct {
	Results []Wire `json:"results"`
}

// ToWire converts a result.
func ToWire(r probe.Result) Wire {
	return Wire{MonitorID: r.MonitorID, At: r.At, Region: r.Region, Class: uint8(r.Class),
		TTFTms: r.TTFT.Milliseconds(), Totalms: r.Total.Milliseconds(), HTTP: r.HTTP, Official: r.Official}
}

// Result converts back.
func (w Wire) Result() probe.Result {
	return probe.Result{MonitorID: w.MonitorID, At: w.At.UTC(), Region: w.Region, Class: probe.ErrClass(w.Class),
		TTFT: time.Duration(w.TTFTms) * time.Millisecond, Total: time.Duration(w.Totalms) * time.Millisecond,
		HTTP: w.HTTP, Official: w.Official}
}

// Header names of a signed ingest request.
const (
	HeaderTimestamp = "X-OpenSI-Timestamp"
	HeaderSignature = "X-OpenSI-Signature"
	// SignatureWindow is how old a signed request may be.
	SignatureWindow = 5 * time.Minute
)

// Sign returns the hex HMAC-SHA256 of "<timestamp>.<body>".
func Sign(secret string, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte("."))
	mac.Write(body)

	return hex.EncodeToString(mac.Sum(nil))
}

// Verify checks a signed request. An empty secret never verifies: an
// instance without INGEST_SECRET does not accept ingest at all.
func Verify(secret, tsHeader, sig string, body []byte, now time.Time) error {
	if secret == "" {
		return errors.New("ingest is not configured")
	}

	ts, err := strconv.ParseInt(tsHeader, 10, 64)
	if err != nil {
		return errors.New("bad timestamp")
	}

	if d := now.Sub(time.Unix(ts, 0)); d > SignatureWindow || d < -SignatureWindow {
		return errors.New("timestamp outside the allowed window")
	}

	if !hmac.Equal([]byte(Sign(secret, ts, body)), []byte(sig)) {
		return errors.New("bad signature")
	}

	return nil
}

// Remote buffers results and posts them to the main instance.
type Remote struct {
	URL    string // MAIN_URL
	Secret string // INGEST_SECRET
	Client *http.Client
	Now    func() time.Time

	mu  sync.Mutex
	buf []Wire
}

// Add buffers one result. It is the Sink of a ROLE=probe scheduler.
func (r *Remote) Add(res probe.Result) {
	r.mu.Lock()
	defer r.mu.Unlock()

	// If the main instance is unreachable, keep the most recent results.
	if len(r.buf) >= 20_000 {
		r.buf = r.buf[len(r.buf)/2:]
	}

	r.buf = append(r.buf, ToWire(res))
}

// Flush posts the buffered results. On failure they are kept for next time.
func (r *Remote) Flush(ctx context.Context) error {
	r.mu.Lock()
	batch := r.buf
	r.buf = nil
	r.mu.Unlock()

	if len(batch) == 0 {
		return nil
	}

	err := r.post(ctx, batch)
	if err != nil {
		r.mu.Lock()
		r.buf = append(batch, r.buf...)
		r.mu.Unlock()
	}

	return err
}

func (r *Remote) post(ctx context.Context, batch []Wire) error {
	body, err := json.Marshal(Batch{Results: batch})
	if err != nil {
		return err
	}

	now := time.Now
	if r.Now != nil {
		now = r.Now
	}

	ts := now().Unix()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.URL+"/internal/ingest", bytes.NewReader(body))
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(HeaderTimestamp, strconv.FormatInt(ts, 10))
	req.Header.Set(HeaderSignature, Sign(r.Secret, ts, body))

	c := r.Client
	if c == nil {
		c = &http.Client{Timeout: 15 * time.Second}
	}

	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("ingest: main instance answered %d", resp.StatusCode)
	}

	return nil
}
