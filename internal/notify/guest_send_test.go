package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

// log records each send in order, and answers as answer says.
type sendLog struct {
	mu   sync.Mutex
	urls []string
}

func (l *sendLog) client(answer func(*http.Request) (int, error)) *http.Client {
	return &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		l.mu.Lock()
		l.urls = append(l.urls, req.URL.String())
		l.mu.Unlock()

		code, err := answer(req)
		if err != nil {
			return nil, err
		}

		return (&places{answer: code}).RoundTrip(req)
	})}
}

func (l *sendLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return slices.Clone(l.urls)
}

func hookN(i int) string { return guestSlackURL + "n" + strconv.Itoa(i) }

// A guest gets one short try; the second comes only after every guest has had
// its first. A channel that failed last time goes after the others.
func TestI146DeadGuestsWaitTheirTurn(t *testing.T) {
	r := newGuestRig(t)
	n := 3 * workers

	for i := range n {
		r.connect(t, account.GuestInput{URL: hookN(i)})
	}

	dead := hookN(0)

	var log sendLog

	r.d.guestTimeout = 30 * time.Millisecond
	r.d.o.HTTP = log.client(func(req *http.Request) (int, error) {
		if req.URL.String() != dead {
			return http.StatusOK, nil
		}

		<-req.Context().Done()

		return 0, req.Context().Err()
	})

	start := time.Now()

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	sent := log.all()
	if len(sent) != n+1 || sent[n] != dead {
		t.Fatalf("%d sends, the last to %q: want every first try, then the one retry", len(sent), sent[len(sent)-1])
	}

	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("a dead address held the sends for %s", took)
	}

	if got := r.rig.repo.outcomes(); got[store.DeliverySent] != n-1 || got[store.DeliveryFailed] != 1 {
		t.Errorf("recorded %v", got)
	}

	log.urls = nil
	ev := event(incident.Opened, status.Major)
	ev.Incident.ID = 2
	r.d.HandleIncident(context.Background(), ev)

	// It is started last, so only those still in flight can be behind it.
	if sent = log.all(); slices.Index(sent, dead) < n-workers {
		t.Errorf("the channel that failed was send %d of %d", slices.Index(sent, dead)+1, n)
	}
}

// A guest is not told an incident is over before it was told of it, while a
// signed-in team waits for no guest.
func TestI146AGuestHearsAnIncidentInOrder(t *testing.T) {
	r := newGuestRig(t)
	r.connect(t, account.GuestInput{URL: hookN(1)})
	r.team(1, "free", 7)
	r.channel(t, 1, account.ChannelSlack, guestSlackURL, "")

	var (
		log           sendLog
		once          sync.Once
		held, release = make(chan struct{}), make(chan struct{})
		team          = make(chan struct{}, 2)
	)

	r.d.o.HTTP = log.client(func(req *http.Request) (int, error) {
		if req.URL.String() == guestSlackURL {
			team <- struct{}{}
		} else {
			once.Do(func() {
				close(held)
				<-release
			})
		}

		return http.StatusOK, nil
	})

	var wg sync.WaitGroup

	wg.Go(func() { r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major)) })
	<-held
	wg.Go(func() { r.d.HandleIncident(context.Background(), event(incident.Resolved, status.Major)) })

	for range 2 {
		select {
		case <-team:
		case <-time.After(5 * time.Second):
			t.Fatal("the team waits for a guest")
		}
	}

	time.Sleep(50 * time.Millisecond)

	guest := func() int {
		return len(slices.DeleteFunc(log.all(), func(u string) bool { return u == guestSlackURL }))
	}
	if guest() != 1 {
		t.Errorf("%d sends to the guest while the first is under way", guest())
	}

	close(release)
	wg.Wait()

	if guest() != 2 || len(r.d.turns.last) != 0 {
		t.Errorf("%d sends to the guest, %d turns kept", guest(), len(r.d.turns.last))
	}
}

// The post about an incident does not wait for guests.
func TestI146APostWaitsForNoGuest(t *testing.T) {
	r := newGuestRig(t)
	r.connect(t, account.GuestInput{URL: hookN(1)})

	posted := make(chan struct{}, 1)
	x := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		posted <- struct{}{}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(x.Close)

	s := NewSocial(r.rig.repo, func() bool { return true }, SocialConfig{XToken: "t"}, Options{Now: func() time.Time { return t0 }})
	s.XAPI = x.URL
	r.d.o.Social = s

	release, done := make(chan struct{}), make(chan struct{})
	r.d.o.HTTP = (&sendLog{}).client(func(*http.Request) (int, error) {
		<-release

		return http.StatusOK, nil
	})

	go func() {
		r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))
		close(done)
	}()

	select {
	case <-posted:
	case <-time.After(5 * time.Second):
		t.Error("the post waits for a guest")
	}

	close(release)
	<-done
}

