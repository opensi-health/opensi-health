package notify

// Every channel, end to end against a local receiver. The channels keep their
// real addresses (hooks.slack.com, discord.com, chat.googleapis.com, …): the
// HTTP client of the test carries each request to the receiver instead, so
// nothing leaves the machine and the outbound guard is not touched.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

type hit struct {
	method, host, path, query string
	header                    http.Header
	body                      []byte
}

type inbox struct {
	mu    sync.Mutex
	hits  []hit
	codes []int // the answers, in turn; then 200
	srv   *httptest.Server
}

func newInbox(t *testing.T) *inbox {
	t.Helper()

	in := &inbox{}
	in.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		in.mu.Lock()
		in.hits = append(in.hits, hit{r.Method, r.Header.Get("X-Test-Host"), r.URL.Path, r.URL.RawQuery, r.Header.Clone(), body})

		code := http.StatusOK
		if len(in.codes) > 0 {
			code, in.codes = in.codes[0], in.codes[1:]
		}
		in.mu.Unlock()

		if code/100 == 3 {
			w.Header().Set("Location", "https://hooks.example.com/moved")
		}

		if strings.HasSuffix(r.URL.Path, "createSession") {
			_, _ = io.WriteString(w, `{"accessJwt":"jwt-1","did":"did:plc:test"}`)

			return
		}

		w.WriteHeader(code)
	}))
	t.Cleanup(in.srv.Close)

	return in
}

func (in *inbox) client() *http.Client {
	to, _ := url.Parse(in.srv.URL)

	return &http.Client{Timeout: 2 * time.Second, Transport: redirectTo{to}}
}

func (in *inbox) take() []hit {
	in.mu.Lock()
	defer in.mu.Unlock()

	out := in.hits
	in.hits = nil

	return out
}

type redirectTo struct{ to *url.URL }

func (t redirectTo) RoundTrip(r *http.Request) (*http.Response, error) {
	c := r.Clone(r.Context())
	c.Header.Set("X-Test-Host", r.URL.Host)
	c.URL.Scheme, c.URL.Host, c.Host = t.to.Scheme, t.to.Host, t.to.Host

	return http.DefaultTransport.RoundTrip(c)
}

const (
	slackURL   = "https://hooks.slack.com/services/T000/B000/XXXX"
	discordURL = "https://discord.com/api/webhooks/123/abc"
	chatURL    = "https://chat.googleapis.com/v1/spaces/AAA/messages?key=k&token=t"
	hookURL    = "https://hooks.example.com/opensi"
	hookSecret = "a-signing-secret-of-enough-length"
)

type allRig struct {
	repo *fakeRepo
	in   *inbox
	d    *Dispatcher
	ids  map[string]uint64
}

// allChannels is one Pro team with every kind of channel, mail included: the
// real Resend mailer, pointed at the receiver.
func allChannels(t *testing.T) *allRig {
	t.Helper()

	c, err := account.NewCipher(keyHex)
	if err != nil {
		t.Fatal(err)
	}

	r := &allRig{repo: newRepo(), in: newInbox(t), ids: map[string]uint64{}}
	mail := &account.Resend{Key: "re_test", From: "OpenSI Health <alerts@health.example>", HTTP: r.in.client(), URL: "https://api.resend.com/emails"}
	r.d = NewDispatcher(r.repo, c, mail, Options{
		BaseURL: "https://health.example", Now: func() time.Time { return t0 }, HTTP: r.in.client(), Backoff: time.Millisecond,
	})

	r.repo.plans[1] = "pro"

	for _, kind := range []string{store.RuleStatus, store.RuleDrift} {
		_, _ = r.repo.CreateAlertRule(context.Background(), store.AlertRule{
			TeamID: 1, ServiceID: 7, Kind: kind, MinSeverity: uint8(status.Degraded),
		}, t0)
	}

	for name, ep := range map[string]struct{ kind, url, secret string }{
		"slack": {account.ChannelSlack, slackURL, ""}, "discord": {account.ChannelDiscord, discordURL, ""},
		"chat": {account.ChannelWebhook, chatURL, ""}, "webhook": {account.ChannelWebhook, hookURL, hookSecret},
		"email": {account.ChannelEmail, "ada@example.com", ""},
	} {
		ch := store.AlertChannel{TeamID: 1, Kind: ep.kind, Target: ep.url}

		if ep.kind != account.ChannelEmail {
			raw, _ := json.Marshal(endpoint{URL: ep.url, Secret: ep.secret})

			sealed, err := c.Seal(raw)
			if err != nil {
				t.Fatal(err)
			}

			ch.SecretEnc, ch.Target = sealed, "masked"
		}

		r.ids[name], _ = r.repo.CreateAlertChannel(context.Background(), ch, t0)
	}

	return r
}

