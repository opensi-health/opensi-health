package web

import (
	"context"
	"database/sql/driver"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/store"
)

// named gives a silent service an open incident whose status page names a
// cause, and returns the incident.
func named(t *testing.T, w *Web, now time.Time, slug, sentence string) uint64 {
	t.Helper()

	var m *catalog.Monitor

	for _, x := range w.Engine.Snapshot().Catalog().Service(slug).Monitors {
		if x.Mode == catalog.ModeOfficial {
			m = x
		}
	}

	if m == nil {
		t.Fatalf("%s has no official page", slug)
	}

	words := probe.Words{Title: "Errors", Updates: []probe.Said{{At: now, Text: sentence, URL: "https://status.example.test/i/1"}}}.Pack()

	for _, at := range []time.Time{now.Add(-time.Minute), now} {
		w.Engine.Ingest(probe.Result{MonitorID: m.ID, At: at, Class: probe.OK, Official: &probe.OfficialState{
			State: probe.OfficialPartial, IncidentTitle: "Errors", IncidentStarted: now.Add(-5 * time.Minute), Said: words,
		}})
		w.Engine.Step(at)
	}

	open := w.Engine.Build(now).Service(slug).Open
	if open == nil || open.Detail.Cause == nil {
		t.Fatalf("%s has no named cause: %+v", slug, open)
	}

	return open.ID
}

func TestAdminListsNamedCausesAndLinksToReview(t *testing.T) {
	t.Parallel()

	w, now := siteFrom(t, fixture{silent: []string{"huggingface", "groq"}})
	w.Viewer = func(*gofr.Context) Viewer { return Viewer{SignedIn: true, Admin: true, CSRF: "tok"} }

	old := w.Config.Get().Catalog.Links[0]
	old.Checked, old.CheckedAt = "2025-01-01", time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

	id := named(t, w, now, "huggingface", "This is due to an ongoing AWS outage.")
	// We hold no link from Groq to Supabase.
	named(t, w, now, "groq", "This is due to an ongoing Supabase outage.")

	page := do(t, w.admin, in{url: "/admin"})

	mustHave(t, "/admin", page.body,
		"Links between services", "2 causes named in 90 days", " without a link", "This is due to an ongoing AWS outage.", `action="/admin/cause/`+strconv.FormatUint(id, 10)+`/hide"`, `name="csrf" value="tok"`,
		old.Source, "Checked 2025-01-01",
		">No link<", "Groq", "Supabase")

	if s := leaks(page.body); s != "" {
		t.Errorf("the admin page shows %q", s)
	}
}

func TestI76HidingACauseIsForAdminsNeedsTheTokenAndIsSaved(t *testing.T) {
	t.Parallel()

	w, now := siteFrom(t, fixture{silent: []string{"huggingface"}})

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	w.Writer = &store.Writer{Store: store.New(db)}

	var audited []uint64

	w.CauseHidden = func(_ *gofr.Context, id uint64) { audited = append(audited, id) }

	who := Viewer{}
	w.Viewer = func(*gofr.Context) Viewer { return who }
	id := named(t, w, now, "huggingface", "This is due to an ongoing AWS outage.")
	raw := strconv.FormatUint(id, 10)

	post := func(incident, csrf string) out {
		return do(t, w.adminHideCause, in{method: "POST", path: map[string]string{"incident": incident}, form: map[string]string{"csrf": csrf}})
	}
	hidden := func() bool { return w.Engine.Build(now).Incident(id).Detail.Cause.Hidden }

	if res := post(raw, "tok"); res.location != "/signin" {
		t.Errorf("signed out: %d %q", res.code, res.location)
	}

	who = Viewer{SignedIn: true, CSRF: "tok"}
	if res := post(raw, "tok"); res.code != 404 {
		t.Errorf("not an admin: %d", res.code)
	}

	who = Viewer{SignedIn: true, Admin: true, CSRF: "tok"}
	if res := post(raw, "wrong"); res.code != 403 {
		t.Errorf("a stale form: %d", res.code)
	}

	if res := post("nope", "tok"); res.code != 404 {
		t.Errorf("no such incident: %d", res.code)
	}

	if hidden() || len(audited) != 0 {
		t.Fatalf("hidden %v, audited %v before an admin asked", hidden(), audited)
	}

	if res := post(raw, "tok"); res.location != "/admin?links=open#causes" {
		t.Fatalf("hide: %d %q", res.code, res.location)
	}

	if !hidden() || len(audited) != 1 || audited[0] != id {
		t.Errorf("hidden %v, audited %v", hidden(), audited)
	}

	// The next flush writes it.
	mock.ExpectExec("INSERT INTO incidents").WithArgs(id, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
		sqlmock.AnyArg(), sqlmock.AnyArg(), containing(`"hidden":true`)).WillReturnResult(sqlmock.NewResult(0, 1))

	if err := w.Writer.Flush(context.Background(), now); err != nil {
		t.Fatal(err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}

	if page := do(t, w.admin, in{url: "/admin"}); strings.Contains(page.body, "/admin/cause/"+raw+"/hide") || !strings.Contains(page.body, "Hidden") {
		t.Error("a hidden cause can still be hidden, or is not said to be")
	}
}

// containing matches a string argument that holds the text.
type containing string

func (c containing) Match(v driver.Value) bool {
	s, ok := v.(string)

	return ok && strings.Contains(s, string(c))
}
