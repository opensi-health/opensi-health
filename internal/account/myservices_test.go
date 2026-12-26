package account

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/myservices/mstest"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

// sites answers the checks of My services: 200, unless a test says not.
type sites struct{ down map[string]bool }

func (s *sites) Get(_ context.Context, address string, _ netguard.Ask) netguard.Answer {
	if s.down[address] {
		return netguard.Answer{Code: 503}
	}

	return netguard.Answer{Code: 200, Took: 120 * time.Millisecond}
}

func (*sites) Resolve(context.Context, string) netguard.Reason { return netguard.Answered }

// servicesRig is an account rig with My services on.
type servicesRig struct {
	*auditRig
	repo   *mstest.Repo
	sites  *sites
	runner *myservices.Runner
}

func newServicesRig(t *testing.T) *servicesRig {
	t.Helper()

	r := &servicesRig{auditRig: newAuditRig(t, 365), repo: mstest.New(), sites: &sites{down: map[string]bool{}}}
	r.runner = myservices.NewRunner(myservices.Options{
		Repo: r.repo, Checker: r.sites, Limits: ServiceLimits, Now: r.clk.now, Log: r.log, Own: []string{"health.example"}, Secret: "s3cret",
		TXT: func(context.Context, string) ([]string, error) { return nil, nil },
	})
	r.h.d.My = myservices.NewManager(r.runner)
	r.h.d.Public = true
	r.h.Probes.services, r.h.caps.Services = true, true
	// The runner runs when a test says so: no answer waits for it.
	r.h.firstWait = 0

	return r
}

// team signs a person in on a plan, in both stores.
func (r *servicesRig) teamOn(email, plan string) (string, *Session) {
	cookie, s := r.signIn(email)
	r.auditRig.repo.teams[s.TeamID] = teamRow(s.TeamID, plan)
	r.repo.Plans[s.TeamID] = plan

	return cookie, r.look(cookie)
}

// check runs one round of checks, a minute later.
func (r *servicesRig) check() {
	r.clk.add(time.Minute)

	ctx, stop := context.WithCancel(context.Background())
	stop()

	// A team has a few checks at a time; each run starts the next few.
	for range 5 {
		r.runner.Run(ctx)
	}
}

func serviceValues(name, address string, more ...string) url.Values {
	v := url.Values{"name": {name}, "address": {address}, "every": {"5"}, "fail_after": {"3"}, "to": {"all"}}
	for i := 0; i+1 < len(more); i += 2 {
		v.Set(more[i], more[i+1])
	}

	return v
}

func (r *servicesRig) add(cookie, name, address string, more ...string) uint64 {
	r.t.Helper()

	out, err := r.post(r.h.ServiceAdd, cookie, "/app/services", serviceValues(name, address, more...), "")
	if err != nil || !strings.HasSuffix(location(r.t, out), "?msg=service_added") {
		r.t.Fatalf("add %s: %v, %v", name, out, err)
	}

	for id, s := range r.repo.Rows {
		if s.Name == name && s.Address == address && location(r.t, out) == "/app/services/"+idText(id)+"?msg=service_added" {
			return id
		}
	}

	r.t.Fatalf("%s was not stored", name)

	return 0
}

func (r *servicesRig) show(cookie string, id uint64) (string, error) {
	r.t.Helper()

	ex := exchange(cookie, nil)
	ex.Path = "/app/services/" + idText(id)

	out, err := r.req(r.h.ServiceShow, ex, idText(id))

	return html(r.t, out), err
}

var tags = regexp.MustCompile(`<[^>]*>`)

func (r *servicesRig) must(what, body string, want ...string) {
	r.t.Helper()

	text := strings.Join(strings.Fields(tags.ReplaceAllString(body, " ")), " ")

	for _, w := range want {
		if !strings.Contains(body, w) && !strings.Contains(text, w) {
			r.t.Errorf("%s lacks %q", what, w)
		}
	}
}

