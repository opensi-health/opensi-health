package account

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/store"
	rule "github.com/opensi-health/opensi-health/internal/wording"
)

// The site's wording rule, for everything this package writes for a person:
// "Super Intelligence" in full, never "AI", "artificial intelligence" or "SI".
// (OpenAI is a provider's name and a single word; it is not matched.)

// clean fails for every slip in a text a person reads.
func clean(t *testing.T, what, text string) {
	t.Helper()

	if strings.TrimSpace(text) == "" {
		t.Errorf("%s: nothing to read", what)
	}

	for _, s := range rule.Slips(text) {
		t.Errorf("%s: %q", what, s)
	}
}

var tagsRe = regexp.MustCompile(`<[^>]*>`)

// Every email: subject and body. Sign-in, the invitation in both wordings,
// the newsletter confirmation, the waitlist notice of each feature, and the
// weekly email.
func TestNoEmailSaysAIOrSI(t *testing.T) {
	ctx := context.Background()
	n := 0

	read := func(what string, m Message) {
		t.Helper()

		n++

		clean(t, what+" subject", m.Subject)
		clean(t, what+" body", m.Text)
	}

	r := newTeamsRig(t)

	if err := r.h.Auth.RequestMagicLink(ctx, "ada@example.com", "203.0.113.9"); err != nil {
		t.Fatal(err)
	}

	read("sign-in", r.mail.last())

	_, ada := r.signIn("ada@example.com")
	r.plan(ada.TeamID, Team)
	r.signIn("carol@example.com")
	r.invite(ada, "carol@example.com")
	read("invitation to an existing customer", r.mail.last())
	r.invite(ada, "bob@example.com")
	read("invitation to a new address", r.mail.last())

	if err := r.h.Newsletter.Subscribe(ctx, "dan@example.com", "203.0.113.9"); err != nil {
		t.Fatal(err)
	}

	confirm := r.mail.last()
	read("newsletter confirmation", confirm)

	if want := "Confirm that you want the weekly email about Super Intelligence service reliability:\n\n"; !strings.HasPrefix(confirm.Text, want) {
		t.Errorf("the confirmation starts %q, want %q", confirm.Text, want)
	}

	read("alert address confirmation", alertEmailMail("ada@example.org", "a***@example.com", "https://health.example/alert-email?token=x"))
	read("account deleted", accountDeletedMail("ada@example.com", "https://health.example"))

	for _, f := range features {
		before := len(r.mail.sent)

		if err := r.h.Waitlist.notice(ctx, store.WaitlistRow{Email: "eve@example.com", Feature: f.Key}); err != nil {
			t.Fatalf("%s: %v", f.Key, err)
		}

		if len(r.mail.sent) != before+1 {
			t.Fatalf("%s: the notice sent %d mails, want 1", f.Key, len(r.mail.sent)-before)
		}

		read("waitlist notice, "+f.Key, r.mail.last())
		clean(t, "coming-soon heading, "+f.Key, f.Soon)
		clean(t, "coming-soon lead, "+f.Key, f.Lead)
		clean(t, "feature name, "+f.Key, f.Name)
	}

	subject, body := DigestText(weekFacts(monday.AddDate(0, 0, -7), monday, false), "https://health.example")
	read("weekly email", Message{Subject: subject, Text: body + footer("https://health.example/newsletter/unsubscribe?token=x")})

	if n != 7+len(features) {
		t.Fatalf("%d emails read, want %d", n, 7+len(features))
	}
}

// Plan cards, the lines under them, and every refusal a plan can give.
func TestNoPlanLineOrRefusalSaysAIOrSI(t *testing.T) {
	n := 0

	for _, c := range append(Catalogue(), append(Upgrades(Free), Upgrades(Pro)...)...) {
		clean(t, "plan card "+c.Name, strings.Join(append([]string{c.Name, c.PriceUSD + c.PriceINR + " " + c.Period}, c.Features...), "\n"))

		n++
	}

	old := limits[Free]
	limits[Free] = Limits{MaxAlertServices: 1, PrivateProbes: 1, Seats: 1}

	t.Cleanup(func() { limits[Free] = old })

	for _, p := range []Plan{Free, Pro, Team, Enterprise} {
		l := LimitsFor(p)

		for what, err := range map[string]error{
			"alerts": CanAddAlert(p, l.MaxAlertServices), "probes": CanAddPrivateProbe(p, l.PrivateProbes), "seats": CanAddSeat(p, l.Seats),
			"slack": CanUseChannel(p, ChannelSlack), "webhook": CanUseChannel(p, ChannelWebhook), "unknown channel": CanUseChannel(p, "pager"),
			"drift": CanUseDriftAlerts(p), "api key": CanCreateAPIKey(p),
		} {
			if err != nil {
				clean(t, string(p)+" refusal: "+what, err.Error())

				n++
			}
		}
	}

	if n < 12 {
		t.Fatalf("only %d cards and refusals were read", n)
	}
}

