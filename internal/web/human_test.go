package web

import (
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/account"
)

func TestHumanPrivatePage(t *testing.T) {
	w, _ := site(t)
	w.PostHogKey, w.AhrefsKey, w.GoogleTagID = "phc_example", "abcdefghijklmnopqrstuv", "G-ABCDEF1234"
	render := func(s *account.Session) string {
		return do(t, func(ctx *gofr.Context) (any, error) {
			opening := map[string]string{"Flags": "any sat", "Clock": "3:15 pm", "URL": "https://www.superhealth.co.in/appointment/koramangala/slot/example"}
			day := map[string]any{"Label": "Sat 2 Jan", "Times": []any{opening}}
			doctor := map[string]any{"ID": "one", "Name": "Demo", "Specialty": "Skin", "Days": []any{day}}
			return w.Page(ctx, "app_human", map[string]any{
				"Google": true, "Mail": true, "Session": s, "Selling": true, "Remaining": 1, "CanFollow": s != nil,
				"Targets": []map[string]string{{"Value": "one", "Label": "Demo"}}, "Doctors": []any{doctor},
			})
		}, in{url: "/human"}).body
	}
	guest := render(nil)
	if !strings.Contains(guest, "/auth/google?next=/human") || strings.Contains(guest, `name="csrf"`) {
		t.Fatal("guest login")
	}
	signed := render(&account.Session{Email: "example@example.org", CSRF: "test-csrf"})
	for _, part := range []string{"test-csrf", "₹99", "Save email alert", "You have 1 free email.", "Sat 2 Jan", "3:15 pm", "/slot/example"} {
		if !strings.Contains(signed, part) {
			t.Errorf("missing %s", part)
		}
	}
	for _, part := range []string{"phc_example", "ahrefs.com", "googletagmanager.com"} {
		if strings.Contains(signed+guest, part) {
			t.Errorf("unexpected analytics %s", part)
		}
	}
}

// While the setting is off nobody hears of the page: no list, no menu, no word
// in the privacy page. While it is on the privacy page says what is kept, and
// still nothing links there.
func TestAppointmentsAreNamedOnlyWhereTheyAreOn(t *testing.T) {
	names := func(body string) bool {
		return strings.Contains(body, "/human") || strings.Contains(body, "Superhealth") || strings.Contains(body, "ppointment")
	}

	var privacy string
	for _, on := range []bool{false, true} {
		w, _ := site(t)
		w.Appointments = on
		pages := map[string]gofr.Handler{
			"/": w.home, "/tools": w.tools, "/sitemap.xml": w.sitemap, "/llms.txt": w.llms, "/terms": w.static_("terms"), "/refund": w.static_("refund"), "/docs/api": w.static_("docs_api"),
		}
		for path, page := range pages {
			if names(do(t, page, in{url: path}).body) {
				t.Errorf("on=%v: %s names the appointments", on, path)
			}
		}
		privacy = do(t, w.static_("privacy"), in{url: "/privacy"}).body
		if got := names(privacy); got != on {
			t.Errorf("on=%v: the privacy page names them: %v", on, got)
		}
	}

	mustHave(t, "/privacy", privacy, `id="appointments"`, "about your health", "for 30 days", "Deleting your account deletes all of it", "the doctors and specialties you follow", "Last updated "+laterDay(privacyUpdated, appointmentsPrivacy))
}

func TestLaterDay(t *testing.T) {
	for _, c := range [][3]string{{"26 December 2026", "30 December 2026", "30 December 2026"}, {"2 January 2027", "30 December 2026", "2 January 2027"}} {
		if got := laterDay(c[0], c[1]); got != c[2] {
			t.Errorf("laterDay(%q, %q) = %q", c[0], c[1], got)
		}
	}
}

// Whoever looks for a doctor is not led to the alerts about AI services, and is
// told at once that this is not the hospital.
func TestHumanPageIsNotTheHospital(t *testing.T) {
	w, _ := site(t)
	w.Appointments, w.Caps = true, allLive{}
	page := func(data map[string]any) string {
		return do(t, func(ctx *gofr.Context) (any, error) { return w.Page(ctx, "app_human", data) }, in{url: "/human"}).body
	}
	lacks := func(name, body string, words ...string) {
		t.Helper()
		for _, word := range words {
			if strings.Contains(body, word) {
				t.Errorf("%s: there is %q", name, word)
			}
		}
	}
	doctor := map[string]any{"ID": "one", "Name": "Demo", "Specialty": "Skin"}
	guest := page(map[string]any{"Mail": true, "Doctors": []any{doctor}, "Checked": "2 Jan at 3:04 pm"})
	mustHave(t, "/human", guest, "is not the hospital", "book on the hospital’s own website", `data-alerts href="#alerts"`, "No times listed", "call 112", `content="noindex"`)
	lacks("a guest", guest, "Get alerts for", "notice-warn")

	mustHave(t, "with no times yet", page(map[string]any{"Mail": true}), "We don’t have the times yet")
	mustHave(t, "after a quiet night", page(map[string]any{"Mail": true, "Checked": "x", "Old": true}), "We’re reading them again")
	mustHave(t, "while the source is down", page(map[string]any{"Mail": true, "Checked": "x", "Paused": true}), "We can’t read new times right now")

	// Turned away, the page says so and offers nothing that can't be set. Who is
	// followed already can still be stopped.
	who := &account.Session{Email: "example@example.org", CSRF: "c"}
	followed := []any{map[string]any{"Target": "one", "Name": "Demo", "When": "Any time"}}
	refused := page(map[string]any{"Mail": true, "Session": who, "Admins": true, "Paused": true, "Refused": true, "NoList": true, "Remaining": 10, "Watches": followed,
		"Paces": []any{map[string]string{"Value": "1", "Label": "1 minute"}}, "Pace": "1", "Reads": "1 minute", "WaitsUntil": "31 Dec at 11:00 am"})
	mustHave(t, "refused", refused, "didn’t let us read its times when we last asked, so you can’t follow a doctor here now", "See them on Superhealth", "There is nothing to follow until we can read",
		"Waiting until 31 Dec at 11:00 am", "ask again once somebody follows a doctor or opens this page, and wait another day if it still refuses", "Stop alerts", "call 112")
	lacks("refused", refused, "in a few minutes", "we email you", "Emails go to", "left today", "Save email alert", "slow down", "check every")
	first := page(map[string]any{"Mail": true, "NoList": true, "Google": true, "Selling": true})
	mustHave(t, "before the first reading", first, "We don’t have the times yet. Open this page again in a few minutes.", "There is nothing to follow until we can read")
	lacks("before the first reading", first, "let us read its times", "Sign in to set alerts", "Continue with Google", "₹99")
	mustHave(t, "refused, with a list", page(map[string]any{"Mail": true, "Checked": "x", "Paused": true, "Refused": true}), "We can’t read new times right now", "Sign in to set alerts")

	// The free email is used and no pass is sold: no alert is offered.
	s := &account.Session{Email: "example@example.org", CSRF: "c"}
	used := page(map[string]any{"Mail": true, "Session": s, "Remaining": 0, "Doctors": []any{doctor}})
	mustHave(t, "the free email used", used, "You’ve used your free email.", "We send no more to this account")
	lacks("the free email used", used, "Save email alert", "Get alerts for", "₹99")
}
