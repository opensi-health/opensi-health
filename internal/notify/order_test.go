package notify

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// held is the far end of the alerts in these tests. While a send is held it
// does not return; said lists the levels that arrived at the live addresses.
type held struct {
	mu      sync.Mutex
	hold    func(url, level string) bool
	release chan struct{}
	said    []string
}

func newHeld() *held { return &held{release: make(chan struct{})} }

func (h *held) take(ctx context.Context, url, text string) {
	level := "partial"
	if strings.Contains(text, "now degraded") {
		level = "degraded"
	}

	h.mu.Lock()
	wait := h.hold != nil && h.hold(url, level)
	h.mu.Unlock()

	if wait {
		select {
		case <-h.release:
		case <-ctx.Done():
		}
	}

	if !strings.Contains(url, "dead") {
		h.mu.Lock()
		defer h.mu.Unlock()

		h.said = append(h.said, level)
	}
}

func (h *held) holding(f func(url, level string) bool) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.hold = f
}

func (h *held) heard() []string {
	h.mu.Lock()
	defer h.mu.Unlock()

	return slices.Clone(h.said)
}

func (h *held) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	h.take(r.Context(), r.URL.String(), string(body))

	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok")), Request: r}, nil
}

func (h *held) Send(ctx context.Context, m account.Message) error {
	h.take(ctx, "mailto:"+m.To, m.Subject)

	return nil
}

// inOrder opens an incident for one live channel and a number of others, then
// eases it and takes it back while sends are held, and returns what arrived
// at the live one while they were held and after.
func inOrder(t *testing.T, guests bool, others int, hold func(url, level string) bool, want int) (before, after []string) {
	t.Helper()

	far := newHeld()

	var r *rig

	if guests {
		g := newGuestRig(t)
		g.connect(t, account.GuestInput{URL: hookN(1000)})

		for i := range others {
			g.connect(t, account.GuestInput{URL: guestSlackURL + "dead" + strconv.Itoa(i)})
		}

		r = g.rig
		r.d.guestTimeout = time.Minute
	} else {
		r = newRig(t)
		r.d.mail = far

		for i := range others {
			id := uint64(i + 10)
			r.team(id, "pro", 7)
			r.channel(t, id, account.ChannelWebhook, "https://dead.example/"+strconv.Itoa(i), "0123456789abcdef")
		}

		r.team(1, "pro", 7)
		r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	}

	r.d.o.HTTP = &http.Client{Transport: far}

	m := incident.NewManager()

	var wg sync.WaitGroup

	read := func(minute int, level status.Status) {
		for _, ev := range m.Observe(reading(level), t0.Add(time.Duration(minute)*time.Minute)) {
			send := r.d.QueueIncident(ev)
			wg.Go(func() { send(context.Background()) })
		}
	}

	read(-1, status.Partial)
	read(0, status.Partial)
	wg.Wait()

	far.holding(hold)
	read(3, status.Degraded)
	read(6, status.Partial)

	for end := time.Now().Add(5 * time.Second); len(far.heard()) < want && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}

	// Anything that would overtake has had time to.
	time.Sleep(50 * time.Millisecond)

	before = far.heard()

	close(far.release)
	wg.Wait()

	if n := len(r.d.lines.last) + len(r.d.events.last) + len(r.d.channels.last); n != 0 {
		t.Errorf("%d lines left", n)
	}

	return before, far.heard()
}

// I166: an address that does not answer holds up only itself: the next change
// reaches the others, each in order.
func TestI166AChangeIsNotHeldByAnotherChannelsSend(t *testing.T) {
	want := []string{"partial", "degraded", "partial"}

	for _, guests := range []bool{false, true} {
		others := workers + 2
		if guests {
			others = 5
		}

		before, after := inOrder(t, guests, others, func(url, _ string) bool { return strings.Contains(url, "dead") }, len(want))
		if !slices.Equal(before, want) || !slices.Equal(after, want) {
			t.Errorf("guests %v: heard %v while others were held, %v after; want %v", guests, before, after, want)
		}
	}
}

