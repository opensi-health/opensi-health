package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/notify"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/web"
)

var testNow = time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

// testAccounts wires the account handlers to a mocked database.
func testAccounts(t *testing.T) (*accounts, sqlmock.Sqlmock) {
	t.Helper()

	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := m.ExpectationsWereMet(); err != nil {
			t.Errorf("unmet expectations: %v", err)
		}

		_ = db.Close()
	})

	h := account.NewHandlers(account.Deps{
		Store: store.New(db), Now: func() time.Time { return testNow },
		BaseURL: "https://health.example", AdminEmails: []string{"root@example.com"},
	})

	return &accounts{h: h}, m
}

func statusCode(err error) int {
	var sc interface{ StatusCode() int }
	if errors.As(err, &sc) {
		return sc.StatusCode()
	}

	return 0
}

const keyByHash = `FROM api_keys k JOIN teams t ON t\.id = k\.team_id\s+WHERE k\.key_hash = \? AND k\.revoked_at IS NULL`

func TestAuthorize(t *testing.T) {
	ctx := &gofr.Context{Context: context.Background()}
	key := account.KeyPrefix + strings.Repeat("ab", 24)
	owner := []string{"id", "team_id", "plan"}

	// The data API is off on an instance without accounts.
	if _, err := (&accounts{}).authorize(ctx, key); statusCode(err) != http.StatusUnauthorized {
		t.Fatalf("no account handlers: %v", err)
	}

	a, m := testAccounts(t)

	// Not a key at all: refused without a query.
	for _, bad := range []string{"", "Bearer", "sk-live-123", strings.Repeat("ab", 24)} {
		if _, err := a.authorize(ctx, bad); statusCode(err) != http.StatusUnauthorized {
			t.Errorf("key %q: %v", bad, err)
		}
	}

	// Unknown or revoked: the lookup, by hash, matches no row.
	m.ExpectQuery(keyByHash).WithArgs(account.HashToken(key)).WillReturnRows(sqlmock.NewRows(owner))

	if _, err := a.authorize(ctx, key); statusCode(err) != http.StatusUnauthorized {
		t.Fatalf("an unknown key: %v", err)
	}

	// A database failure is a refusal that says nothing about the database.
	m.ExpectQuery(keyByHash).WillReturnError(errors.New("dial tcp 10.0.0.9:3306: connection refused"))

	_, err := a.authorize(ctx, key)
	if statusCode(err) != http.StatusUnauthorized || strings.Contains(err.Error(), "10.0.0.9") {
		t.Fatalf("lookup failure: %v", err)
	}

	for plan, history := range map[string]time.Duration{"pro": 90 * 24 * time.Hour, "team": 365 * 24 * time.Hour, "enterprise": 0} {
		m.ExpectQuery(keyByHash).WithArgs(account.HashToken(key)).WillReturnRows(sqlmock.NewRows(owner).AddRow(5, 2, plan))

		acc, err := a.authorize(ctx, key)
		if err != nil || acc.TeamID != 2 || acc.History != history {
			t.Errorf("%s: %+v, %v; want team 2 and %v of history", plan, acc, err, history)
		}
	}

	// A team that fell back to Free keeps its key, and the key makes no calls.
	for _, plan := range []string{"free", "", "platinum"} {
		m.ExpectQuery(keyByHash).WillReturnRows(sqlmock.NewRows(owner).AddRow(6, 3, plan))

		if _, err := a.authorize(ctx, key); statusCode(err) != http.StatusForbidden {
			t.Errorf("plan %q: %v, want 403", plan, err)
		}
	}
}

func TestAuthorizeCountsAgainstTheMonth(t *testing.T) {
	ctx := &gofr.Context{Context: context.Background()}
	key := account.KeyPrefix + strings.Repeat("cd", 24)
	a, m := testAccounts(t)

	// Boot loads what the month already used: one call is left for team 2.
	m.ExpectQuery(`SELECT team_id, calls FROM api_usage WHERE month = \?`).WithArgs("2026-10").
		WillReturnRows(sqlmock.NewRows([]string{"team_id", "calls"}).AddRow(2, 9_999))

	a.boot(ctx, testNow)

	results := make([]int, 0, 3)

	for range 3 {
		m.ExpectQuery(keyByHash).WillReturnRows(sqlmock.NewRows([]string{"id", "team_id", "plan"}).AddRow(5, 2, "pro"))

		_, err := a.authorize(ctx, key)
		results = append(results, statusCode(err))
	}

	if results[0] != 0 || results[1] != http.StatusTooManyRequests || results[2] != http.StatusTooManyRequests {
		t.Fatalf("statuses of three calls with one left = %v", results)
	}

	// The minute cron writes the one call that was allowed, stamps the key,
	// and runs no private probe on a server without ENCRYPTION_KEY.
	m.ExpectExec(`INSERT INTO api_usage \(team_id, month, calls\) VALUES \(\?, \?, \?\)`).
		WithArgs(uint64(2), "2026-10", int64(1), int64(1)).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec(`UPDATE api_keys SET last_used_at = \? WHERE id = \?`).
		WithArgs("2026-10-04 12:00:00.000", uint64(5)).WillReturnResult(sqlmock.NewResult(0, 1))

	a.everyMinute(ctx)
	a.ownCalls(ctx, testNow)
}