// The way through: add, see it checked, open it, change it, pause, resume
// and remove it.
func TestMyServicesWalk(t *testing.T) {
	r := newServicesRig(t)
	cookie, _ := r.teamOn("ada@example.com", "free")

	empty := r.pages(cookie, "/app/services")
	r.must("the empty page", empty, "No services yet", "checked as often as every 5 minutes", "0 of 20", "100 with Pro", `href="#add-service"`,
		"Your own websites and APIs", `id="own-calls"`)

	id := r.add(cookie, "Checkout", "https://shop.example.com/health")
	r.must("the list before a check", r.pages(cookie, "/app/services"), "Checkout", ">shop<wbr>.example<wbr>.com/<wbr>health<", "Checking", "1 of 20", "At busy times a check can run late", "from one server")

	r.check()
	r.must("the list", r.pages(cookie, "/app/services"), "Answering", "1 of 1", "5 min", "ada@example.com", "0 s ago")

	page, err := r.show(cookie, id)
	if err != nil {
		t.Fatal(err)
	}

	r.must("the page of a service", page, "<h1>Checkout</h1>", "Answering", "Checks answered, last 7 days", "120 ms", "No outage in the last 7 days.",
		"Show that example.com is yours", "_opensi.example.com", "opensi-verify=", "Track it in public too", "Between two checks we can’t see it")

	if strings.Contains(page, `id="own-calls"`) {
		t.Error("the page of one service also shows the checks of model calls")
	}

	r.sites.down["https://shop.example.com/health"] = true
	r.clk.add(5 * time.Minute)

	for range 3 {
		r.check()
	}

	page, _ = r.show(cookie, id)
	r.must("the page while it fails", page, "Not answering", "so far", "503")

	edit := serviceValues("Checkout API", "https://shop.example.com/health", "every", "15", "status", "503")
	if out, err := r.post(r.h.ServiceEdit, cookie, "/app/services/"+idText(id), edit, idText(id)); err != nil ||
		location(t, out) != "/app/services/"+idText(id)+"?msg=service_saved" {
		t.Fatalf("edit: %v, %v", out, err)
	}

	r.check()

	page, _ = r.show(cookie, id)
	r.must("the page after the change", page, "<h1>Checkout API</h1>", "Answering", `value="503"`)

	for _, step := range []struct {
		h            gofr.Handler
		path, notice string
		want         string
	}{
		{r.h.serviceAct(ActServicePause, "service_paused", r.h.d.My.Pause), "/pause", "service_paused", "Paused"},
		{r.h.serviceAct(ActServiceResume, "service_resumed", r.h.d.My.Resume), "/resume", "service_resumed", "Checking"},
	} {
		if out, err := r.post(step.h, cookie, "/app/services/"+idText(id)+step.path, nil, idText(id)); err != nil ||
			location(t, out) != "/app/services/"+idText(id)+"?msg="+step.notice {
			t.Fatalf("%s: %v, %v", step.path, out, err)
		}

		page, _ = r.show(cookie, id)
		r.must("the page after "+step.path, page, step.want)
	}

	remove := r.h.asks(r.h.askService(), r.h.ServiceDelete)

	out, err := r.post(remove, cookie, "/app/services/"+idText(id)+"/delete", url.Values{"ask": {"1"}}, idText(id))
	if err != nil || len(r.repo.Rows) != 1 {
		t.Fatalf("asked: %v, %d services left", err, len(r.repo.Rows))
	}

	r.must("the question", html(t, out), "Remove the service “Checkout API”?", "Its checks, its alerts and its history go with it.")

	if out, err := r.post(remove, cookie, "/app/services/"+idText(id)+"/delete", nil, idText(id)); err != nil ||
		location(t, out) != "/app/services?msg=service_removed" || len(r.repo.Rows) != 0 {
		t.Fatalf("remove: %v, %v, %d left", out, err, len(r.repo.Rows))
	}
}

