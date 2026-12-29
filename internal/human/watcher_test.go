package human

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/notify"
	"github.com/opensi-health/opensi-health/internal/store"
)

func TestScheduleAndReopening(t *testing.T) {
	at := time.Date(2027, 1, 2, 16, 0, 0, 0, ist)
	a := slot{Doctor: "one", Start: at, ID: "old"}
	b := slot{Doctor: "one", Start: at.UTC(), ID: "new"}
	if a.key(1) != b.key(1) || a.key(1) == b.key(2) {
		t.Fatal("wrong identity on reopening")
	}
	b.Doctor = "two"
	if a.key(1) == b.key(1) {
		t.Fatal("new doctor should count")
	}
	sunday := at.AddDate(0, 0, 1)
	if !matches(preferred, at) || matches(preferred, sunday) || !matches(preferred, sunday.Add(-6*time.Hour-15*time.Minute)) || matches(preferred, sunday.Add(-6*time.Hour)) {
		t.Fatal("schedule")
	}
	if bucket, n := allowance(at, at); bucket != "free" || n != 1 {
		t.Fatal("expiry boundary")
	}
	if bucket, n := allowance(at.Add(8*time.Hour).UTC(), sunday); bucket != "2027-01-03" || n != 10 {
		t.Fatal("midnight IST")
	}
}

type inbox struct {
	sent []account.Message
	fail bool
	why  error
}

func (i *inbox) Send(_ context.Context, m account.Message) error {
	if i.fail && i.why != nil {
		return i.why
	}
	if i.fail {
		return errors.New("offline")
	}
	i.sent = append(i.sent, m)
	return nil
}

// budget is what TakeAppointment reads when a day begins.
type budget struct {
	notify.Repo
	sent int
}

func (b budget) AlertEmailsSince(context.Context, time.Time) (int, error)  { return b.sent, nil }
func (b budget) WeeklyEmailsSince(context.Context, time.Time) (int, error) { return 0, nil }
func (b budget) ListEmailsSince(context.Context, time.Time) (int, error)   { return 0, nil }
func (b budget) HumanEmailsSince(context.Context, time.Time) (int, error)  { return b.sent, nil }

type rig struct {
	*Handler
	mail *inbox
	db   sqlmock.Sqlmock
	docs map[string]doctor
}

// newRig sends no more than emails appointment emails, or any number for -1.
func newRig(t *testing.T, emails int) *rig {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Error(err)
		}
		db.Close()
	})
	mail, room := &inbox{}, notify.Options{EmailCap: -1}
	if emails >= 0 {
		room.EmailCap = 4 * emails // a quarter is theirs
	}
	return &rig{mail: mail, db: mock, docs: map[string]doctor{"a": {"a", "Dr One", "Skin"}, "b": {"b", "Dr Two", "Skin"}},
		Handler: &Handler{db: store.New(db), base: "https://health.example", accounts: &account.Handlers{Billing: &account.Billing{}, Mailer: mail}, budget: notify.NewDispatcher(budget{}, nil, mail, room)}}
}

// plan answers with a pass until expiry, or none, and the places used today.
func (r *rig) plan(expiry any, used ...int) {
	r.db.ExpectQuery("SELECT MAX").WillReturnRows(sqlmock.NewRows([]string{"expires"}).AddRow(expiry))
	rows := sqlmock.NewRows([]string{"ordinal"})
	for _, n := range used {
		rows.AddRow(n)
	}
	r.db.ExpectQuery("SELECT ordinal").WillReturnRows(rows)
}

func (r *rig) claim(ordinal int, n int64) {
	any := sqlmock.AnyArg()
	r.db.ExpectExec("INSERT IGNORE INTO human_deliveries").WithArgs(any, any, ordinal, any, any, any, any, any, any).WillReturnResult(sqlmock.NewResult(0, n))
}

func (r *rig) wrote(statement string) {
	r.db.ExpectExec(statement).WillReturnResult(sqlmock.NewResult(0, 1))
}

const sent, released = "UPDATE human_deliveries SET sent_at", "DELETE FROM human_deliveries"