// offered is the catalogue's cards of the plans that are offered: Free and
// Pro. Team and Enterprise stay in the code and get no card.
func offered() []account.Card {
	var out []account.Card

	for _, c := range account.Catalogue() {
		if account.Offered(c.Plan) {
			out = append(out, c)
		}
	}

	return out
}

func TestPricingCards(t *testing.T) {
	cards := (&accounts{}).plans(everythingLive)

	if len(cards) != len(offered()) || len(cards) != 2 {
		t.Fatalf("%d cards for %d plans offered", len(cards), len(offered()))
	}

	featured := 0

	for i, c := range offered() {
		card := cards[i]
		if card.Name != c.Name || len(card.Features) != len(everythingLive.CardFeatures(c.Features)) {
			t.Errorf("card %d = %+v, want the %s plan", i, card, c.Name)
		}

		if card.Featured {
			featured++
		}

		to, err := url.Parse(card.Href)
		if err != nil || to.Host != "" || !strings.HasPrefix(to.Path, "/") {
			t.Errorf("%s links off the site: %q", c.Name, card.Href)
			continue
		}

		switch {
		case c.Contact:
			if !card.Contact || card.Price != "Contact" || strings.Contains(card.Href, "checkout") {
				t.Errorf("%s is sold by contact: %+v", c.Name, card)
			}
		case account.SelfServe(c.Plan):
			// The link names the plan the checkout handler will parse back.
			if to.Path != "/app/billing/checkout" || account.ParsePlan(to.Query().Get("plan")) != c.Plan ||
				card.Price != c.PriceUSD || strings.Contains(card.Suffix, "₹") {
				t.Errorf("%s card = %+v", c.Name, card)
			}
		default:
			if to.Path != "/signup" || card.Suffix != "" {
				t.Errorf("%s card = %+v", c.Name, card)
			}
		}
	}

	if featured != 1 || !cards[1].Featured {
		t.Fatalf("%d featured cards", featured)
	}
}

func TestViewer(t *testing.T) {
	bare := &gofr.Context{Context: context.Background()}

	if v := (&accounts{}).viewer(bare); v.SignedIn || v.ID != "" {
		t.Fatalf("viewer without account handlers = %+v", v)
	}

	a, m := testAccounts(t)

	// No cookie: no query, nobody.
	if v := a.viewer(bare); v.SignedIn {
		t.Fatalf("viewer without a cookie = %+v", v)
	}

	withCookie := func() *gofr.Context {
		ex := &httpx.Exchange{Header: http.Header{"Cookie": {account.SessionCookie + "=cookie-value"}}}

		return &gofr.Context{Context: httpx.With(context.Background(), ex)}
	}

	cols := []string{"id", "user_id", "team_id", "csrf", "expires_at", "email", "name", "tname", "plan", "role", "seat", "zone", "alert"}

	for _, c := range []struct {
		email, plan  string
		admin, noAds bool
	}{
		{"ada@example.com", "free", false, false},
		{"ada@example.com", "pro", false, true},
		{"Root@Example.com", "free", true, false},
	} {
		m.ExpectQuery(`FROM sessions s`).WithArgs(account.HashToken("cookie-value"), "2026-10-04 12:00:00.000").
			WillReturnRows(sqlmock.NewRows(cols).AddRow("hash", 7, 2, "csrf-token", "2026-11-03 12:00:00.000", c.email, "", "team", c.plan, "owner", 1, "", ""))

		v := a.viewer(withCookie())
		if !v.SignedIn || v.ID != "user_7" || v.Email != c.email || v.Admin != c.admin || v.NoAds != c.noAds || v.CSRF != "csrf-token" {
			t.Errorf("%s on %s: %+v", c.email, c.plan, v)
		}
	}

	// An unknown or expired cookie, or a database that is down, is nobody.
	m.ExpectQuery(`FROM sessions s`).WillReturnRows(sqlmock.NewRows(cols))

	if v := a.viewer(withCookie()); v.SignedIn {
		t.Fatalf("viewer with a dead cookie = %+v", v)
	}

	m.ExpectQuery(`FROM sessions s`).WillReturnError(errors.New("down"))

	if v := a.viewer(withCookie()); v.SignedIn {
		t.Fatalf("viewer with the database down = %+v", v)
	}
}

