package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// failOnce sends an incident to a team whose channel's endpoint answers 404,
// then mends the endpoint. It returns the failed delivery.
func failOnce(t *testing.T, r *rig, hook *receiver, channel uint64) *delivery {
	t.Helper()

	hook.status = http.StatusNotFound
	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))
	hook.status = http.StatusOK

	d := r.repo.lastOf(channel)
	if d == nil || d.status != store.DeliveryFailed || r.repo.texts[d.id] == "" {
		t.Fatalf("not failed with its text kept: %+v", d)
	}

	return d
}

func hookRig(t *testing.T) (*rig, *receiver, uint64) {
	t.Helper()

	r, hook := newRig(t), newReceiver(t)
	r.team(1, "pro", 7)

	return r, hook, r.channel(t, 1, account.ChannelWebhook, hook.URL, "s3cret-s3cret-s3cret")
}

func TestRetrySendsTheAlertAgainOnce(t *testing.T) {
	r, hook, ch := hookRig(t)
	d := failOnce(t, r, hook, ch)

	if daily, err := r.d.Retry(context.Background(), 2, d.id); daily || !errors.Is(err, ErrNoRetry) || hook.hits() != 1 {
		t.Fatalf("another team's: %v, %v", daily, err)
	}

	r.d.o.Now = func() time.Time { return t0.Add(time.Hour) }

	if daily, err := r.d.Retry(context.Background(), 1, d.id); daily || err != nil {
		t.Fatalf("Retry = %v, %v", daily, err)
	}

	// The receiver gets the body it would have had, signed for the new time.
	if hook.hits() != 2 || string(hook.bodies[0]) != string(hook.bodies[1]) {
		t.Fatalf("%d calls; the bodies differ:\n%s\n%s", hook.hits(), hook.bodies[0], hook.bodies[1])
	}

	head := hook.heads[1]
	if head.Get("X-OpenSI-Timestamp") == hook.heads[0].Get("X-OpenSI-Timestamp") ||
		head.Get("X-OpenSI-Signature") != Sign("s3cret-s3cret-s3cret", head.Get("X-OpenSI-Timestamp"), hook.bodies[1]) {
		t.Fatal("not signed for the time it was sent")
	}

	if d.status != store.DeliverySent || d.err != "" || r.repo.kept() != 0 {
		t.Fatalf("recorded as %+v, %d texts kept", d, r.repo.kept())
	}

	// It arrived: not again.
	if _, err := r.d.Retry(context.Background(), 1, d.id); !errors.Is(err, ErrNoRetry) || hook.hits() != 2 {
		t.Fatalf("again: %v, %d calls", err, hook.hits())
	}
}

func TestRetryThatFailsCanBeTriedAgain(t *testing.T) {
	r, hook, ch := hookRig(t)
	log := &logSpy{}
	r.d.o.Logger = log
	d := failOnce(t, r, hook, ch)

	hook.status = http.StatusGone

	_, err := r.d.Retry(context.Background(), 1, d.id)
	if err == nil || err.Error() != "endpoint answered 410 (127.0.0.1)" {
		t.Fatalf("Retry = %v", err)
	}

	if d.status != store.DeliveryFailed || d.err != err.Error() || r.repo.kept() != 1 {
		t.Fatalf("recorded as %+v, %d texts kept", d, r.repo.kept())
	}

	if !strings.Contains(log.text(), "again failed") || strings.Contains(log.text(), hook.URL) {
		t.Errorf("log = %q", log.text())
	}

	hook.status = http.StatusOK

	if _, err := r.d.Retry(context.Background(), 1, d.id); err != nil || d.status != store.DeliverySent {
		t.Fatalf("after it was mended: %v, %+v", err, d)
	}
}

// A retry that cannot be made sends nothing and leaves the delivery as it
// was, with its text.
func TestRetryRefusals(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(r *rig, d *delivery)
		refusal bool // worded by the plan
	}{
		{"three days old", func(r *rig, _ *delivery) {
			r.d.o.Now = func() time.Time { return t0.Add(RetryFor + time.Millisecond) }
		}, false},
		{"its channel is removed", func(r *rig, _ *delivery) { r.repo.channels = nil }, false},
		{"its channel is off", func(r *rig, _ *delivery) { r.repo.channels[0].Enabled = false }, false},
		{"the plan has no such channel", func(r *rig, _ *delivery) { r.repo.channels[0].Kind = "sms" }, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, hook, ch := hookRig(t)
			d := failOnce(t, r, hook, ch)
			was := d.err

			tc.arrange(r, d)

			_, err := r.d.Retry(context.Background(), 1, d.id)

			var plan account.Refusal
			if (tc.refusal && !errors.As(err, &plan)) || (!tc.refusal && !errors.Is(err, ErrNoRetry)) {
				t.Fatalf("Retry = %v", err)
			}

			if hook.hits() != 1 || d.status != store.DeliveryFailed || d.err != was || r.repo.kept() != 1 {
				t.Fatalf("%d calls, %+v, %d texts", hook.hits(), d, r.repo.kept())
			}
		})
	}

	r, hook, ch := hookRig(t)
	d := failOnce(t, r, hook, ch)
	r.d.o.Now = func() time.Time { return t0.Add(RetryFor) }

	if _, err := r.d.Retry(context.Background(), 1, d.id); err != nil {
		t.Errorf("at three days: %v", err)
	}
}