// The notices a redirect puts on the dashboard and the sentences of the
// activity log, for every action, outcome and reason there is.
func TestNoNoticeOrActivityLineSaysAIOrSI(t *testing.T) {
	for code, text := range notices {
		clean(t, "notice "+code, text)
	}

	n := 0

	for _, action := range []string{
		ActSignin, ActSigninRefused, ActSignout, ActTeamSwitch, ActKeyCreate, ActKeyRevoke, ActProbeAdd, ActProbeDelete, ActAlertAdd,
		ActAlertDelete, ActChannelAdd, ActChannelDelete, ActInvite, ActPlanChanged, ActSeatLost, ActConfigReload, ActCauseHidden, ActCSRFRefused,
		ActAlertEmail, ActAccountDeleted, ActIssuesClosed, ActIssuesOpened, ActIssuesRemoved, ActIssuesAnswer, ActWrote, ActWroteAgain, ActWroteHalt, ActSitesKept, ActSitesRemoved, ActOwnerProved, ActOwnerAsked, ActOwnerDropped, ActOwnerAnswered, "unknown.action",
	} {
		for _, outcome := range []string{OutcomeOK, OutcomeRefused, OutcomeError} {
			for _, reason := range []string{
				"", ReasonPlanLimit, ReasonForbidden, ReasonNotFound, ReasonRateLimit, ReasonCSRF, ReasonNotMember, ReasonSeat,
				ReasonLinkInvalid, ReasonCrossSite, ReasonGoogle,
			} {
				for _, d := range []Detail{{Reason: reason}, {Reason: reason, Name: "OpenAI, status", Method: "google", From: "free", To: "pro", Plan: "pro", Provider: "stripe"}} {
					clean(t, "activity "+action+" "+outcome+" "+reason, describe(store.AuditRow{Action: action, Outcome: outcome, Detail: d.encode()}))

					n++
				}
			}
		}
	}

	if n < 1000 {
		t.Fatalf("only %d sentences were read", n)
	}
}

// The pages of the signed-in app and of the operators, and every coming-soon
// page: the text, and the alt, aria-label, title and placeholder attributes.
func TestNoAccountPageSaysAIOrSI(t *testing.T) {
	n := 0

	read := func(what string, out any, err error) {
		t.Helper()

		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}

		page := html(t, out)
		if !strings.Contains(page, "<") {
			t.Fatalf("%s: not a page: %.80q", what, page)
		}

		n++

		// Tags go, their attributes stay: the whole page is read.
		clean(t, what, tagsRe.ReplaceAllStringFunc(page, func(tag string) string { return " " + strings.Trim(tag, "<>") + " " }))
	}

	get := func(r *launchRig, what string, h func() (any, error)) {
		t.Helper()

		out, err := h()
		read(what, out, err)
	}

	on := newLaunchRig(t, func(d *Deps) { d.Digest = weekFacts })
	off := newLaunchRig(t, nothing)

	for name, r := range map[string]*launchRig{"live": on, "coming soon": off} {
		for _, f := range features {
			ex := exchange("", nil)
			ex.Query = url.Values{"feature": {f.Key}}

			out, err := r.req(r.h.WaitlistPage, ex, "")
			if _, isPage := out.(response.File); err == nil && !isPage {
				continue // a live feature sends the visitor to the feature itself
			}

			read(name+" /waitlist?feature="+f.Key, out, err)
		}

		get(r, name+" /signin", func() (any, error) { return r.req(r.h.SigninPage, exchange("", nil), "") })
	}

	for _, p := range []Plan{Free, Pro, Team, Enterprise} {
		cookie, s := on.signIn(string(p) + "@example.com")
		on.repo.teams[s.TeamID] = teamRow(s.TeamID, string(p))

		for code := range notices {
			ex := exchange(cookie, nil)
			ex.Query = url.Values{"notice": {code}}

			get(on, string(p)+" dashboard, notice "+code, func() (any, error) { return on.req(on.h.Dashboard, ex, "") })
		}
	}

	for i, e := range []string{"p1@example.com", "p2@example.com"} {
		if err := on.repo.InsertWaitlist(context.Background(), e, features[i].Key, "/pricing", "", true, on.clk.now()); err != nil {
			t.Fatal(err)
		}
	}

	on.clk.t = monday.Add(2 * 3600e9)
	admin, _ := on.signIn("root@example.com")

	get(on, "/admin/waitlist", func() (any, error) { return adminGet(on, on.h.AdminWaitlist, admin, nil) })
	wr := newWriteRig(t, nil)
	wr.joins(FeaturePlanPro, "p1@example.com")

	for _, q := range []url.Values{nil, {"list": {FeaturePlanPro}}, {"issue": {wr.asked(store.Issue{About: "question", Text: "Hello", Email: "p2@example.com"})}}} {
		get(wr.launchRig, "/admin/write?"+q.Encode(), func() (any, error) { return adminGet(wr.launchRig, wr.h.AdminWrite, wr.admin, q) })
	}

	get(on, "/admin/digest", func() (any, error) { return adminGet(on, on.h.AdminDigest, admin, nil) })

	ar := newAuditRig(t, 365)
	_, ada := ar.signIn("ada@example.com")
	root, _ := ar.signIn("root@example.com")

	for _, action := range []string{ActKeyCreate, ActSignin, ActAlertAdd, ActInvite, ActPlanChanged} {
		ar.seed(ada.TeamID, ada.UserID, 1, action)
	}

	out, err := ar.get(ar.h.AdminAudit, root, nil)
	read("/admin/audit", out, err)

	if n < 50 {
		t.Fatalf("only %d pages were read", n)
	}
}
