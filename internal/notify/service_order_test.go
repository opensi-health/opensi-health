package notify

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// heardBy records what each address got, in order. The end of the first
// incident is slow to go, so that whatever did not wait for it would pass it.
type heardBy struct {
	mu  sync.Mutex
	got map[string][]string
}

func (h *heardBy) take(to, text string) {
	which := "theirs"
	if strings.Contains(text, "/incidents/2") {
		which = "ours"
	}

	if strings.Contains(text, "Resolved") || strings.Contains(text, `"resolved_at":"`) {
		which += " over"
		time.Sleep(20 * time.Millisecond)
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	h.got[to] = append(h.got[to], which)
}

type orderMail struct{ h *heardBy }

func (m orderMail) Send(_ context.Context, msg account.Message) error {
	m.h.take("email", msg.Subject+"\n"+msg.Text)

	return nil
}

// lifeTransport sends while the process has a send in it.
type lifeTransport struct{ l *life }

func (t lifeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if !t.l.step() {
		return nil, errDead
	}

	return http.DefaultTransport.RoundTrip(r)
}

// A channel is told that one incident of a service is over before it is told of
// the next, when both change in one minute, and also where the process ends
// between or during the two.
func TestI166TheEndOfOneIncidentComesBeforeTheNextOfItsService(t *testing.T) {
	of := func(id uint64, kind incident.EventKind) incident.Event {
		ev := event(kind, status.Major)
		ev.Incident.ID = id

		return ev
	}

	ended := of(1, incident.Resolved)
	opened := of(2, incident.Opened)

	// lives -1: the process does not end.
	for lives := int64(-1); lives < 20; lives++ {
		r := newRig(t)
		h := &heardBy{got: map[string][]string{}}

		hooks := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, q *http.Request) {
			body, _ := io.ReadAll(q.Body)
			h.take(q.URL.Path, string(body))
		}))

		r.team(1, "pro", 7)
		r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
		r.channel(t, 1, account.ChannelSlack, hooks.URL+"/slack", "")
		r.channel(t, 1, account.ChannelWebhook, hooks.URL+"/hook", "0123456789abcdef")

		clock := t0
		mortal := func(l *life) *Dispatcher {
			d := NewDispatcher(mortalRepo{r.repo, l}, r.cipher, mortalMail{&fakeMailer{}, l}, Options{
				BaseURL: "https://health.example/", Now: func() time.Time { return clock }, Backoff: time.Millisecond, EmailCap: -1,
				HTTP: &http.Client{Transport: lifeTransport{l}, Timeout: time.Second},
			})
			d.mail = lifeMail{orderMail{h}, l}

			return d
		}

		live := &life{}
		live.left.Store(1 << 30)
		mortal(live).HandleIncident(context.Background(), of(1, incident.Opened))

		first := &life{}
		first.left.Store(1 << 30)

		if lives >= 0 {
			first.left.Store(lives)
		}

		d := mortal(first)
		sendEnd, sendOpening := d.QueueIncident(ended), d.QueueIncident(opened)

		var wg sync.WaitGroup
		wg.Go(func() { sendOpening(context.Background()) })
		wg.Go(func() { sendEnd(context.Background()) })
		wg.Wait()

		if lives >= 0 {
			clock = t0.Add(20 * time.Minute)
			next := mortal(live)
			clock = clock.Add(2 * time.Minute)

			incidents := map[uint64]incident.Incident{1: ended.Incident, 2: opened.Incident}
			if err := next.Resume(context.Background(), func(id uint64) (incident.Incident, bool) {
				inc, ok := incidents[id]

				return inc, ok
			}); err != nil {
				t.Fatal(err)
			}

			// What had not been claimed of either comes with its next event.
			next.HandleIncident(context.Background(), ended)
			next.HandleIncident(context.Background(), opened)
		}

		hooks.Close()

		for _, to := range []string{"email", "/slack", "/hook"} {
			if want := []string{"theirs", "theirs over", "ours"}; !slices.Equal(h.got[to], want) {
				t.Errorf("lives %d: %s got %v, want %v", lives, to, h.got[to], want)
			}
		}
	}
}

type lifeMail struct {
	to orderMail
	l  *life
}

func (m lifeMail) Send(ctx context.Context, msg account.Message) error {
	if !m.l.step() {
		return errDead
	}

	return m.to.Send(ctx, msg)
}
