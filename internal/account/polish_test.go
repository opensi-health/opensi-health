package account

import (
	"net/url"
	"regexp"
	"strings"
	"testing"

	stdhtml "html"
)

// A refused channel keeps the drawer open with what was typed, but for the
// secret.
func TestARefusedChannelKeepsWhatWasTyped(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, _ := r.signIn("ada@example.com")

	out, err := r.post(r.h.ChannelAdd, cookie, "/app/channels", url.Values{
		"kind": {"pigeon"}, "name": {"Payments"}, "url": {"https://hooks.slack.com/services/T1/B2/xyz"},
		"secret": {"a-secret-nobody-sees-again"},
	}, "")
	if err == nil {
		t.Fatal("an unknown kind was added")
	}

	page := stdhtml.UnescapeString(html(t, out))
	if _, rest, ok := strings.Cut(page, `class="panel open" id="add-channel"`); ok {
		page = rest
	} else {
		t.Fatal("the drawer is shut after a refused add")
	}

	for _, want := range []string{`id="channel-error"`, `value="https://hooks.slack.com/services/T1/B2/xyz"`, `value="Payments"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the drawer lacks %q", want)
		}
	}

	if strings.Contains(page, "a-secret-nobody-sees-again") {
		t.Error("the secret went back into the page")
	}
}

// The key page's form, sent twice, makes one key.
func TestAReloadMakesNoSecondKey(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("ada@example.com")
	r.plan(s.TeamID, Pro)

	found := regexp.MustCompile(`name="once" value="([^"]+)"`).FindStringSubmatch(r.pages(cookie, "/app/keys"))
	if found == nil {
		t.Fatal("the form carries no one-time token")
	}

	form := url.Values{"name": {"ci"}, "once": {found[1]}}

	if _, err := r.post(r.h.KeyAdd, cookie, "/app/keys", form, ""); err != nil {
		t.Fatal(err)
	}

	out, err := r.post(r.h.KeyAdd, cookie, "/app/keys", form, "")
	if err != nil {
		t.Fatal(err)
	}

	if got := location(t, out); got != "/app/keys?msg=key_made" || len(r.repo.keys) != 1 {
		t.Errorf("the second send led to %q and there are %d keys, want one", got, len(r.repo.keys))
	}
}

// The question before a member is removed names them.
func TestRemovingAMemberNamesThem(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("ada@example.com")
	_, bob := r.signIn("bob@example.com")
	r.plan(s.TeamID, Team)

	if _, err := r.repo.AddMember(t.Context(), s.TeamID, bob.UserID, "member", r.h.d.Now()); err != nil {
		t.Fatal(err)
	}

	out, err := r.post(r.h.asks(r.h.askMember(), r.h.TeamRemove), cookie, "/app/team/remove", url.Values{"ask": {"1"}, "user": {uintString(bob.UserID)}}, "")
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(html(t, out), "Remove bob@example.com from the team?") {
		t.Error("the question does not name the member")
	}
}

// A form from an old page says once that it has expired.
func TestAnExpiredFormSaysSoOnce(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, _ := r.signIn("ada@example.com")

	out, _ := r.post(r.h.KeyAdd, cookie, "/app/keys", url.Values{"csrf": {"wrong"}}, "")
	body := html(t, out)
	if n := strings.Count(body, "That form has expired"); n != 1 {
		t.Errorf("the page says it %d times", n)
	}
}

// "Send another email" brings the form back with the address in it.
func TestSendAnotherKeepsTheAddress(t *testing.T) {
	r := newAuditRig(t, 365)

	ex := exchange("", url.Values{"email": {"ada@example.com"}, "again": {"1"}})
	ex.Path = "/signin"

	out, err := r.req(r.h.SigninPost, ex, "")
	if err != nil {
		t.Fatal(err)
	}

	if body := html(t, out); !strings.Contains(body, `id="signin-email" type="email" name="email" value="ada@example.com"`) {
		t.Error("the form lost the address")
	}
}

// A team on the Team plan sees its own plan and no trial of a lower one.
func TestATeamSeesItsOwnPlanAndNoTrial(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("ada@example.com")
	r.plan(s.TeamID, Team)

	_, plans, _ := strings.Cut(r.pages(cookie, "/app/billing"), `class="plans"`)
	plans, _, _ = strings.Cut(plans, `id="cancelling"`)

	if !strings.Contains(plans, "<h3>"+Name(Team)+"</h3><span class=\"badge\">Current plan</span>") {
		t.Error("the team's own plan has no card")
	}

	if strings.Contains(plans, Trial()) {
		t.Error("a trial of a lower plan is offered")
	}
}

// Without a script nothing offers to copy.
func TestCopyWaitsForTheScript(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("ada@example.com")
	r.plan(s.TeamID, Pro)

	out, err := r.post(r.h.KeyAdd, cookie, "/app/keys", url.Values{"name": {"ci"}}, "")
	if err != nil {
		t.Fatal(err)
	}

	for _, tag := range regexp.MustCompile(`<button[^>]*data-copy[^>]*>`).FindAllString(html(t, out), -1) {
		if !strings.Contains(tag, " data-script hidden") {
			t.Errorf("shown without a script: %s", tag)
		}
	}

	if !strings.Contains(html(t, out), "data-copy") {
		t.Fatal("the key page has no Copy button to check")
	}
}

// The filter of the sent alerts says what it finds: skipped ones too.
func TestSentFilterNamesSkippedToo(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, _ := r.signIn("ada@example.com")

	if page := r.pages(cookie, "/app/history?result=failed"); !strings.Contains(page, ">Failed or not sent</option>") {
		t.Error("the filter does not say that it holds skipped alerts")
	}
}
