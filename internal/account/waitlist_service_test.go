package account

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// soonWith is an instance with nothing connected that knows two services.
func soonWith(d *Deps) {
	nothing(d)

	d.Services = func(slug string) (uint32, string, bool) {
		switch slug {
		case "openai":
			return 7, "OpenAI", true
		case "anthropic":
			return 8, "Anthropic", true
		}

		return 0, "", false
	}
}

// joinAbout posts an alerts form that names a service.
func (r *launchRig) joinAbout(email, service string, htmx bool) (any, *httpx.Exchange, error) {
	ex := exchange("", url.Values{"email": {email}, "feature": {FeatureAlerts}, "source": {"/status/" + service}, "service": {service}})
	ex.Header.Set("Origin", "https://health.example")
	ex.IP = "203.0.113.9"

	if htmx {
		ex.Header.Set("HX-Request", "true")
	}

	out, err := r.req(r.h.WaitlistJoin, ex, "")

	return out, ex, err
}

// "Alert me about OpenAI" keeps which service: the row holds its slug. A
// slug the catalog does not know is stored as none and is no error, and a
// second join by the same address for another service leaves the first row.
func TestWaitlistJoinKeepsTheService(t *testing.T) {
	r := newLaunchRig(t, soonWith)

	out, _, err := r.joinAbout("ada@example.com", "openai", true)
	if err != nil || !strings.Contains(bodyOf(out), "You are on the list for OpenAI alerts.") {
		t.Fatalf("join about a service: %v, %v", bodyOf(out), err)
	}

	rows := r.repo.waitlist()
	if len(rows) != 1 || rows[0].Service != "openai" || rows[0].Feature != FeatureAlerts || rows[0].Source != "/status/{id}" {
		t.Fatalf("rows = %+v; want one about openai, from /status/{id}", rows)
	}

	// The answer names the service this form asked about. It is the answer
	// a new address gets for that service, so it says nothing about the row.
	again, _, err := r.joinAbout("ada@example.com", "anthropic", true)
	if err != nil || !strings.Contains(bodyOf(again), "You are on the list for Anthropic alerts.") {
		t.Fatalf("a second service: %v, %v", bodyOf(again), err)
	}

	if rows = r.repo.waitlist(); len(rows) != 1 || rows[0].Service != "openai" {
		t.Fatalf("rows after a second service = %+v; want the first row as it was", rows)
	}

	fresh, _, err := r.joinAbout("new@example.com", "anthropic", true)
	if err != nil || bodyOf(fresh) != bodyOf(again) {
		t.Fatalf("a known address is answered %q and a new one %q; want one answer", bodyOf(again), bodyOf(fresh))
	}

	if rows = r.repo.waitlist(); len(rows) != 2 {
		t.Fatalf("rows = %+v; want the new address stored", rows)
	}

	for _, unknown := range []string{"nope", `"><script>`, strings.Repeat("a", 80), ""} {
		out, _, err := r.joinAbout("bob"+string(rune('a'+len(r.repo.waitlist())))+"@example.com", unknown, false)
		if err != nil || bodyOf(out) != "redirect /waitlist?joined=alerts" {
			t.Fatalf("service %q: %v, %v; want the thanks page", unknown, bodyOf(out), err)
		}

		rows = r.repo.waitlist()
		if got := rows[len(rows)-1].Service; got != "" {
			t.Errorf("service %q was stored as %q, want none", unknown, got)
		}
	}

	// A feature that is not about a service takes none from the form.
	ex := exchange("", url.Values{"email": {"cy@example.com"}, "feature": {FeatureSignin}, "source": {"/signin"}, "service": {"openai"}})
	ex.Header.Set("Origin", "https://health.example")

	if _, err := r.req(r.h.WaitlistJoin, ex, ""); err != nil {
		t.Fatal(err)
	}

	rows = r.repo.waitlist()
	if last := rows[len(rows)-1]; last.Feature != FeatureSignin || last.Service != "" {
		t.Errorf("a sign-in row holds the service %q", last.Service)
	}
}

