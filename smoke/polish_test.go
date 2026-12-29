package smoke

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// sized is a viewport of its own width and height.
func sized(w, h int64) tabOption {
	return func(c *tabConfig) { c.width, c.height, c.mobile = w, h, w < 800 }
}

// twoChannels gives a team a Slack and a webhook channel. The server resolves
// no real address here, so they are written to the smoke database.
func twoChannels(t *testing.T, addr string) {
	t.Helper()

	name := os.Getenv("SMOKE_DB_NAME")
	if !regexp.MustCompile(`^opensi_smoke_[0-9]+$`).MatchString(name) || !regexp.MustCompile(`^[a-z0-9@.\-]+$`).MatchString(addr) {
		t.Skipf("no smoke database (%q)", name)
	}

	stmt := fmt.Sprintf(`INSERT INTO alert_channels (team_id, kind, name, target, enabled, created_at)
		SELECT t.id, k.kind, k.name, k.target, 1, UTC_TIMESTAMP(3) FROM teams t JOIN users u ON u.id = t.owner_id
		JOIN (SELECT 'email' kind, '' name, '%s' target UNION ALL SELECT 'slack', 'Ops', 'hooks.slack.com/x' UNION ALL SELECT 'webhook', 'Pager', 'hooks.example.com/y') k
		WHERE u.email = '%s'`, addr, addr)

	out, err := exec.Command("mysql", "--protocol=TCP", "-N", "-B",
		"-h", os.Getenv("SMOKE_DB_HOST"), "-P", os.Getenv("SMOKE_DB_PORT"), "-u", os.Getenv("SMOKE_DB_USER"), "-D", name, "-e", stmt).CombinedOutput()
	if err != nil {
		t.Fatalf("channels for %s: %v: %s", addr, err, out)
	}
}

// The picker counts services, and leaves the channel boxes to the person.
func TestPickerLeavesTheChannelBoxesAlone(t *testing.T) {
	atBoth(t, func(t *testing.T, p *tab, vp string) {
		addr := email("chans" + vp)
		p.signIn(addr)
		twoChannels(t, addr)

		p.goTo("/app/alerts#add-alert")

		const channels = `[...document.querySelectorAll('#alert-form input[name=channel]')]`

		if n := p.num(channels + `.length`); n != 3 {
			fatalf(t, "%s: the drawer offers %v channels, want 3", vp, n)
		}

		p.run("choose channels and three services", waitFor, script(`
			document.querySelector('#alert-form input[name=to][value=some]').click();
			[...document.querySelectorAll('#alert-form .plist input')].slice(0, 3).forEach(function (i) { i.click(); });
			`+channels+`[0].click();`))

		if got := p.text("#pick-submit"); got != "Add 3 alerts" {
			failf(t, "%s: with 3 services and 1 channel the button reads %q", vp, got)
		}

		if got := p.text("#pick-selected"); got != "3 selected" {
			failf(t, "%s: the count reads %q", vp, got)
		}

		if !p.is(channels+`.every(function (i) { return !i.disabled; })`) || !p.is(channels+`.filter(function (i) { return i.checked; }).length === 1`) {
			failf(t, "%s: the Free limit of services touched the channel boxes", vp)
		}

		p.click("clear", "#pick-clear")
		p.run("search", waitFor, script(`var s = document.querySelector('#pick-search'); s.value = 'openai'; s.dispatchEvent(new Event('input'));`))
		p.click("select all", "#pick-all")

		if !p.is(channels + `.filter(function (i) { return i.checked; }).length === 1`) {
			failf(t, "%s: Select all ticked channels", vp)
		}

		p.run("search for nothing", waitFor, script(`var s = document.querySelector('#pick-search'); s.value = 'zzzzqq'; s.dispatchEvent(new Event('input'));`))

		if p.is(`document.querySelector('#pick-none').hidden`) {
			failf(t, "%s: nothing says that no service matches", vp)
		}

		p.shot("add alert with three channels " + vp)
		p.clean("the picker with channels")
	})
}

