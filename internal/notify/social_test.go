package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

const incidentLink = "https://health.example/incidents/9007199254740993"

func TestSocialText(t *testing.T) {
	text, moment, ok := SocialText(event(incident.Opened, status.Major), incidentLink, t0)
	if !ok || moment != momentOpen || text != "Major outage: OpenAI. Detected 11:40 UTC. "+incidentLink {
		t.Fatalf("open: %q, %q, %v", text, moment, ok)
	}

	text, moment, ok = SocialText(event(incident.Resolved, status.Major), incidentLink, t0)
	want := "Resolved: OpenAI is back after a major outage that lasted 20 minutes. " +
		"We saw it 12 minutes before the provider's status page. " + incidentLink
	if !ok || moment != momentResolved || text != want {
		t.Fatalf("resolved:\n got  %q\n want %q", text, want)
	}

	// L1: one that was not that bad all along is not given its whole length as
	// a major outage.
	got := event(incident.Resolved, status.Major)
	got.Incident.Detail.OpenedLevel = "partial-outage"
	got.Incident.Detail.Timeline = append(got.Incident.Detail.Timeline,
		incident.Entry{At: got.Incident.StartedAt.Add(5 * time.Minute), Text: "Status changed to major outage."})

	if text, _, _ := SocialText(got, incidentLink, t0); !strings.HasPrefix(text, "Resolved: OpenAI is back after an incident of 20 minutes, a major outage at its worst. ") {
		t.Errorf("got worse: %q", text)
	}

	// An incident that became Major after opening is posted when it does.
	if _, moment, ok := SocialText(event(incident.Updated, status.Major), incidentLink, t0); !ok || moment != momentOpen {
		t.Fatalf("updated to Major: %q, %v", moment, ok)
	}

	// Anything less than a Major outage is not posted, at any moment.
	for _, sev := range []status.Status{status.Degraded, status.Partial} {
		for _, kind := range []incident.EventKind{incident.Opened, incident.Updated, incident.Resolved} {
			if text, _, ok := SocialText(event(kind, sev), incidentLink, t0); ok {
				t.Errorf("%s at %s is posted: %q", kind, sev, text)
			}
		}
	}

	// A Major incident that has already eased is not announced as an outage.
	eased := event(incident.Updated, status.Major)
	eased.Incident.Current = status.Degraded

	if text, _, ok := SocialText(eased, incidentLink, t0); ok {
		t.Errorf("an eased incident is posted: %q", text)
	}
}

func TestSocialTextFitsThePost(t *testing.T) {
	ev := event(incident.Resolved, status.Major)
	ev.Incident.ServiceName = strings.Repeat("Très Long Nom ", 30)

	text, _, ok := SocialText(ev, incidentLink, t0)
	if !ok {
		t.Fatal("not posted")
	}

	if n := utf8.RuneCountInString(text); n > PostLimit {
		t.Fatalf("post is %d characters, limit %d", n, PostLimit)
	}

	if !strings.HasSuffix(text, " "+incidentLink) || !utf8.ValidString(text) {
		t.Fatalf("the link was cut or the text is not valid UTF-8: %q", text)
	}
}

// networks is a fake X and Bluesky.
type networks struct {
	*httptest.Server

	mu    sync.Mutex
	calls []string
	posts map[string][]map[string]any
	auth  map[string]string
}

func newNetworks(t *testing.T) *networks {
	t.Helper()

	n := &networks{posts: map[string][]map[string]any{}, auth: map[string]string{}}
	n.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)

		var body map[string]any
		_ = json.Unmarshal(raw, &body)

		n.mu.Lock()
		n.calls = append(n.calls, req.URL.Path)
		n.posts[req.URL.Path] = append(n.posts[req.URL.Path], body)
		n.auth[req.URL.Path] = req.Header.Get("Authorization")
		n.mu.Unlock()

		if strings.HasSuffix(req.URL.Path, "createSession") {
			_, _ = io.WriteString(w, `{"accessJwt":"jwt-1","did":"did:plc:abc"}`)

			return
		}

		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(n.Close)

	return n
}

func (n *networks) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()

	return len(n.calls)
}

func newSocial(t *testing.T, enabled bool, cfg SocialConfig) (*Social, *networks, *fakeRepo) {
	t.Helper()

	n, repo := newNetworks(t), newRepo()

	s := NewSocial(repo, func() bool { return enabled }, cfg, Options{
		BaseURL: "https://health.example", Now: func() time.Time { return t0 }, HTTP: &http.Client{Timeout: 2 * time.Second},
	})
	s.XAPI, s.BlueskyAPI = n.URL, n.URL

	return s, n, repo
}

var allNetworks = SocialConfig{XToken: "x-token", BlueskyHandle: "opensi.bsky.social", BlueskyPassword: "app-pw"}