// The waitlist page reached from a service's page names the service, says
// that alerts are coming soon, and its form carries the service on.
func TestWaitlistPageNamesTheService(t *testing.T) {
	r := newLaunchRig(t, soonWith)

	get := func(q url.Values) string {
		ex := exchange("", nil)
		ex.Query = q

		out, err := r.req(r.h.WaitlistPage, ex, "")
		if err != nil {
			t.Fatalf("%v: %v", q, err)
		}

		return html(t, out)
	}

	page := get(url.Values{"feature": {FeatureAlerts}, "service": {"openai"}})

	for _, want := range []string{
		">Get an email the next time OpenAI goes down<", "Alerts are coming soon.",
		`<input type="hidden" name="feature" value="alerts">`, `<input type="hidden" name="service" value="openai">`,
		`id="waitlist-alerts-openai"`, `id="waitlist-alerts-openai-answer"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page about OpenAI lacks %q", want)
		}
	}

	f, _ := FeatureOf(FeatureAlerts)

	// No service, one the catalog does not know, or another feature: the
	// feature's own page, with no service in the form.
	for name, q := range map[string]url.Values{
		"no service":      {"feature": {FeatureAlerts}},
		"unknown service": {"feature": {FeatureAlerts}, "service": {`x"><b>`}},
		"another feature": {"feature": {FeatureSignin}, "service": {"openai"}},
	} {
		page := get(q)
		soon := f.Soon

		if q.Get("feature") == FeatureSignin {
			g, _ := FeatureOf(FeatureSignin)
			soon = g.Soon
		}

		if !strings.Contains(page, ">"+soon+"<") || strings.Contains(page, "the next time") || strings.Contains(page, `name="service"`) || strings.Contains(page, "<b>") {
			t.Errorf("%s: the page is not the feature's own", name)
		}
	}
}

// A refused join about a service answers into that form's own slot, and the
// page a plain form gets back still names the service.
func TestWaitlistRefusalStaysWithTheServiceForm(t *testing.T) {
	r := newLaunchRig(t, soonWith)

	out, ex, err := r.joinAbout("not an address", "openai", true)
	if err != nil || !strings.Contains(bodyOf(out), `role="alert"`) {
		t.Fatalf("refusal: %v, %v", bodyOf(out), err)
	}

	if got := ex.ResponseHeader("HX-Retarget"); got != "#waitlist-alerts-openai-answer" {
		t.Errorf("the refusal goes to %q, want the service form's answer slot", got)
	}

	out, ex, _ = r.joinAbout("not an address", "nope", true)
	if got := ex.ResponseHeader("HX-Retarget"); got != "#waitlist-alerts-answer" || !strings.Contains(bodyOf(out), `role="alert"`) {
		t.Errorf("with no known service the refusal goes to %q", got)
	}

	out, _, _ = r.joinAbout("not an address", "openai", false)
	if page := bodyOf(out); !strings.Contains(page, `<input type="hidden" name="service" value="openai">`) || !strings.Contains(page, "the next time OpenAI goes down") {
		t.Errorf("the page after a refusal forgot the service")
	}

	if len(r.repo.waitlist()) != 0 {
		t.Errorf("a refused join stored a row")
	}
}

// The operators' list shows which service a row asked about.
func TestAdminWaitlistShowsTheService(t *testing.T) {
	// No mail: alerts are not live, so their list is on the page.
	r := newLaunchRig(t, func(d *Deps) { d.Services, d.Mailer = nil, nil })

	if err := r.repo.InsertWaitlist(context.Background(), "ada@example.com", FeatureAlerts, "/status/{id}", "openai", true, r.clk.now()); err != nil {
		t.Fatal(err)
	}

	admin, _ := r.signIn("root@example.com")

	out, err := adminGet(r, r.h.AdminWaitlist, admin, nil)
	if err != nil {
		t.Fatal(err)
	}

	page := html(t, out)
	if !strings.Contains(page, `<th scope="col">Service</th>`) || !strings.Contains(page, `<td data-l="Service" class="mono">openai</td>`) {
		t.Errorf("the operators' list does not show the row's service")
	}
}