func follow(user uint64, target string) store.HumanWatch {
	return store.HumanWatch{UserID: user, Target: target, Email: fmt.Sprintf("p%d@example.org", user), Schedule: anytime}
}

// opened is a time that a reading a minute ago did not list.
func opened(doctor, id string, start time.Time) slot {
	return slot{Doctor: doctor, ID: id, Start: start, Absent: time.Now().Add(-time.Minute)}
}

// The one free email waits for a time that opened after the watch was saved. A
// pass is told of what is open.
func TestTheFreeEmailWaitsForNews(t *testing.T) {
	now := time.Now()
	docs := map[string]doctor{"a": {"a", "Dr One", "Skin"}, "b": {"b", "Dr Two", "Skin"}, "c": {"c", "Dr Three", "Eyes"}}
	saved := now.Add(-time.Hour)
	watch := func(target string, since time.Time) store.HumanWatch {
		w := follow(7, target)
		w.Since = since
		return w
	}
	at := func(doctor, id string, in, absent time.Duration, entered bool) slot {
		s := slot{Doctor: doctor, ID: id, Start: now.Add(in), Entered: entered}
		if absent != 0 {
			s.Absent = now.Add(-absent)
		}
		return s
	}
	const day = 24 * time.Hour
	listed, older, fresh := at("a", "listed", day, 0, false), at("a", "older", day, 2*time.Hour, false), at("a", "fresh", 2*day, time.Minute, false)
	entered, soon := at("a", "entered", 13*day, time.Minute, true), at("a", "soon", time.Hour, 0, false)
	for name, tc := range map[string]struct {
		rules      []store.HumanWatch
		slots      []slot
		free, pass string
	}{
		"nothing but what was listed":        {[]store.HumanWatch{watch("a", saved)}, []slot{listed, older}, "", "listed older"},
		"one that opened":                    {[]store.HumanWatch{watch("a", saved)}, []slot{listed, fresh}, "fresh", "listed fresh"},
		"the reading they saw":               {[]store.HumanWatch{watch("a", now.Add(-time.Minute))}, []slot{fresh}, "fresh", "fresh"},
		"before they saved":                  {[]store.HumanWatch{watch("a", now)}, []slot{fresh}, "", "fresh"},
		"the weeks moved on":                 {[]store.HumanWatch{watch("a", saved)}, []slot{listed, entered}, "", "listed entered"},
		"the weeks moved on, nothing else":   {[]store.HumanWatch{watch("a", saved)}, []slot{entered}, "entered", "entered"},
		"what is left is about to begin":     {[]store.HumanWatch{watch("a", saved)}, []slot{soon, entered}, "entered", "entered"},
		"another doctor's times don't count": {[]store.HumanWatch{watch("a", saved)}, []slot{at("c", "eyes", day, 0, false), entered}, "entered", "entered"},
		"the older of two watches":           {[]store.HumanWatch{watch("a", now), watch("specialty/Skin", saved)}, []slot{fresh}, "fresh", "fresh"},
		"a watch from before this":           {[]store.HumanWatch{follow(7, "a")}, []slot{listed, fresh}, "fresh", "listed fresh"},
	} {
		for free, want := range map[bool]string{true: tc.free, false: tc.pass} {
			var got []string
			for _, o := range due(tc.rules, docs, tc.slots, free, now) {
				if got = append(got, o.ID); free && o.rule.Since.After(o.Absent) {
					t.Errorf("%s: claimed for a watch that was saved later", name)
				}
			}
			if strings.Join(got, " ") != want {
				t.Errorf("%s, free %v: %v, want %q", name, free, got, want)
			}
		}
	}

	// And nothing is claimed, taken from the day's emails or sent for old times.
	r := newRig(t, 1)
	r.plan(nil)
	if err := r.deliver(t.Context(), []store.HumanWatch{watch("a", saved)}, r.docs, []slot{listed, older}); err != nil || len(r.mail.sent) != 0 {
		t.Fatal(err, r.mail.sent)
	}
	if _, ok := r.budget.TakeAppointment(t.Context()); !ok {
		t.Fatal("an email was held for nothing")
	}
}