// Another team's service is "no such service" to every handler, like one that
// never was, and nothing of it is shown or changed.
func TestAnotherTeamsServiceDoesNotExist(t *testing.T) {
	r := newServicesRig(t)
	ada, _ := r.teamOn("ada@example.com", "free")
	bob, _ := r.teamOn("bob@example.com", "pro")
	id := r.add(ada, "Marked name", "https://marked-host.example.com/x")

	form := serviceValues("mine now", "https://evil.example.com/")
	handlers := map[string]gofr.Handler{
		"edit": r.h.ServiceEdit, "pause": r.h.serviceAct(ActServicePause, "x", r.h.d.My.Pause), "resume": r.h.serviceAct(ActServiceResume, "x", r.h.d.My.Resume),
		"domain": r.h.ServiceProve, "public": r.h.ServicePublic, "delete": r.h.ServiceDelete,
	}

	for _, target := range []string{idText(id), "999", "0", "x"} {
		for name, h := range handlers {
			out, err := r.post(h, bob, "/app/services/"+target+"/"+name, form, target)
			if statusOf(err) != http.StatusNotFound {
				t.Errorf("%s of %s: %v, want 404", name, target, err)
			}

			if body := html(t, out); strings.Contains(body, "Marked") || strings.Contains(body, "marked-host") {
				t.Errorf("%s of %s shows the other team's service", name, target)
			}
		}
	}

	if page, err := r.show(bob, id); statusOf(err) != http.StatusNotFound || strings.Contains(page, "arked") {
		t.Errorf("the page: %v", err)
	}

	// Bulk reaches only the team's own, also when it says "all".
	for _, form := range []url.Values{{"action": {"remove"}, "confirm": {"1"}, "id": {idText(id)}}, {"action": {"pause"}, "scope": {"all"}}} {
		if _, err := r.post(r.h.ServiceBulk, bob, "/app/services/bulk", form, ""); statusOf(err) != http.StatusBadRequest {
			t.Errorf("bulk %v: %v, want 400", form, err)
		}
	}

	if s := r.repo.Rows[id]; s == nil || s.Name != "Marked name" || !s.PausedAt.IsZero() {
		t.Fatalf("the service changed: %+v", s)
	}

	if body := r.pages(bob, "/app/services", "/app", "/app/alerts", "/app/channels", "/app/keys", "/app/billing", "/app/settings", "/app/settings?tab=activity"); strings.Contains(body, "arked") {
		t.Error("bob's pages hold ada's service")
	}
}

// Every route wants a signed-in session, and every POST its token.
func TestMyServicesNeedSessionAndToken(t *testing.T) {
	r := newServicesRig(t)
	cookie, _ := r.teamOn("ada@example.com", "free")
	id := r.add(cookie, "Checkout", "https://shop.example.com/")

	posts := map[string]gofr.Handler{
		"add": r.h.ServiceAdd, "find": r.h.ServiceFind, "bulk": r.h.ServiceBulk, "edit": r.h.ServiceEdit, "delete": r.h.ServiceDelete, "domain": r.h.ServiceProve,
		"public": r.h.ServicePublic, "pause": r.h.serviceAct(ActServicePause, "x", r.h.d.My.Pause),
	}

	for name, h := range posts {
		if out, err := r.req(h, exchange("", serviceValues("x", "https://x.example.com/")), idText(id)); err != nil || location(t, out) != "/signin" {
			t.Errorf("%s signed out: %v, %v", name, out, err)
		}

		form := serviceValues("x", "https://x.example.com/")
		form.Set("csrf", "wrong")

		if _, err := r.post(h, cookie, "/app/services", form, idText(id)); statusOf(err) != http.StatusForbidden {
			t.Errorf("%s with a wrong token: %v, want 403", name, err)
		}
	}

	if out, err := r.req(r.h.ServiceShow, exchange("", nil), idText(id)); err != nil || location(t, out) != "/signin" {
		t.Errorf("the page signed out: %v, %v", out, err)
	}

	if len(r.repo.Rows) != 1 {
		t.Fatal("a refused request changed the services")
	}
}

