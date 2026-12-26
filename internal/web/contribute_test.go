package web

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/opensi-health/opensi-health/internal/store"
)

func TestContributePageExplainsAndAsks(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	page := do(t, w.contribute, in{})
	if page.code != 200 {
		t.Fatalf("/contribute: %d", page.code)
	}

	for _, want := range []string{
		`<form method="post" action="/contribute/send"`, `name="kind"`, `value="tokens"`, `value="code"`,
		`name="email"`, `name="provider"`, `name="note"`,
		"Source-available: free to self-host for non-commercial use under the <a href=\"https://polyformproject.org/licenses/noncommercial/1.0.0/\" rel=\"noopener\">PolyForm Noncommercial 1.0.0</a> licence", "contact <a href=\"mailto:aryan@opensi.health\">aryan@opensi.health</a>", "never changes a status", "Do not put a key in this form",
		// The code is public now: the page links to its one repository and
		// says nothing about a repository yet to open.
		`href="https://github.com/opensi-health/opensi-health"`,
		`href="https://github.com/opensi-health/opensi-health/blob/main/CONTRIBUTING.md"`,
		`label%3A%22good+first+issue%22`,
	} {
		if !strings.Contains(untied(page.body), want) {
			t.Errorf("/contribute does not contain %q", want)
		}
	}

	if strings.Contains(page.body, "Thank you") {
		t.Errorf("/contribute thanks a visitor who sent nothing")
	}

	// Sponsorship is not offered.
	if strings.Contains(strings.ToLower(page.body), "sponsor") {
		t.Errorf("/contribute offers sponsorship")
	}

	// Every page says the same of the code: it is published, in one place.
	for name, body := range map[string]string{"contribute": page.body, "about": do(t, w.static_("about"), in{}).body} {
		for _, stale := range []string{"will publish the code", "when the repository opens", "will be open source", "open source", "open-source", "MIT", "aryanmehrotra"} {
			if strings.Contains(untied(body), stale) {
				t.Errorf("%s says %q", name, stale)
			}
		}

		if !strings.Contains(body, `href="https://github.com/opensi-health/opensi-health"`) {
			t.Errorf("%s does not link to the repository", name)
		}
	}

	if sent := do(t, w.contribute, in{query: map[string]string{"sent": "1"}}); !strings.Contains(sent.body, "Thank you") {
		t.Errorf("/contribute?sent=1 does not thank the visitor")
	}

	// It is reachable: the footer of every page, the home page and the sitemap.
	for name, body := range map[string]string{"home": do(t, w.home, in{}).body, "tools": do(t, w.tools, in{}).body, "about": do(t, w.static_("about"), in{}).body} {
		if !strings.Contains(body, `href="/contribute"`) {
			t.Errorf("%s does not link to /contribute", name)
		}
	}

	listed := false
	for _, p := range familyPaths(w, "/contribute") {
		listed = listed || p == "/contribute"
	}

	if !listed {
		t.Errorf("the sitemap does not list /contribute")
	}
}