func TestSLARows(t *testing.T) {
	days := func(n int, st status.Status, uptime float64) []engine.Day {
		out := make([]engine.Day, n)
		for i := range out {
			out[i] = engine.Day{Status: st, Uptime: uptime, Measured: st != status.NoData}
		}

		return out
	}

	svc := func(slug string, hasM bool, d []engine.Day) *engine.Service {
		return &engine.Service{Def: &catalog.Service{Slug: slug, Name: strings.ToUpper(slug)}, HasM: hasM, Trend: engine.Trend{Days: d}}
	}

	snap := &engine.Snapshot{Services: []*engine.Service{
		// Forty days: only the last thirty count, so the bad first ten do not.
		svc("openai", true, append(days(10, status.Major, 0), days(30, status.Operational, 1)...)),
		// Days without data are left out of the average and of the window.
		svc("mixed", true, append(days(5, status.NoData, 0), append(days(1, status.Degraded, 0.5), days(1, status.Operational, 1)...)...)),
		svc("status-page-only", false, days(30, status.Operational, 1)),
		svc("no-days", true, nil),
		svc("no-data-at-all", true, days(30, status.NoData, 0)),
	}}

	rows := slaRows(snap, "https://health.example")
	if len(rows) != 2 {
		t.Fatalf("%d rows, want the two measured services: %+v", len(rows), rows)
	}

	if r := rows[0]; r.Service != "OPENAI" || r.Window != "Last 30 days" || r.Uptime != "100.00%" || r.URL != "https://health.example/status/openai" {
		t.Errorf("openai row = %+v", r)
	}

	if r := rows[1]; r.Service != "MIXED" || r.Window != "Last 2 days" || r.Uptime != "75.00%" {
		t.Errorf("mixed row = %+v", r)
	}

	if rows := slaRows(&engine.Snapshot{}, ""); len(rows) != 0 {
		t.Fatalf("rows of an empty snapshot = %+v", rows)
	}
}

// mailSpy is the mailer behind the dispatcher: it reports each send.
type mailSpy struct{ sent chan account.Message }

func (m mailSpy) Send(_ context.Context, msg account.Message) error {
	m.sent <- msg

	return nil
}

// logSpy keeps what the dispatcher logged.
type logSpy struct {
	mu    sync.Mutex
	lines []string
}

func (l *logSpy) Infof(format string, args ...any) { l.Errorf(format, args...) }

func (l *logSpy) Errorf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logSpy) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return append([]string(nil), l.lines...)
}

