package account

import (
	stdhtml "html"
	"net/url"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/status"
)

// add posts the Add alert form.
func (r *listRig) add(form url.Values) (string, error) {
	r.t.Helper()

	form.Set("csrf", r.s.CSRF)

	ex := exchange(r.cookie, form)
	ex.Path = "/app/alerts"

	out, err := r.req(r.h.AlertAdd, ex, "")
	if err != nil && out != nil {
		return html(r.t, out), err
	}

	return "", err
}

// A service nothing gives a status is not offered, and is refused if posted.
// An alert it already has can still be removed.
func TestI59AServiceWithNoStatusSourceCannotBeAlertedOn(t *testing.T) {
	r := newListRig(t, 5, Free)
	r.h.d.Unwatched = func(slug string) bool { return slug == "svc-002" }

	page := r.view("/app/alerts")
	if strings.Contains(page, `value="svc-002"`) || !strings.Contains(page, `value="svc-003"`) {
		t.Fatal("the picker offers a service with no status source, or lost another")
	}

	for _, pick := range [][]string{{"svc-002"}, {"svc-001", "svc-002"}} {
		_, err := r.add(url.Values{"service": pick})
		if statusOf(err) != 400 || !strings.Contains(err.Error(), "We have no status source for Service 002 yet") {
			t.Errorf("adding %v: %v", pick, err)
		}
	}

	if len(r.alerts.rules) != 0 {
		t.Fatalf("%d rules stored", len(r.alerts.rules))
	}

	r.watch(2)

	_, err := r.post(r.h.AlertDelete, r.cookie, "/app/alerts/2/delete", nil, "2")
	if err != nil || len(r.alerts.rules) != 1 {
		t.Fatalf("removing its alert: %v, %d rules left", err, len(r.alerts.rules))
	}
}

// Free email is a daily digest, and the header, the empty state and the
// picker all say so. A plan with instant email says nothing of a digest.
func TestI51FreeSaysThatEmailComesOnceADay(t *testing.T) {
	const note = "On Free, email alerts come as one digest a day. Slack, Discord, Google Chat and webhook alerts go out as they happen."

	r := newListRig(t, 5, Free)
	page := stdhtml.UnescapeString(r.view("/app/alerts"))

	for where, part := range map[string]string{
		"header":      between(page, `<h1>Alerts</h1>`, `</div>`),
		"empty state": between(page, `<h3>No alerts yet</h3>`, `class="acts"`),
		"picker":      between(page, `id="alert-form"`, `</form>`),
	} {
		if !strings.Contains(part, "one digest a day") {
			t.Errorf("the %s does not say that email comes once a day: %q", where, part)
		}
	}

	if !strings.Contains(page, note) {
		t.Error("the note is not on the page")
	}

	pro := newListRig(t, 5, Pro)
	if strings.Contains(pro.view("/app/alerts"), "digest a day") {
		t.Error("a Pro page speaks of a daily digest")
	}
}

func between(s, from, to string) string {
	_, s, _ = strings.Cut(s, from)
	s, _, _ = strings.Cut(s, to)

	return s
}

// The pickers and the table's search find a service by any name the home
// search knows it by.
func TestI57SearchKnowsOtherNames(t *testing.T) {
	r := newListRig(t, 3, Pro)
	r.refs[1].Aliases = []string{"ChatGPT", "chat-openai"}

	if page := r.view("/app/alerts"); !strings.Contains(page, `data-name="service 002|chatgpt|chat-openai"`) {
		t.Error("the picker's option does not carry the other names")
	}

	r.watch(3)

	if got := listed(r.view("/app/alerts?q=chatgpt")); len(got) != 1 || got[0] != "Service 002" {
		t.Errorf("q=chatgpt lists %v", got)
	}
}

// A refused add comes back with the drawer open, the picks still ticked and
// the refusal inside it, with no script needed.
func TestI56ARefusedAddKeepsTheDrawerAndThePicks(t *testing.T) {
	r := newListRig(t, 6, Free)
	r.watch(2)

	page, err := r.add(url.Values{"service": {"svc-003", "svc-004"}, "serious": {"1"}})
	if statusOf(err) != 403 {
		t.Fatalf("%d, %v", statusOf(err), err)
	}

	drawer := stdhtml.UnescapeString(between(page, `id="add-alert"`, `</form>`))

	for _, want := range []string{
		`value="svc-003" checked`, `value="svc-004" checked`, `name="serious" value="1" checked`,
		"The Free plan includes alerts for 3 services. You can add 1 more service.",
		`href="/app/alerts">Cancel</a>`,
	} {
		if !strings.Contains(drawer, want) {
			t.Errorf("the drawer lacks %s", want)
		}
	}

	if !strings.Contains(page, `<div class="panel open" id="add-alert"`) {
		t.Error("the drawer is not open")
	}

	if strings.Count(page, `role="alert"`) != 1 {
		t.Error("the refusal is not said exactly once")
	}

	if strings.Contains(r.view("/app/alerts"), `panel open" id="add-alert"`) {
		t.Error("the drawer is open without a refusal")
	}
}

func TestI56TheRefusalCountsWhatStillFits(t *testing.T) {
	for _, tc := range []struct {
		covered, adding int
		want            string
	}{
		{2, 2, "You can add 1 more service."},
		{1, 3, "You can add 2 more services."},
		{3, 2, "Upgrade to Pro"},
	} {
		err := CanAddAlerts(Free, tc.covered, tc.adding)
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "0 more") {
			t.Errorf("CanAddAlerts(%d, %d) = %v", tc.covered, tc.adding, err)
		}
	}
}

// Enter on a row's checkbox submits the form's first button. It must be one
// that changes nothing: a browser skips a disabled one for the next.
func TestI53EnterInTheBulkFormChangesNothing(t *testing.T) {
	r := newListRig(t, 3, Pro)
	r.watch(3)

	form := between(r.view("/app/alerts"), `id="bulk-form"`, `</form>`)
	_, after, _ := strings.Cut(form, "<button")
	first, _, _ := strings.Cut(after, ">")

	if !strings.Contains(first, `value="keep"`) || strings.Contains(first, "disabled") {
		t.Fatalf("the first button of the bulk form is <button%s>", first)
	}

	out, err := r.bulk("q=service", url.Values{"action": {"keep"}, "id": {"1", "2"}, "min_severity": {"major-outage"}})
	if err != nil || location(t, out) != "/app/alerts?q=service" {
		t.Fatalf("keep: %v", err)
	}

	if len(r.alerts.rules) != 3 {
		t.Fatalf("%d rules left", len(r.alerts.rules))
	}

	for _, rule := range r.alerts.rules {
		if rule.MinSeverity != uint8(status.Degraded) {
			t.Fatalf("rule %d now alerts from %d", rule.ID, rule.MinSeverity)
		}
	}
}