// A refused form comes back open, as it was filled in, with what is wrong,
// and nothing is stored.
func TestServiceFormRefusals(t *testing.T) {
	r := newServicesRig(t)
	cookie, _ := r.teamOn("ada@example.com", "free")

	for want, form := range map[string]url.Values{
		"Type the address":                     serviceValues(" ", " "),
		"at the fastest":                       serviceValues("Shop", "https://a.example.com/", "every", "1"),
		"must be a number from 200 to 599":     serviceValues("Shop", "https://a.example.com/", "status", "abc"),
		"Alerts can start after 2 to 5":        serviceValues("Shop", "https://a.example.com/", "fail_after", "9"),
		"Pick at least one channel":            serviceValues("Shop", "https://a.example.com/", "to", "picked"),
		"“?”":                                  serviceValues("Shop", "https://a.example.com/?token=1"),
		"https":                                serviceValues("Shop", "http://a.example.com/"),
		`id="add-service-error" role="alert"`:  serviceValues("Shop", "https://health.example/"),
		`role="alert" tabindex="-1" autofocus`: serviceValues("Shop", "https://user:pw@a.example.com/"),
	} {
		out, err := r.post(r.h.ServiceAdd, cookie, "/app/services", form, "")
		if code := statusOf(err); code != http.StatusBadRequest && code != http.StatusForbidden {
			t.Errorf("%q: %v, want 400 or 403", want, err)

			continue
		}

		body := html(t, out)
		r.must("the refused form", body, want, `<div class="panel open" id="add-service"`, `value="`+strings.TrimSpace(form.Get("name"))+`"`)

		if strings.Contains(body, `id="error"`) {
			t.Errorf("%q: the page behind the form says it a second time", want)
		}
	}

	if len(r.repo.Rows) != 0 {
		t.Fatalf("%d services stored by refused forms", len(r.repo.Rows))
	}

	// The plan's count is the last word, also for a form posted anyway.
	for i := range LimitsFor(Free).Services {
		r.add(cookie, fmt.Sprintf("s%d", i), fmt.Sprintf("https://s%d.example.com/", i))
	}

	if _, err := r.post(r.h.ServiceAdd, cookie, "/app/services", serviceValues("one more", "https://more.example.com/"), ""); statusOf(err) != http.StatusForbidden {
		t.Fatalf("one service more than Free has: %v", err)
	}

	full := r.pages(cookie, "/app/services")
	r.must("the full page", full, "20 of 20", "Remove one to add another.")

	if strings.Contains(full, `href="#add-service"`) {
		t.Error("a full plan still offers to add one")
	}
}

// Search, filter and pages are posted: what was searched for is in no
// address and in no link.
func TestServicesAreFoundWithoutAnAddress(t *testing.T) {
	r := newServicesRig(t)
	cookie, _ := r.teamOn("ada@example.com", "pro")

	for i := range 12 {
		r.add(cookie, fmt.Sprintf("Service %02d", i), fmt.Sprintf("https://s%02d.example.com/", i))
	}

	r.sites.down["https://s11.example.com/"] = true
	for range 4 {
		r.check()
	}

	first := r.pages(cookie, "/app/services")
	r.must("page one", first, "1 to 10 of 12", `name="page" value="2">Next`)

	// What does not answer comes first.
	if a, b := strings.Index(first, "Service 11"), strings.Index(first, "Service 00"); a < 0 || a > b {
		t.Error("the one that does not answer is not first")
	}

	find := func(form url.Values) string {
		out, err := r.post(r.h.ServiceFind, cookie, "/app/services/find", form, "")
		if err != nil {
			t.Fatal(err)
		}

		return html(t, out)
	}

	r.must("page two", find(url.Values{"page": {"2"}}), "11 to 12 of 12", "Previous")
	r.must("a page past the last", find(url.Values{"page": {"99"}}), "11 to 12 of 12")

	hit := find(url.Values{"q": {"S07.example"}})
	r.must("a search", hit, "Service 07", "1 to 1 of 1", `value="S07.example"`)

	if strings.Contains(hit, "Service 03") {
		t.Error("the search shows what does not match")
	}

	r.must("a filter", find(url.Values{"state": {"down"}}), "Service 11", "1 to 1 of 1")
	r.must("no match", find(url.Values{"q": {"<script>"}}), "No service matches.", "&lt;script&gt;")

	for _, m := range regexp.MustCompile(`(?:href|action)="([^"]*)"`).FindAllStringSubmatch(hit, -1) {
		if strings.Contains(strings.ToLower(m[1]), "s07") || strings.Contains(m[1], "q=") {
			t.Errorf("an address on the page holds the search: %s", m[1])
		}
	}
}