// The answer of an "is it down" page reads as a sentence, not a word a line.
func TestIsDownAnswerUsesItsWidth(t *testing.T) {
	s := discover(t)

	for _, w := range []int64{1280, 390, 320} {
		p := open(t, sized(w, 800))
		path := "/is-" + s.slug + "-down"
		p.see(path, p.goTo(path), 200, "")

		lines := p.num(`(function(){ var e = document.querySelector('.answer-box .answer'), r = document.createRange(); r.selectNodeContents(e); return Math.round(e.getBoundingClientRect().height / parseFloat(getComputedStyle(e).lineHeight)); })()`)
		width := p.num(`document.querySelector('.answer-box .answer').getBoundingClientRect().width`)

		if most := map[int64]float64{1280: 2, 390: 4, 320: 4}[w]; lines > most || width < float64(w)/2 {
			failf(t, "%s at %d: the answer is %v lines, %vpx wide", path, w, lines, width)
		}

		p.shot(fmt.Sprintf("is down %d", w))
	}
}

// Focus goes into a side panel, also into one the server opened, and leaving
// the edit panel takes it out of the address.
func TestFocusGoesIntoPanels(t *testing.T) {
	atBoth(t, func(t *testing.T, p *tab, vp string) {
		addr := email("focus" + vp)
		p.signIn(addr)
		promote(t, addr, "pro")

		p.goTo("/app/alerts#add-alert")
		p.until(vp+": the cursor is in Add alert's search", `document.activeElement.id === "pick-search"`)

		p.click("pick one", `#add-alert .plist label`)
		p.submit("add", "#pick-submit", 200)

		p.clickThrough("Edit", `a[aria-label^="Edit the"]`)
		p.until(vp+": the cursor is in Edit alert", `document.querySelector("#edit-alert").contains(document.activeElement) && document.activeElement !== document.body`)
		p.run("Escape", waitFor, chromedp.KeyEvent(kb.Escape))
		p.until(vp+": the panel is shut and ?edit is gone", `!document.querySelector("#edit-alert.open") && location.search.indexOf("edit") < 0`)
		p.until(vp+": the cursor is back on the button that opened it", `(document.activeElement.getAttribute("aria-label") || "").indexOf("Edit the") === 0`)

		p.goTo("/app/keys#add-key")
		p.fill("name", "#key-name", strings.Repeat("k", 120))
		p.submit("create", `#add-key button[type="submit"]`, 200)
		p.until(vp+`: the cursor is on the new key's Copy button`, `document.querySelector("#reveal").contains(document.activeElement)`)

		p.goTo("/app/keys")

		if w := p.overflow(); w > 0 {
			failf(t, "%s: a long key name makes the page %vpx too wide", vp, w)
		}

		if !p.is(`[...document.querySelectorAll('#keys .t .r button')].every(function (b) { return b.getBoundingClientRect().right <= innerWidth; })`) {
			failf(t, "%s: a long key name pushes Revoke off the screen", vp)
		}

		p.shot("keys with a long name " + vp)
		p.clean("panels")
	})
}

// reach is where a row's button is to be pressed: in the row, or on a phone in
// the panel that a press on the row opens.
func (p *tab) reach(sel string) string {
	p.t.Helper()

	if !p.is(fmt.Sprintf(`(function(){
		var b = document.querySelector(%q), row = b && b.closest("tr"), open = row && row.querySelector("a.open");
		if (!open || b.checkVisibility()) return false;
		open.id = "opens-the-row";
		return true;
	})()`, sel)) {
		return sel
	}

	p.clickThrough("open the row", "#opens-the-row")

	return ".panel.open .away"
}