// After a join about a service the answer names it, keeps the sentence about
// the one email, and offers two things that work today: the service's badge
// for a README and the incident feed. With no service it offers the feed.
// Another feature's answer is as it was.
func TestAlertsJoinAnswerNamesTheServiceAndOffersTwoLinks(t *testing.T) {
	r := newLaunchRig(t, soonWith)

	const one = "We will send one email when it is ready, and nothing else."

	out, _, err := r.joinAbout("ada@example.com", "openai", true)
	if err != nil {
		t.Fatal(err)
	}

	about := bodyOf(out)
	for _, want := range []string{
		`<p class="notice notice-ok" role="status">`, "You are on the list for OpenAI alerts. " + one,
		`<a href="/status/openai#badge">`, `<a href="/rss/incidents.xml">`,
	} {
		if !strings.Contains(about, want) {
			t.Errorf("the answer about OpenAI lacks %q: %s", want, about)
		}
	}

	if strings.Count(about, "<a ") != 2 || strings.Contains(about, "<html") {
		t.Errorf("the answer about OpenAI is not a fragment with two links: %s", about)
	}

	// No service, or one the catalog does not know: no name, the feed only.
	for name, service := range map[string]string{"none": "", "unknown": `x"><b>`} {
		out, _, err := r.joinAbout("bob-"+name+"@example.com", service, true)
		if err != nil {
			t.Fatal(err)
		}

		plain := bodyOf(out)
		if !strings.Contains(plain, "You are on the list. "+one) || strings.Count(plain, "<a ") != 1 || !strings.Contains(plain, `<a href="/rss/incidents.xml">`) ||
			strings.Contains(plain, "#badge") || strings.Contains(plain, "<b>") || strings.Contains(plain, " for ") {
			t.Errorf("service %s: the answer is %s", name, plain)
		}
	}

	// A plain form is sent to the thanks page, which says the same.
	out, _, err = r.joinAbout("cy@example.com", "openai", false)
	if err != nil || bodyOf(out) != "redirect /waitlist?joined=alerts&service=openai" {
		t.Fatalf("plain join about a service: %v, %v", bodyOf(out), err)
	}

	thanks := func(q url.Values) string {
		ex := exchange("", nil)
		ex.Query = q

		out, err := r.req(r.h.WaitlistPage, ex, "")
		if err != nil {
			t.Fatalf("%v: %v", q, err)
		}

		return html(t, out)
	}

	page := thanks(url.Values{"joined": {FeatureAlerts}, "service": {"openai"}})
	for _, want := range []string{"You are on the list for OpenAI alerts.", one, `href="/status/openai#badge"`, `href="/rss/incidents.xml"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the thanks page about OpenAI lacks %q", want)
		}
	}

	if strings.Contains(page, "<form") {
		t.Errorf("the thanks page still shows a form")
	}

	// The thanks page shows no text a visitor chose, and names a service
	// for alerts only.
	for name, q := range map[string]url.Values{
		"unknown service": {"joined": {FeatureAlerts}, "service": {`x"><b>`}},
		"another feature": {"joined": {FeatureSignin}, "service": {"openai"}},
	} {
		page := thanks(q)
		if strings.Contains(page, "<b>") || strings.Contains(page, "#badge") || strings.Contains(page, "OpenAI alerts") || !strings.Contains(page, "You are on the list") {
			t.Errorf("%s: the thanks page is not the plain one", name)
		}
	}

	// Another feature: the answer it always gave.
	out, _, err = r.join("dee@example.com", FeatureSignin, "/signin", "203.0.113.9", true)
	if err != nil || bodyOf(out) != `<p class="notice notice-ok" role="status">You are on the list. `+one+`</p>` {
		t.Errorf("the sign-in answer changed: %s, %v", bodyOf(out), err)
	}
}

// A row stored under a name that is now a named alias of a provider (an app
// that used to be a service of its own) is shown as the provider's service.
// A row whose service left the catalog keeps what was stored.
func TestAdminWaitlistShowsANamedAliasAsItsService(t *testing.T) {
	r := newLaunchRig(t, func(d *Deps) {
		d.Mailer = nil // alerts not live: their list is on the page
		d.Services = func(slug string) (uint32, string, bool) {
			if slug == "openai" || slug == "chatgpt" {
				return 7, "OpenAI", true
			}

			return 0, "", false
		}
		d.ServiceList = func() []ServiceRef { return []ServiceRef{{ID: 7, Slug: "openai", Name: "OpenAI"}} }
	})

	for email, service := range map[string]string{"ada@example.com": "chatgpt", "bob@example.com": "left-the-catalog"} {
		if err := r.repo.InsertWaitlist(context.Background(), email, FeatureAlerts, "/is-{id}-down", service, true, r.clk.now()); err != nil {
			t.Fatal(err)
		}
	}

	if slug, name := r.h.Waitlist.About(FeatureAlerts, "chatgpt"); slug != "openai" || name != "OpenAI" {
		t.Fatalf("a link that names chatgpt is about %q (%q), want openai", slug, name)
	}

	admin, _ := r.signIn("root@example.com")

	out, err := adminGet(r, r.h.AdminWaitlist, admin, nil)
	if err != nil {
		t.Fatal(err)
	}

	page := html(t, out)
	if strings.Count(page, `<td data-l="Service" class="mono">openai</td>`) != 1 || strings.Contains(page, `<td data-l="Service" class="mono">chatgpt</td>`) {
		t.Errorf("the row stored as chatgpt is not shown as openai")
	}

	if !strings.Contains(page, `<td data-l="Service" class="mono">left-the-catalog</td>`) {
		t.Errorf("the row of a service that left the catalog lost what was stored")
	}

	// Nothing is rewritten: the row holds what the visitor's form said.
	stored := map[string]bool{}
	for _, row := range r.repo.waitlist() {
		stored[row.Service] = true
	}

	if !stored["chatgpt"] || !stored["left-the-catalog"] {
		t.Errorf("the stored rows were changed: %v", stored)
	}
}