// Bulk: the ones ticked, or with scope=all every one that matches; removing
// and setting channels ask first.
func TestServicesBulk(t *testing.T) {
	r := newServicesRig(t)
	cookie, s := r.teamOn("ada@example.com", "pro")
	r.alerts.channels = []store.AlertChannel{{ID: 71, TeamID: s.TeamID, Kind: ChannelEmail, Target: "ada@example.com", Enabled: true}, {ID: 72, TeamID: s.TeamID + 1, Kind: ChannelEmail, Target: "bob@example.com", Enabled: true}}

	ids := make([]uint64, 4)
	for i := range ids {
		ids[i] = r.add(cookie, fmt.Sprintf("s%d", i), fmt.Sprintf("https://s%d.example.com/", i))
	}

	bulk := func(form url.Values) (any, error) {
		return r.post(r.h.ServiceBulk, cookie, "/app/services/bulk", form, "")
	}
	paused := func() (n int) {
		for _, v := range r.repo.Rows {
			if !v.PausedAt.IsZero() {
				n++
			}
		}

		return n
	}

	if out, err := bulk(url.Values{"action": {"pause"}, "id": {idText(ids[0]), idText(ids[1])}}); err != nil || location(t, out) != "/app/services?msg=services_paused" || paused() != 2 {
		t.Fatalf("pause two: %v, %v, %d paused", out, err, paused())
	}

	if _, err := bulk(url.Values{"action": {"resume"}, "scope": {"all"}, "state": {"paused"}}); err != nil || paused() != 0 {
		t.Fatalf("resume all that match: %v, %d paused", err, paused())
	}

	for _, form := range []url.Values{{"action": {"pause"}}, {"action": {"launch"}, "id": {idText(ids[0])}}} {
		if _, err := bulk(form); statusOf(err) != http.StatusBadRequest {
			t.Errorf("%v: %v, want 400", form, err)
		}
	}

	if _, err := bulk(url.Values{"action": {"keep"}, "scope": {"all"}}); err != nil || paused() != 0 {
		t.Errorf("Enter on a checkbox did something: %v", err)
	}

	out, err := bulk(url.Values{"action": {"channels"}, "id": {idText(ids[2])}})
	if err != nil {
		t.Fatal(err)
	}

	r.must("the channel question", html(t, out), "Where should its alerts go?", "ada@example.com", `value="71"`)

	if strings.Contains(html(t, out), "bob@example.com") {
		t.Error("another team's channel is offered")
	}

	if _, err := bulk(url.Values{"action": {"channels"}, "confirm": {"1"}, "to": {"picked"}, "id": {idText(ids[2])}}); statusOf(err) != http.StatusBadRequest {
		t.Errorf("no channel picked: %v, want 400", err)
	}

	if _, err := bulk(url.Values{"action": {"channels"}, "confirm": {"1"}, "to": {"picked"}, "channel": {"71"}, "id": {idText(ids[2])}}); err != nil ||
		!slices.Equal(r.repo.Rows[ids[2]].Channels, []uint64{71}) {
		t.Fatalf("set channels: %v, %v", err, r.repo.Rows[ids[2]].Channels)
	}

	out, err = bulk(url.Values{"action": {"remove"}, "scope": {"all"}})
	if err != nil || len(r.repo.Rows) != 4 {
		t.Fatalf("remove asks first: %v, %d left", err, len(r.repo.Rows))
	}

	r.must("the question", html(t, out), "Remove 4 services?", "s0", "Their checks, alerts and history go with them.")

	if _, err := bulk(url.Values{"action": {"remove"}, "confirm": {"1"}, "id": {idText(ids[0]), idText(ids[3])}}); err != nil || len(r.repo.Rows) != 2 {
		t.Fatalf("remove two: %v, %d left", err, len(r.repo.Rows))
	}
}

