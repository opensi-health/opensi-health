package notify

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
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

// A guest's second try comes only after every guest has had its first. A channel that failed last time goes after the others.
func TestI146DeadGuestsWaitTheirTurn(t *testing.T) {
	r := newGuestRig(t)
	n := 3 * workers

	for i := range n {
		r.connect(t, account.GuestInput{URL: hookN(i)})
	}

	dead := hookN(0)

	var log sendLog

	r.d.guestSlots = make(chan struct{}, workers)
	r.d.o.HTTP = log.client(func(req *http.Request) (int, error) {
		if req.URL.String() != dead {
			return http.StatusOK, nil
		}

		return http.StatusInternalServerError, nil
	})

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	sent := log.all()
	if len(sent) != n+1 || sent[n] != dead {
		t.Fatalf("%d sends, the last to %q: want every first try, then the one retry", len(sent), sent[len(sent)-1])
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

	if guest() != 2 || len(r.d.events.last) != 0 || len(r.d.channels.last) != 0 {
		t.Errorf("%d sends to the guest, %d places kept", guest(), len(r.d.channels.last))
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
		{guestChatURL, "https://CHAT.googleapis.com:443/v1/spaces/AAA/messages/?token=t&key=k&messageReplyOption=REPLY_MESSAGE_OR_FAIL"},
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
		{guestDiscordURL, guestDiscordURL + "?thread_id=5"},
		{guestDiscordURL + "?thread_id=5", guestDiscordURL + "?thread_id=6"},
		{guestChatURL, guestChatURL + "&threadKey=a"},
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
	if code := r.g.SendCode(ctx, more, "1"); err == nil || code == nil || !strings.Contains(code.Error(), "as many sets of alerts") || strings.Contains(code.Error(), "Disconnect") {
		t.Errorf("one more: %v, %v", err, code)
	}

	if len(r.out.all()) != sent {
		t.Error("something was sent to a full host")
	}

	// A place of an account is not one of them.
	if err := r.g.SendAccountCode(ctx, more, "1"); err != nil {
		t.Errorf("an account's place was counted among alerts without one: %v", err)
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

// Every send to a guest has the same limit, and one that may have arrived is
// not sent again: only one that surely was not taken.
func TestI146AGuestHasOneLimitAndNoSecondGuess(t *testing.T) {
	ctx := context.Background()

	for name, tc := range map[string]struct {
		answer func(*http.Request) (int, error)
		sends  int
	}{
		"no answer": {func(req *http.Request) (int, error) {
			<-req.Context().Done()

			return 0, req.Context().Err()
		}, 1},
		"cut off after sending": {func(*http.Request) (int, error) {
			return 0, &net.OpError{Op: "read", Err: syscall.ECONNRESET}
		}, 1},
		"refused":      {func(*http.Request) (int, error) { return 0, &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED} }, 2},
		"no such host": {func(*http.Request) (int, error) { return 0, &net.DNSError{Err: "no such host"} }, 2},
		"busy":         {func(*http.Request) (int, error) { return http.StatusTooManyRequests, nil }, 2},
		"server error": {func(*http.Request) (int, error) { return http.StatusBadGateway, nil }, 2},
	} {
		r := newGuestRig(t)
		now := t0
		r.d.o.Now = func() time.Time { return now }
		token := r.connect(t, account.GuestInput{URL: hookN(1)})
		r.d.guestTimeout = 30 * time.Millisecond

		var log sendLog

		r.d.o.HTTP = log.client(tc.answer)

		count := func(what string, want int, do func()) {
			log.urls = nil
			start := time.Now()

			do()

			if got := len(log.all()); got != want || time.Since(start) > 2*time.Second {
				t.Errorf("%s, %s: %d sends in %s, want %d", name, what, got, time.Since(start), want)
			}
		}

		count("an alert", tc.sends, func() { r.d.HandleIncident(ctx, event(incident.Opened, status.Major)) })

		now = now.Add(2 * time.Minute)

		count("a test", tc.sends, func() { _ = r.g.Test(ctx, token) })
		count("a first message", tc.sends, func() {
			_, _, _ = r.g.Connect(ctx, account.GuestInput{URL: hookN(2), Services: two})
		})
		count("a code", 1, func() { _ = r.g.SendCode(ctx, ownURL, "1") })
	}
}

// A slow channel keeps only its own messages waiting, and each channel gets
// its messages in the order of the calls.
func TestI146ASlowGuestHoldsUpOnlyItself(t *testing.T) {
	r := newGuestRig(t)
	r.connect(t, account.GuestInput{URL: hookN(1)})
	r.connect(t, account.GuestInput{URL: hookN(2)})

	release, fast := make(chan struct{}), make(chan struct{}, 8)

	var log sendLog

	r.d.o.HTTP = log.client(func(req *http.Request) (int, error) {
		if req.URL.String() == hookN(1) {
			<-release
		} else {
			fast <- struct{}{}
		}

		return http.StatusOK, nil
	})

	var wg sync.WaitGroup

	// Queued in order, run in any: here the later ones first.
	other := event(incident.Opened, status.Major)
	other.Incident.ID = 2

	var queued []func(context.Context)
	for _, ev := range []incident.Event{event(incident.Opened, status.Major), event(incident.Resolved, status.Major), other} {
		queued = append(queued, r.d.QueueIncident(ev))
	}

	for i := range queued {
		send := queued[len(queued)-1-i]
		wg.Go(func() { send(context.Background()) })
	}

	// All three reach the other channel while the slow one has one.
	for i := range 3 {
		select {
		case <-fast:
		case <-time.After(5 * time.Second):
			t.Fatalf("the other channel got %d of 3", i)
		}
	}

	// The slow one's send may start last of all.
	for end := time.Now().Add(5 * time.Second); len(log.all()) < 4 && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}

	if n := len(log.all()); n != 4 {
		t.Errorf("%d sends while one channel is slow, want 4", n)
	}

	close(release)
	wg.Wait()

	var of []string

	r.rig.repo.mu.Lock()
	var ds []*delivery
	for _, d := range r.rig.repo.deliveries {
		if d.IncidentID != 2 {
			ds = append(ds, d)
		}
	}
	r.rig.repo.mu.Unlock()

	slices.SortFunc(ds, func(a, b *delivery) int { return int(a.id) - int(b.id) })

	perChannel := map[uint64][]string{}
	for _, d := range ds {
		perChannel[d.ChannelID] = append(perChannel[d.ChannelID], d.Event)
	}

	for _, of = range perChannel {
		if !slices.Equal(of, []string{"opened", "resolved"}) {
			t.Errorf("a channel got %v", of)
		}
	}

	if len(r.d.events.last)+len(r.d.channels.last) != 0 {
		t.Error("places are kept after the sends")
	}
}

// An account that an agent opened holds up nobody else's alert.
func TestI146AgentsWaitForPlacesOfTheirOwn(t *testing.T) {
	r := newGuestRig(t)
	r.connect(t, account.GuestInput{URL: hookN(1)})
	r.connect(t, account.GuestInput{URL: hookN(2)})

	var (
		log     sendLog
		release = make(chan struct{})
		arrived = make(chan struct{}, 1)
	)

	matches, err := r.rig.repo.MatchingRules(context.Background(), 7, store.RuleStatus, uint8(status.Major))
	if err != nil || len(matches) != 2 {
		t.Fatalf("%d, %v", len(matches), err)
	}

	// The first, whose address does not answer, is an agent's account.
	r.rig.repo.agents = map[uint64]bool{matches[0].TeamID: true}
	r.d.guestSlots, r.d.agentSlots = make(chan struct{}, 1), make(chan struct{}, 1)
	r.d.o.HTTP = log.client(func(req *http.Request) (int, error) {
		if req.URL.String() == hookN(1) {
			<-release
		} else {
			arrived <- struct{}{}
		}

		return http.StatusOK, nil
	})

	done := make(chan struct{})

	go func() {
		defer close(done)

		r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))
	}()

	select {
	case <-arrived:
	case <-time.After(time.Second):
		t.Error("the other alert waited for the agent's")
	}

	close(release)
	<-done
}