// An incident event becomes an alert through the real store and dispatcher;
// a sample incident, which the simulator generated, reaches nobody.
func TestOnIncident(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	m.MatchExpectationsInOrder(true)

	st, mail, log := store.New(db), mailSpy{sent: make(chan account.Message, 4)}, &logSpy{}
	a := &accounts{st: st, disp: notify.NewDispatcher(st, nil, mail, notify.Options{
		BaseURL: "https://health.example", Now: func() time.Time { return testNow }, Logger: log,
	})}

	ev := incident.Event{Kind: incident.Opened, At: testNow, Incident: incident.Incident{
		ID: 177000000000007, ServiceID: 7, Service: "openai", ServiceName: "OpenAI", Severity: status.Major, Current: status.Major,
		StartedAt: testNow.Add(-5 * time.Minute), Summary: "OpenAI had a major outage; ongoing for 5 min.",
	}}

	// Sample incidents first: with no statement expected, anything the
	// dispatcher did for them would be refused by the mock and logged.
	sample := ev
	sample.Incident.Detail.Sample = true

	for _, kind := range []incident.EventKind{incident.Opened, incident.Updated, incident.Resolved} {
		sample.Kind = kind
		a.onIncident(context.Background(), sample)
	}

	// A long-running regional event sends no alert either.
	long := ev
	long.Incident.Detail.LongRunning = true

	for _, kind := range []incident.EventKind{incident.Opened, incident.Updated, incident.Resolved} {
		long.Kind = kind
		a.onIncident(context.Background(), long)
	}

	// The real one: one rule of a Pro team, one email channel, one claim,
	// and the day's count of alert emails, under the cap.
	m.ExpectQuery(`FROM alert_rules r JOIN teams t ON t\.id = r\.team_id\s+WHERE r\.service_id = \? AND r\.enabled = 1 AND r\.kind = \? AND r\.min_severity <= \?`).
		WithArgs(uint32(7), store.RuleStatus, uint8(status.Major)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "team_id", "plan", "position", "channel_ids", "guest", "agent"}).AddRow(11, 2, "pro", 1, nil, 0, 0))
	m.ExpectQuery(`FROM alert_channels c\s+WHERE c.team_id IN \(\?\) AND c.enabled = 1`).WithArgs(uint64(2)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "team_id", "kind", "name", "target", "secret_enc", "left"}).AddRow(3, 2, "email", "", "ada@example.com", nil, false))
	m.ExpectExec(`INSERT IGNORE INTO alert_deliveries`).
		WithArgs(uint64(2), uint64(11), uint64(3), uint64(177000000000007), "opened", notify.DedupeKey(11, 3, 177000000000007, "opened"), store.DeliveryPending, "2026-10-04 12:00:00.000",
			uint32(7), "OpenAI: Major outage", "Email").
		WillReturnResult(sqlmock.NewResult(77, 1))
	m.ExpectQuery(`SELECT\s+\(SELECT COUNT\(\*\) FROM alert_deliveries`).
		WithArgs(store.DeliverySent, "2026-10-04 00:00:00.000", store.DeliveryDigested, "2026-10-04 00:00:00.000", "2026-10-04 00:00:00.000", "2026-10-04 00:00:00.000", "2026-10-04 00:00:00.000", "2026-10-04 00:00:00.000", "2026-10-04 00:00:00.000", "2026-10-04 00:00:00.000", "2026-10-04 00:00:00.000").
		WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(3))
	m.ExpectQuery(`SELECT COUNT\(\*\) FROM digest_sends`).
		WithArgs("2026-10-04 00:00:00.000", "2026-10-04 00:00:00.000", "2026-10-04 00:00:00.000").
		WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(0))

	m.ExpectQuery(`SELECT COUNT\(\*\) FROM written_mails`).WithArgs("2026-10-04 00:00:00.000").
		WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(0))
	m.ExpectQuery(`FROM human_deliveries`).WithArgs("2026-10-04 00:00:00.000").
		WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(0))

	finished := make(chan struct{})
	m.ExpectExec(`UPDATE alert_deliveries SET status = \?, error = \?, sent_at = \? WHERE id = \?`).
		WithArgs(store.DeliverySent, "", "2026-10-04 12:00:00.000", uint64(77)).
		WillDelayFor(time.Millisecond).WillReturnResult(sqlmock.NewResult(0, 1))

	a.onIncident(context.Background(), ev)

	select {
	case msg := <-mail.sent:
		if msg.To != "ada@example.com" || msg.Subject != "OpenAI: Major outage" ||
			!strings.Contains(msg.Text, "https://health.example/incidents/177000000000007") {
			t.Fatalf("alert email = %+v", msg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no alert was sent for a real incident")
	}

	// onIncident does not wait for the delivery; the test does.
	go func() {
		defer close(finished)

		for m.ExpectationsWereMet() != nil {
			time.Sleep(time.Millisecond)
		}
	}()

	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatalf("the outcome was not recorded: %v", m.ExpectationsWereMet())
	}

	if len(mail.sent) != 0 {
		t.Fatalf("%d more emails; a sample incident alerted somebody", len(mail.sent))
	}

	if lines := log.all(); len(lines) != 0 {
		t.Fatalf("the dispatcher touched storage for something else: %q", lines)
	}

	// Nothing to send with, nothing to read from: a no-op, not a panic.
	for name, broken := range map[string]*accounts{
		"no dispatcher": {st: st}, "no store": {disp: a.disp}, "no database": {disp: a.disp, st: &store.Store{}},
	} {
		broken.onIncident(context.Background(), ev)

		if len(mail.sent) != 0 || len(log.all()) != 0 {
			t.Errorf("%s: something was sent or tried", name)
		}
	}
}