// byChannel sorts what arrived into the channel it was sent to.
func byChannel(t *testing.T, hits []hit) map[string]map[string]any {
	t.Helper()

	names := map[string]string{
		"hooks.slack.com": "slack", "discord.com": "discord", "chat.googleapis.com": "chat",
		"hooks.example.com": "webhook", "api.resend.com": "email",
	}
	out := map[string]map[string]any{}

	for _, h := range hits {
		name := names[h.host]
		if name == "" || out[name] != nil {
			t.Fatalf("unexpected or second request to %s%s", h.host, h.path)
		}

		if h.method != http.MethodPost || h.header.Get("Content-Type") != "application/json" {
			t.Errorf("%s: %s with Content-Type %q", name, h.method, h.header.Get("Content-Type"))
		}

		var body map[string]any
		if err := json.Unmarshal(h.body, &body); err != nil {
			t.Fatalf("%s: body is not JSON: %v", name, err)
		}

		out[name] = body

		switch name {
		case "slack":
			if h.path != "/services/T000/B000/XXXX" {
				t.Errorf("slack path = %s", h.path)
			}
		case "discord":
			if h.path != "/api/webhooks/123/abc" {
				t.Errorf("discord path = %s", h.path)
			}
		case "chat":
			if h.path != "/v1/spaces/AAA/messages" || h.query != "key=k&token=t" {
				t.Errorf("chat address = %s?%s", h.path, h.query)
			}
		case "email":
			if h.header.Get("Authorization") != "Bearer re_test" || h.path != "/emails" {
				t.Errorf("email request: %s %q", h.path, h.header.Get("Authorization"))
			}
		case "webhook":
			// The recipe of /docs/api, computed here and not with Sign.
			ts := h.header.Get("X-OpenSI-Timestamp")
			m := hmac.New(sha256.New, []byte(hookSecret))
			_, _ = m.Write([]byte(ts + "." + string(h.body)))

			if want := "sha256=" + hex.EncodeToString(m.Sum(nil)); h.header.Get("X-OpenSI-Signature") != want {
				t.Errorf("webhook signature = %q, want %q", h.header.Get("X-OpenSI-Signature"), want)
			}

			if ts != strconv.FormatInt(t0.Unix(), 10) {
				t.Errorf("webhook timestamp = %q", ts)
			}
		}

		if name != "webhook" && h.header.Get("X-OpenSI-Signature") != "" {
			t.Errorf("%s is signed", name)
		}
	}

	return out
}

// keys are the names of a JSON object, for a payload with exactly one field.
func only(t *testing.T, name string, body map[string]any, key string) string {
	t.Helper()

	s, ok := body[key].(string)
	if !ok || len(body) != 1 {
		t.Fatalf("%s body = %v, want only %q", name, body, key)
	}

	return s
}

func checkText(t *testing.T, name, got string, want ...string) {
	t.Helper()

	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%s: %q is not in:\n%s", name, w, got)
		}
	}
}

