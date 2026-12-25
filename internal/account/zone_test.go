package account

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// Every zone offered is one the program can load, UTC comes first, and every
// older name a browser may give leads to a zone of the list.
func TestI61EveryZoneOfferedLoads(t *testing.T) {
	if len(zoneNames) < 400 || zoneNames[0] != "UTC" || !slices.Contains(zoneNames, "Asia/Kolkata") || !slices.IsSorted(zoneNames[1:]) {
		t.Fatalf("the list has %d zones and starts %q", len(zoneNames), zoneNames[:2])
	}

	for _, n := range zoneNames {
		if _, ok := zoneOf(n); !ok {
			t.Errorf("%s does not load", n)
		}
	}

	for old, name := range zoneAliases {
		if !slices.Contains(zoneNames, name) || slices.Contains(zoneNames, old) {
			t.Errorf("%s stands for %s, which must be on the list and the older name not", old, name)
		}
	}
}

// Only a zone of the list is stored. time.LoadLocation alone would take a
// file path, "Local" and names that are not places.
func TestI61OnlyAZoneOfTheListIsStored(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "UTC": "", "Etc/UTC": "", " Asia/Kolkata ": "Asia/Kolkata", "Asia/Calcutta": "Asia/Kolkata", "America/New_York": "America/New_York",
	} {
		if got, err := CleanZone(in); err != nil || got != want {
			t.Errorf("CleanZone(%q) = %q, %v; want %q", in, got, err, want)
		}
	}

	for _, in := range []string{"Local", "EST", "asia/kolkata", "../../etc/passwd", "Asia/Kolkata\x00", "Mars/Olympus", "<b>"} {
		if got, err := CleanZone(in); err == nil {
			t.Errorf("CleanZone(%q) = %q, want a refusal", in, got)
		}
	}
}

// A time carries the short name of its zone, or an offset where the zone has
// none, and follows summer time.
func TestI61ATimeCarriesItsZone(t *testing.T) {
	winter, summer := time.Date(2026, 1, 2, 20, 4, 0, 0, time.UTC), time.Date(2026, 7, 2, 20, 4, 0, 0, time.UTC)

	for _, tc := range []struct {
		zone, when, day string
		at              time.Time
	}{
		{"", "2 Jan 20:04 UTC", "2 Jan 2026", winter},
		{"Asia/Kolkata", "3 Jan 01:34 IST", "3 Jan 2026", winter},
		{"Asia/Kathmandu", "3 Jan 01:49 UTC+05:45", "3 Jan 2026", winter},
		{"America/Sao_Paulo", "2 Jan 17:04 UTC-03:00", "2 Jan 2026", winter},
		{"Europe/Berlin", "2 Jan 21:04 CET", "2 Jan 2026", winter},
		{"Europe/Berlin", "2 Jul 22:04 CEST", "2 Jul 2026", summer},
		{"Gone/Away", "2 Jan 20:04 UTC", "2 Jan 2026", winter},
	} {
		s := &Session{TimeZone: tc.zone}
		if s.When(tc.at) != tc.when || s.Day(tc.at) != tc.day {
			t.Errorf("%q: %q and %q, want %q and %q", tc.zone, s.When(tc.at), s.Day(tc.at), tc.when, tc.day)
		}
	}
}

// Every signed-in page writes its times in the zone the reader chose and says
// so; operators' pages stay in UTC.
func TestI61EverySignedInPageUsesTheReadersZone(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("root@example.com")
	r.plan(s.TeamID, Pro)

	at := time.Date(2026, 10, 4, 20, 30, 0, 0, time.UTC) // 5 Oct 02:00 IST
	r.clk.t = at

	if _, err := r.repo.CreateAPIKey(r.ctx, s.TeamID, "ci", "hash", "opensi_abcde", at); err != nil {
		t.Fatal(err)
	}

	id, _ := r.repo.CreatePrivateTarget(r.ctx, store.PrivateTarget{TeamID: s.TeamID, Name: "Chat", Kind: "http"}, at)
	_ = r.repo.SavePrivateResult(r.ctx, s.TeamID, id, store.PrivateResult{At: at})
	r.alerts.channels = append(r.alerts.channels, store.AlertChannel{ID: 90, TeamID: s.TeamID, Kind: ChannelEmail, Target: "root@example.com",
		LastStatus: store.DeliverySent, LastAt: at})
	_ = r.repo.UpsertSubscription(r.ctx, store.Subscription{TeamID: s.TeamID, Provider: Dodo, ExternalID: "x", Status: "active", CurrentPeriodEnd: at})
	r.seed(s.TeamID, s.UserID, 1, ActKeyCreate)
	r.audit.rows[len(r.audit.rows)-1].At = at

	pages := []string{"/app/keys", "/app/checks", "/app/channels", "/app/billing", "/app/settings?tab=activity"}

	utc := r.pages(cookie, append(pages, "/app/settings")...)
	utc += "\n" + strings.Join(strings.Fields(tagsRe.ReplaceAllString(utc, " ")), " ") // and its words alone

	for _, want := range []string{"4 Oct 2026", "Delivered 4 Oct 20:30 UTC", ">4 Oct 20:30 UTC<", "Times are UTC.", `<option value="UTC" selected>`} {
		if !strings.Contains(utc, want) {
			t.Errorf("in UTC the pages lack %q", want)
		}
	}

	out, err := r.post(r.h.TimeZoneSet, cookie, "/app/settings/time-zone", url.Values{"zone": {"Asia/Calcutta"}}, "")
	if err != nil || location(t, out) != "/app/settings?msg=zone_saved" {
		t.Fatalf("saving a zone: %v, %v", out, err)
	}

	for _, path := range pages {
		page := r.pages(cookie, path)

		if !strings.Contains(page, "5 Oct") || strings.Contains(page, "4 Oct") || strings.Contains(page, "UTC") {
			t.Errorf("%s is not in the reader's zone", path)
		}
	}

	if page := r.pages(cookie, "/app/settings?tab=activity"); !strings.Contains(page, "Times are in your time zone, Asia/Kolkata.") {
		t.Error("the activity page does not say which zone it is in")
	}

	settings := r.pages(cookie, "/app/settings")
	for _, want := range []string{`<option value="Asia/Kolkata" data-also="Asia/Calcutta" selected>`, "always give times in UTC", `<dt>Time zone</dt><dd>Asia/Kolkata</dd>`} {
		if !strings.Contains(settings, want) {
			t.Errorf("the profile lacks %q", want)
		}
	}

	out, err = r.get(r.h.AdminAudit, cookie, nil)
	if err != nil || !strings.Contains(html(t, out), "4 Oct 2026, 20:30:00 UTC") {
		t.Errorf("the operators' page is not in UTC: %v", err)
	}

	// A zone that is not on the list changes nothing.
	if _, err := r.post(r.h.TimeZoneSet, cookie, "/app/settings/time-zone", url.Values{"zone": {"Mars/Olympus"}}, ""); statusOf(err) != http.StatusBadRequest {
		t.Fatalf("an unknown zone: %v", err)
	}

	if now, _ := r.h.Auth.Lookup(context.Background(), cookie); now.TimeZone != "Asia/Kolkata" {
		t.Fatalf("the zone is %q after a refusal", now.TimeZone)
	}
}

// The image has no zone files: the program carries its own.
func TestI61TheProgramCarriesTheZones(t *testing.T) {
	src, err := os.ReadFile("../../cmd/opensi/main.go")
	if err != nil || !strings.Contains(string(src), `_ "time/tzdata"`) {
		t.Fatalf("cmd/opensi does not import time/tzdata: %v", err)
	}
}
