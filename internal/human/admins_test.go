package human

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/store"
)

const admin = "p1@example.org" // follow(1, …)

// adminsOnly makes the page one for these addresses.
func (r *rig) adminsOnly(list ...string) {
	r.only = func(email string) bool {
		for _, a := range list {
			if a == email {
				return true
			}
		}
		return false
	}
}

func (r *rig) used(ordinals ...int) {
	rows := sqlmock.NewRows([]string{"ordinal"})
	for _, n := range ordinals {
		rows.AddRow(n)
	}
	r.db.ExpectQuery("SELECT ordinal").WillReturnRows(rows)
}

func TestWhoseThePageIs(t *testing.T) {
	r := newRig(t, -1)
	who := func(email string) *account.Session { return &account.Session{UserID: 1, Email: email} }
	if !r.theirs(nil) || !r.theirs(who("p2@example.org")) {
		t.Error("open to everybody: somebody is left out")
	}
	r.adminsOnly(admin)
	if r.theirs(nil) || r.theirs(who("p2@example.org")) || r.theirs(who("")) || !r.theirs(who(admin)) {
		t.Error("the page is not the admin's alone")
	}
	// Off the list, it is gone for them too. Nothing is sold to an admin.
	r.adminsOnly()
	if r.theirs(who(admin)) || r.selling(who(admin)) {
		t.Error("somebody who is no admin any more still has it")
	}
}

// Only the watches of admins count, and only while there is something left to
// send. An admin has what a pass gives, with no pass and no free email used.
func TestOnlyAnAdminsWatchesCount(t *testing.T) {
	r := newRig(t, -1)
	all := []store.HumanWatch{follow(1, "a"), follow(1, "b"), follow(2, "a"), follow(3, "a")}
	heard := func(want string) {
		t.Helper()
		got, err := r.heard(t.Context(), append([]store.HumanWatch(nil), all...), time.Now())
		var of []string
		for _, w := range got {
			of = append(of, fmt.Sprintf("%d%s", w.UserID, w.Target))
		}
		if s := strings.Join(of, " "); err != nil || s != want {
			t.Errorf("%q, want %q (%v)", s, want, err)
		}
	}
	heard("1a 1b 2a 3a")
	r.adminsOnly(admin)
	r.used()
	heard("1a 1b")
	r.used(1, 2, 3, 4, 5, 6, 7, 8, 9, 10)
	heard("")
	r.adminsOnly()
	heard("")

	r.adminsOnly(admin)
	r.used(1)
	at := time.Now().Add(3 * time.Hour)
	bucket := time.Now().In(ist).Format(time.DateOnly)
	any := sqlmock.AnyArg()
	for n := 2; n <= 3; n++ {
		r.db.ExpectExec("INSERT IGNORE INTO human_deliveries").WithArgs(any, bucket, n, any, any, any, any, any, any).WillReturnResult(sqlmock.NewResult(0, 1))
	}
	r.wrote(sent)
	if err := r.deliver(t.Context(), all[:2], r.docs, []slot{opened("a", "x", at), {Doctor: "a", ID: "listed", Start: at}, opened("b", "y", at)}); err != nil || len(r.mail.sent) != 1 || strings.Contains(r.mail.sent[0].Text, "free email") || strings.Contains(r.mail.sent[0].Text, "/slot/listed") {
		t.Fatal(err, r.mail.sent)
	}
}

// provider is a made-up one on this machine that lists one time, id.
func provider(t *testing.T, r *rig, fails *bool, asked *[]string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		*asked = append(*asked, q.UserAgent())
		if *fails {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		at := time.Now().In(ist).AddDate(0, 0, 2)
		_, _ = fmt.Fprintf(w, `{"count":1,"next":null,"results":[{"resource_id":"a","slots":[{"slot_id":"fresh","date":%q,"start_time":"10:00:00","status":"AVAILABLE"}]}]}`, at.Format(time.DateOnly))
	}))
	t.Cleanup(srv.Close)
	r.client, r.standIn = srv.Client(), srv.URL
	r.view.Store(&view{})
}