// all checks the five forms of one alert and returns the webhook body.
func (r *allRig) all(t *testing.T, subject, webhookEvent string, say ...string) map[string]any {
	t.Helper()

	got := byChannel(t, r.in.take())
	if len(got) != 5 {
		t.Fatalf("%s: %d channels were sent to, want 5 (%v)", webhookEvent, len(got), got)
	}

	checkText(t, "slack", only(t, "slack", got["slack"], "text"), append([]string{"*" + slackEscape(subject) + "*"}, say...)...)
	checkText(t, "chat", only(t, "chat", got["chat"], "text"), append([]string{"*" + subject + "*"}, say...)...)

	content, _ := got["discord"]["content"].(string)
	checkText(t, "discord", content, append([]string{"**" + subject + "**"}, say...)...)

	if m, _ := got["discord"]["allowed_mentions"].(map[string]any); m == nil || len(m["parse"].([]any)) != 0 || len(got["discord"]) != 2 {
		t.Errorf("discord body = %v", got["discord"])
	}

	mail := got["email"]
	if mail["subject"] != subject || mail["from"] != "OpenSI Health <alerts@health.example>" ||
		mail["to"].([]any)[0] != "ada@example.com" || !strings.Contains(mail["html"].(string), "<html") {
		t.Errorf("email = subject %q from %q to %v", mail["subject"], mail["from"], mail["to"])
	}

	checkText(t, "email", mail["text"].(string), say...)

	hook := got["webhook"]
	if hook["event"] != webhookEvent || hook["sent_at"] != t0.Format(time.RFC3339) {
		t.Errorf("webhook event %v sent_at %v", hook["event"], hook["sent_at"])
	}

	for _, d := range r.repo.deliveries {
		if d.status != store.DeliverySent {
			t.Errorf("delivery of %s is %s (%s)", d.Event, d.status, d.err)
		}
	}

	return hook
}

func TestEveryChannelHearsAnIncident(t *testing.T) {
	r := allChannels(t)
	ctx := context.Background()
	link := "https://health.example/incidents/9007199254740993"

	r.d.HandleIncident(ctx, event(incident.Opened, status.Major))
	h := r.all(t, "OpenAI: Major outage", "incident.opened",
		"OpenAI has a major outage. Elevated error rates on chat completions.", "Started: 4 October, 11:40 UTC", "Affected: gpt-x, gpt-y", link)

	inc := h["incident"].(map[string]any)
	if inc["id"] != "9007199254740993" || inc["status"] != "major-outage" || inc["resolved_at"] != nil || inc["url"] != link ||
		inc["started_at"] != "2026-10-04T11:40:00Z" || inc["first_seen_at"] != "2026-10-04T11:40:00Z" || inc["already_open"] != false {
		t.Errorf("opened incident = %v", inc)
	}

	up := event(incident.Updated, status.Major)
	up.Incident.Current = status.Degraded
	r.d.HandleIncident(ctx, up)
	r.all(t, "OpenAI: now degraded", "incident.updated",
		"The incident on OpenAI changed: it is now degraded.", "Worst so far: Major outage", link)

	r.d.HandleIncident(ctx, event(incident.Resolved, status.Major))
	h = r.all(t, "Resolved: OpenAI, after 20 minutes", "incident.resolved",
		"OpenAI has recovered.", "Lasted: 20 minutes", "Worst status: Major outage",
		"We saw this 12 minutes before the provider's status page did.", link)

	inc = h["incident"].(map[string]any)
	if inc["resolved_at"] != "2026-10-04T12:00:00Z" || inc["lead_seconds"] != float64(720) {
		t.Errorf("resolved incident = %v", inc)
	}
}

func TestEveryChannelHearsOfAnIncidentAlreadyOpen(t *testing.T) {
	r := allChannels(t)
	r.d.HandleOngoing(context.Background(), 1, event(incident.Opened, status.Partial).Incident)
	r.all(t, "OpenAI: Partial outage, already in progress", "incident.ongoing",
		"It began before this alert was set up or changed")
}

func TestEveryChannelHearsDrift(t *testing.T) {
	r := allChannels(t)
	r.d.HandleDrift(context.Background(), DriftEvent{
		ID: 3, ServiceID: 7, Service: "openai", ServiceName: "OpenAI", Model: "gpt-x", At: t0, Score: 61, Baseline: 90,
		Summary: "Fewer answers passed this week.",
	})

	h := r.all(t, "OpenAI (gpt-x): answer quality changed", "drift.detected",
		"The answers of OpenAI (gpt-x) changed.", "Fewer answers passed this week.", "https://health.example/status/openai")

	d := h["drift"].(map[string]any)
	if d["service"] != "openai" || d["model"] != "gpt-x" || d["score"] != 61.0 || d["baseline"] != 90.0 {
		t.Errorf("drift = %v", d)
	}
}