func TestWhatOpenedIsKeptFromReadingToReading(t *testing.T) {
	first := time.Date(2027, 1, 2, 10, 0, 0, 0, ist)
	s := func(doctor, id string, start time.Time) slot { return slot{Doctor: doctor, ID: id, Start: start} }
	noon := first.Add(26 * time.Hour)
	read := func(n int, prev snapshot, slots ...slot) snapshot {
		out := snapshot{Checked: first.Add(time.Duration(n) * time.Minute), Slots: slots}
		out.tell(prev)
		// What the database gives back.
		raw, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		var back snapshot
		if err = json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		return back
	}
	zero := read(0, snapshot{}, s("a", "1", noon))
	one := read(1, zero, s("a", "1b", noon), s("b", "2", noon), s("a", "3", first.AddDate(0, 0, ahead)))
	two := read(2, one, s("a", "1", noon), s("b", "2", noon), s("a", "3", first.AddDate(0, 0, ahead)))
	none := read(3, two)
	again := read(4, none, s("a", "1", noon))

	if !zero.Slots[0].Absent.IsZero() || zero.Slots[0].openedAfter(time.Time{}) {
		t.Error("the first reading has news")
	}
	for _, r := range []snapshot{one, two} {
		if !r.Slots[0].Absent.IsZero() {
			t.Error("a new ID made an old time news")
		}
		if b := r.Slots[1]; !b.Absent.Equal(first) || b.Entered || !b.openedAfter(first) || b.openedAfter(first.Add(time.Minute)) {
			t.Error("opened", b)
		}
		if c := r.Slots[2]; !c.Absent.Equal(first) || !c.Entered {
			t.Error("came within the two weeks", c)
		}
	}
	if !again.Slots[0].Absent.Equal(none.Checked) {
		t.Error("a time that was gone and is back is news")
	}
}

func TestFollowingBeginsAtTheReadingOnTheScreen(t *testing.T) {
	now := time.Now()
	recent, old := now.Add(-3*time.Minute), now.Add(-3*time.Hour)
	for _, tc := range []struct {
		checked time.Time
		stale   bool
		minutes int
		want    time.Time
	}{{recent, false, 1, recent}, {recent, true, 1, now}, {old, false, 1, now}, {time.Time{}, false, 1, now},
		{now.Add(-50 * time.Minute), false, 60, now.Add(-50 * time.Minute)}, {now.Add(-50 * time.Minute), false, 0, now}} {
		if got := (&view{snapshot{Checked: tc.checked}, tc.stale, tc.minutes, true}).from(now); !got.Equal(tc.want) {
			t.Error(tc, got)
		}
	}
}

func TestMailQuotaAcrossWatches(t *testing.T) {
	r := newRig(t, -1)
	rules := []store.HumanWatch{follow(7, "a"), follow(7, "specialty/Skin")}
	at := time.Now().Add(3 * time.Hour)
	slots := []slot{opened("a", "first", at), opened("b", "second", at.Add(time.Minute)), opened("b", "third", at.Add(2*time.Minute))}
	send := func(fails bool) {
		t.Helper()
		r.mail.fail = fails
		if err := r.deliver(t.Context(), rules, r.docs, slots); (err != nil) != fails {
			t.Fatal(err)
		}
	}

	// The one free email: the earliest opening, once, and again if it failed.
	r.plan(nil)
	r.claim(1, 1)
	r.wrote(released)
	send(true)
	r.plan(nil)
	r.claim(1, 1)
	r.wrote(sent)
	send(false)
	r.plan(nil, 1)
	send(false)
	// A pass: what was not sent before, as many as are left today. A claim that
	// was taken back left the fourth place free.
	r.plan(at, 1, 2, 3, 5, 6, 7, 8, 9)
	r.claim(4, 0)
	r.claim(4, 1)
	r.claim(10, 1)
	r.wrote(sent)
	send(false)
	r.plan(at, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10)
	send(false)

	if len(r.mail.sent) != 2 || r.mail.sent[0].To != "p7@example.org" {
		t.Fatal(r.mail.sent)
	}
	one, two := r.mail.sent[0], r.mail.sent[1]
	if !strings.Contains(one.Text, "/slot/first") || strings.Contains(one.Text, "/slot/second") || strings.Contains(two.Text, "/slot/first") || !strings.Contains(two.Text, "/slot/second") || !strings.Contains(two.Text, "/slot/third") {
		t.Fatal("two openings of one minute are one email", one.Text, two.Text)
	}
}

