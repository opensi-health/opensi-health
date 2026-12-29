//go:build integration

package itest

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/notify"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The sender is a process of its own, so that it can be killed: this test
// binary run again, with the real dispatcher on the real database. Its
// channels and its mail service are the stand-ins of the test.
const (
	senderDSN   = "OPENSI_IT_SENDER_DSN"
	senderMail  = "OPENSI_IT_SENDER_MAIL"
	senderStart = "OPENSI_IT_SENDER_START" // "open" tells of the incident, "resume" sends what was left
	senderBegan = "OPENSI_IT_SENDER_BEGAN"
)

const (
	cipherKey = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	manyTeams = 60
)

type standInMail struct{ url string }

func (m standInMail) Send(ctx context.Context, msg account.Message) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.url, strings.NewReader(msg.Subject))
	if err != nil {
		return err
	}

	req.Header.Set("Idempotency-Key", msg.Key)
	req.Header.Set("X-To", msg.To)

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}

	return res.Body.Close()
}

func theIncident(began time.Time) incident.Incident {
	return incident.Incident{
		ID: 9007199254740993, ServiceID: 7, Service: "openai", ServiceName: "OpenAI",
		Severity: status.Partial, Current: status.Partial, StartedAt: began, Summary: "Elevated error rates.",
	}
}

// TestAlertSender is not a test: it is the process the tests below kill.
func TestAlertSender(t *testing.T) {
	dsn := os.Getenv(senderDSN)
	if dsn == "" {
		t.Skip("run by TestI166ManyTeamsEachToldOnce")
	}

	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	key, _ := hex.DecodeString(cipherKey)

	cipher, err := account.NewCipher(hex.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}

	unix, err := strconv.ParseInt(os.Getenv(senderBegan), 10, 64)
	if err != nil {
		t.Fatal(err)
	}

	inc := theIncident(time.Unix(unix, 0).UTC())

	// The minute a new server waits before it takes up what was left is
	// passed by moving its clock.
	var ahead atomic.Int64

	disp := notify.NewDispatcher(&store.Store{DB: db}, cipher, standInMail{os.Getenv(senderMail)}, notify.Options{
		BaseURL: "https://health.example", HTTP: &http.Client{Timeout: 10 * time.Second}, EmailCap: -1,
		Now: func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) },
	})

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)

	done := make(chan struct{})

	go func() {
		defer close(done)

		if os.Getenv(senderStart) == "open" {
			disp.HandleIncident(context.Background(), incident.Event{Kind: incident.Opened, At: time.Now(), Incident: inc})

			return
		}

		for _, minutes := range []time.Duration{2, 4} {
			ahead.Store(int64(minutes * time.Minute))

			if err := disp.Resume(context.Background(), func(id uint64) (incident.Incident, bool) { return inc, id == inc.ID }); err != nil {
				t.Error(err)
			}
		}
	}()

	select {
	case <-done:
	case <-stop:
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		disp.Stop(ctx)
	}
}

// receiver stands in for Slack, the webhooks and the mail service, which drops
// a second email of one key.
type receiver struct {
	mu    sync.Mutex
	got   map[string]int // by place
	keys  map[string]bool
	all   int
	delay time.Duration
}

func (rc *receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	place := r.URL.Path

	rc.mu.Lock()

	if place == "/mail" {
		place = "/mail/" + r.Header.Get("X-To")
		key := r.Header.Get("Idempotency-Key")

		if rc.keys[key] {
			rc.mu.Unlock()

			return
		}

		rc.keys[key] = true
	}

	if len(bytes.TrimSpace(body)) > 0 {
		rc.got[place]++
		rc.all++
	}

	delay := rc.delay
	rc.mu.Unlock()

	time.Sleep(delay)
	w.WriteHeader(http.StatusOK)
}

func (rc *receiver) count() int {
	rc.mu.Lock()
	defer rc.mu.Unlock()

	return rc.all
}

func (rc *receiver) copy() map[string]int {
	rc.mu.Lock()
	defer rc.mu.Unlock()

	out := map[string]int{}
	for k, v := range rc.got {
		out[k] = v
	}

	return out
}

// I166: sixty teams, each with an email address, a Slack channel and a webhook,
// and a server that is killed, or told to stop, while it sends: with the one
// started next every place is told. After a stop each is told once. After a
// kill a chat channel or webhook whose send was under way may be told twice,
// as it cannot be known whether it arrived; an email is dropped by its key.
func TestI166ManyTeamsEachToldOnce(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name   string
		signal syscall.Signal
		delay  time.Duration // of each stand-in's answer
		after  int           // how many have arrived when the signal comes
	}{
		{"killed early", syscall.SIGKILL, 150 * time.Millisecond, 10},
		{"killed late", syscall.SIGKILL, 150 * time.Millisecond, 130},
		{"told to stop, sends end in time", syscall.SIGTERM, 150 * time.Millisecond, 40},
		// 180 sends of a second each, 8 at a time, take longer than a process
		// told to stop goes on starting them.
		{"told to stop, sends held back", syscall.SIGTERM, time.Second, 16},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			manyTeamsStopped(t, c.signal, c.delay, c.after)
		})
	}
}