func TestEveryChannelHearsAboutTheTeamsOwnCheck(t *testing.T) {
	r := allChannels(t)
	a := account.PrivateAlert{
		TeamID: 1, Plan: account.Pro, TargetID: 4, Name: "prod", Kind: "llm.openai", Model: "gpt-x", Failing: true,
		Class: probe.AuthError, Since: t0.Add(-3 * time.Minute), At: t0,
	}

	r.d.HandlePrivate(context.Background(), a)
	h := r.all(t, "Your check “prod” is failing", "check.failing", "failed 3 times in a row", "The provider refused your key")

	if c := h["check"].(map[string]any); c["name"] != "prod" || c["result"] != "auth_error" || c["recovered_at"] != nil {
		t.Errorf("check = %v", c)
	}

	a.Failing, a.Class = false, probe.OK
	r.d.HandlePrivate(context.Background(), a)
	h = r.all(t, "Recovered: your check “prod”, after 3 minutes", "check.recovered", "passes again", "after 3 minutes")

	if c := h["check"].(map[string]any); c["result"] != "ok" || c["recovered_at"] != "2026-10-04T12:00:00Z" {
		t.Errorf("check = %v", c)
	}
}

func TestEveryChannelTakesATestSend(t *testing.T) {
	for _, name := range []string{"slack", "discord", "chat", "webhook", "email"} {
		r := allChannels(t)

		if err := r.d.SendTest(context.Background(), 1, r.ids[name], account.Pro); err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		got := byChannel(t, r.in.take())
		if len(got) != 1 || got[name] == nil {
			t.Fatalf("a test of %s went to %v", name, got)
		}

		raw, _ := json.Marshal(got[name])
		if name == "webhook" {
			if got[name]["event"] != "test" || len(got[name]) != 2 {
				t.Errorf("webhook test body = %s", raw)
			}

			continue
		}

		checkText(t, name, string(raw), "This was only a test, and it worked")
	}
}

// What /guides/channels promises: a 2xx within the limit; after a server
// error, a 429 or no answer we try once more; a redirect is not followed.
func TestRetryAndFailureAreRecorded(t *testing.T) {
	for name, c := range map[string]struct {
		codes  []int
		hits   int
		status string
		text   string
	}{
		"500 then 200":  {[]int{500}, 2, store.DeliverySent, ""},
		"429 then 200":  {[]int{429}, 2, store.DeliverySent, ""},
		"500 twice":     {[]int{500, 500, 500}, 2, store.DeliveryFailed, "endpoint answered 500 (hooks.example.com)"},
		"400":           {[]int{400}, 1, store.DeliveryFailed, "endpoint answered 400 (hooks.example.com)"},
		"404":           {[]int{404}, 1, store.DeliveryFailed, "endpoint answered 404 (hooks.example.com)"},
		"a redirect":    {[]int{302}, 1, store.DeliveryFailed, "endpoint answered 302 (hooks.example.com)"},
		"204 is taken":  {[]int{204}, 1, store.DeliverySent, ""},
		"202 is taken":  {[]int{202}, 1, store.DeliverySent, ""},
		"503 then fine": {[]int{503}, 2, store.DeliverySent, ""},
	} {
		r := allChannels(t)
		r.repo.channels = r.only("webhook")
		r.in.codes = c.codes
		// The redirect policy is the one the dispatcher's own client has.
		policy := account.GuardedClient(SendTimeout).CheckRedirect
		if policy == nil {
			t.Fatal("the default client has no redirect policy")
		}

		r.d.o.HTTP.CheckRedirect = policy

		r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

		hits := r.in.take()
		if len(hits) != c.hits {
			t.Errorf("%s: %d requests, want %d", name, len(hits), c.hits)
		}

		for _, h := range hits {
			if h.path == "/moved" {
				t.Errorf("%s: the redirect was followed", name)
			}
		}

		for _, d := range r.repo.deliveries {
			if d.status != c.status || d.err != c.text {
				t.Errorf("%s: recorded %s %q, want %s %q", name, d.status, d.err, c.status, c.text)
			}
		}

		if len(r.repo.deliveries) != 1 {
			t.Errorf("%s: %d deliveries", name, len(r.repo.deliveries))
		}
	}
}