// The Pro pricing card lists what works here and nothing more: before Pro
// can be bought, nothing of the API or of checks of your own calls, and no
// "coming soon"; once it can, both. A plan that can be bought shows its
// yearly price, what that saves, and the trial.
func TestProPricingCardListsOnlyWhatWorks(t *testing.T) {
	pro := func(caps account.Capabilities) web.Plan {
		for _, c := range (&accounts{}).plans(caps) {
			if c.Name == account.Name(account.Pro) {
				return c
			}
		}

		t.Fatal("no Pro card")

		return web.Plan{}
	}

	// Mail works, nothing can be bought: the state of a site whose checkout
	// is not open yet.
	soon := pro(account.Deps{ResendAPIKey: "re_1", SessionSecret: "s"}.Capabilities())
	want := "Everything in Free, plus\nAlerts for unlimited services (Free: 3)\nEmail alerts as they happen\nDrift alerts"

	if got := strings.Join(soon.Features, "\n"); got != want {
		t.Errorf("Pro card before checkout opens:\n%s\nwant\n%s", got, want)
	}

	if soon.Price != "" || soon.YearPrice != "" || soon.Trial != "" || soon.YearHref != "" {
		t.Errorf("a Pro card that cannot be bought shows a price or trial: %+v", soon)
	}

	live := pro(account.Deps{
		ResendAPIKey: "re_1", SessionSecret: "s",
		Billing: account.BillingConfig{StripeSecretKey: "sk", StripePricePro: "price_pro"},
	}.Capabilities())

	got := strings.Join(live.Features, "\n")
	if !strings.Contains(got, "10,000 API calls a month") {
		t.Errorf("Pro card once it can be bought: %s", got)
	}

	if !strings.HasPrefix(got, "Everything in Free, plus\n5 checks of your own calls\n") {
		t.Errorf("Pro card once it can be bought does not start with the checks of your own calls: %s", got)
	}

	for _, never := range []string{"private probe", "coming soon", "Checks your own calls"} {
		if strings.Contains(got, never) || strings.Contains(want, never) {
			t.Errorf("the Pro card says %q", never)
		}
	}

	if live.Price != "$9" || live.YearPrice != "$79" || live.Save != "Save 27%" || live.Trial != "14-day free trial" ||
		live.YearHref != "/app/billing/checkout?plan=pro&period=year" {
		t.Errorf("Pro card once it can be bought = %+v", live)
	}
}

func TestOpenIncidentForANewAlert(t *testing.T) {
	at := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	mk := func(id uint64, service uint32, open bool, edit func(*incident.Incident)) *incident.Incident {
		inc := &incident.Incident{ID: id, ServiceID: service, Severity: status.Major, Current: status.Major, StartedAt: at}
		if !open {
			inc.ResolvedAt = at.Add(time.Hour)
		}

		if edit != nil {
			edit(inc)
		}

		return inc
	}

	s := &engine.Snapshot{Incidents: []*incident.Incident{
		mk(1, 7, false, nil),
		mk(2, 8, true, func(i *incident.Incident) { i.Detail.Sample = true }),
		mk(3, 9, true, func(i *incident.Incident) { i.Detail.Other = "Sora" }),
		mk(4, 7, true, nil),
		mk(5, 10, true, func(i *incident.Incident) { i.Detail.LongRunning = true }),
	}}

	if inc, ok := openIncident(s, 7); !ok || inc.ID != 4 {
		t.Fatalf("service 7: %+v, %v; want the open incident 4", inc, ok)
	}

	for _, service := range []uint32{8, 9, 10} {
		if inc, ok := openIncident(s, service); ok {
			t.Errorf("service %d: %+v; want none", service, inc)
		}
	}

	if _, ok := openIncident(nil, 7); ok {
		t.Error("an open incident from no snapshot")
	}
}

// While the customers' own checks run, the next minute leaves them out: the
// same checks are still due, and their calls would be made twice.
func TestAMinuteLeavesOutChecksThatStillRun(t *testing.T) {
	cipher, err := account.NewCipher("correct horse battery staple, for this test only")
	if err != nil {
		t.Fatal(err)
	}

	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := &gofr.Context{Context: context.Background()}
	a := &accounts{h: account.NewHandlers(account.Deps{Store: store.New(db), Cipher: cipher, Now: func() time.Time { return testNow }})}

	reading, read := make(chan struct{}), make(chan struct{})

	// One run is held at its first query; a second query would not be
	// expected, and would fail the test.
	m.ExpectQuery(`FROM private_targets p`).WillDelayFor(300 * time.Millisecond).WillReturnRows(sqlmock.NewRows([]string{"id"}))

	go func() {
		defer close(read)
		close(reading)
		a.ownCalls(ctx, testNow)
	}()

	<-reading

	for deadline := time.Now().Add(5 * time.Second); a.checking.TryLock(); time.Sleep(time.Millisecond) {
		a.checking.Unlock()

		if time.Now().After(deadline) {
			t.Fatal("a run does not say that it runs")
		}
	}

	a.ownCalls(ctx, testNow)

	select {
	case <-read:
		t.Fatal("the second run waited for the first")
	default:
	}

	<-read

	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}

	// Once it is over the next one runs.
	m.ExpectQuery(`FROM private_targets p`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	a.ownCalls(ctx, testNow)

	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