func TestSocialFlagOffSendsNothing(t *testing.T) {
	s, n, repo := newSocial(t, false, allNetworks)

	for _, kind := range []incident.EventKind{incident.Opened, incident.Updated, incident.Resolved} {
		s.HandleIncident(context.Background(), event(kind, status.Major))
	}

	if n.count() != 0 {
		t.Fatalf("%d calls with flags.social_posting off: %v", n.count(), n.calls)
	}

	if len(repo.deliveries) != 0 {
		t.Fatal("a post was claimed with the flag off; it could never be sent later")
	}

	// A nil flag function and a nil poster are off too.
	NewSocial(repo, nil, allNetworks, Options{}).HandleIncident(context.Background(), event(incident.Opened, status.Major))

	var none *Social
	none.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if n.count() != 0 {
		t.Fatal("a call was made")
	}
}

func TestSocialPosts(t *testing.T) {
	s, n, repo := newSocial(t, true, allNetworks)
	ctx := context.Background()

	s.HandleIncident(ctx, event(incident.Opened, status.Major))

	want := []string{"/2/tweets", "/xrpc/com.atproto.server.createSession", "/xrpc/com.atproto.repo.createRecord"}
	if strings.Join(n.calls, " ") != strings.Join(want, " ") {
		t.Fatalf("calls = %v, want %v", n.calls, want)
	}

	text := "Major outage: OpenAI. Detected 11:40 UTC. " + incidentLink

	if got := n.posts["/2/tweets"][0]["text"]; got != text || n.auth["/2/tweets"] != "Bearer x-token" {
		t.Fatalf("X post = %v, auth %q", got, n.auth["/2/tweets"])
	}

	if got := n.posts["/xrpc/com.atproto.server.createSession"][0]; got["identifier"] != "opensi.bsky.social" || got["password"] != "app-pw" {
		t.Fatalf("bluesky session request = %v", got)
	}

	rec := n.posts["/xrpc/com.atproto.repo.createRecord"][0]
	record := rec["record"].(map[string]any)

	if rec["repo"] != "did:plc:abc" || rec["collection"] != "app.bsky.feed.post" || record["text"] != text ||
		record["$type"] != "app.bsky.feed.post" || n.auth["/xrpc/com.atproto.repo.createRecord"] != "Bearer jwt-1" {
		t.Fatalf("bluesky record = %v", rec)
	}

	// The link facet covers exactly the URL's bytes.
	index := record["facets"].([]any)[0].(map[string]any)["index"].(map[string]any)
	start, end := int(index["byteStart"].(float64)), int(index["byteEnd"].(float64))

	if text[start:end] != incidentLink {
		t.Fatalf("facet covers %q", text[start:end])
	}

	// The same moment again posts nothing; so does the incident being
	// reported as updated while still Major.
	s.HandleIncident(ctx, event(incident.Opened, status.Major))
	s.HandleIncident(ctx, event(incident.Updated, status.Major))

	if n.count() != 3 {
		t.Fatalf("%d calls after replays, want 3", n.count())
	}

	s.HandleIncident(ctx, event(incident.Resolved, status.Major))

	if n.count() != 6 || !strings.HasPrefix(n.posts["/2/tweets"][1]["text"].(string), "Resolved: OpenAI") {
		t.Fatalf("resolve: %d calls, posts %v", n.count(), n.posts["/2/tweets"])
	}

	if got := repo.outcomes(); got[store.DeliverySent] != 4 || len(got) != 1 {
		t.Fatalf("recorded posts = %v, want 4 sent", got)
	}

	// Lesser incidents are not posted.
	s.HandleIncident(ctx, event(incident.Opened, status.Partial))

	if n.count() != 6 {
		t.Fatal("a partial outage was posted")
	}
}

func TestSocialSkipsNetworksWithoutCredentials(t *testing.T) {
	cases := map[string]struct {
		cfg   SocialConfig
		calls int
	}{
		"none":                {SocialConfig{}, 0},
		"x only":              {SocialConfig{XToken: "t"}, 1},
		"bluesky only":        {SocialConfig{BlueskyHandle: "h", BlueskyPassword: "p"}, 2},
		"bluesky no password": {SocialConfig{BlueskyHandle: "h"}, 0},
	}

	for name, c := range cases {
		s, n, _ := newSocial(t, true, c.cfg)
		s.HandleIncident(context.Background(), event(incident.Opened, status.Major))

		if n.count() != c.calls {
			t.Errorf("%s: %d calls, want %d (%v)", name, n.count(), c.calls, n.calls)
		}
	}
}

func TestDispatcherTellsSocial(t *testing.T) {
	s, n, _ := newSocial(t, true, SocialConfig{XToken: "t"})

	r := newRig(t)
	r.d.o.Social = s

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if n.count() != 1 {
		t.Fatalf("%d social calls from the dispatcher, want 1", n.count())
	}
}

