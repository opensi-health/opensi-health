package account

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/sponsor"
	"github.com/opensi-health/opensi-health/internal/store"
	rule "github.com/opensi-health/opensi-health/internal/wording"
)

const aDay = 24 * time.Hour

// From a website to the last day, with nobody of ours in between: checked,
// shown to be theirs, paid, lit, dark.
func TestASponsorAsksPaysAndItsSignGoesDark(t *testing.T) {
	r := newSponsorRig(t, DodoLive)

	page, err := r.req(r.s.Page, exchange("", nil), "")
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"Put your logo in the city", "$29", "$99", "$1,029", "and $1,000 more", "Paying never changes a status", "can be replaced", "Starts when you pay",
		"After three dark days it is over, and you get back the days that are left. When we could not check your website, you get back the dark days too."} {
		if !strings.Contains(html(t, page), want) {
			t.Errorf("the page lacks %q", want)
		}
	}

	r.web.site("acme.com", "Acme", "")

	to, err := r.sends("", "url", "Acme.com/?ref=1")
	if err != nil {
		t.Fatal(err)
	}

	o := r.repo.orders[0]
	if to != "redirect /sponsor/order?token="+o.Token || o.URL != "https://acme.com" || o.Name != "Acme" || o.Price != 9900 || o.Currency != "USD" || o.Test {
		t.Fatalf("%s: %+v", to, o)
	}

	if p := r.order(o, ""); !strings.Contains(p, "Your sign for acme.com") || !strings.Contains(p, "Code from the email") || strings.Contains(p, "/sponsor/pay") {
		t.Errorf("before the rest: %s", p)
	}

	// The one email so far is the code. Nobody of ours is asked anything.
	code := r.code()
	if len(r.mail.sent) != 1 || r.mail.sent[0].To != "admin@acme.com" || r.mail.sent[0].Subject != "Your code for acme.com" || len(r.letters()) != 0 {
		t.Errorf("mails %+v", r.mail.sent)
	}

	if strings.Contains(o.Code, code) || strings.Contains(r.order(o, ""), code) {
		t.Error("the code stands somewhere else than in the email")
	}

	if _, why := r.follows("token=" + o.Token + "&shown=slot+now"); why == "" {
		t.Error("it can be paid before it passed")
	}

	if to, err := r.rest(o, logoFile(t, 1), "code", strings.ToLower(code)); err != nil || to != "redirect /sponsor/order?token="+o.Token {
		t.Fatalf("%s, %v", to, err)
	}

	if o = r.repo.orders[0]; o.State != store.SponsorApproved || o.Proved != "email" || o.LogoID == "" {
		t.Fatalf("%+v", o)
	}

	if n := len(r.s.Signs(false)); n != 0 {
		t.Error("a sign is up before anybody paid")
	}

	o = r.pays(r.repo.orders[0])
	if up := r.s.Signs(false); len(up) != 1 || up[0].ID != 1 || !o.EndsAt.Equal(o.StartsAt.Add(30*aDay)) {
		t.Errorf("the sign after it was paid: %+v", up)
	}

	if got := r.dodo.last["product_cart"].([]any)[0].(map[string]any); got["product_id"] != "pdt_sponsor" || got["amount"] != 9900.0 {
		t.Errorf("the checkout asked for %v", got)
	}

	m := r.letters()
	if len(m) != 2 || m[0].Subject != "Your sign is lit: Acme" || !strings.Contains(m[0].Text, "the sign with the fewest days left that isn't secured") {
		t.Errorf("mails %+v", m)
	}

	// The operators hear of it, with the way to take it down.
	if m[1].To != "hello@site.example" || !strings.Contains(m[1].Text, "/admin/sponsors?do=stop&id=1") || !strings.Contains(m[1].Text, "acme[.]com") {
		t.Errorf("the operators read %+v", m[1])
	}

	r.works()

	if m := r.letters(); len(m) != 0 {
		t.Errorf("told again: %+v", m)
	}

	r.later(30*aDay - time.Second)

	if n := len(r.s.Signs(false)); n != 1 {
		t.Error("the sign is dark before its time")
	}

	r.clk.add(time.Second) // nobody has to look for it to go dark

	if n := len(r.s.Signs(false)); n != 0 {
		t.Error("the sign is up after its last day")
	}

	if p := r.order(o, ""); !strings.Contains(p, "Your sign is dark") || strings.Contains(p, "Money back") {
		t.Errorf("after the end: %s", p)
	}
}

func TestWhatASponsorCantSend(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.web.site("acme.com", "Acme", "")

	for name, c := range map[string]struct {
		kv   []string
		want string
	}{
		"a service we track":       {[]string{"url", "https://www.acme-ai.com/x"}, "We track Acme AI"},
		"a name like a service's":  {[]string{"url", "getacmeai.com"}, "has the name of Acme AI in it. A sign must not be taken for Acme AI’s. If it is yours, tell us through Talk to us, at /contact."},
		"a chat":                   {[]string{"url", "https://t.me/acme"}, "That is a chat"},
		"a short link":             {[]string{"url", "https://bit.ly/3x"}, "That is a short link"},
		"a page on another site":   {[]string{"url", "https://www.linkedin.com/company/acme"}, "a page on another website"},
		"a site that is not there": {[]string{"url", "nothing.example.org"}, "We can’t open nothing.example.org"},
		"an address without https": {[]string{"url", "http://acme.com"}, "https://"},
		"a script":                 {[]string{"url", "javascript:alert(1)"}, "https://"},
		"an address with a name":   {[]string{"url", "https://acme.com@evil.example"}, "https://"},
		"a machine's address":      {[]string{"url", "https://127.0.0.1/"}, "https://"},
		"a number for a host":      {[]string{"url", "https://acme.2130706433"}, "https://"},
		"a local name":             {[]string{"url", "https://localhost"}, "https://"},
		"a service with a dot":     {[]string{"url", "https://acme-ai.com./"}, "We track Acme AI"},
		"an address that grows":    {[]string{"url", "https://acme.com/" + strings.Repeat("^", 280)}, "https://"},
		"dots alone at the end":    {[]string{"url", "https://acme.com../"}, "https://"},
		"a port":                   {[]string{"url", "https://acme.com:8443"}, "https://"},
		"no email":                 {[]string{"email", "ann"}, "email address"},
		"a length there is not":    {[]string{"length", "year"}, "how long"},
	} {
		if _, err := r.sends("", c.kv...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}

		r.s.limits = newSponsorLimits(r.s.now)
	}

	if len(r.repo.orders) != 0 || len(r.mail.sent) != 0 {
		t.Errorf("%d orders were stored, %d emails sent", len(r.repo.orders), len(r.mail.sent))
	}

	// One address can't fill the list.
	for i := range sponsorAsksHour + 2 {
		ex := exchange("", url.Values{"url": {"acme.com"}, "email": {"admin@acme.com"}, "length": {"week"}})
		ex.Path, ex.IP = SponsorPath, "198.51.100.7"

		if _, err := r.req(r.s.Post, ex, ""); (err == nil) != (i < sponsorAsksHour) {
			t.Errorf("ask %d: %v", i+1, err)
		}
	}

	for path, do := range map[string]func(*gofr.Context) (any, error){SponsorPath: r.s.Post, SponsorOrderPath: r.s.OrderPost} {
		ex := exchange("", url.Values{})
		ex.Path = path
		ex.Header.Set("Sec-Fetch-Site", "cross-site")

		if _, err := r.req(do, ex, ""); statusOf(err) != http.StatusForbidden {
			t.Errorf("%s from another site: %v", path, err)
		}
	}
}

