package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// lastOf is the outcome recorded for a team's latest delivery to a channel.
func (f *fakeRepo) lastOf(channelID uint64) *delivery {
	f.mu.Lock()
	defer f.mu.Unlock()

	var last *delivery

	for _, d := range f.deliveries {
		if d.ChannelID == channelID && (last == nil || d.id > last.id) {
			last = d
		}
	}

	return last
}

func TestSendTestReachesAWebhookSigned(t *testing.T) {
	r := newRig(t)
	hook := newReceiver(t)

	r.team(1, "free")
	id := r.channel(t, 1, account.ChannelWebhook, hook.URL, "webhook-signing-secret")

	if err := r.d.SendTest(context.Background(), 1, id, account.Pro); err != nil {
		t.Fatalf("SendTest = %v", err)
	}

	if hook.hits() != 1 {
		t.Fatalf("%d calls, want 1", hook.hits())
	}

	body, head := hook.bodies[0], hook.heads[0]
	if head.Get("X-OpenSI-Signature") != Sign("webhook-signing-secret", head.Get("X-OpenSI-Timestamp"), body) {
		t.Fatal("the test is not signed like an alert")
	}

	var p Payload
	if err := json.Unmarshal(body, &p); err != nil || p.Event != EventTest || p.Incident != nil {
		t.Fatalf("payload = %s, %v", body, err)
	}

	if d := r.repo.lastOf(id); d == nil || d.status != store.DeliverySent || d.Event != EventTest || d.RuleID != 0 {
		t.Fatalf("recorded = %+v", d)
	}
}

func TestSendTestReportsWhyItFailed(t *testing.T) {
	tests := []struct {
		name    string
		answer  int
		hits    int
		wantErr string
	}{
		{"404 is final", http.StatusNotFound, 1, "endpoint answered 404 (127.0.0.1)"},
		{"500 is tried again", http.StatusInternalServerError, attempts, "endpoint answered 500 (127.0.0.1)"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, log := newRig(t), &logSpy{}
			r.d.o.Logger = log
			hook := newReceiver(t)
			hook.status = tc.answer

			r.team(1, "pro")
			id := r.channel(t, 1, account.ChannelWebhook, hook.URL, "s3cret-s3cret-s3cret")

			err := r.d.SendTest(context.Background(), 1, id, account.Pro)
			if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("SendTest = %v, want %q", err, tc.wantErr)
			}

			if hook.hits() != tc.hits {
				t.Errorf("%d calls, want %d", hook.hits(), tc.hits)
			}

			if d := r.repo.lastOf(id); d == nil || d.status != store.DeliveryFailed || d.err != tc.wantErr {
				t.Errorf("recorded = %+v", d)
			}

			if !strings.Contains(log.text(), tc.wantErr) || strings.Contains(log.text(), hook.URL) {
				t.Errorf("log = %q: the failure is not logged, or the URL is", log.text())
			}
		})
	}
}

func TestSendTestRetriesOnceThenSucceeds(t *testing.T) {
	r := newRig(t)

	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)

			return
		}

		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	r.team(1, "pro")
	id := r.channel(t, 1, account.ChannelWebhook, srv.URL, "s3cret-s3cret-s3cret")

	if err := r.d.SendTest(context.Background(), 1, id, account.Pro); err != nil || calls.Load() != 2 {
		t.Fatalf("SendTest = %v after %d calls, want success on the second", err, calls.Load())
	}

	if d := r.repo.lastOf(id); d.status != store.DeliverySent {
		t.Fatalf("recorded = %+v", d)
	}
}

func TestSendTestTimesOut(t *testing.T) {
	r := newRig(t)

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		select {
		case <-release:
		case <-req.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })

	r.d.o.HTTP = &http.Client{Timeout: 50 * time.Millisecond}

	r.team(1, "pro")
	id := r.channel(t, 1, account.ChannelWebhook, srv.URL, "s3cret-s3cret-s3cret")

	err := r.d.SendTest(context.Background(), 1, id, account.Pro)
	if err == nil || err.Error() != "127.0.0.1 did not answer in time" {
		t.Fatalf("SendTest = %v, want a timeout", err)
	}

	if strings.Contains(err.Error(), srv.URL) {
		t.Fatalf("the error quotes the URL: %v", err)
	}

	if d := r.repo.lastOf(id); d.status != store.DeliveryFailed {
		t.Fatalf("recorded = %+v", d)
	}
}