// Whoever pressed Stop, or deleted the account, while the scan ran gets nothing.
func TestAStopDuringTheScanSendsNothing(t *testing.T) {
	r := newRig(t, 1)
	at := time.Now().Add(3 * time.Hour)
	r.plan(nil)
	r.claim(1, 0)
	if err := r.deliver(t.Context(), []store.HumanWatch{follow(7, "a")}, r.docs, []slot{opened("a", "x", at)}); err != nil || len(r.mail.sent) != 0 {
		t.Fatal(err, r.mail.sent)
	}
	// And the day's email that was held for it is there for the next person.
	if _, ok := r.budget.TakeAppointment(t.Context()); !ok {
		t.Fatal("the email was not given back")
	}
}

func TestAUsedUpDayStopsTheRound(t *testing.T) {
	r := newRig(t, 1)
	at := time.Now().Add(3 * time.Hour)
	fresh := snapshot{Doctors: []doctor{r.docs["a"]}, Slots: []slot{opened("a", "x", at)}}
	r.plan(nil)
	r.claim(1, 1)
	r.wrote(sent)
	r.plan(nil) // the second person finds no email left, and nothing is claimed
	if err := r.dispatch(t.Context(), fresh, []store.HumanWatch{follow(1, "a"), follow(2, "a"), follow(3, "a")}); err != nil || len(r.mail.sent) != 1 {
		t.Fatal(err, r.mail.sent)
	}
}

func TestOneFailureHoldsUpNobodyAndManyStopTheRound(t *testing.T) {
	r := newRig(t, -1)
	at := time.Now().Add(3 * time.Hour)
	fresh := snapshot{Doctors: []doctor{r.docs["a"]}, Slots: []slot{opened("a", "x", at)}}
	lost := errors.New("lost")
	r.db.ExpectQuery("SELECT MAX").WillReturnError(lost)
	r.plan(nil)
	r.claim(1, 1)
	r.wrote(sent)
	if err := r.dispatch(t.Context(), fresh, []store.HumanWatch{follow(1, "a"), follow(2, "a")}); !errors.Is(err, lost) || len(r.mail.sent) != 1 || r.mail.sent[0].To != "p2@example.org" {
		t.Fatal(err, r.mail.sent)
	}

	r.mail.fail = true
	var many []store.HumanWatch
	for user := range uint64(9) {
		many = append(many, follow(user+1, "a"))
	}
	for range tooMany {
		r.plan(nil)
		r.claim(1, 1)
		r.wrote(released)
	}
	var failed mailError
	if err := r.dispatch(t.Context(), fresh, many); !errors.As(err, &failed) {
		t.Fatal(err)
	}
}

// Addresses that the mail service will never take don't keep the others waiting.
func TestRefusedAddressesHoldUpNobody(t *testing.T) {
	r := newRig(t, -1)
	r.mail.fail, r.mail.why = true, &account.Refused{Status: 422}
	var many []store.HumanWatch
	for user := range uint64(tooMany + 2) {
		many = append(many, follow(user+1, "a"))
		r.plan(nil)
		r.claim(1, 1)
		r.wrote(released)
	}
	fresh := snapshot{Doctors: []doctor{r.docs["a"]}, Slots: []slot{opened("a", "x", time.Now().Add(3*time.Hour))}}
	if err := r.dispatch(t.Context(), fresh, many); err == nil {
		t.Fatal("no error")
	}
}