// feed is what the database holds: a reading of an hour ago with a time that is
// gone since, every how many minutes to read, and who follows Dr One.
func (r *rig) feed(minutes int) {
	was := time.Now().UTC().Add(-time.Hour)
	raw, _ := json.Marshal(snapshot{Listed: was, Checked: was, Doctors: []doctor{r.docs["a"]}, Slots: []slot{{Doctor: "a", ID: "stale", Start: was.AddDate(0, 0, 1)}}})
	r.db.ExpectQuery("SELECT snapshot").WillReturnRows(sqlmock.NewRows([]string{"s", "f", "m"}).AddRow(raw, 0, minutes))
	for range 3 { // TidyHuman
		r.db.ExpectExec("human_deliveries").WillReturnResult(sqlmock.NewResult(0, 0))
	}
}

func (r *rig) followed(who ...uint64) {
	rows := sqlmock.NewRows([]string{"u", "e", "t", "s", "since"})
	for _, user := range who {
		w := follow(user, "a")
		rows.AddRow(w.UserID, w.Email, w.Target, w.Schedule, nil)
	}
	r.db.ExpectQuery("SELECT w.user_id").WillReturnRows(rows)
}

// claimScan answers whether the database lets this copy of the server read now.
func (r *rig) claimScan(may int64) {
	r.db.ExpectExec("minutes>0 AND next_at").WillReturnResult(sqlmock.NewResult(0, may))
}

// The minute job of a page for admins: for whom it reads, and what it sends.
func TestTheJobReadsForAdminsOnly(t *testing.T) {
	var (
		asked []string
		fails bool
	)
	r := newRig(t, -1)
	provider(t, r, &fails, &asked)
	r.adminsOnly(admin)

	// Somebody else follows, and nobody else came: nothing is asked.
	r.feed(1)
	r.followed(2)
	if err := r.tick(t.Context()); err != nil || len(asked) != 0 {
		t.Fatal("read for somebody who is no admin", err, asked)
	}

	// The admin follows, and gets what this reading found, not what the last had.
	r.feed(1)
	r.followed(1, 2)
	r.used()
	r.claimScan(1)
	r.db.ExpectExec("SET snapshot=").WillReturnResult(sqlmock.NewResult(0, 1))
	r.used()
	r.claim(1, 1)
	r.wrote(sent)
	if err := r.tick(t.Context()); err != nil || len(asked) != 1 || len(r.mail.sent) != 1 {
		t.Fatal(err, asked, r.mail.sent)
	}
	if m := r.mail.sent[0]; m.To != admin || !strings.Contains(m.Text, "/slot/fresh") || strings.Contains(m.Text, "/slot/stale") {
		t.Error("the wrong email", m.To, m.Text)
	}
	if !strings.HasSuffix(asked[0], "+https://opensi.health/contact)") {
		t.Error("the provider is led to a page that is not there for it:", asked)
	}

	// It is not time yet, by the choice or by the provider.
	asked = nil
	r.feed(60)
	r.followed(1)
	r.used()
	r.claimScan(0)
	if err := r.tick(t.Context()); err != nil || len(asked) != 0 {
		t.Fatal(err, asked)
	}

	// Asked to slow down, it waits an hour at least, whatever was chosen.
	fails = true
	var pause seconds
	r.feed(1)
	r.followed(1)
	r.used()
	r.claimScan(1)
	r.db.ExpectExec("SET snapshot=").WithArgs(sqlmock.AnyArg(), true, &pause).WillReturnResult(sqlmock.NewResult(0, 1))
	if err := r.tick(t.Context()); err == nil || pause < 3600 || !r.view.Load().stale {
		t.Fatal(err, pause)
	}
	if len(r.mail.sent) != 1 {
		t.Error("an email went out after a reading that failed")
	}
}

// Off: the job reads nothing, for nobody, and the page has the last times.
func TestOffReadsNothing(t *testing.T) {
	var (
		asked []string
		fails bool
	)
	r := newRig(t, -1)
	provider(t, r, &fails, &asked)
	for _, list := range [][]string{nil, {admin}} {
		if list != nil {
			r.adminsOnly(list...)
		}
		r.visited.Store(time.Now().Unix())
		r.feed(0)
		if err := r.tick(t.Context()); err != nil || len(asked) != 0 {
			t.Fatal(err, asked)
		}
		if v := r.view.Load(); !v.off() || len(v.Slots) != 1 || v.Checked.IsZero() {
			t.Error("the last times are not on the page", v)
		}
	}
}

