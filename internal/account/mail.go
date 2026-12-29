package account

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"
)

// Message is one email: a plain-text part, and an HTML part when HTML is set.
type Message struct {
	To      string
	Subject string
	// Preheader is what an inbox shows after the subject. It is a part of
	// HTML already; a page that shows the email before it goes shows it too.
	Preheader string
	Text      string
	// HTML is the same email laid out for a mail client that shows HTML.
	HTML string
	// ReplyTo, when set, is where an answer to this email goes. It must have
	// passed NormalizeEmail: it stands in a header.
	ReplyTo string
	// Key, when set, names this one email: the mail service sends it once,
	// however often it is handed over within a day.
	Key string
	// Unsubscribe, when set, is the address that stops this kind of email. It
	// goes in the headers, for a mail program's own unsubscribe button: that
	// sends a POST to it, with no page and no cookie (RFC 8058).
	Unsubscribe string
}

// Mailer sends email. Alerts, sign-in links and newsletter confirmations all
// go through it.
type Mailer interface {
	Send(ctx context.Context, m Message) error
}

// Logger is the part of GoFr's logger this package uses.
type Logger interface {
	Infof(format string, args ...any)
	Errorf(format string, args ...any)
}

type nopLogger struct{}

func (nopLogger) Infof(string, ...any)  {}
func (nopLogger) Errorf(string, ...any) {}

// NewMailer picks the mailer for the configuration: Resend when a key is
// set, otherwise the log. dev is MODE=dev: only then does the log carry the
// mail itself, which is how a developer gets the sign-in link with no keys.
func NewMailer(resendKey, from string, dev bool, log Logger) Mailer {
	if resendKey != "" {
		return &Resend{Key: resendKey, From: from, HTTP: &http.Client{Timeout: 10 * time.Second}}
	}

	return LogMailer{Log: log, Dev: dev}
}

// MaskEmail is an address as a log may show it: the first character and the
// domain. An address is personal data and the log is read by more people
// than the mailbox.
func MaskEmail(addr string) string {
	at := strings.LastIndexByte(addr, '@')
	if at < 0 {
		return "***"
	}

	if at == 0 {
		return "***" + addr
	}

	return addr[:1] + "***" + addr[at:]
}

// LogMailer sends nothing and says so in the log. The body carries a sign-in
// link, and a link in a log signs in whoever reads it, so the body and the
// full address are logged in dev mode only.
type LogMailer struct {
	Log Logger
	Dev bool
}

// Send implements Mailer.
func (l LogMailer) Send(_ context.Context, m Message) error {
	switch {
	case l.Log == nil:
	case l.Dev:
		l.Log.Infof("email not sent (MODE=dev, RESEND_API_KEY is unset) to=%s subject=%q body=%q", m.To, m.Subject, m.Text)
	default:
		l.Log.Infof("email not sent (RESEND_API_KEY is unset) to=%s subject=%q", MaskEmail(m.To), m.Subject)
	}

	return nil
}

// Refused is a send the mail provider answered with an error status: the mail
// surely did not go out. Any other error leaves that open.
type Refused struct {
	Status int
	Body   string
}

// Error implements error.
func (r *Refused) Error() string { return fmt.Sprintf("resend: status %d: %s", r.Status, r.Body) }

// Resend sends through the Resend HTTP API.
type Resend struct {
	Key  string
	From string
	HTTP *http.Client
	// URL overrides the endpoint. Tests use it.
	URL string
}

const resendURL = "https://api.resend.com/emails"

// nowhere reports whether an address is one nobody has: .invalid is kept for
// that (RFC 2606). A placeholder's address ends in it.
func nowhere(email string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(email)), ".invalid")
}

var errNowhere = errors.New("nobody has an address that ends in .invalid")

// Send implements Mailer.
func (r *Resend) Send(ctx context.Context, m Message) error {
	if nowhere(m.To) {
		return errNowhere
	}

	fields := map[string]any{
		"from": r.From, "to": []string{m.To}, "subject": m.Subject, "text": m.Text,
	}
	if m.HTML != "" {
		fields["html"] = m.HTML
	}

	if m.ReplyTo != "" {
		fields["reply_to"] = m.ReplyTo
	}

	if m.Unsubscribe != "" {
		headers := map[string]string{"List-Unsubscribe": "<" + m.Unsubscribe + ">"}
		// One press is only for an https address.
		if strings.HasPrefix(m.Unsubscribe, "https://") {
			headers["List-Unsubscribe-Post"] = "List-Unsubscribe=One-Click"
		}

		fields["headers"] = headers
	}

	body, err := json.Marshal(fields)
	if err != nil {
		return err
	}

	endpoint := r.URL
	if endpoint == "" {
		endpoint = resendURL
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}

	req.Header.Set("Authorization", "Bearer "+r.Key)
	req.Header.Set("Content-Type", "application/json")

	if m.Key != "" {
		req.Header.Set("Idempotency-Key", m.Key)
	}

	resp, err := r.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 512))

		return &Refused{Status: resp.StatusCode, Body: strings.TrimSpace(string(detail))}
	}

	return nil
}

// NormalizeEmail lower-cases and validates an address. It accepts a bare,
// plain ASCII address only, so "Name <a@b>" and header injection are both refused.
func NormalizeEmail(s string) (string, bool) {
	s = strings.TrimSpace(s)

	// Addresses are plain ASCII. Checked before the case is folded.
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return "", false
		}
	}

	s = strings.ToLower(s)
	if s == "" || len(s) > 254 || strings.ContainsAny(s, " \r\n\t<>,;") {
		return "", false
	}

	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s {
		return "", false
	}

	at := strings.LastIndexByte(s, '@')
	if at < 1 || !strings.Contains(s[at+1:], ".") || nowhere(s) {
		return "", false
	}

	return s, true
}