func manyTeamsStopped(t *testing.T, sig syscall.Signal, delay time.Duration, after int) {
	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	rc := &receiver{got: map[string]int{}, keys: map[string]bool{}, delay: delay}

	srv := httptest.NewServer(rc)
	defer srv.Close()

	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
	st := &store.Store{DB: db}

	cipher, err := account.NewCipher(cipherKey)
	if err != nil {
		t.Fatal(err)
	}

	places := map[string]uint64{} // the channel of each place

	for i := range manyTeams {
		email := fmt.Sprintf("many%d@example.com", i)
		team, _ := person(t, st, email, "pro")

		if _, err := st.CreateAlertRule(ctx, store.AlertRule{TeamID: team, ServiceID: 7, Kind: store.RuleStatus, MinSeverity: 2}, now); err != nil {
			t.Fatal(err)
		}

		for _, kind := range []string{account.ChannelEmail, account.ChannelSlack, account.ChannelWebhook} {
			channel := store.AlertChannel{TeamID: team, Kind: kind, Target: email, Enabled: true}
			place := "/mail/" + email

			if kind != account.ChannelEmail {
				place = fmt.Sprintf("/%s/%d", kind, i)
				channel.Target = place

				raw, err := json.Marshal(map[string]string{"url": srv.URL + place})
				if err != nil {
					t.Fatal(err)
				}

				if channel.SecretEnc, err = cipher.Seal(raw); err != nil {
					t.Fatal(err)
				}
			}

			if places[place], err = st.CreateAlertChannel(ctx, channel, now); err != nil {
				t.Fatal(err)
			}
		}
	}

	cfg := h.cfg.Clone()
	cfg.DBName, cfg.ParseTime, cfg.Loc = name, true, time.UTC

	sender := func(start string) (*exec.Cmd, *bytes.Buffer) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAlertSender$", "-test.v")
		cmd.Env = append(os.Environ(), senderDSN+"="+cfg.FormatDSN(), senderMail+"="+srv.URL+"/mail", senderStart+"="+start,
			senderBegan+"="+strconv.FormatInt(now.Add(-time.Hour).Unix(), 10))

		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out

		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { _ = cmd.Process.Kill() })

		return cmd, &out
	}

	first, out := sender("open")

	eventually(t, time.Minute, "sends are under way", func() bool { return rc.count() >= after })

	if err := first.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}

	stopped := time.Now()
	err = first.Wait()

	if sig == syscall.SIGTERM && err != nil {
		t.Fatalf("the sender did not stop cleanly: %v\n%s", err, out)
	}

	atStop := rc.copy()

	// The places whose delivery was claimed and not marked sent.
	unmarked := map[uint64]bool{}

	rows, err := db.Query(`SELECT channel_id FROM alert_deliveries WHERE status <> 'sent'`)
	if err != nil {
		t.Fatal(err)
	}

	for rows.Next() {
		var id uint64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}

		unmarked[id] = true
	}

	rows.Close()

	claimed := count(t, db, `SELECT COUNT(*) FROM alert_deliveries`)
	t.Logf("gone %s after the signal: %d of %d claimed, %d arrived, %d claimed and not marked sent",
		time.Since(stopped).Round(time.Millisecond), claimed, len(places), len(atStop), len(unmarked))

	if claimed != len(places) || len(unmarked) == 0 && sig == syscall.SIGKILL {
		t.Fatalf("nothing is tried\n%s", out)
	}

	second, out := sender("resume")
	if err := second.Wait(); err != nil {
		t.Fatalf("the second sender: %v\n%s", err, out)
	}

	got, never, twice, underWay := rc.copy(), []string{}, 0, 0

	for place, channel := range places {
		if atStop[place] > 0 && unmarked[channel] {
			underWay++
		}

		switch {
		case got[place] == 0:
			never = append(never, place)
		case got[place] == 1:
		case got[place] == 2 && sig == syscall.SIGKILL && atStop[place] == 1 && unmarked[channel] && !strings.HasPrefix(place, "/mail/"):
			twice++
		default:
			t.Errorf("%s was told %d times (%d before the stop, marked sent: %v)", place, got[place], atStop[place], !unmarked[channel])
		}
	}

	t.Logf("%d places: %d never told, %d told twice, %d were under way at the stop", len(places), len(never), twice, underWay)

	if len(never) > 0 {
		t.Errorf("never told: %v\n%s", never, out)
	}

	// A stop waits for what is under way.
	if sig == syscall.SIGTERM && underWay != 0 {
		t.Errorf("%d sends were not waited for", underWay)
	}

	if n := count(t, db, `SELECT COUNT(*) FROM alert_deliveries WHERE status <> 'sent'`); n != 0 {
		t.Errorf("%d deliveries are not marked sent", n)
	}
}