// seconds catches the pause that the database is given.
type seconds int64

func (s *seconds) Match(v driver.Value) bool {
	n, ok := v.(int64)
	*s = seconds(n)
	return ok
}

func TestNothingListsTheMethodsOfAPageForAdmins(t *testing.T) {
	for path, want := range map[string]string{"/human": elsewhere, "/humans": "GET, POST"} {
		rec := httptest.NewRecorder()
		unlisted(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Allow", "GET, POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
		})).ServeHTTP(rec, httptest.NewRequest(http.MethodPut, path, http.NoBody))
		if got := rec.Header().Get("Allow"); got != want || rec.Code != 405 {
			t.Errorf("%s: %d, %s", path, rec.Code, got)
		}
	}
}

// The page says that times are old only where a reading is due.
func TestWhenTheTimesAreOld(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		minutes, ago int
		stale, want  bool
	}{{1, 10, false, false}, {1, 16, false, true}, {1, 16, true, false}, {60, 59, false, false}, {60, 66, false, true}} {
		v := &view{snapshot{Checked: now.Add(-time.Duration(tc.ago) * time.Minute)}, tc.stale, tc.minutes, true}
		if v.old(now) != tc.want || v.off() {
			t.Error(tc)
		}
	}
	if (&view{}).off() {
		t.Error("off before anybody looked")
	}
}

// Turned away, we wait a day, and the page knows why, also after a restart. A
// reading that works forgets it.
func TestARefusalWaitsADayAndIsRemembered(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusMethodNotAllowed, http.StatusBadGateway} {
		asked := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			asked++
			w.WriteHeader(status)
		}))
		r := newRig(t, -1)
		r.client, r.standIn = srv.Client(), srv.URL
		r.view.Store(&view{})
		r.visited.Store(time.Now().Unix())

		var (
			kept  saved
			pause seconds
		)
		r.db.ExpectQuery("SELECT snapshot").WillReturnRows(sqlmock.NewRows([]string{"s", "f", "m"}).AddRow(nil, 0, 1))
		for range 3 { // TidyHuman
			r.db.ExpectExec("human_deliveries").WillReturnResult(sqlmock.NewResult(0, 0))
		}
		r.followed()
		r.claimScan(1)
		r.db.ExpectExec("SET snapshot=").WithArgs(&kept, true, &pause).WillReturnResult(sqlmock.NewResult(0, 1))
		err := r.tick(t.Context())
		srv.Close()

		refused := status != http.StatusBadGateway
		if err == nil || asked != 1 || (pause >= 24*3600) != refused || r.view.Load().Refused != refused {
			t.Errorf("%d: asked %d times, waits %d s, refused %v (%v)", status, asked, pause, r.view.Load().Refused, err)
		}

		r.db.ExpectQuery("SELECT snapshot").WillReturnRows(sqlmock.NewRows([]string{"s", "f", "m"}).AddRow([]byte(kept), 1, 1))
		if _, _, _, err := r.last(t.Context()); err != nil || r.view.Load().Refused != refused || !r.view.Load().Checked.IsZero() {
			t.Errorf("%d: after a restart %+v (%v)", status, r.view.Load(), err)
		}
	}

	src := source{client: &http.Client{Transport: transport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"count":0,"next":null,"results":[]}`))}, nil
	})}}
	now := time.Now()
	if got, err := src.scan(t.Context(), now, snapshot{Listed: now, Doctors: []doctor{{ID: "a"}}, Refused: true}); err != nil || got.Refused {
		t.Error("a reading that worked still says refused", got, err)
	}
}

// saved catches the reading that the database is given.
type saved []byte

func (s *saved) Match(v driver.Value) bool {
	raw, ok := v.([]byte)
	*s = raw
	return ok
}