func TestWhatTheRestOfAnAskCantBe(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.web.site("acme.com", "Acme", "")

	if _, err := r.sends(""); err != nil {
		t.Fatal(err)
	}

	o, logo, code := r.repo.orders[0], logoFile(t, 1), r.code()

	for name, c := range map[string]struct {
		file []byte
		kv   []string
		want string
	}{
		"no logo":                 {nil, []string{"code", code}, "Pick a file"},
		"an SVG":                  {[]byte("<svg/>"), []string{"code", code}, "PNG, JPEG or WebP"},
		"a copy of ours":          {logoFile(t, 250), []string{"code", code}, "That is the logo of Acme AI"},
		"no name":                 {logo, []string{"name", " ", "code", code}, "name of your company"},
		"a name with a link":      {logo, []string{"name", "https://acme.com", "code", code}, "name of your company"},
		"a name that turns round": {logo, []string{"name", "Acme\u202egnp", "code", code}, "name of your company"},
		"a long name":             {logo, []string{"name", strings.Repeat("a", 41), "code", code}, "name of your company"},
		"somebody else's name":    {logo, []string{"name", "Globex", "code", code}, "We don’t find “Globex”"},
		"the name of a service":   {logo, []string{"name", "Acme AI", "code", code}, "can be taken for Acme AI, so a sign can’t have it. If it is yours, tell us through Talk to us, at /contact."},
		"no yes to the rules":     {logo, []string{"agree", "", "code", code}, "Tick the box"},
	} {
		if _, err := r.rest(o, c.file, c.kv...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}

	if _, err := r.rest(o, logo); err == nil || !strings.Contains(err.Error(), "Type the code") {
		t.Errorf("no proof: %v", err)
	}

	if r.repo.orders[0].State != store.SponsorAsked {
		t.Error("one of them passed")
	}

	// The logo that was right stayed, so the code is all that is missing.
	if _, err := r.rest(o, nil, "code", code); err != nil || r.repo.orders[0].State != store.SponsorApproved {
		t.Errorf("with the code: %v", err)
	}
}

// A code can't be guessed, and an old one is worth nothing.
func TestACodeHasFewTries(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.web.site("acme.com", "Acme", "")
	_, _ = r.sends("")
	o, first := r.repo.orders[0], r.code()

	for i := range sponsorCodeTries {
		if _, err := r.rest(o, logoFile(t, 1), "code", "AAAAA"+string("BCDEF"[i])); err == nil || !strings.Contains(err.Error(), "not right") {
			t.Errorf("try %d: %v", i+1, err)
		}
	}

	if _, err := r.rest(o, nil, "code", first); err == nil || !strings.Contains(err.Error(), "can’t be used any more") {
		t.Errorf("the right one after five wrong ones: %v", err)
	}

	if to, err := r.rest(o, nil, "do", "code", "email", "webmaster@acme.com"); err != nil || !strings.HasSuffix(to, "&sent=1#code") {
		t.Fatalf("%s, %v", to, err)
	}

	second := r.code()
	r.clk.add(sponsorCodeFor)

	if _, err := r.rest(o, nil, "code", second); err == nil || !strings.Contains(err.Error(), "can’t be used any more") {
		t.Errorf("after half an hour: %v", err)
	}

	// Nor does one go to an address that shows nothing.
	for _, bad := range []string{"admin@gmail.com", "ann@acme.com", "admin@acme.co", "admin@notacme.com", "admin@acme.com.evil.example"} {
		if _, err := r.rest(o, nil, "do", "code", "email", bad); err == nil || !strings.Contains(err.Error(), "or postmaster@acme.com") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

// Codes for one website, or asked for from one place, don't use up everybody's.
func TestNobodyUsesUpTheCodes(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.web.site("acme.com", "Acme", "")
	r.web.site("beta.dev", "Beta", "")

	for i := range 9 {
		if _, err := r.sends("", "email", "postmaster@acme.com"); err != nil {
			t.Fatalf("ask %d: %v", i+1, err)
		}
	}

	if n := len(r.mail.sent); n != sponsorCodesTo {
		t.Errorf("%d codes went to one website", n)
	}

	if _, err := r.sends("", "url", "beta.dev", "email", "admin@beta.dev"); err != nil || len(r.mail.sent) != sponsorCodesTo+1 {
		t.Errorf("another website got none: %v", err)
	}

	// The page of the one without a code has the line for the website.
	if p := r.order(r.repo.orders[8], ""); strings.Contains(p, "Code from the email") || !strings.Contains(p, "opensi-verify") {
		t.Error("the page asks for a code that was not sent")
	}

	r = newSponsorRig(t, DodoLive)

	for i := range sponsorCodesFrom + 1 {
		host := fmt.Sprintf("acme%c.com", 'a'+i)
		r.web.site(host, "Acme", "")

		ex := exchange("", url.Values{"url": {host}, "email": {"admin@" + host}, "length": {"week"}})
		ex.Path, ex.IP = SponsorPath, "198.51.100.7"

		if _, err := r.req(r.s.Post, ex, ""); err != nil {
			t.Errorf("ask %d: %v", i+1, err)
		}
	}

	if n := len(r.mail.sent); n != sponsorCodesFrom {
		t.Errorf("%d codes from one place", n)
	}
}

// A code whose email did not go out is not asked for.
func TestACodeThatWasNotSent(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.web.site("acme.com", "Acme", "")
	r.mail.down = &Refused{Status: 500}

	if _, err := r.sends(""); err != nil {
		t.Fatal(err)
	}

	o := r.repo.orders[0]
	if o.Code != "" || r.repo.codes != 0 || strings.Contains(r.order(o, ""), "Code from the email") {
		t.Errorf("%+v, %d counted", o, r.repo.codes)
	}

	if _, err := r.rest(o, nil, "do", "code", "email", "admin@acme.com"); err == nil || !strings.Contains(err.Error(), "did not go out") {
		t.Errorf("%v", err)
	}

	r.mail.down = nil

	if _, err := r.rest(o, nil, "do", "code", "email", "admin@acme.com"); err != nil || r.repo.orders[0].Code == "" {
		t.Errorf("once it works again: %v", err)
	}
}

// Two forms at once: the one that did not pass changes nothing of what the
// other one lights.
func TestAFormThatFailsSwapsNothing(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.web.site("evil.com", "Evil", "")
	r.web.site("victimbank.com", "Victimbank", "")

	if _, err := r.sends("", "url", "evil.com", "email", "admin@evil.com"); err != nil {
		t.Fatal(err)
	}

	o, code := r.repo.orders[0], r.code()
	r.web.pages["https://evil.com"] = netguard.Answer{Code: 302, Next: "https://victimbank.com", Host: "evil.com"}

	if _, err := r.rest(o, logoFile(t, 1), "name", "Victimbank"); err == nil || !strings.Contains(err.Error(), "leads to another website now") {
		t.Errorf("it leads elsewhere now: %v", err)
	}

	if o = r.repo.orders[0]; o.URL != "https://evil.com" {
		t.Errorf("the address is %s", o.URL)
	}

	// The logo changes between the look at the order and the yes.
	r.web.site("evil.com", "Evil", "")

	if _, err := r.rest(o, logoFile(t, 1), "name", "Evil"); err == nil {
		t.Fatal("no code, and it passed")
	}

	o = r.repo.orders[0]
	r.web.before = func() {
		r.web.before = nil
		r.repo.orders[0].LogoID = "another"
	}

	if _, err := r.rest(o, nil, "name", "Evil", "code", code); err == nil || r.repo.orders[0].State != store.SponsorAsked {
		t.Errorf("another logo than the one that was checked: %v", err)
	}
}

// One visitor has one website checked at a time.
func TestOneCheckAtATime(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.web.site("acme.com", "Acme", "")
	r.web.before = func() {
		r.web.before = nil

		if _, err := r.s.alone("203.0.113.1"); err == nil {
			t.Error("a second check runs beside the first")
		}

		if _, err := r.s.alone("203.0.113.200"); err != nil {
			t.Errorf("another visitor: %v", err)
		}
	}

	if _, err := r.sends(""); err != nil {
		t.Fatal(err)
	}

	if done, err := r.s.alone("203.0.113.1"); err != nil {
		t.Errorf("after it: %v", err)
	} else {
		done()
	}
}

// Without an address at the website, a line on it or in its DNS does.
func TestALineOnTheWebsiteProvesIt(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.web.site("acme.com", "Acme", "")

	if _, err := r.sends("", "email", "ann@gmail.com"); err != nil {
		t.Fatal(err)
	}

	o := r.repo.orders[0]
	tag := sponsor.OwnerTag("opensi-verify=" + o.ProofKey)

	if p := r.order(o, ""); len(r.mail.sent) != 0 || !strings.Contains(p, o.ProofKey) || strings.Contains(p, "Code from the email") {
		t.Errorf("%d mails, %s", len(r.mail.sent), p)
	}

	if p := r.order(o, ""); !strings.Contains(p, "An address that only the people who run acme.com have") {
		t.Errorf("the address it asks for: %s", p)
	}

	if _, err := r.rest(o, logoFile(t, 1)); err == nil || !strings.Contains(err.Error(), "We don’t see the line") {
		t.Errorf("before it is there: %v", err)
	}

	// Words of a visitor in the body are not the owner's.
	r.web.site("acme.com", "Acme", "</head><body>"+tag)

	if _, err := r.rest(o, nil); err == nil {
		t.Error("a line in the body counts")
	}

	r.web.site("acme.com", "Acme", tag)

	if _, err := r.rest(o, nil); err != nil || r.repo.orders[0].Proved != "site" {
		t.Errorf("in the head: %v", err)
	}

	r.web.site("beta.dev", "Beta", "")
	_, _ = r.sends("", "url", "beta.dev", "email", "ann@gmail.com")
	o = r.repo.orders[1]
	r.dns["beta.dev"] = o.ProofKey

	if _, err := r.rest(o, logoFile(t, 2)); err != nil {
		t.Errorf("in the DNS: %v", err)
	}
}

// The logo is taken from the website where it has one that will do.
func TestALogoIsFoundOnTheWebsite(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.web.site("acme.com", "Acme", `<link rel="icon" href="/small.png" sizes="32x32"><link rel="icon" href="https://cdn.acme.net/big.png" sizes="512x512">`)
	r.web.pages["https://cdn.acme.net/big.png"] = netguard.Answer{Code: 200, Body: logoFile(t, 3)}

	if _, err := r.sends(""); err != nil {
		t.Fatal(err)
	}

	o := r.repo.orders[0]
	if o.LogoID == "" || !strings.Contains(r.order(o, ""), "with the logo we found there") {
		t.Fatalf("%+v", o)
	}

	if _, err := r.rest(o, nil, "code", r.code()); err != nil {
		t.Errorf("with the website's own logo: %v", err)
	}
}

// A check that can't run lets nobody through.
func TestAFilterThatIsSilentPassesNobody(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.web.site("acme.com", "Acme", "")
	r.web.silent = true

	if _, err := r.sends(""); statusOf(err) != http.StatusServiceUnavailable || !strings.Contains(err.Error(), "try again") {
		t.Errorf("%v", err)
	}

	r.web.silent, r.web.harmful["acme.com"] = false, true

	if _, err := r.sends(""); err == nil || !strings.Contains(err.Error(), "list of harmful") {
		t.Errorf("%v", err)
	}
}

// The website is looked at again before anybody pays, and every day after.
func TestAWebsiteThatChanges(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	o := r.approved("Acme", sponsor.Month)
	good := r.web.pages["https://acme.com"]

	r.later(2 * time.Hour)
	r.web.site("acme.com", "Acme Casino", "")

	if _, why := r.opens(o); !strings.Contains(why, "reads like gambling") || len(r.dodo.sessions) != 0 {
		t.Errorf("a casino can pay: %q", why)
	}

	r.web.pages["https://acme.com"] = good
	o = r.pays(o)
	r.letters()

	run := func(d time.Duration) {
		for end := r.clk.now().Add(d); r.clk.now().Before(end); {
			r.later(30 * time.Minute)
			r.works()
		}
	}
	lit := func() bool { return len(r.s.Signs(false)) == 1 }
	said := func() (all string) {
		for _, m := range r.letters() {
			all += m.Subject + "|"
		}

		return all
	}

	// A blip of an hour is nobody's business.
	delete(r.web.pages, "https://acme.com")
	run(25 * time.Hour)
	r.web.pages["https://acme.com"] = good
	run(2 * time.Hour)

	if got := said(); got != "" || !lit() {
		t.Errorf("after a blip: %q, lit %v", got, lit())
	}

	// Closed for long: a warning, then darkness, then light again by itself.
	delete(r.web.pages, "https://acme.com")
	run(28 * time.Hour)

	if got := said(); got != "We can't open your website: Acme|" || !lit() {
		t.Errorf("closed for some hours: %q, lit %v", got, lit())
	}

	run(24 * time.Hour)

	if got := said(); got != "Your sign is dark for now: Acme|" || lit() {
		t.Errorf("closed for a day: %q, lit %v", got, lit())
	}

	if p := r.order(o, ""); !strings.Contains(p, "Your sign is dark for now") || strings.Contains(p, "Secure your place") {
		t.Errorf("its page: %s", p)
	}

	r.web.pages["https://acme.com"] = good
	run(2 * time.Hour)

	if got := said(); got != "Your sign is lit again: Acme|" || !lit() {
		t.Errorf("open again: %q, lit %v", got, lit())
	}

	// While our own connection is bad nobody is blamed.
	r.trust = false
	delete(r.web.pages, "https://acme.com")
	run(3 * aDay)

	if got := said(); got != "" || !lit() {
		t.Errorf("our own trouble: %q, lit %v", got, lit())
	}

	// A broken rule: dark at once, over after three days, the rest paid back.
	r.trust = true
	r.web.site("acme.com", "Acme Casino", "")
	run(25 * time.Hour)

	if got := said(); got != "Your sign is dark for now: Acme|" || lit() {
		t.Errorf("a casino: %q, lit %v", got, lit())
	}

	run(3*aDay + time.Hour)

	if got := said(); !strings.Contains(got, "Your sign is over: Acme|") || !strings.Contains(got, "We paid back") {
		t.Errorf("after three dark days: %q", got)
	}

	if f := r.repo.refunds; len(f) != 1 || f[0].Why != sponsor.Unfit || f[0].State != store.RefundDone || f[0].Unused != sponsor.DaysLeft(r.repo.orders[0].CutAt, o.EndsAt) {
		t.Errorf("paid back %+v", f)
	}
}

// Before it goes up a sponsor takes the sign back alone.
func TestASponsorTakesItBack(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	first := r.pays(r.approved("Acme", sponsor.Week))
	r.fills(1, 2)

	second := r.pays(r.approved("Beta", sponsor.Week))
	r.letters()

	if _, err := r.rest(first, nil, "do", "undo"); err == nil || !strings.Contains(err.Error(), "is up already") {
		t.Errorf("one that is up: %v", err)
	}

	if !strings.Contains(r.order(second, ""), "Take it back and return my money") {
		t.Error("the page has no way back")
	}

	if _, err := r.rest(second, nil, "do", "undo"); err != nil {
		t.Fatal(err)
	}

	r.works()

	if f := r.repo.refunds; len(f) != 1 || f[0].Amount != r.repo.payments[1].Total || f[0].State != store.RefundDone {
		t.Errorf("paid back %+v", f)
	}

	if m := r.letters(); len(m) != 2 || !strings.Contains(m[0].Subject, "You took your sign back: Beta") {
		t.Errorf("mails %+v", m)
	}
}

// Whatever is off, the site says and shows nothing.
func TestNothingShowsWhileItIsOff(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	o := r.pays(r.approved("Acme", sponsor.Month))
	open := func(cookie string) int {
		_, err := r.req(r.s.Page, exchange(cookie, nil), "")
		if err == nil {
			return http.StatusOK
		}

		return statusOf(err)
	}

	if !r.s.Sells(false) || open("") != http.StatusOK {
		t.Error("it is not on")
	}

	if why := r.press("do", "off"); why != "" {
		t.Fatal(why)
	}

	if n := len(r.s.Signs(true)); n != 0 || r.s.Sells(true) || open(r.admin) != http.StatusNotFound {
		t.Error("something shows while it is off")
	}

	// The sponsor's own page still says what was bought.
	if p := r.order(o, ""); !strings.Contains(p, "Acme") {
		t.Error("the page of the order is gone")
	}

	_ = r.press("do", "on")

	if n := len(r.s.Signs(false)); n != 1 {
		t.Error("the sign does not come back")
	}

	r.h.Billing.cfg.DodoProductSponsor = ""

	if r.s.Sells(true) || open("") != http.StatusNotFound {
		t.Error("it sells with no product")
	}
}

// In Dodo's test mode only an operator sees any of it, and what was bought
// with a test card never shows once the live keys are in.
func TestTestModeIsForOperators(t *testing.T) {
	r := newSponsorRig(t, DodoTest)

	if r.s.Sells(false) || !r.s.Sells(true) {
		t.Error("test mode sells to visitors")
	}

	if _, err := r.sends(""); statusOf(err) != http.StatusNotFound {
		t.Errorf("a visitor's ask: %v", err)
	}

	o := r.pays(r.approved("Acme", sponsor.Month))
	if n := len(r.s.Signs(true)); n != 1 || !o.Test {
		t.Error("the operator does not see the test")
	}

	if n := len(r.s.Signs(false)); n != 0 {
		t.Error("a visitor sees a test")
	}

	r.h.Billing.cfg.DodoMode = DodoLive
	r.load()

	if n := len(r.s.Signs(true)); n != 0 {
		t.Error("a sign paid with a test card is up")
	}
}

// A payment counts only when it was made on a checkout that we opened.
func TestOnlyOurCheckoutsCount(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	o := r.approved("Acme", sponsor.Week)
	p := dodoPayment{PaymentID: "pay_9", SessionID: "cks_other", Status: "succeeded", Total: 1, Currency: "USD"}
	r.dodo.payments["pay_9"] = p

	if err := r.tell("payment.succeeded", p); err != nil {
		t.Fatal(err)
	}

	if to := r.order(o, "&payment_id=pay_9&status=succeeded&email=ann%40acme.com"); to != "redirect /sponsor/order?token="+o.Token+"&paid=1" {
		t.Errorf("back from the payment page: %s", to)
	}

	if len(r.repo.payments) != 0 || r.repo.orders[0].Paid() {
		t.Error("a payment that is none of ours lit the sign")
	}

	// Ours, but of another sum than we asked: it is owed back whole.
	session, _ := r.opens(o)
	p = r.charge(session)
	p.Total = 100

	if err := r.tell("payment.succeeded", p); err != nil || r.repo.orders[0].Paid() {
		t.Errorf("a payment of $1 lit the sign: %v", err)
	}

	if f := r.repo.refunds; len(f) != 1 || f[0].Why != sponsor.Short || f[0].Amount != 100 {
		t.Errorf("owed %+v", f)
	}

	// Ours, but it failed.
	session, _ = r.opens(o)
	p = r.charge(session)
	p.Status = "failed"

	if err := r.tell("payment.succeeded", p); err != nil || r.repo.orders[0].Paid() {
		t.Errorf("a failed payment counts: %v", err)
	}
}

// The buyer comes back before the event is there, the event comes twice, and
// nothing happens twice.
func TestTheSamePaymentCountsOnce(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	o := r.approved("Acme", sponsor.Week)
	session, why := r.opens(o)

	if why != "" {
		t.Fatal(why)
	}

	p := r.charge(session)
	_ = r.order(o, "&payment_id="+p.PaymentID+"&status=succeeded")

	if !r.repo.orders[0].Paid() {
		t.Fatal("coming back did not light the sign")
	}

	was := r.repo.orders[0]
	r.later(time.Hour)

	for range 2 {
		if err := r.tell("payment.succeeded", p); err != nil {
			t.Fatal(err)
		}
	}

	if len(r.repo.payments) != 1 || len(r.repo.refunds) != 0 || r.repo.orders[0] != was {
		t.Errorf("%d payments, %d refunds, %+v", len(r.repo.payments), len(r.repo.refunds), r.repo.orders[0])
	}
}

// A product at Dodo that asks another price, or a Dodo that is down, takes
// nobody's money.
func TestACheckoutAsksWhatThePageSaid(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	o := r.approved("Acme", sponsor.Month)

	r.dodo.fixed = 500
	if _, why := r.opens(o); !strings.Contains(why, "Nothing was charged") || len(r.dodo.sessions) != 0 {
		t.Errorf("a product with a price of its own: %q", why)
	}

	r.dodo.fixed, r.dodo.down = 0, true
	if _, why := r.opens(o); !strings.Contains(why, "Nothing was charged") {
		t.Errorf("Dodo is down: %q", why)
	}

	r.dodo.down = false

	// The price holds for whoever asked before it changed.
	if why := r.press("do", "prices", "week", "50", "month", "150", "secure", "2,000", "currency", "EUR"); why != "" {
		t.Fatal(why)
	}

	if _, why := r.opens(o); why != "" || r.dodo.sessions["cks_1"] != 9900 || r.dodo.coin["cks_1"] != "USD" {
		t.Errorf("%q: %v", why, r.dodo.sessions)
	}

	if n := r.approved("Beta", sponsor.Secured); n.Price != 205000 || n.Currency != "EUR" {
		t.Errorf("the next one pays %d %s", n.Price, n.Currency)
	}

	for _, bad := range [][]string{{"week", "0"}, {"week", "x"}, {"secure", "1.5"}, {"month", "9999999"}, {"currency", "INR"}} {
		form := []string{"do", "prices", "week", "50", "month", "150", "secure", "2000", "currency", "EUR"}
		form[slices.Index(form, bad[0])+1] = bad[1]

		if why := r.press(form...); why == "" {
			t.Errorf("%v was taken", bad)
		}
	}

	r.later(sponsorPayIn)

	if _, why := r.opens(o); why != "no link to pay" || !strings.Contains(r.order(o, ""), "The time to pay is over") {
		t.Errorf("after 14 days: %q", why)
	}
}

// Somebody pays for the slot while another one's page is open: that page's
// button does not lead to a payment for dates that are no longer true.
func TestDatesThatMovedAreShownBeforePaying(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	a, b := r.approved("Acme", sponsor.Month), r.approved("Beta", sponsor.Month)

	r.fills(1, 2)
	r.pays(a)

	if _, why := r.follows("token=" + b.Token + "&shown=slot+now"); !strings.Contains(why, "dates changed") {
		t.Errorf("with the old date: %q", why)
	}

	if p := r.order(b, ""); !strings.Contains(p, "No place is free for all of your days yet, so yours starts when one is") || !strings.Contains(p, moment(r.repo.orders[0].EndsAt)) {
		t.Errorf("the page does not say when it starts: %s", p)
	}

	if got := r.pays(b); !got.StartsAt.Equal(r.repo.orders[0].EndsAt) {
		t.Errorf("it starts %v", got.StartsAt)
	}
}

// A secured week: it takes the slot, the replaced sponsor hears of it at once,
// and the exact amount goes back by itself, once.
func TestASecuredWeekReplacesAndIsPaidBack(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	month := r.pays(r.approved("Acme", sponsor.Month))
	r.fills(1, 2)
	r.letters()
	r.later(10*aDay + 5*time.Hour)

	week := r.pays(r.approved("Beta", sponsor.Secured))
	if up := r.s.Signs(false); len(up) != 3 || up[0].ID != week.ID {
		t.Errorf("up are %+v", up)
	}

	// $99 and 19% tax, 20 of 30 days: what is left of a day counts as a whole one.
	if f := r.repo.refunds; len(f) != 1 || f[0].Amount != 7854 || f[0].Unused != 20 || f[0].Of != 30 {
		t.Fatalf("owed %+v", f)
	}

	said := ""
	for _, m := range r.letters() {
		said += m.To + ": " + m.Subject + "\n" + m.Text
	}

	for _, want := range []string{"admin@acme.com: Your sign ends early: Acme", "You get back $78.54 for the 20 days", "Your sign is lit: Beta", "Nobody can take the place from you"} {
		if !strings.Contains(said, want) {
			t.Errorf("the mails lack %q:\n%s", want, said)
		}
	}

	if p := r.order(month, ""); !strings.Contains(p, "$78.54") || !strings.Contains(p, "We send it soon") {
		t.Errorf("the sponsor's page: %s", p)
	}

	for range 3 {
		r.works()
		r.later(time.Minute)
	}

	item := r.dodo.last["items"].([]any)[0].(map[string]any)
	if r.dodo.last["payment_id"] != "pay_1" || item["amount"] != 7854.0 || item["tax_inclusive"] != true || r.dodo.last["currency"] != "USD" {
		t.Errorf("the refund asked for %v", r.dodo.last)
	}

	if why := r.press("do", "refund", "id", "1"); !strings.Contains(why, "pressed already") || r.dodo.refunds != 1 {
		t.Errorf("a press on top: %q, %d refunds", why, r.dodo.refunds)
	}

	if m := r.letters(); len(m) != 1 || !strings.Contains(m[0].Subject, "We paid back $78.54") {
		t.Errorf("mails %+v", m)
	}

	if why := r.press("do", "byhand", "id", "1"); why == "" {
		t.Error("a refund that is done was noted as paid another way")
	}
}

// A refund whose answer got lost is never sent a second time.
func TestARefundWithNoAnswerIsLookedUp(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.pays(r.approved("Acme", sponsor.Month))
	_ = r.press("do", "stop", "id", "1")

	r.dodo.lost = true
	r.works()

	if f := r.repo.refunds[0]; f.State != store.RefundAsked || f.Note == "" {
		t.Errorf("%+v", f)
	}

	if why := r.press("do", "refund", "id", "1"); why == "" || r.dodo.refunds != 1 {
		t.Errorf("it can be pressed: %q", why)
	}

	r.dodo.lost = false
	r.later(20 * time.Minute)
	r.works()

	if r.repo.refunds[0].State != store.RefundDone || r.dodo.refunds != 1 {
		t.Errorf("after a look: %+v, %d refunds", r.repo.refunds[0], r.dodo.refunds)
	}

	// All of it: nothing was used, so no part is named.
	if r.dodo.last["items"] != nil {
		t.Errorf("a whole refund names a part: %v", r.dodo.last)
	}
}

// Dodo refuses: it is tried again, then an operator hears of it, once.
func TestARefundThatDoesNotGoThrough(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.pays(r.approved("Acme", sponsor.Month))
	r.later(3 * aDay)
	_ = r.press("do", "stop", "id", "1")
	r.letters()

	r.dodo.refund = "422"
	r.works()

	if f := r.repo.refunds[0]; f.State != store.RefundOwed || f.Tries != 1 || !strings.Contains(f.Note, "answer 422") {
		t.Errorf("refused once: %+v", f)
	}

	r.later(time.Minute)
	r.works()

	if r.dodo.refunds != 1 {
		t.Error("it is tried again at once")
	}

	for range 20 {
		r.later(12 * time.Hour)
		r.works()
	}

	if f := r.repo.refunds[0]; f.State != store.RefundFailed || r.dodo.refunds != 1+len(refundWaits) {
		t.Errorf("%d tries, %+v", r.dodo.refunds, f)
	}

	if m := r.letters(); len(m) != 1 || m[0].To != "hello@site.example" || !strings.Contains(m[0].Subject, "refund did not go through") {
		t.Errorf("mails %+v", m)
	}

	r.admin, r.as = r.signIn("root@example.com")

	if p := r.panel(""); !strings.Contains(p, "Did not go through") || !strings.Contains(p, "do=refund&amp;id=1") {
		t.Error("it can't be pressed again")
	}

	r.dodo.refund = "pending"
	_ = r.press("do", "refund", "id", "1")

	last := fmt.Sprintf("ref_%d", r.dodo.refunds)
	if f := r.repo.refunds[0]; f.State != store.RefundSent || f.RefundID != last {
		t.Errorf("under way: %+v", f)
	}

	event := func(kind, id, status string) {
		t.Helper()

		if err := r.tell(kind, dodoRefund{RefundID: id, PaymentID: "pay_1", Status: status, Metadata: map[string]string{"sponsor_refund": "1"}}); err != nil {
			t.Fatal(err)
		}
	}

	event("refund.failed", "ref_other", "failed")

	if r.repo.refunds[0].State != store.RefundSent {
		t.Error("an event about another refund counts")
	}

	event("refund.succeeded", last, "succeeded")
	event("refund.failed", last, "failed")

	if f := r.repo.refunds[0]; f.State != store.RefundDone || f.DoneAt.IsZero() {
		t.Errorf("done: %+v", f)
	}
}

// Securing a sign that is up: the page says how long before it is paid.
func TestSecuringASignThatIsUp(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	week := r.pays(r.approved("Acme", sponsor.Week))
	r.later(3 * aDay)

	if p := r.order(week, ""); !strings.Contains(p, "Secure your place") || !strings.Contains(p, "for the next 4 days") || !strings.Contains(p, "Pay $1,000") {
		t.Fatalf("the offer: %s", p)
	}

	session, why := r.opens(week)
	again, _ := r.opens(week) // the same button in another tab

	if why != "" || r.dodo.sessions[session] != 100000 {
		t.Fatalf("%q: %v", why, r.dodo.sessions)
	}

	_ = r.tell("payment.succeeded", r.charge(session))

	if o := r.repo.orders[0]; !sponsor.IsSecured(o, r.clk.now()) || !o.EndsAt.Equal(week.EndsAt) {
		t.Errorf("%+v", o)
	}

	if p := r.order(week, ""); strings.Contains(p, "Pay $1,000") || !strings.Contains(p, "nobody can take your place until") {
		t.Errorf("after it: %s", p)
	}

	// Paid twice: the second one bought nothing.
	_ = r.tell("payment.succeeded", r.charge(again))

	if f := r.repo.refunds; len(f) != 1 || f[0].Why != sponsor.Late || f[0].Amount != 119000 {
		t.Errorf("owed %+v", f)
	}

	// While it is secured the next secured week waits, and its page says so
	// before it is paid.
	r.fills(1, 2)

	rich := r.approved("Beta", sponsor.Secured)
	if p := r.order(rich, ""); !strings.Contains(p, "Every place has another sponsor’s secured week first, so yours starts after one of those") || !strings.Contains(p, moment(week.EndsAt)) {
		t.Errorf("the next one: %s", p)
	}

	if got := r.pays(rich); !got.StartsAt.Equal(week.EndsAt) {
		t.Errorf("it starts %v, want %v", got.StartsAt, week.EndsAt)
	}
}

// A sign that broke the rules comes down with nothing owed; a refund that Dodo
// no longer takes is noted by hand.
func TestTakingDownAndPayingByHand(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.pays(r.approved("Acme", sponsor.Month))

	if why := r.press("do", "broke", "id", "1"); why != "" || len(r.repo.refunds) != 0 {
		t.Errorf("%q, owed %+v", why, r.repo.refunds)
	}

	if n := len(r.s.Signs(false)); n != 0 {
		t.Error("the sign is still up")
	}

	if why := r.press("do", "stop", "id", "1"); !strings.Contains(why, "not up and not planned") {
		t.Errorf("a second time: %q", why)
	}

	// Somebody who waits pays long before their sign goes up, so Dodo's days can
	// be over while it is lit.
	r.fills(1, 2)
	r.pays(r.approved("Beta", sponsor.Month))
	r.pays(r.approved("Gamma", sponsor.Month))
	r.later(40 * aDay)
	r.admin, r.as = r.signIn("root@example.com")
	_ = r.press("do", "stop", "id", "5")
	r.works()

	if p := r.panel(""); !strings.Contains(p, "Over: pay it back another way") {
		t.Error("the panel does not say that Dodo's days are over")
	}

	r.letters()

	if why := r.press("do", "byhand", "id", "1"); why != "" || r.repo.refunds[0].State != store.RefundByHand || r.dodo.refunds != 0 {
		t.Errorf("%q, %+v", why, r.repo.refunds[0])
	}

	if m := r.letters(); len(m) != 1 || !strings.Contains(m[0].Subject, "We paid back") {
		t.Errorf("mails %+v", m)
	}
}

// Where a check is wrong an operator can still say yes or no.
func TestAnOperatorAnswersByHand(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.web.site("acme.com", "Acme", "")
	r.web.site("beta.com", "Beta", `<link rel="icon" href="/i.png" sizes="256x256">`)
	r.web.pages["https://beta.com/i.png"] = netguard.Answer{Code: 200, Body: logoFile(t, 4)}
	_, _ = r.sends("")
	_, _ = r.sends("", "url", "beta.com", "email", "ann@gmail.com")

	if why := r.press("do", "approve", "id", "1"); !strings.Contains(why, "no logo yet") {
		t.Errorf("approved with nothing to show: %q", why)
	}

	if why := r.press("do", "refuse", "id", "1", "reason", " "); !strings.Contains(why, "Say why") {
		t.Errorf("without a reason: %q", why)
	}

	if why := r.press("do", "refuse", "id", "1", "reason", "The website does not open."); why != "" {
		t.Fatal(why)
	}

	o := r.repo.orders[0]
	if m := r.letters(); len(m) != 1 || !strings.Contains(m[0].Text, "The website does not open.") || !strings.Contains(m[0].Text, "paid nothing") {
		t.Errorf("mails %+v", m)
	}

	if _, why := r.follows("token=" + o.Token + "&shown=slot+now"); why == "" {
		t.Error("it can be paid")
	}

	for i, want := range []string{"", "answered that one already"} {
		if why := r.press("do", "approve", "id", "2"); (why == "") != (want == "") || !strings.Contains(why, want) {
			t.Errorf("yes, time %d: %q", i+1, why)
		}
	}

	if m := r.letters(); len(m) != 1 || m[0].To != "ann@gmail.com" || !strings.Contains(m[0].Text, "$99 before tax") {
		t.Errorf("mails %+v", m)
	}

	// The checks leave it alone from then on.
	delete(r.web.pages, "https://beta.com")
	r.pays(r.repo.orders[1])
	r.later(2 * aDay)
	r.works()

	if o := r.repo.orders[1]; !o.FailedAt.IsZero() || !o.CheckedAt.Equal(r.clk.now()) {
		t.Errorf("%+v", o)
	}
}

// Only a logo that is paid for has an address, and only while it is on.
func TestALogoHasAnAddressOnceItIsPaid(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	o := r.approved("Acme", sponsor.Week)
	get := func(file string) int {
		ex := exchange("", nil)
		ctx := httpx.With(context.Background(), ex)
		out, err := r.s.Logo(&gofr.Context{Context: ctx, Request: fakeReq{ctx: ctx, id: file}})

		if err != nil {
			return statusOf(err)
		}

		if !strings.HasPrefix(bodyOf(out), "\x89PNG") {
			t.Errorf("%s: %q", file, bodyOf(out))
		}

		return http.StatusOK
	}

	if got := get(o.LogoID + ".png"); got != http.StatusNotFound {
		t.Errorf("before it is paid: %d", got)
	}

	r.pays(o)

	for file, want := range map[string]int{o.LogoID + ".png": 200, o.LogoID: 404, "x.png": 404, "../" + o.LogoID + ".png": 404} {
		if got := get(file); got != want {
			t.Errorf("%s: %d, want %d", file, got, want)
		}
	}

	_ = r.press("do", "off")

	if got := get(o.LogoID + ".png"); got != http.StatusNotFound {
		t.Errorf("while it is off: %d", got)
	}
}

func TestAnEmailThatFailsIsSentLater(t *testing.T) {
	r := newSponsorRig(t, DodoLive)

	r.pays(r.approved("Acme", sponsor.Week))
	r.repo.mails = r.repo.mails[:1]
	r.mail.sent = nil
	r.mail.down = errors.New("the mail service is down")

	if n, err := r.s.Send(context.Background(), nil); n != 0 || err == nil {
		t.Errorf("%d, %v", n, err)
	}

	r.mail.down = nil

	if n, _ := r.s.Send(context.Background(), nil); n != 0 {
		t.Error("it is tried again at once")
	}

	r.clk.add(ownerRetry)

	r.s.Budget = func(context.Context) (func(), bool) { return nil, false }
	if n, err := r.s.Send(context.Background(), nil); n != 0 || err != nil {
		t.Errorf("with none of the day's emails left: %d, %v", n, err)
	}

	r.s.Budget = nil
	if n, err := r.s.Send(context.Background(), nil); n != 1 || err != nil {
		t.Errorf("%d, %v", n, err)
	}

	if n, _ := r.s.Send(context.Background(), nil); n != 0 {
		t.Error("it is sent twice")
	}
}

// Nobody but an operator gets to the page, and each of their steps is written
// down.
func TestSponsorStepsAreInTheAuditLog(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	cookie, ada := r.signIn("ada@example.com")

	if _, err := r.req(r.s.AdminPage, exchange(cookie, nil), ""); statusOf(err) != http.StatusNotFound {
		t.Errorf("a visitor on the operators' page: %v", err)
	}

	if _, err := r.req(r.s.AdminPost, exchange(cookie, url.Values{"csrf": {ada.CSRF}, "do": {"off"}}), ""); statusOf(err) != http.StatusNotFound || !r.repo.set.On {
		t.Errorf("a visitor's press: %v", err)
	}

	r.audit.rows = nil
	r.pays(r.approved("Acme", sponsor.Month))
	_ = r.press("do", "stop", "id", "1")
	r.repo.refunds[0].State = store.RefundFailed
	_ = r.press("do", "refund", "id", "1")
	r.web.site("beta.com", "Beta", "")
	_, _ = r.sends("", "url", "beta.com")
	_ = r.press("do", "refuse", "id", "2", "reason", "No.")
	_ = r.press("do", "prices", "week", "30", "month", "99", "secure", "1000", "currency", "USD")
	_ = r.press("do", "off")

	var said []string
	for _, row := range r.audit.rows {
		said = append(said, describe(row))
	}

	want := `Took down the sign of the sponsor “Acme”.|Pressed the refund for the sponsor “Acme”.|Turned down the sponsor “Beta”.|` +
		`Changed the prices of the sponsor's sign, “to $30, $99 and $1,000 for a secured week”.|Switched the sponsor's sign “off”.`
	if got := strings.Join(said, "|"); got != want {
		t.Errorf("the log says\n%s\nwant\n%s", got, want)
	}
}

func TestMoney(t *testing.T) {
	for _, c := range []struct {
		n    int
		coin string
		want string
	}{{2900, "USD", "$29"}, {102900, "USD", "$1,029"}, {7854, "EUR", "€78.54"}, {100000005, "GBP", "£1,000,000.05"}, {750, "CHF", "CHF 7.50"}} {
		if got := money(c.n, c.coin); got != c.want {
			t.Errorf("%d %s: %q, want %q", c.n, c.coin, got, c.want)
		}
	}
}

// A code goes to an address that only those who run the domain have, and only
// while the day's mail has room for one.
func TestACodeGoesToARoleWhileThereIsMail(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.web.site("acme.com", "Acme", "")

	if _, err := r.sends("", "email", "ann@acme.com"); err != nil || len(r.mail.sent) != 0 {
		t.Fatalf("%d codes, %v", len(r.mail.sent), err)
	}

	o := r.repo.orders[0]

	if _, err := r.rest(o, nil, "do", "code", "email", "info@acme.com"); err == nil || !strings.Contains(err.Error(), "webmaster@") {
		t.Errorf("%v", err)
	}

	r.s.CodeBudget = func(context.Context) (func(), bool) { return nil, false }

	if _, err := r.rest(o, nil, "do", "code", "email", "admin@acme.com"); err == nil || !strings.Contains(err.Error(), "in its DNS") || len(r.mail.sent) != 0 {
		t.Errorf("%d codes, %v", len(r.mail.sent), err)
	}

	if p := r.order(o, ""); !strings.Contains(p, `id="line" open`) {
		t.Error("the page does not offer the line")
	}
}

func TestTheSiteHasFewCodesInADay(t *testing.T) {
	r := newSponsorRig(t, DodoLive)

	for i := range 9 {
		host := fmt.Sprintf("acme%c.com", 'a'+i)
		r.web.site(host, "Acme", "")

		ex := exchange("", url.Values{"url": {host}, "email": {"admin@" + host}, "length": {"week"}})
		ex.Path, ex.IP = SponsorPath, fmt.Sprintf("198.51.%d.7", i)

		if _, err := r.req(r.s.Post, ex, ""); err != nil {
			t.Errorf("ask %d: %v", i+1, err)
		}
	}

	if n := len(r.mail.sent); n != 8 {
		t.Errorf("%d codes in a day", n)
	}
}

// While there is nothing to buy, a form sent to the page is answered as the page
// is, wherever it comes from.
func TestAFormIsAnsweredAsThePageWhileNothingSells(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.web.site("acme.com", "Acme", "")
	r.h.Billing.cfg.DodoProductSponsor = ""

	get := exchange("", nil)
	get.Path = SponsorPath
	page, pageErr := r.req(r.s.Page, get, "")

	for _, from := range []string{"same-origin", "cross-site"} {
		ex := exchange("", url.Values{"url": {"acme.com"}, "email": {"admin@acme.com"}, "length": {"week"}})
		ex.Path = SponsorPath
		ex.Header.Set("Sec-Fetch-Site", from)

		out, err := r.req(r.s.Post, ex, "")
		if statusOf(err) != http.StatusNotFound || statusOf(pageErr) != http.StatusNotFound || bodyOf(out) != bodyOf(page) {
			t.Errorf("%s: %d %v", from, statusOf(err), err)
		}
	}

	if len(r.repo.orders) != 0 || len(r.web.asked) != 0 {
		t.Error("the form was taken")
	}
}

// A website that leads to another domain is dark for that, whatever is at the
// other one and whether or not the filter answers.
func TestAWebsiteThatLeadsAwayIsDark(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	o := r.pays(r.approved("Acme", sponsor.Month))
	r.web.pages["https://acme.com"] = netguard.Answer{Code: 301, Next: "https://other.com"}
	r.web.site("other.com", "Other Casino", "")
	r.web.silent = true
	r.web.asked = nil

	r.later(25 * time.Hour)
	r.works()

	if _, ok := r.s.Sign(false); ok {
		t.Error("the sign is up")
	}

	if p := r.order(o, ""); !strings.Contains(p, "acme.com leads to another website now, other.com.") {
		t.Errorf("its page: %s", p)
	}

	if len(r.web.asked) != 1 {
		t.Errorf("asked %v", r.web.asked)
	}
}

func TestASignThatCannotBeCheckedGoesDark(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	o := r.pays(r.approved("Acme", sponsor.Month))
	r.letters()

	look := func(d time.Duration) (said string, lit bool) {
		r.later(d)
		r.works()

		for _, m := range r.letters() {
			said += m.To + ": " + m.Subject + "|"
		}

		_, lit = r.s.Sign(false)

		return said, lit
	}

	r.web.silent = true

	if said, lit := look(25 * time.Hour); said != "" || !lit {
		t.Errorf("one look: %q, lit %v", said, lit)
	}

	if said, lit := look(61 * time.Minute); said != "hello@site.example: We could not check a sponsor's website (#1)|" || !lit {
		t.Errorf("two looks: %q, lit %v", said, lit)
	}

	if said, lit := look(61 * time.Minute); said != "admin@acme.com: Your sign is dark for now: Acme|" || lit {
		t.Errorf("three looks: %q, lit %v", said, lit)
	}

	told := r.mail.sent[len(r.mail.sent)-1].Text
	if !strings.Contains(told, "We could not check your website") || !strings.Contains(told, "may be our fault") || strings.Contains(told, "did not pass") {
		t.Errorf("it says %q", told)
	}

	if len(r.log.lines()) == 0 || !strings.Contains(strings.Join(r.log.lines(), "\n"), "could not check acme.com: The list of harmful websites did not answer") {
		t.Errorf("the log: %q", r.log.lines())
	}

	if p := r.order(o, ""); !strings.Contains(p, "Your sign is dark for now") || !strings.Contains(p, "We could not check your website") || strings.Contains(p, "doesn’t pass") ||
		!strings.Contains(p, "the dark ones included") || strings.Contains(p, "Secure your place") {
		t.Errorf("its page: %s", p)
	}

	if p := r.panel(""); !strings.Contains(p, "Dark for now") {
		t.Error("the operators' page shows it lit")
	}

	r.web.silent = false

	if said, lit := look(61 * time.Minute); said != "admin@acme.com: Your sign is lit again: Acme|" || !lit {
		t.Errorf("a look that passed: %q, lit %v", said, lit)
	}
}

// A sign that stays dark because we could not check it is over after three days,
// and the dark days are paid back too.
func TestASignThatCannotBeCheckedForThreeDaysIsOver(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	o := r.pays(r.approved("Acme", sponsor.Month))
	r.web.silent = true

	for _, d := range []time.Duration{25 * time.Hour, 61 * time.Minute, 61 * time.Minute} {
		r.later(d)
		r.works()
	}

	r.letters()

	dark := r.clk.now()

	r.later(73 * time.Hour)
	r.works()

	var said []string

	for _, m := range r.letters() {
		if m.To == "admin@acme.com" {
			said = append(said, m.Subject+"\n"+m.Text)
		}
	}

	if len(said) == 0 || !strings.Contains(said[0], "Your sign is over") || !strings.Contains(said[0], "We could not check your website, which may be our fault.") {
		t.Errorf("it was told %q", said)
	}

	got, _, err := r.repo.SponsorOrder(context.Background(), o.ID)
	if err != nil || got.CutWhy != sponsor.Unfit {
		t.Fatalf("%q, %v", got.CutWhy, err)
	}

	refunds, err := r.repo.SponsorRefunds(context.Background(), []uint64{o.ID})
	if err != nil || len(refunds) != 1 || refunds[0].Unused != sponsor.DaysLeft(dark, got.EndsAt) {
		t.Errorf("owed %+v, want %d days, %v", refunds, sponsor.DaysLeft(dark, got.EndsAt), err)
	}

	if p := r.order(o, ""); !strings.Contains(p, "because it was dark for three days. We could not check your website") {
		t.Errorf("its page: %s", p)
	}
}

// While our own connection is bad nothing is counted, and a website is asked
// again in an hour, not every minute.
func TestOurOwnBadConnectionIsAskedAboutHourly(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.pays(r.approved("Acme", sponsor.Month))
	r.web.silent, r.trust = true, false
	r.later(25 * time.Hour)

	asked := func() int {
		r.web.asked = nil
		r.works()

		return len(r.web.asked)
	}

	if asked() == 0 {
		t.Error("it was not asked")
	}

	r.later(time.Minute)

	if n := asked(); n != 0 {
		t.Errorf("a minute later: asked %d times", n)
	}

	r.later(time.Hour)

	if asked() == 0 {
		t.Error("it was not asked again")
	}

	if _, ok := r.s.Sign(false); !ok {
		t.Error("it was counted")
	}
}

// A refund that Dodo took is found by its number, and is never sent again.
func TestARefundThatDodoTookIsNotSentAgain(t *testing.T) {
	for _, listed := range []bool{true, false} {
		r := newSponsorRig(t, DodoLive)
		r.pays(r.approved("Acme", sponsor.Month))
		_ = r.press("do", "stop", "id", "1")
		r.letters()

		r.dodo.refund = "pending"
		r.works()

		if f := r.repo.refunds[0]; f.State != store.RefundSent || f.RefundID == "" {
			t.Fatalf("%+v", f)
		}

		// The payment lists it with nothing of ours on it, or not at all.
		for id, p := range r.dodo.payments {
			if listed {
				p.Refunds = []dodoRefund{{RefundID: p.Refunds[0].RefundID, PaymentID: id, Status: "succeeded"}}
			} else {
				p.Refunds = nil
			}

			r.dodo.payments[id] = p
		}

		for range 3 {
			r.later(20 * time.Minute)
			r.works()
		}

		want, told := store.RefundDone, ""
		if !listed {
			want, told = store.RefundFailed, "refund did not go through"
		}

		if f := r.repo.refunds[0]; f.State != want || r.dodo.refunds != 1 {
			t.Errorf("listed %v: %+v, %d refunds", listed, f, r.dodo.refunds)
		}

		var said string
		for _, m := range r.letters() {
			if m.To == "hello@site.example" {
				said += m.Subject
			}
		}

		if told != "" && !strings.Contains(said, told) {
			t.Errorf("the operators read %q", said)
		}
	}
}

// Three sponsors have a sign at once. Two pay for the last place at the same
// moment: both pages said "now", the second one waits and is told so. A sign
// that is dark for its website, one that is taken down and one that is taken
// back each touch their own place alone.
func TestThreePlaces(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	page := func() string {
		out, err := r.req(r.s.Page, exchange("", nil), "")
		if err != nil {
			t.Fatal(err)
		}

		return bodyOf(out)
	}
	up := func(want string) {
		t.Helper()

		got := ""
		for _, o := range r.s.Signs(false) {
			got += fmt.Sprintf("%d %s, ", o.Seat, o.Name)
		}

		if got != want {
			t.Errorf("up are %q, want %q", got, want)
		}
	}

	mustSay := func(p, want string) {
		t.Helper()

		if !strings.Contains(p, want) {
			t.Errorf("the page lacks %q: %s", want, p)
		}
	}

	mustSay(page(), "All three places are free now.")

	a := r.pays(r.approved("Acme", sponsor.Month))
	b := r.pays(r.approved("Beta", sponsor.Week))
	up("0 Acme, 1 Beta, ")
	mustSay(page(), "One of the three places is free now. Acme is up until")

	c, d := r.approved("Gamma", sponsor.Month), r.approved("Delta", sponsor.Month)
	one, _ := r.opens(c)
	two, _ := r.opens(d)
	r.letters()

	if err := errors.Join(r.tell("payment.succeeded", r.charge(one)), r.tell("payment.succeeded", r.charge(two))); err != nil {
		t.Fatal(err)
	}

	c, d = r.repo.orders[c.ID-1], r.repo.orders[d.ID-1]
	up("0 Acme, 1 Beta, 2 Gamma, ")
	mustSay(page(), "All three places are taken or booked now.")

	if !d.StartsAt.Equal(b.EndsAt) || d.Seat != b.Seat {
		t.Errorf("the one who paid second starts %v in place %d, want %v in %d", d.StartsAt, d.Seat, b.EndsAt, b.Seat)
	}

	said := ""
	for _, m := range r.letters() {
		said += m.Subject + ": " + m.Text + "\n"
	}

	if !strings.Contains(said, "another sponsor paid before you") {
		t.Errorf("the mails: %s", said)
	}

	// Beta's website closes: its place stays its own.
	delete(r.web.pages, "https://beta.com")

	for range 60 {
		r.later(time.Hour)
		r.works()
	}

	up("0 Acme, 2 Gamma, ")

	if p := page(); !strings.Contains(p, "All three places are taken or booked now.") || strings.Contains(p, "Beta") {
		t.Errorf("with one that is dark for now: %s", p)
	}

	if o := r.repo.orders[b.ID-1]; o.DarkAt.IsZero() || !o.End().Equal(b.EndsAt) {
		t.Errorf("Beta: %+v", o)
	}

	// Delta takes its order back, and Gamma's sign is taken down.
	if err := r.s.stop(t.Context(), d.ID, sponsor.Undone); err != nil {
		t.Fatal(err)
	}

	if err := r.s.stop(t.Context(), c.ID, sponsor.Stopped); err != nil {
		t.Fatal(err)
	}

	up("0 Acme, ")

	if o := r.repo.orders[a.ID-1]; !o.EndsAt.Equal(a.EndsAt) || !o.CutAt.IsZero() {
		t.Errorf("Acme: %+v", o)
	}

	owed := map[uint64]string{}
	for _, f := range r.repo.refunds {
		owed[f.OrderID] += f.Why
	}

	if len(owed) != 2 || owed[c.ID] != sponsor.Stopped || owed[d.ID] != sponsor.Undone {
		t.Errorf("owed %+v", owed)
	}

	// Acme buys more: that starts after what it has, though places are free.
	more := r.approved("Acme", sponsor.Week)
	mustSay(r.order(more, ""), "You have days paid for already, so these start after them.")
	r.letters()

	if more = r.pays(more); !more.StartsAt.Equal(a.EndsAt) {
		t.Errorf("it starts %v, want %v", more.StartsAt, a.EndsAt)
	}

	if m := r.letters(); len(m) == 0 || !strings.Contains(m[0].Text, "These days start after the ones you had already.") {
		t.Errorf("mails %+v", m)
	}

	// The place that came free is the next one's at once.
	if e := r.pays(r.approved("Echo", sponsor.Week)); e.Seat != 2 || !e.StartsAt.Equal(r.clk.now()) {
		t.Errorf("Echo starts %v in place %d", e.StartsAt, e.Seat)
	}
}

// Every email to a sponsor, and to the operators about one, has a short subject,
// a line for the inbox and nothing said twice, and the one to a sponsor writes
// out the link of the page that nothing else leads to.
func TestSponsorEmailsSayItOnce(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	now := r.clk.now()
	day := func(n int) time.Time { return now.AddDate(0, 0, n) }

	up := store.SponsorOrder{Name: "Acme", URL: "https://acme.com", Email: "ann@acme.com", Token: "t", Length: sponsor.Month, Price: 9900, Currency: "USD", State: store.SponsorApproved,
		AnsweredAt: now, StartsAt: day(-1), EndsAt: day(29), Reason: "We can't show this logo.", FailedAt: now, FailedWhy: "acme.com doesn’t open."}
	later, week, cut, gone, dark, soon := up, up, up, up, up, up
	later.StartsAt, later.EndsAt = day(3), day(33)
	week.Length, week.SecuredFrom, week.SecuredTo = sponsor.Secured, day(-1), day(6)
	cut.CutAt, cut.CutWhy = day(3), sponsor.Replaced
	gone.CutAt, gone.CutWhy = day(0), sponsor.Stopped
	dark.DarkAt = now
	soon.StartsAt, soon.EndsAt, soon.DarkAt = day(3), day(33), now
	long := up
	long.Name = "The Exceedingly Long Name Of One Company"

	for _, c := range []struct {
		kind string
		o    store.SponsorOrder
	}{
		{"approved", up}, {"refused", up}, {"paid", up}, {"paid", long}, {"paid", later}, {"paid", week}, {"paid_later", later}, {"secured", week}, {"moved", later},
		{sponsor.Replaced, cut}, {sponsor.Replaced, gone}, {"kept", up}, {sponsor.Stopped, gone}, {"closed", up}, {"dark", dark}, {"dark", soon}, {"back", up}, {"back", later},
		{sponsor.Unfit, gone}, {sponsor.Undone, gone}, {sponsor.Broke, gone}, {sponsor.Twice, up}, {sponsor.Short, up}, {sponsor.Late, up}, {"refunded", up},
		{"lit", up}, {"sold", later}, {"stuck", up},
	} {
		c.o.ID = 1
		r.repo.orders = []store.SponsorOrder{c.o}
		r.repo.refunds = []store.SponsorRefund{{ID: 1, OrderID: 1, Why: c.kind, Unused: 20, Of: 30, Amount: 7854, Currency: "USD", State: store.RefundFailed, Note: "The balance is too small."}}

		m, err := r.s.letter(t.Context(), store.SponsorMail{ID: 1, OrderID: 1, Kind: c.kind, Ref: 1})
		if err != nil || m.To == "" {
			t.Errorf("%s: %+v, %v", c.kind, m, err)

			continue
		}

		for _, fault := range rule.Repeats(m.Subject, m.HTML) {
			t.Errorf("%s, %q: %s", c.kind, m.Subject, fault)
		}

		if ours := c.kind == "lit" || c.kind == "sold" || c.kind == "stuck"; !ours && strings.Count(m.HTML, "/sponsor/order?token=t") < 3 {
			t.Errorf("%s: the link of the page is not written out", c.kind)
		}
	}

	m := r.s.codeLetter(up, "ann@acme.com", "ABCDEF", now)
	for _, fault := range rule.Repeats(m.Subject, m.HTML) {
		t.Errorf("the code: %s", fault)
	}
}

// A part of a payment is asked for only when Dodo says that so much is left. All
// of it names no sum, so Dodo itself refuses it when that is too much.
func TestWhatIsLeftLimitsAPartRefundOnly(t *testing.T) {
	for _, c := range []struct {
		used   time.Duration
		answer string
		sent   int
		note   string
	}{
		{0, "succeeded", 1, ""},
		{0, "422", 1, "answer 422"},
		{3 * aDay, "succeeded", 0, "can pay back only $1 of this payment"},
	} {
		r := newSponsorRig(t, DodoLive)
		r.pays(r.approved("Acme", sponsor.Month))
		r.later(c.used)
		_ = r.press("do", "stop", "id", "1")

		r.dodo.left, r.dodo.refund = 100, c.answer
		r.works()

		if f := r.repo.refunds[0]; r.dodo.refunds != c.sent || !strings.Contains(f.Note, c.note) {
			t.Errorf("%+v: %d asked, %+v", c, r.dodo.refunds, f)
		}
	}
}

// The days of several refunds of one payment add up. Two payments can be for the
// same days, which count once.
func TestTheDaysOwedAddUp(t *testing.T) {
	two := []store.SponsorRefund{
		{Payment: 1, Why: sponsor.Replaced, Unused: 20, Amount: 2000, Currency: "USD"},
		{Payment: 1, Why: sponsor.Replaced, Unused: 4, Amount: 400, Currency: "USD"},
		{Payment: 2, Why: sponsor.Replaced, Unused: 5, Amount: 100, Currency: "USD"},
	}

	if got := owedWords(two, sponsor.Replaced); !strings.Contains(got, "$25 for the 24 days") || !strings.Contains(got, "over 30 days old") {
		t.Errorf("%q", got)
	}
}