func TestSendTestRefusals(t *testing.T) {
	r := newRig(t)
	hook := newReceiver(t)

	r.team(1, "pro")
	r.team(2, "pro")
	id := r.channel(t, 1, account.ChannelWebhook, hook.URL, "s3cret-s3cret-s3cret")

	// Another team's channel is not found.
	if err := r.d.SendTest(context.Background(), 2, id, account.Pro); !errors.Is(err, ErrNoChannel) {
		t.Fatalf("other team: %v", err)
	}

	if err := r.d.SendTest(context.Background(), 1, id, account.Pro); err != nil {
		t.Fatal(err)
	}

	// One a minute.
	if err := r.d.SendTest(context.Background(), 1, id, account.Pro); !errors.Is(err, ErrTestTooSoon) || hook.hits() != 1 {
		t.Fatalf("second test: %v, %d calls", err, hook.hits())
	}

	r.d.o.Now = func() time.Time { return t0.Add(time.Minute) }

	if err := r.d.SendTest(context.Background(), 1, id, account.Pro); err != nil || hook.hits() != 2 {
		t.Fatalf("a minute later: %v, %d calls", err, hook.hits())
	}
}

func TestSendTestEmail(t *testing.T) {
	r := newRig(t)

	r.team(1, "free")
	id := r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	if err := r.d.SendTest(context.Background(), 1, id, account.Pro); err != nil || r.mail.count() != 1 {
		t.Fatalf("SendTest = %v, %d emails", err, r.mail.count())
	}

	m := r.mail.sent[0]
	if m.To != "ada@example.com" || !strings.Contains(m.Subject, "test alert") || m.HTML == "" ||
		!strings.Contains(m.Text, "https://health.example/app/channels") {
		t.Fatalf("email = %+v", m)
	}
}

// Real email alerts of a Free team wait for the daily mail: its test says so.
// A webhook's go out as they happen on every plan.
func TestATestEmailSaysWhenRealAlertsCome(t *testing.T) {
	for _, tc := range []struct {
		kind  string
		plan  account.Plan
		daily bool
	}{{account.ChannelEmail, account.Free, true}, {account.ChannelEmail, account.Pro, false}, {account.ChannelSlack, account.Free, false}} {
		m, err := testMessage("https://health.example", t0, tc.kind == account.ChannelEmail && !account.InstantEmail(tc.plan), false)
		if err != nil {
			t.Fatal(err)
		}

		if strings.Contains(m.Text, "once a day") != tc.daily || strings.Contains(m.Text, "the same way") == tc.daily {
			t.Errorf("%s, %v: %q", tc.kind, tc.plan, m.Text)
		}

		// A test may be asked for on the site or in a connected app.
		if !strings.Contains(m.HTML, "you asked for a test, on OpenSI Health or in an app you connected to it.") {
			t.Errorf("%s: the email doesn't say where a test is asked for", tc.kind)
		}
	}

	r := newRig(t)
	r.team(1, "free")
	id := r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	if err := r.d.SendTest(context.Background(), 1, id, account.Free); err != nil || !strings.Contains(r.mail.sent[0].Text, "come here once a day, in one email") {
		t.Errorf("SendTest = %v: %+v", err, r.mail.sent)
	}
}

// An alert that fails is logged as well as recorded: a failure that is only
// in a table is one nobody sees.
func TestAFailedAlertIsLogged(t *testing.T) {
	r, log := newRig(t), &logSpy{}
	r.d.o.Logger = log
	hook := newReceiver(t)
	hook.status = http.StatusGone

	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelWebhook, hook.URL, "s3cret-s3cret-s3cret")

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if !strings.Contains(log.text(), "endpoint answered 410") || strings.Contains(log.text(), hook.URL) {
		t.Fatalf("log = %q", log.text())
	}
}

// Tests by email have a number a day: they come out of the mail of
// everybody's alerts.
func TestTestsByEmailHaveADay(t *testing.T) {
	r := newRig(t)
	r.team(1, "free")
	id := r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	now := t0
	r.d.o.Now = func() time.Time { return now }

	for i := range TestEmails + 1 {
		now = now.Add(2 * time.Minute)

		if err := r.d.SendTest(context.Background(), 1, id, account.Free); (err != nil) != (i == TestEmails) {
			t.Fatalf("test %d: %v", i+1, err)
		}
	}

	now = now.Add(24 * time.Hour)

	if err := r.d.SendTest(context.Background(), 1, id, account.Free); err != nil {
		t.Errorf("the next day: %v", err)
	}
}