// The link is never cut, however little room it leaves the sentence.
func TestSocialTextWithALongLink(t *testing.T) {
	for _, n := range []int{200, 270, 277, 278, 279, 280, 400} {
		link := "https://health.example/" + strings.Repeat("a", n-len("https://health.example/"))

		for _, kind := range []incident.EventKind{incident.Opened, incident.Resolved} {
			text, _, ok := SocialText(event(kind, status.Major), link, t0)
			if !ok {
				t.Fatalf("link of %d, %s: not posted", n, kind)
			}

			if !strings.HasSuffix(text, link) {
				t.Errorf("link of %d, %s: the link was cut: %q", n, kind, text)
			}

			if got := utf8.RuneCountInString(text); n < PostLimit && got > PostLimit {
				t.Errorf("link of %d, %s: post is %d characters", n, kind, got)
			}

			if strings.HasPrefix(text, " ") {
				t.Errorf("link of %d, %s: post starts with a space: %q", n, kind, text)
			}
		}
	}
}

func TestSocialTextMoments(t *testing.T) {
	tests := []struct {
		name   string
		change func(*incident.Event)
		moment string
		ok     bool
		has    string
	}{
		{"opened at major", func(*incident.Event) {}, momentOpen, true, "Major outage: OpenAI. Detected 11:40 UTC."},
		{"escalated to major", func(e *incident.Event) { e.Kind = incident.Updated }, momentOpen, true, "Major outage: OpenAI."},
		{"eased from major: said once already", func(e *incident.Event) { e.Kind, e.Incident.Current = incident.Updated, status.Partial }, "", false, ""},
		{"never reached major", func(e *incident.Event) { e.Incident.Severity, e.Incident.Current = status.Partial, status.Partial }, "", false, ""},
		{"no display name: the slug", func(e *incident.Event) { e.Incident.ServiceName = "" }, momentOpen, true, "Major outage: openai."},
		{"resolved with no lead", func(e *incident.Event) {
			e.Kind, e.Incident.ResolvedAt, e.Incident.Current = incident.Resolved, t0, status.Operational
		}, momentResolved, true, "lasted 20 minutes. https://"},
		{"resolved when the vendor was first", func(e *incident.Event) {
			e.Kind, e.Incident.ResolvedAt, e.Incident.Current = incident.Resolved, t0, status.Operational
			e.Incident.OfficialStartedAt = e.Incident.StartedAt.Add(-time.Minute)
		}, momentResolved, true, "lasted 20 minutes. https://"},
	}

	for _, tc := range tests {
		ev := event(incident.Opened, status.Major)
		tc.change(&ev)

		text, moment, ok := SocialText(ev, incidentLink, t0)
		if ok != tc.ok || moment != tc.moment || !strings.Contains(text, tc.has) {
			t.Errorf("%s: %q %q %v", tc.name, text, moment, ok)
		}
	}
}

// A network that refuses the post: recorded as failed, said once in the log
// without a credential, and not tried again.
func TestSocialFailures(t *testing.T) {
	cfg := SocialConfig{XToken: "x-token-SECRET", BlueskyHandle: "opensi.bsky.social", BlueskyPassword: "app-pw-SECRET"}

	tests := []struct {
		name    string
		handler http.HandlerFunc
		failed  int
		sent    int
		errs    []string
	}{
		{"both refuse", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) },
			2, 0, []string{" answered 401"}},
		{"a redirect is a refusal", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotModified) },
			2, 0, []string{" answered 304"}},
		{"bluesky session with no token", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) },
			1, 1, []string{"bluesky session has no token"}},
		{"bluesky session that is not JSON", func(w http.ResponseWriter, req *http.Request) {
			if strings.HasSuffix(req.URL.Path, "createSession") {
				_, _ = io.WriteString(w, `<html>`)
			}
		}, 1, 1, []string{"invalid character"}},
		{"bluesky refuses the record", func(w http.ResponseWriter, req *http.Request) {
			if strings.HasSuffix(req.URL.Path, "createSession") {
				_, _ = io.WriteString(w, `{"accessJwt":"jwt-SECRET","did":"did:plc:abc"}`)

				return
			}

			if strings.HasSuffix(req.URL.Path, "createRecord") {
				w.WriteHeader(http.StatusBadRequest)
			}
		}, 1, 1, []string{" answered 400"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var calls int32

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				atomic.AddInt32(&calls, 1)
				tc.handler(w, req)
			}))
			defer srv.Close()

			repo, log := newRepo(), &logSpy{}
			s := NewSocial(repo, func() bool { return true }, cfg, Options{
				BaseURL: "https://health.example", Now: func() time.Time { return t0 }, Logger: log,
				HTTP: &http.Client{Timeout: 2 * time.Second},
			})
			s.XAPI, s.BlueskyAPI = srv.URL, srv.URL

			s.HandleIncident(context.Background(), event(incident.Opened, status.Major))

			if got := repo.outcomes(); got[store.DeliveryFailed] != tc.failed || got[store.DeliverySent] != tc.sent {
				t.Fatalf("recorded = %v, want %d failed and %d sent", got, tc.failed, tc.sent)
			}

			stored := ""
			for _, d := range repo.deliveries {
				stored += d.err + "\n"
			}

			for _, want := range tc.errs {
				if !strings.Contains(stored, want) || !strings.Contains(log.text(), want) {
					t.Errorf("want %q stored and logged; stored %q, logged %q", want, stored, log.text())
				}
			}

			if all := stored + log.text(); strings.Contains(all, "SECRET") {
				t.Errorf("a credential was stored or logged: %q", all)
			}

			// The moment is spent: a replay calls nobody.
			before := atomic.LoadInt32(&calls)

			s.HandleIncident(context.Background(), event(incident.Opened, status.Major))

			if after := atomic.LoadInt32(&calls); after != before {
				t.Errorf("a failed post was tried again (%d more calls)", after-before)
			}
		})
	}
}