// Each action on a service is in the team's activity, by its number: a name
// or an address there would outlive the service.
func TestServiceActionsAreAudited(t *testing.T) {
	r := newServicesRig(t)
	cookie, s := r.teamOn("ada@example.com", "free")
	id := r.add(cookie, "Marked name", "https://marked-host.example.com/")
	target := idText(id)

	for _, step := range []struct {
		h    gofr.Handler
		form url.Values
	}{
		{r.h.ServiceEdit, serviceValues("Marked name two", "https://marked-host.example.com/")},
		{r.h.serviceAct(ActServicePause, "service_paused", r.h.d.My.Pause), nil},
		{r.h.serviceAct(ActServiceResume, "service_resumed", r.h.d.My.Resume), nil},
		{r.h.ServiceDelete, nil},
	} {
		if _, err := r.post(step.h, cookie, "/app/services/"+target, step.form, target); err != nil {
			t.Fatal(err)
		}
	}

	var got []string

	for _, row := range r.audit.all() {
		if strings.HasPrefix(row.Action, "service.") {
			got = append(got, row.Action)

			if row.TeamID != s.TeamID || row.TargetID != target {
				t.Errorf("%s: team %d, target %q", row.Action, row.TeamID, row.TargetID)
			}
		}

		if strings.Contains(row.Detail, "arked") {
			t.Errorf("%s keeps the name or the address: %s", row.Action, row.Detail)
		}
	}

	if want := []string{ActServiceAdd, ActServiceEdit, ActServicePause, ActServiceResume, ActServiceDelete}; !slices.Equal(got, want) {
		t.Fatalf("recorded %v, want %v", got, want)
	}

	out, err := r.getAt(r.h.Dashboard, cookie, "/app/settings", settingsActivity(nil))
	if err != nil {
		t.Fatal(err)
	}

	r.must("the activity", html(t, out), "service")

	if strings.Contains(html(t, out), "arked") {
		t.Error("the activity shows the name or the address")
	}
}

// Make public carries the host alone, in a cookie, to the public form; and a
// host brought back fills this one in, once, if it is one.
func TestTheHostTravelsInACookie(t *testing.T) {
	r := newServicesRig(t)
	cookie, sess := r.teamOn("ada@example.com", "free")
	id := r.add(cookie, "Checkout", "https://shop.example.com/secret-path")

	ex := exchange(cookie, url.Values{"csrf": {sess.CSRF}})
	ex.Path = "/app/services/" + idText(id) + "/public"

	out, err := r.req(r.h.ServicePublic, ex, idText(id))
	if err != nil || location(t, out) != "/track" {
		t.Fatalf("%v, %v", out, err)
	}

	set := ex.ResponseCookies()
	if len(set) != 1 || set[0].Name != draftCookie || set[0].Value != "shop.example.com" || !set[0].HttpOnly || set[0].MaxAge <= 0 {
		t.Fatalf("cookies: %v", set)
	}

	for value, open := range map[string]bool{"new.example.com": true, "": false, "127.0.0.1": false, `"><script>`: false} {
		ex := exchange(cookie, nil)
		ex.Path = "/app/services"
		ex.Header.Add("Cookie", draftCookie+"="+value)

		out, err := r.req(r.h.Dashboard, ex, "")
		if err != nil {
			t.Fatal(err)
		}

		body := html(t, out)
		if strings.Contains(body, `<div class="panel open" id="add-service"`) != open {
			t.Errorf("%q: the form is open = %v", value, !open)
		}

		if open && !strings.Contains(body, `value="https://new.example.com"`) {
			t.Errorf("%q is not filled in", value)
		}
	}
}

// The old address of the checks leads to them, and to the step it names.
func TestTheOldChecksPageKeepsTheStep(t *testing.T) {
	for query, want := range map[string]string{"": "/app/services#own-calls", "19": "/app/services?setup=19#setup-19", "//x.example": "/app/services#own-calls"} {
		ex := exchange("", nil)
		ex.Query = url.Values{"setup": {query}}

		out, err := (&Handlers{}).checksMoved(&gofr.Context{Context: httpx.With(context.Background(), ex)})
		if got := location(t, out); err != nil || got != want {
			t.Errorf("%q leads to %q, %v, want %q", query, got, err, want)
		}
	}
}

// Off, nothing of it is there: the page is the one from before.
func TestMyServicesOffChangesNothing(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	cookie, _ := r.signIn("ada@example.com")

	body := r.pages(cookie, "/app/checks")
	if !strings.Contains(body, "<h1>Your own calls</h1>") || strings.Contains(body, "My services") {
		t.Error("the page of own calls is not the one from before")
	}

	if r.h.ServicesOn() || r.h.sectionOf("/app/services").Key == "services" {
		t.Error("My services is on without its manager")
	}

	for _, c := range Catalogue() {
		if got := r.h.caps.FeaturesOf(c); !slices.Equal(got, r.h.caps.CardFeatures(c.Features)) {
			t.Errorf("%s's card changed: %v", c.Plan, got)
		}
	}

	if list, on, err := r.h.ServicesJSON(context.Background(), 1, Free); list != nil || on || err != nil {
		t.Errorf("the API: %v, %v, %v", list, on, err)
	}
}