// noAnswer fails every request before an answer, and counts them.
type noAnswer struct {
	mu sync.Mutex
	n  int
}

func (t *noAnswer) RoundTrip(*http.Request) (*http.Response, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.n++

	return nil, syscall.ECONNREFUSED
}

func TestNoAnswerIsTriedOnceMore(t *testing.T) {
	r := allChannels(t)
	r.repo.channels = r.only("webhook")

	down := &noAnswer{}
	r.d.o.HTTP = &http.Client{Transport: down}
	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if down.n != 2 || len(r.repo.deliveries) != 1 {
		t.Fatalf("%d attempts, %d deliveries; want 2 and 1", down.n, len(r.repo.deliveries))
	}

	for _, d := range r.repo.deliveries {
		if d.status != store.DeliveryFailed || d.err != "hooks.example.com refused the connection" {
			t.Errorf("recorded %s %q", d.status, d.err)
		}
	}
}

func (r *allRig) only(name string) []store.AlertChannel {
	for _, c := range r.repo.channels {
		if c.ID == r.ids[name] {
			return []store.AlertChannel{c}
		}
	}

	return nil
}

func TestSocialPostsReachBothNetworks(t *testing.T) {
	in := newInbox(t)
	s := NewSocial(newRepo(), func() bool { return true },
		SocialConfig{XToken: "x-token", BlueskyHandle: "opensi.example", BlueskyPassword: "app-pass"},
		Options{BaseURL: "https://health.example", Now: func() time.Time { return t0 }, HTTP: in.client()})

	ctx := context.Background()

	for _, c := range []struct {
		ev   incident.Event
		text string
	}{
		{event(incident.Opened, status.Major), "Major outage: OpenAI. Detected 11:40 UTC. https://health.example/incidents/9007199254740993"},
		{event(incident.Resolved, status.Major), "Resolved: OpenAI is back after a major outage that lasted 20 minutes. " +
			"We saw it 12 minutes before the provider's status page. https://health.example/incidents/9007199254740993"},
	} {
		s.HandleIncident(ctx, c.ev)
		s.HandleIncident(ctx, c.ev) // once per moment

		hits := in.take()
		if len(hits) != 3 {
			t.Fatalf("%d requests, want a tweet, a session and a record", len(hits))
		}

		var tweet struct{ Text string }
		_ = json.Unmarshal(hits[0].body, &tweet)

		if hits[0].host != "api.x.com" || hits[0].path != "/2/tweets" || hits[0].header.Get("Authorization") != "Bearer x-token" || tweet.Text != c.text {
			t.Errorf("tweet: %s%s %q", hits[0].host, hits[0].path, tweet.Text)
		}

		var session map[string]string
		_ = json.Unmarshal(hits[1].body, &session)

		if hits[1].host != "bsky.social" || hits[1].path != "/xrpc/com.atproto.server.createSession" ||
			session["identifier"] != "opensi.example" || session["password"] != "app-pass" {
			t.Errorf("session: %s%s %v", hits[1].host, hits[1].path, session)
		}

		var rec struct {
			Repo, Collection string
			Record           struct {
				Type   string `json:"$type"`
				Text   string `json:"text"`
				Facets []struct {
					Index    struct{ ByteStart, ByteEnd int }
					Features []struct{ URI string }
				} `json:"facets"`
			}
		}
		_ = json.Unmarshal(hits[2].body, &rec)

		if hits[2].host != "bsky.social" || hits[2].path != "/xrpc/com.atproto.repo.createRecord" || hits[2].header.Get("Authorization") != "Bearer jwt-1" ||
			rec.Repo != "did:plc:test" || rec.Collection != "app.bsky.feed.post" || rec.Record.Type != "app.bsky.feed.post" ||
			rec.Record.Text != c.text || len(rec.Record.Facets) != 1 {
			t.Fatalf("record: %s", hits[2].body)
		}

		f := rec.Record.Facets[0]
		if got := rec.Record.Text[f.Index.ByteStart:f.Index.ByteEnd]; got != f.Features[0].URI || !strings.HasPrefix(got, "https://") {
			t.Errorf("facet marks %q", got)
		}
	}
}