// Of two presses at once one sends.
func TestTwoRetriesAtOnceSendOnce(t *testing.T) {
	r, hook, ch := hookRig(t)
	d := failOnce(t, r, hook, ch)

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)

	for range 8 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			_, err := r.d.Retry(context.Background(), 1, d.id)

			mu.Lock()
			defer mu.Unlock()

			if err != nil {
				errs = append(errs, err)
			}
		}()
	}

	wg.Wait()

	if len(errs) != 7 || hook.hits() != 2 {
		t.Fatalf("%d refused, %d calls; want 7 and 2", len(errs), hook.hits())
	}

	for _, err := range errs {
		if !errors.Is(err, ErrNoRetry) {
			t.Errorf("refused with %v", err)
		}
	}
}

func TestRetryOfAnEmail(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()

	r.team(1, "pro", 7)
	ch := r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	r.mail.fail = errors.New("mail server is down")
	r.d.HandleIncident(ctx, event(incident.Opened, status.Major))
	r.mail.fail = nil

	d := r.repo.lastOf(ch)

	if daily, err := r.d.Retry(ctx, 1, d.id); daily || err != nil || r.mail.count() != 1 {
		t.Fatalf("Retry = %v, %v, %d emails", daily, err, r.mail.count())
	}

	m := r.mail.sent[0]
	for part, s := range map[string]string{"subject": m.Subject, "text": m.Text, "HTML": m.HTML} {
		if !strings.Contains(s, "Sent again") {
			t.Errorf("the %s does not say that it is sent again: %.200s", part, s)
		}
	}

	// On a plan whose email waits for the daily one, it goes there, and is
	// no longer shown as a failure.
	r.mail.fail = errors.New("mail server is down")
	other := event(incident.Opened, status.Major)
	other.Incident.ID = 42
	r.d.HandleIncident(ctx, other)
	r.mail.fail = nil
	r.repo.plans[1] = "free"

	d = r.repo.lastOf(ch)

	if daily, err := r.d.Retry(ctx, 1, d.id); !daily || err != nil || r.mail.count() != 1 {
		t.Fatalf("on Free: %v, %v, %d emails", daily, err, r.mail.count())
	}

	if d.status != store.DeliveryDigest || d.err != "" || !strings.Contains(d.line, "4 October, 12:00 UTC") || r.repo.kept() != 0 {
		t.Fatalf("held as %+v, %d texts", d, r.repo.kept())
	}

	if n, err := r.d.SendDigests(ctx); n != 1 || err != nil {
		t.Fatalf("SendDigests = %d, %v", n, err)
	}
}

// An alert the day's email limit stopped can be sent when there is room.
func TestRetryKeepsToTheEmailLimit(t *testing.T) {
	r := newRig(t)
	r.d.o.EmailCap = 1
	r.repo.emailsToday = 1
	ctx := context.Background()

	r.team(1, "pro", 7)
	ch := r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	r.d.HandleIncident(ctx, event(incident.Opened, status.Major))

	d := r.repo.lastOf(ch)
	if d.status != store.DeliveryCapped || r.repo.kept() != 1 {
		t.Fatalf("recorded as %+v, %d texts", d, r.repo.kept())
	}

	if _, err := r.d.Retry(ctx, 1, d.id); err == nil || err.Error() != capReached || d.status != store.DeliveryCapped || d.err != capReached {
		t.Fatalf("still full: %v, %+v", err, d)
	}

	// The next day.
	r.repo.emailsToday = 0
	r.d.o.Now = func() time.Time { return t0.Add(24 * time.Hour) }

	if _, err := r.d.Retry(ctx, 1, d.id); err != nil || r.mail.count() != 1 || d.status != store.DeliverySent {
		t.Fatalf("the next day: %v, %d emails, %+v", err, r.mail.count(), d)
	}
}