// On, the cards say what a plan includes of it, and no more than the limits
// give.
func TestCardsSayWhatMyServicesIncludes(t *testing.T) {
	r := newServicesRig(t)

	for _, c := range Catalogue() {
		got := strings.Join(r.h.caps.FeaturesOf(c), "\n")
		want := map[Plan]string{Free: "20 of your own websites and APIs, checked every 5 minutes", Pro: "100 of your own websites and APIs, checked every minute"}[c.Plan]

		if want != "" && !strings.Contains(got, want) {
			t.Errorf("%s's card lacks %q:\n%s", c.Plan, want, got)
		}

		// Email about a team's own goes out at once on every plan.
		if n := map[Plan]string{Free: "4", Pro: "20"}[c.Plan]; n != "" && !strings.Contains(got, "Email at once when one of them stops answering, up to "+n+" a day\n") {
			t.Errorf("%s's card on email:\n%s", c.Plan, got)
		}

		if c.Plan == Pro && (!strings.Contains(got, "Checks of your own calls, within those 100") || strings.Contains(got, "5 checks of your own calls")) {
			t.Errorf("Pro's card on model calls:\n%s", got)
		}
	}
}

// On, a check of a model call shares the allowance, and websites are added
// as services alone.
func TestModelCallsShareTheAllowance(t *testing.T) {
	r := newServicesRig(t)
	ctx := context.Background()

	if err := r.h.Probes.Create(ctx, 1, Pro, ProbeInput{Name: "site", Kind: "http", BaseURL: "https://api.example.com/"}); statusOf(err) != http.StatusBadRequest {
		t.Errorf("a website as a check of a call: %v, want 400", err)
	}

	if slices.Contains(r.h.Probes.Kinds(), "http") {
		t.Error("the form of own calls offers a website")
	}

	for i := range LimitsFor(Pro).Services {
		if err := r.h.Probes.Create(ctx, 1, Pro, goodProbe); err != nil {
			t.Fatalf("check %d: %v", i+1, err)
		}
	}

	if err := r.h.Probes.Create(ctx, 1, Pro, goodProbe); err == nil || !strings.Contains(err.Error(), "100 services, checks of your own calls among them") {
		t.Errorf("one past the allowance: %v", err)
	}

	if err := r.h.Probes.Create(ctx, 2, Free, goodProbe); err == nil {
		t.Error("Free added a check of a model call")
	}
}

// The API gives a team its own services and no figure that a website check
// cannot carry.
func TestServicesJSON(t *testing.T) {
	r := newServicesRig(t)
	ada, s := r.teamOn("ada@example.com", "pro")
	bob, _ := r.teamOn("bob@example.com", "pro")

	r.add(ada, "Checkout", "https://shop.example.com/")
	r.add(ada, "Docs", "https://docs.example.com/")
	r.add(bob, "Other", "https://other.example.com/")
	r.sites.down["https://docs.example.com/"] = true

	for range 8 {
		r.check()
	}

	got, on, err := r.h.ServicesJSON(context.Background(), s.TeamID, Pro)
	if err != nil || !on || len(got) != 2 {
		t.Fatalf("%+v, %v, %v", got, on, err)
	}

	up, down := got[0], got[1]
	if up.Name != "Checkout" || up.State != "answering" || up.Answered24h == 0 || up.Answered24h != up.Checks24h || up.LastCheck == nil || up.Reason != "" {
		t.Errorf("the one that answers: %+v", up)
	}

	if down.State != "not_answering" || down.Reason == "" || down.Since == nil || down.Answered24h != 0 {
		t.Errorf("the one that does not: %+v", down)
	}
}

// Every word a service's page can say is the site's: none claims uptime.
func TestMyServicesClaimNoUptime(t *testing.T) {
	b, err := os.ReadFile("../../web/templates/services_parts.html")
	if err != nil {
		t.Fatal(err)
	}

	for _, word := range []string{"uptime", "Operational", "is up", "is down", "AI "} {
		if strings.Contains(string(b), word) {
			t.Errorf("the templates of My services say %q", word)
		}
	}
}