// However a webhook of Slack, Discord or Google Chat is written, it is the
// one place; another channel is another.
func TestI143OneWebhookIsOnePlaceHoweverItIsWritten(t *testing.T) {
	for _, same := range [][]string{
		{guestSlackURL, guestSlackURL + "/", guestSlackURL + "?x=1", guestSlackURL + "#f", "https://HOOKS.slack.com:443/services/T0/B0/abcdefgh1234"},
		{guestDiscordURL, guestDiscordURL + "/", guestDiscordURL + "?wait=true", "https://discordapp.com/api/webhooks/1/abcdefgh1234",
			"https://canary.discord.com/api/v10/webhooks/1/abcdefgh1234", "https://ptb.discord.com/api/v9/webhooks/01/abcdefgh1234/slack"},
		{guestChatURL, "https://CHAT.googleapis.com:443/v1/spaces/AAA/messages/?token=t&key=k&threadKey=z"},
		{ownURL, "https://HOOKS.example.com.:443/in/abcdefgh1234#x", "https://hooks.example.com:0443/in/abcdefgh1234"},
	} {
		for _, raw := range same[1:] {
			if samePlace(raw) != samePlace(same[0]) {
				t.Errorf("%s is another place than %s: %q, %q", raw, same[0], samePlace(raw), samePlace(same[0]))
			}
		}
	}

	for _, other := range [][2]string{
		{guestSlackURL, guestSlackURL + "5"},
		{guestDiscordURL, "https://discord.com/api/webhooks/2/abcdefgh1234"},
		{guestChatURL, "https://chat.googleapis.com/v1/spaces/BBB/messages?key=k&token=t"},
		{guestChatURL, "https://chat.googleapis.com/v1/spaces/AAA/messages?key=k&token=u"},
		{ownURL, ownURL + "/"},
		{ownURL, "https://hooks.example.com:8443/in/abcdefgh1234"},
	} {
		if samePlace(other[0]) == samePlace(other[1]) {
			t.Errorf("%s and %s are one place", other[0], other[1])
		}
	}
}

// One host of one's own takes so many sets of alerts; the three services take
// any number. A place can always be set up again.
func TestI142AHostTakesSoManySetsOfAlerts(t *testing.T) {
	r := newGuestRig(t)
	ctx := context.Background()

	for i := range guestsPerHost {
		r.connect(t, account.GuestInput{URL: ownURL + strconv.Itoa(i), Secret: "s"})
		r.connect(t, account.GuestInput{URL: hookN(i)})
	}

	r.connect(t, account.GuestInput{URL: hookN(guestsPerHost)})
	r.connect(t, account.GuestInput{URL: ownURL + "0", Secret: "s"})

	sent := len(r.out.all())
	more := "https://HOOKS.example.com/another"

	_, _, err := r.g.Connect(ctx, account.GuestInput{URL: more, Secret: "s", Services: two})
	if code := r.g.SendCode(ctx, more, "1"); err == nil || code == nil || !strings.Contains(code.Error(), "already has 20 sets of alerts") {
		t.Errorf("one more: %v, %v", err, code)
	}

	if len(r.out.all()) != sent {
		t.Error("something was sent to a full host")
	}
}

// An address that is taken is one that can be stored: it is written without
// HTML's escapes, and one still too long is refused before anything is sent.
func TestI141AnAddressTooLongToStoreIsSentNothing(t *testing.T) {
	r := newGuestRig(t)
	ctx := context.Background()

	amps := ownURL + "?" + strings.Repeat("&", 2000-len(ownURL)-1)
	token := r.connect(t, account.GuestInput{URL: amps, Secret: strings.Repeat("s", 64)})
	s := r.repo.made[account.HashToken(token)]

	if ep, ok := r.g.endpoint(s.SecretEnc); !ok || ep.URL != amps || len(s.SecretEnc) > secretMax {
		t.Errorf("stored %d bytes, read %v", len(s.SecretEnc), ok)
	}

	// What was stored with the escapes still reads.
	old, _ := json.Marshal(endpoint{URL: ownURL + "?a&b"})
	sealed, _ := r.rig.cipher.Seal(old)

	if ep, ok := r.g.endpoint(sealed); !ok || ep.URL != ownURL+"?a&b" {
		t.Errorf("an old value reads as %+v", ep)
	}

	sent := len(r.out.all())
	quotes := ownURL + "?" + strings.Repeat(`"`, 2000-len(ownURL)-1)

	_, _, err := r.g.Connect(ctx, account.GuestInput{URL: quotes, Secret: "s", Services: two})
	if code := r.g.SendCode(ctx, quotes, "1"); err == nil || code == nil || !strings.Contains(code.Error(), "too long") {
		t.Errorf("too long: %v, %v", err, code)
	}

	if len(r.out.all()) != sent || len(r.repo.made) != 1 {
		t.Error("something was sent or stored")
	}
}

// A code is tried once.
func TestI142ACodeIsSentOnce(t *testing.T) {
	r := newGuestRig(t)
	r.out.answer = http.StatusInternalServerError

	if err := r.g.SendCode(context.Background(), ownURL, "1"); err == nil || len(r.out.all()) != 1 {
		t.Errorf("%d sends, %v", len(r.out.all()), err)
	}
}

// Setting a place up again does not tell it a second time of an incident it
// was told is under way.
func TestI143SettingUpAgainRepeatsNoOpenIncident(t *testing.T) {
	r := newGuestRig(t)
	ctx := context.Background()
	r.connect(t, account.GuestInput{URL: guestSlackURL})

	ev := event(incident.Opened, status.Major)
	r.d.HandleIncident(ctx, ev)

	for again := range uint64(2) {
		token := r.connect(t, account.GuestInput{URL: guestSlackURL})
		v := r.repo.made[account.HashToken(token)]
		sent := len(r.out.all())

		r.d.HandleOngoing(ctx, v.TeamID, ev.Incident)

		if len(r.out.all()) != sent {
			t.Error("told of the same incident again")
		}

		other := ev.Incident
		other.ID = 3 + again
		r.d.HandleOngoing(ctx, v.TeamID, other)

		if len(r.out.all()) != sent+1 {
			t.Error("another open incident is not told")
		}
	}
}