// I166: a later change does not arrive before an earlier one that is still on
// its way to the same channel.
func TestI166AChannelHearsChangesInOrder(t *testing.T) {
	for _, guests := range []bool{false, true} {
		before, after := inOrder(t, guests, 0, func(url, level string) bool { return level == "degraded" }, 2)

		if want := []string{"partial", "degraded", "partial"}; !slices.Equal(before, want[:1]) || !slices.Equal(after, want) {
			t.Errorf("guests %v: heard %v while the easing was on its way, then %v", guests, before, after)
		}
	}
}

// I166: the first word of an incident to a channel, and the first after an
// end, is an opening: it may use the whole day's emails.
func TestI166TheFirstWordOfAnIncidentIsAnOpening(t *testing.T) {
	for _, used := range []int{0, DailyEmailCap - 20} {
		// Listed as open again, and worse, after it was told as over.
		r := oneAddress(t)
		r.repo.emailsToday = used
		s := opened(t, r, listed(status.Partial, ""))

		for minute := 1; minute < 14; minute++ {
			s.see(minute, gone())
		}

		for _, minute := range []int{20, 21, 24} {
			s.see(minute, listed(status.Major, ""))
		}

		if got := r.subjects(); r.mail.count() != 3 || !strings.HasSuffix(got, "OpenAI: now a major outage") {
			t.Errorf("%d used: opened again, heard %s", used, got)
		}

		// A rule for major outages hears first when it gets that far.
		r = newRig(t)
		r.repo.emailsToday = used
		r.repo.plans[1] = "pro"
		_, _ = r.repo.CreateAlertRule(context.Background(), store.AlertRule{TeamID: 1, ServiceID: 7, Kind: store.RuleStatus, MinSeverity: uint8(status.Major)}, t0)
		r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

		s = &server{t: t, r: r, m: incident.NewManager(), d: r.d}
		s.see(-1, listed(status.Partial, ""))
		s.see(0, listed(status.Partial, ""))
		s.see(3, listed(status.Major, ""))

		if r.mail.count() != 1 {
			t.Errorf("%d used: a rule for major outages got %d emails", used, r.mail.count())
		}

		// The same for guests, whose alerts spend no email.
		g := newGuestRig(t)
		g.connect(t, account.GuestInput{URL: hookN(1)})
		g.connect(t, account.GuestInput{URL: hookN(2), Serious: true})
		g.repo.emailsToday = used
		s = &server{t: t, r: g.rig, m: incident.NewManager(), d: g.d}
		connected := len(g.out.all())
		s.see(-1, listed(status.Partial, ""))
		s.see(0, listed(status.Partial, ""))

		for minute := 1; minute < 14; minute++ {
			s.see(minute, gone())
		}

		for _, minute := range []int{20, 21, 24} {
			s.see(minute, listed(status.Major, ""))
		}

		heard := map[string]int{}
		for _, x := range g.out.all()[connected:] {
			heard[x.url]++
		}

		if heard[hookN(1)] != 3 || heard[hookN(2)] == 0 {
			t.Errorf("%d used: guests heard %v", used, heard)
		}
	}
}

// I166: sending an alert again counts as what it was to the channel then.
func TestI166SendingAFirstWordAgainCountsAsAnOpening(t *testing.T) {
	r := newRig(t)
	r.repo.emailsToday = DailyEmailCap
	ctx := context.Background()

	r.team(1, "pro", 7)
	ch := r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	r.d.HandleIncident(ctx, event(incident.Updated, status.Major))

	d := r.repo.lastOf(ch)
	if d.status != store.DeliveryCapped || d.err != capReached {
		t.Fatalf("with no email left: %+v", d)
	}

	// The next day, with only the kept emails left.
	r.d.o.Now = func() time.Time { return t0.Add(24 * time.Hour) }
	r.repo.emailsToday = DailyEmailCap - 20

	if _, err := r.d.Retry(ctx, 1, d.id); err != nil || r.mail.count() != 1 {
		t.Fatalf("sent again: %v, %d emails", err, r.mail.count())
	}
}
