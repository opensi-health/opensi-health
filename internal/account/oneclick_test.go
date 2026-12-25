package account

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// The address a mail program's own unsubscribe button posts to takes that
// post as it comes: from another site's server, with no cookie, no token of
// a form and only the fixed field in its body. Opening it changes nothing.
func TestOneClickUnsubscribe(t *testing.T) {
	for _, c := range []struct{ contentType, body string }{
		{"application/x-www-form-urlencoded", "List-Unsubscribe=One-Click"},
		{"multipart/form-data; boundary=x", "--x\r\nContent-Disposition: form-data; name=\"List-Unsubscribe\"\r\n\r\nOne-Click\r\n--x--\r\n"},
	} {
		r := newHandlerRig(t, "https://health.example")

		if _, err := r.req(r.h.NewsletterSubscribe, exchange("", url.Values{"email": {"ada@example.com"}}), ""); err != nil {
			t.Fatal(err)
		}

		ex := exchange("", nil)
		ex.Query.Set("token", newsToken(t, r.mail, "/newsletter/confirm"))

		if _, err := r.req(r.h.NewsletterConfirm, ex, ""); err != nil {
			t.Fatal(err)
		}

		link, ok := r.h.Newsletter.UnsubscribeURL("ada@example.com")
		if !ok {
			t.Fatal("no unsubscribe link")
		}

		var failed error

		site := httpx.Middleware(httpx.Options{})(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
			h := r.h.NewsletterUnsubscribePage
			if req.Method == http.MethodPost {
				h = r.h.NewsletterUnsubscribe
			}

			ctx := req.Context()
			_, failed = h(&gofr.Context{Context: ctx, Request: fakeReq{ctx: ctx}})
		}))

		send := func(method, body string) {
			req := httptest.NewRequestWithContext(context.Background(), method, link, strings.NewReader(body))
			if method == http.MethodPost {
				req.Header.Set("Content-Type", c.contentType)
				req.Header.Set("Origin", "https://mail.example")
				req.Header.Set("Sec-Fetch-Site", "cross-site")
			}

			site.ServeHTTP(httptest.NewRecorder(), req)

			if failed != nil {
				t.Fatalf("%s: %v", method, failed)
			}
		}

		// A mail scanner opens the address.
		send(http.MethodGet, "")

		if r.repo.news["ada@example.com"].unsubscribed {
			t.Fatal("opening the link unsubscribed")
		}

		send(http.MethodPost, c.body)

		if !r.repo.news["ada@example.com"].unsubscribed {
			t.Errorf("%s: the one-press post did not unsubscribe", c.contentType)
		}
	}
}

// The headers go out with a mail that has an address to stop it, and with no
// other.
func TestResendSendsTheUnsubscribeHeaders(t *testing.T) {
	var sent map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent = nil
		_ = json.Unmarshal(b, &sent)
	}))
	defer srv.Close()

	r := &Resend{Key: "k", From: "a@example.com", HTTP: srv.Client(), URL: srv.URL}
	send := func(m Message) string {
		if err := r.Send(context.Background(), m); err != nil {
			t.Fatal(err)
		}

		h, _ := json.Marshal(sent["headers"])

		return string(h)
	}

	got := send(Message{To: "b@example.com", Unsubscribe: "https://health.example/u?token=t"})
	if want := `{"List-Unsubscribe":"\u003chttps://health.example/u?token=t\u003e","List-Unsubscribe-Post":"List-Unsubscribe=One-Click"}`; got != want {
		t.Errorf("headers %s", got)
	}

	// One press is defined for https only.
	if got := send(Message{To: "b@example.com", Unsubscribe: "http://health.example/u"}); strings.Contains(got, "One-Click") {
		t.Errorf("headers %s", got)
	}

	if got := send(Message{To: "b@example.com"}); got != "null" {
		t.Errorf("a mail with nothing to stop has headers %s", got)
	}
}