// The one free email is not spent on a time that nobody can reach.
func TestATimeThatIsAboutToBeginIsNoNews(t *testing.T) {
	r := newRig(t, -1)
	r.plan(nil)
	r.claim(1, 1)
	r.wrote(sent)
	soon := time.Now().Add(notice - time.Minute)
	if err := r.deliver(t.Context(), []store.HumanWatch{follow(7, "a")}, r.docs, []slot{opened("a", "soon", soon), opened("a", "later", soon.Add(time.Hour))}); err != nil || len(r.mail.sent) != 1 || strings.Contains(r.mail.sent[0].Text, "/slot/soon") {
		t.Fatal(err, r.mail.sent)
	}
}

// A server that is stopping finishes the email it began, and writes it down.
func TestAStopOfTheServerLosesNoEmail(t *testing.T) {
	r := newRig(t, -1)
	ctx, stop := context.WithCancel(t.Context())
	r.accounts.Mailer = stopping{r.mail, stop}
	r.plan(nil)
	r.claim(1, 1)
	r.wrote(sent)
	if err := r.deliver(ctx, []store.HumanWatch{follow(7, "a")}, r.docs, []slot{opened("a", "x", time.Now().Add(3*time.Hour))}); err != nil || len(r.mail.sent) != 1 {
		t.Fatal(err, r.mail.sent)
	}
}

type stopping struct {
	*inbox
	stop func()
}

func (s stopping) Send(ctx context.Context, m account.Message) error {
	if s.stop(); ctx.Err() != nil {
		return ctx.Err()
	}
	return s.inbox.Send(ctx, m)
}

func TestWhatTheEmailSays(t *testing.T) {
	docs := map[string]doctor{"a": {"a", "Dr <One>", "Skin"}, "b": {"b", "Dr Two", "Eyes"}}
	at := time.Date(2027, 1, 2, 9, 15, 0, 0, ist)
	open := []slot{opened("a", "first", at), opened("b", "second", at.AddDate(0, 0, 1))}
	for n := 1; n <= 2; n++ {
		m := openingsMail("p@example.org", "https://health.example", docs, open[:n], n == 1)
		for _, want := range []string{"Saturday 2 January, 9:15 am (IST)", "/slot/first", "https://health.example/human#alerts", "not Superhealth"} {
			if !strings.Contains(m.Text, want) || !strings.Contains(m.HTML, want) {
				t.Errorf("%d: no %q", n, want)
			}
		}
		if last := strings.Contains(m.Text, "your one free email") && strings.Contains(m.HTML, "your one free email"); last != (n == 1) {
			t.Errorf("%d: the email says that it is the last: %v", n, last)
		}
		// A locked phone shows these to whoever is beside it.
		for _, private := range []string{"One", "Skin", "Superhealth"} {
			if strings.Contains(m.Subject+m.Preheader, private) {
				t.Errorf("the subject or first line says %q", private)
			}
		}
		if strings.Contains(m.HTML, "<One>") {
			t.Error("a name is not escaped")
		}
		if again := openingsMail("p@example.org", "https://health.example", docs, open[:n], n == 1); again.Key != m.Key {
			t.Error("a second try has another key")
		}
	}
	if a, b := openingsMail("p@example.org", "", docs, open[:1], false), openingsMail("p@example.org", "", docs, open, false); a.Key == b.Key {
		t.Error("two emails have one key")
	}
}

func TestAStandInIsOnThisMachine(t *testing.T) {
	if got := StandIn(" http://127.0.0.1:8080/ "); got != "http://127.0.0.1:8080" {
		t.Fatal(got)
	}
	for _, raw := range []string{"", "https://127.0.0.1:1", "http://localhost:1", "http://example.org", "http://127.0.0.1.example.org", "http://a@127.0.0.1:1", "http://127.0.0.1:1/path", "http://127.0.0.1:1?a=b"} {
		if got := StandIn(raw); got != "" {
			t.Errorf("%q gives %q", raw, got)
		}
	}
}

func TestThePassLeadsToItsCheckout(t *testing.T) {
	got := leadsToCheckout("object-src 'none'; form-action 'self'; script-src 'self'")
	if want := "object-src 'none'; form-action 'self' https://checkout.dodopayments.com https://test.checkout.dodopayments.com; script-src 'self'"; got != want {
		t.Fatal(got)
	}
}