// On a phone a press anywhere on an alert or a channel opens it, the box beside
// an alert only picks it, and Enter in the panel saves and never removes.
func TestAPressOnARowOpensIt(t *testing.T) {
	for _, w := range []int64{390, 360, 320} {
		p := open(t, sized(w, 844))
		addr := email(fmt.Sprintf("rows%d", w))
		p.signIn(addr)
		p.must("/app/alerts", url.Values{"service": p.services(2)})

		for _, list := range [][3]string{{"/app/alerts", "#alerts", "#edit-alert"}, {"/app/channels", "#channels", "#edit-channel"}} {
			p.goTo(list[0])

			if !p.is(`[...document.querySelectorAll(` + strconv.Quote(list[1]+" tbody tr") + `)].every(function (row) {
				var r = row.getBoundingClientRect(), hit = document.elementFromPoint(r.left + r.width / 2, r.top + 24), a = row.querySelector("a.open");
				return r.top > innerHeight - 90 || (hit === a && a.getBoundingClientRect().width >= 44 && r.right <= innerWidth);
			})`) {
				failf(t, "%s at %dpx: a press on a row does not open it", list[0], w)
			}

			p.shot(fmt.Sprintf("rows of %s at %d", list[0], w))
			p.clickThrough("open the row", list[1]+" tbody tr:first-child a.open")

			if !p.has(list[2]+".open") || !p.is(`document.querySelector(`+strconv.Quote(list[2]+" button[type=submit]")+`).textContent.trim() === "Save"`) {
				failf(t, "%s at %dpx: the row did not open its panel, or Enter would not save", list[0], w)
			}
		}

		p.fill("the name", "#rename", "On call")
		p.run("Enter", waitFor, chromedp.KeyEvent(kb.Enter))
		p.until("the channel has its name", `!document.querySelector("#edit-channel.open") && document.querySelector("#channels").textContent.indexOf("On call") > 0`)

		p.goTo("/app/alerts")
		p.click("the box", `#alerts tbody tr:first-child td.ck input`)

		if !p.is(`document.querySelector('#alerts tbody tr:first-child td.ck input').checked && location.search === ""`) {
			failf(t, "at %dpx: the box beside an alert does more than pick it", w)
		}
	}
}

// On a phone the message after a removal lies on no button.
func TestToastCoversNoButton(t *testing.T) {
	for _, w := range []int64{390, 320} {
		p := open(t, sized(w, 844))
		addr := email(fmt.Sprintf("toast%d", w))
		p.signIn(addr)
		twoChannels(t, addr)

		p.goTo("/app/channels")
		p.clickThrough("Remove", p.reach(`#channels button[aria-label^="Remove the"]`))
		p.submit("yes", `#ask button[type="submit"]`, 200)

		for _, at := range []string{"0", "200", "100000"} {
			p.run("scroll", waitFor, script(`scrollTo(0, `+at+`)`))

			if !p.is(`(function(){ var t = document.querySelector('#toast').getBoundingClientRect(); return [...document.querySelectorAll('main .row-acts button, main .row-acts a')].every(function (b) { var r = b.getBoundingClientRect(); return !r.width || r.bottom <= t.top || r.top >= t.bottom || r.right <= t.left || r.left >= t.right; }); })()`) {
				failf(t, "at %d, scrolled to %s: the message lies on a row's button", w, at)
			}
		}

		p.run("scroll up", waitFor, script(`scrollTo(0, 0)`))
		p.shot(fmt.Sprintf("channel removed %d", w))
	}
}

// The way past the menu looks like a button when the keyboard reaches it.
func TestSignedInSkipLink(t *testing.T) {
	atBoth(t, func(t *testing.T, p *tab, vp string) {
		p.signIn(email("skip" + vp))
		p.goTo("/app")
		p.run("Tab", waitFor, chromedp.KeyEvent(kb.Tab))
		p.until(vp+": the skip link is shown, styled", `(function(){ var a = document.activeElement, r = a.getBoundingClientRect(), s = getComputedStyle(a); return a.classList.contains("skip") && r.top >= 0 && r.height >= 36 && s.backgroundColor !== "rgba(0, 0, 0, 0)" && parseFloat(s.paddingLeft) >= 12; })()`)
	})
}

// "Add alert" stands before "How to": above it, or to its left where the two
// are side by side.
func TestSetupStepOrderOnAPhone(t *testing.T) {
	for _, w := range []int64{390, 320} {
		p := open(t, sized(w, 844))
		p.signIn(email(fmt.Sprintf("setup%d", w)))
		p.goTo("/app")

		add, how := p.top(`.step a[href="/app/alerts#add-alert"]`), p.top(`.step a[href="/guides/first-alert"]`)
		beside := add == how && p.num(`document.querySelector('.step a[href="/app/alerts#add-alert"]').getBoundingClientRect().right - document.querySelector('.step a[href="/guides/first-alert"]').getBoundingClientRect().left`) <= 0
		if add < 0 || how < 0 || add >= how && !beside {
			failf(t, "at %d: Add alert is at %v and How to at %v", w, add, how)
		}

		p.shot(fmt.Sprintf("get set up %d", w))
	}
}