// Text is kept only of what did not arrive, and no address or secret of the
// channel is in it.
func TestTextIsKeptOnlyOfWhatFailed(t *testing.T) {
	r := newRig(t)
	good, bad := newReceiver(t), newReceiver(t)
	bad.status = http.StatusNotFound
	ctx := context.Background()

	r.team(1, "pro", 7)
	r.team(2, "free", 7)
	r.channel(t, 1, account.ChannelWebhook, good.URL, "s3cret-s3cret-s3cret")
	failing := r.channel(t, 1, account.ChannelWebhook, bad.URL, "s3cret-s3cret-s3cret")
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	r.channel(t, 2, account.ChannelEmail, "bob@example.com", "") // waits for the daily email

	r.d.HandleIncident(ctx, event(incident.Opened, status.Major))

	if len(r.repo.texts) != 1 {
		t.Fatalf("%d texts kept, want 1", len(r.repo.texts))
	}

	text := r.repo.texts[r.repo.lastOf(failing).id]
	for _, secret := range []string{bad.URL, "s3cret-s3cret", "ada@example.com"} {
		if text == "" || strings.Contains(text, secret) {
			t.Errorf("the kept text is empty or has %q: %s", secret, text)
		}
	}

	// A test alert has a button of its own.
	_ = r.d.SendTest(ctx, 1, failing, account.Pro)

	if len(r.repo.texts) != 1 {
		t.Error("the text of a failed test was kept")
	}
}

func TestLateSaysSoInEveryPart(t *testing.T) {
	msg, err := incidentMessage(event(incident.Opened, status.Major), "https://health.example/incidents/1", "https://health.example", t0)
	if err != nil {
		t.Fatal(err)
	}

	msg.Discord, msg.Chat = msg.Discord+strings.Repeat("é", discordMax), msg.Chat+strings.Repeat("é", chatMax)
	was, _ := json.Marshal(msg)
	got := late(msg, t0)

	const note = "Sent again. We first tried to send this alert on 4 October"

	if got.Subject != "Sent again: "+msg.Subject {
		t.Errorf("subject = %q", got.Subject)
	}

	for part, s := range map[string]string{"text": got.Text, "Slack": got.Slack, "Discord": got.Discord, "Chat": got.Chat} {
		if !strings.HasPrefix(s, note) {
			t.Errorf("%s starts %.80q", part, s)
		}
	}

	if strings.Count(got.HTML, note) != 1 || strings.Index(got.HTML, note) < strings.Index(got.HTML, "</h1>") {
		t.Errorf("the note is not under the heading of the HTML part")
	}

	if len([]rune(got.Discord)) != discordMax || len([]rune(got.Chat)) != chatMax {
		t.Errorf("Discord %d, Chat %d characters", len([]rune(got.Discord)), len([]rune(got.Chat)))
	}

	if string(got.Payload) != string(msg.Payload) || got.Link != msg.Link {
		t.Error("the webhook's body or the link changed")
	}

	// The alert it was made from is as it was, and an email without an HTML
	// part gets none.
	if now, _ := json.Marshal(msg); string(now) != string(was) {
		t.Error("the kept alert changed")
	}

	if h := late(Message{Subject: "x"}, t0).HTML; h != "" {
		t.Errorf("HTML = %q", h)
	}
}

func TestSweepForgetsWhatIsOver(t *testing.T) {
	r := newRig(t)

	if err := r.d.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}

	if want := [2]time.Time{t0.Add(-10 * time.Minute), t0.Add(-72 * time.Hour)}; r.repo.swept != want {
		t.Fatalf("swept before %v, want %v", r.repo.swept, want)
	}
}

// When the channel cannot be read nothing is sent, and the alert can be
// tried again.
func TestRetryWhenStorageFails(t *testing.T) {
	r, hook, ch := hookRig(t)
	d := failOnce(t, r, hook, ch)
	was, down := d.err, errors.New("database is down")

	r.d.repo = failingRepo{fakeRepo: r.repo, channels: down}

	if _, err := r.d.Retry(context.Background(), 1, d.id); !errors.Is(err, down) || hook.hits() != 1 {
		t.Fatalf("Retry = %v, %d calls", err, hook.hits())
	}

	if d.status != store.DeliveryFailed || d.err != was || r.repo.kept() != 1 {
		t.Fatalf("left as %+v, %d texts", d, r.repo.kept())
	}
}

// I166: an update that found only the day's kept emails is recorded as that,
// and sending it again keeps to the same.
func TestI166SendingAnUpdateAgainKeepsTheReserve(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()

	r.team(1, "pro", 7)
	ch := r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	// The channel has heard of the incident: what comes is an update.
	r.repo.emailsToday = 0
	r.d.HandleIncident(ctx, event(incident.Opened, status.Partial))
	r.d.o.Now = func() time.Time { return t0.Add(24 * time.Hour) }
	r.repo.emailsToday = DailyEmailCap - 20
	r.d.HandleIncident(ctx, event(incident.Updated, status.Major))

	d := r.repo.lastOf(ch)
	if d.status != store.DeliveryCapped || d.err != store.CappedKept || r.mail.count() != 1 {
		t.Fatalf("recorded as %+v, %d emails", d, r.mail.count())
	}

	if _, err := r.d.Retry(ctx, 1, d.id); err == nil || err.Error() != store.CappedKept || d.err != store.CappedKept || r.mail.count() != 1 {
		t.Fatalf("sent again: %v, %+v", err, d)
	}
}