func TestSocialTransportFailureHidesNothingAndLeaksNothing(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	dead := "http://" + ln.Addr().String()
	_ = ln.Close()

	repo, log := newRepo(), &logSpy{}
	s := NewSocial(repo, func() bool { return true }, SocialConfig{XToken: "x-token-SECRET"}, Options{Logger: log})
	s.XAPI = dead

	s.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if got := repo.outcomes(); got[store.DeliveryFailed] != 1 || len(got) != 1 {
		t.Fatalf("recorded = %v", got)
	}

	if !strings.Contains(log.text(), "x post failed") || strings.Contains(log.text(), "SECRET") {
		t.Fatalf("log = %q", log.text())
	}

	if s.o.HTTP.Timeout != SendTimeout {
		t.Errorf("default social client timeout = %v", s.o.HTTP.Timeout)
	}
}

func TestSocialStorageFailures(t *testing.T) {
	down := errors.New("database is down")

	// The claim fails: nothing is posted unclaimed.
	n, repo, log := newNetworks(t), newRepo(), &logSpy{}
	s := NewSocial(failingRepo{fakeRepo: repo, insert: down}, func() bool { return true }, allNetworks,
		Options{Logger: log, HTTP: &http.Client{Timeout: 2 * time.Second}})
	s.XAPI, s.BlueskyAPI = n.URL, n.URL

	s.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if n.count() != 0 || !strings.Contains(log.text(), "claiming social post: database is down") {
		t.Fatalf("%d calls, log %q", n.count(), log.text())
	}

	// The outcome cannot be written: posted once all the same, and logged.
	n, repo, log = newNetworks(t), newRepo(), &logSpy{}
	s = NewSocial(failingRepo{fakeRepo: repo, finish: down}, func() bool { return true }, SocialConfig{XToken: "t"},
		Options{Logger: log, HTTP: &http.Client{Timeout: 2 * time.Second}})
	s.XAPI = n.URL

	s.HandleIncident(context.Background(), event(incident.Opened, status.Major))
	s.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if n.count() != 1 || !strings.Contains(log.text(), "recording social post: database is down") {
		t.Fatalf("%d calls, log %q", n.count(), log.text())
	}
}

// As for alerts: a post that was claimed is recorded even when the caller's
// context ended while it was being sent.
func TestSocialOutcomeIsRecordedWhenTheCallerGoesAway(t *testing.T) {
	slow := newHanging(t)
	repo := newRepo()

	s := NewSocial(strictRepo{repo}, func() bool { return true }, SocialConfig{XToken: "t"},
		Options{HTTP: &http.Client{Timeout: 2 * time.Second}})
	s.XAPI = slow.URL

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)

		s.HandleIncident(ctx, event(incident.Opened, status.Major))
	}()

	<-slow.entered
	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("HandleIncident did not return after its context was cancelled")
	}

	if got := repo.outcomes(); got[store.DeliveryFailed] != 1 || len(got) != 1 {
		t.Fatalf("recorded = %v, want 1 failed and none pending", got)
	}
}

func TestSocialConfigFrom(t *testing.T) {
	env := configMap{"X_API_TOKEN": "x", "BLUESKY_HANDLE": "h", "BLUESKY_APP_PASSWORD": "p", "OTHER": "o"}

	if got := SocialConfigFrom(env); got != (SocialConfig{XToken: "x", BlueskyHandle: "h", BlueskyPassword: "p"}) {
		t.Fatalf("config = %+v", got)
	}

	if got := SocialConfigFrom(configMap{}); got != (SocialConfig{}) {
		t.Fatalf("empty config = %+v", got)
	}
}

type configMap map[string]string

func (c configMap) Get(k string) string { return c[k] }