// On a short screen the menu shows the page one is on.
func TestMenuShowsWhereYouAre(t *testing.T) {
	need(t)

	if adminEmail == "" {
		t.Skip("SMOKE_ADMIN_EMAIL is not set")
	}

	p := open(t, sized(1280, 720))
	p.signIn("lineup-" + adminEmail) // an address has three sign-in emails in 15 minutes
	p.goTo("/admin/digest")

	if !p.is(`(function(){ var r = document.querySelector('.side [aria-current=page]').getBoundingClientRect(); return r.top >= 0 && r.bottom <= innerHeight; })()`) {
		failf(t, "the current item of the menu is below the screen")
	}

	p.shot("admin menu 720")

	// With a draft offer, whose link is one long word, the list of offers
	// fits its card and no button is cut off. In this test and not one of
	// its own: an address has three sign-in emails in 15 minutes.
	p.goTo("/admin/offers?do=new")
	p.fill("new offer", "#of-name", "A draft for the look of the table")
	p.fill("new offer", "#of-code", "LOOKATTHETABLE")
	p.clickThrough("save the draft", `button[value="save"]`)

	if !p.is(`document.querySelector('#open').scrollWidth <= document.querySelector('#open').clientWidth`) {
		failf(t, "/admin/offers: the offers are wider than their card")
	}
}

// At 320px the bottom bar's names stand apart, and in Add alert's list no
// name runs into its status.
func TestNarrowestPhoneSpacing(t *testing.T) {
	p := open(t, sized(320, 700))
	p.signIn(email("narrowest"))

	const apart = `(function(){ var a = [...document.querySelectorAll(SEL)].map(function (e) { var r = document.createRange(); r.selectNodeContents(e); var rs = [...r.getClientRects()].filter(function (x) { return x.width; }); return { l: Math.min(...rs.map(function (x) { return x.left; })), r: Math.max(...rs.map(function (x) { return x.right; })) }; }); return a.every(function (x, i) { return !i || x.l - a[i - 1].r >= 6; }); })()`

	p.goTo("/app")

	if !p.is(strings.Replace(apart, "SEL", `'.bbar a'`, 1)) {
		failf(t, "the names of the dashboard's bar run together")
	}

	p.goTo("/app/alerts#add-alert")

	if !p.is(`[...document.querySelectorAll('#add-alert .popt')].filter(function (o) { return o.querySelector('.pill'); }).every(function (o) {
		var r = document.createRange(); r.selectNodeContents(o.querySelector('.svc')); var p = o.querySelector('.pill').getBoundingClientRect();
		return [...r.getClientRects()].every(function (x) { return !x.width || x.right <= p.left - 6 || x.bottom <= p.top + 1 || x.top >= p.bottom - 1; }); })`) {
		failf(t, "a service's name touches its status")
	}

	p.shot("add alert 320")
	p.goTo("/tools")

	if !p.is(strings.Replace(apart, "SEL", `'.bar > a, .bar summary'`, 1)) {
		failf(t, "the names of the site's bar run together")
	}
}

// The bar's search box keeps its width beside all the row holds, and the link
// that public pages add takes none of it: that one is under More.
func TestBarSearchNotCut(t *testing.T) {
	p := open(t)
	p.goTo("/tools/")
	p.goTo("/incidents")

	if p.has(`.top .nav > a[href="/add"]`) {
		failf(t, "Add your app stands in the row, want it under More")
	}

	// The link is there only with the switch for public pages on; put it where
	// the server would.
	p.run("add the link", waitFor, script(`if (!document.querySelector('.top .nav a[href="/add"]')) {
		var a = document.createElement('a'); a.href = '/add'; a.textContent = 'Add your app';
		document.querySelector('.top .nav .menu').prepend(a); }`))

	if w := p.num(`document.querySelector('#top-q').getBoundingClientRect().width`); w < 198 {
		failf(t, "the search box in the bar is %vpx wide at 1280", w)
	}

	if o := p.overflow(); o > 0 {
		failf(t, "the page is %vpx too wide", o)
	}

	p.shot("bar with Add your app 1280")
}

// Without a script nothing offers what only a script does.
func TestNoScriptHidesScriptButtons(t *testing.T) {
	p := open(t, noScript())
	p.signIn(email("plainzone"))
	p.goTo("/app/settings")

	if p.top("#zone-device") >= 0 {
		failf(t, "“Use this device’s zone” shows without a script")
	}
}