func TestContributeStoresAnOfferAndNeverAKey(t *testing.T) {
	t.Parallel()

	w, now := site(t)

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}

	defer db.Close()

	w.Store = store.New(db)
	ip := 0

	post := func(kind, email, provider, note string, header map[string]string) out {
		ip++

		return do(t, w.contributeSend, in{method: "POST", header: header, ip: fmt.Sprintf("198.51.100.%d", ip),
			form: map[string]string{"kind": kind, "email": email, "provider": provider, "note": note}})
	}

	refused := []struct{ why, kind, email, provider, note string }{
		{"no kind", "", "a@b.example", "", ""},
		{"unknown kind", "bribe", "a@b.example", "", ""},
		{"sponsorship, which is not offered", "sponsor", "a@b.example", "", ""},
		{"no address", "tokens", "", "OpenAI", ""},
		{"not an address", "tokens", "not-an-address", "OpenAI", ""},
		{"address with a name", "tokens", "Ann <a@b.example>", "OpenAI", ""},
		{"provider too long", "tokens", "a@b.example", strings.Repeat("p", 121), ""},
		{"note too long", "code", "a@b.example", "", strings.Repeat("n", 1001)},
		{"a key in the note", "tokens", "a@b.example", "OpenAI", "here it is: sk-proj-abcdefghijklmnopqrstuvwx"},
		{"a key as the provider", "tokens", "a@b.example", "sk-ant-api03-abcdefghijklmnopqrstuvwx", ""},
		{"a long token in the note", "tokens", "a@b.example", "", "use " + strings.Repeat("A1b2", 12)},
	}

	for _, tc := range refused {
		res := post(tc.kind, tc.email, tc.provider, tc.note, nil)
		if res.code != 400 || res.location != "" {
			t.Errorf("%s: %d, want 400", tc.why, res.code)
		}

		if strings.Contains(res.body, "abcdefghijklmnop") || strings.Contains(res.body, "A1b2A1b2") {
			t.Errorf("%s: the answer repeats the key", tc.why)
		}
	}

	// Nothing was written for any of them: sqlmock has no expectation yet.
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}

	accepted := []struct{ kind, email, provider, note, wantEmail, wantProvider, wantNote string }{
		{"tokens", "  Ann@Example.COM ", " OpenAI ", " $50 of credit ", "ann@example.com", "OpenAI", "$50 of credit"},
		{"code", "b@c.example", "", "", "b@c.example", "", ""},
		{"code", "d@e.example", "", strings.Repeat("note ", 199) + "note.", "d@e.example", "", strings.Repeat("note ", 199) + "note."},
	}

	for _, tc := range accepted {
		mock.ExpectExec("INSERT INTO contributions").WithArgs(tc.kind, tc.wantEmail, tc.wantProvider, tc.wantNote, store.T(now)).WillReturnResult(sqlmock.NewResult(1, 1))

		if res := post(tc.kind, tc.email, tc.provider, tc.note, nil); res.location != "/contribute?sent=1" {
			t.Errorf("%s from %q: %d, redirect %q", tc.kind, tc.email, res.code, res.location)
		}
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}

	// Another site cannot fill the table through a visitor's browser.
	if res := post("code", "a@b.example", "", "", map[string]string{"Origin": "https://evil.example"}); res.code != 403 {
		t.Errorf("cross-site offer: %d, want 403", res.code)
	}

	// One visitor sends three offers an hour, and the fourth is refused.
	for i := range 4 {
		if i < 3 {
			mock.ExpectExec("INSERT INTO contributions").WillReturnResult(sqlmock.NewResult(1, 1))
		}

		res := do(t, w.contributeSend, in{method: "POST", ip: "203.0.113.9", form: map[string]string{"kind": "code", "email": "a@b.example"}})
		if want := map[bool]int{true: 303, false: 429}[i < 3]; res.code != want && !(i < 3 && res.location != "") {
			t.Errorf("offer %d from one visitor: %d, want %d", i+1, res.code, want)
		}

		if i == 3 && res.code != 429 {
			t.Errorf("the fourth offer in an hour: %d, want 429", res.code)
		}
	}

	// The database being away is our problem, said in our words.
	mock.ExpectExec("INSERT INTO contributions").WillReturnError(errors.New("Error 1146 (42S02): Table 'opensi.contributions' doesn't exist"))

	down := post("code", "a@b.example", "", "", nil)
	if down.code != 500 || down.location != "" || leaks(down.body) != "" || strings.Contains(down.body, "contributions") {
		t.Errorf("store error: %d", down.code)
	}
}

// An offer is counted against the browser's own anonymous id, so it can end
// a funnel. A problem report and a suggestion stay tied to nobody: the site
// promises that.
func TestOnlyAnOfferIsCountedForTheVisitor(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w.PostHogKey = "phc_test"

	var events []string

	w.Track = func(id, event string, props map[string]any) { events = append(events, id+"|"+event) }

	const visitor = "0199f3a2-7c1e-7d4b-9a10-5e2b8c6d4f01"

	header := map[string]string{"Cookie": `ph_phc_test_posthog=%7B%22distinct_id%22%3A%22` + visitor + `%22%7D`}

	if res := do(t, w.contributeSend, in{method: "POST", header: header, ip: "198.51.100.77", form: map[string]string{"kind": "code", "email": "a@b.example"}}); res.location != "/contribute?sent=1" {
		t.Fatalf("offer: %d", res.code)
	}

	if res := do(t, w.suggest, in{method: "POST", header: header, ip: "198.51.100.78", form: map[string]string{"name": "Acme"}}); res.location == "" {
		t.Fatalf("suggestion: %d", res.code)
	}

	if len(events) != 2 || events[0] != visitor+"|contribution_offered" || events[1] != "|service_suggested" {
		t.Errorf("events = %v, want the offer for the visitor and the suggestion for nobody", events)
	}
}

// A headless browser walking the live site, as our release walks do, sends
// no product event when it fills a form: it is not a visitor.
func TestAnAutomatedBrowserIsNotCountedForAForm(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	var events []string

	w.Track = func(id, event string, props map[string]any) { events = append(events, id+"|"+event) }

	header := map[string]string{"User-Agent": "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/143.0.0.0 Safari/537.36"}

	if res := do(t, w.contributeSend, in{method: "POST", header: header, ip: "198.51.100.80", form: map[string]string{"kind": "code", "email": "a@b.example"}}); res.location != "/contribute?sent=1" {
		t.Fatalf("offer: %d", res.code)
	}

	if res := do(t, w.suggest, in{method: "POST", header: header, ip: "198.51.100.81", form: map[string]string{"name": "Acme"}}); res.location == "" {
		t.Fatalf("suggestion: %d", res.code)
	}

	if len(events) != 0 {
		t.Errorf("a headless browser's form posts were counted: %v", events)
	}
}
