package smoke

// The walk of the signed-in app and the admin pages: every page and task, at
// three widths, in light and dark. SMOKE_WALK=1 walks all six variants;
// without it one variant runs. Helpers here are prefixed walkA.

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
)

type walkAView struct {
	w, h   int64
	scheme string
}

func (v walkAView) String() string { return fmt.Sprintf("%d-%s", v.w, v.scheme) }

func walkAViews() []walkAView {
	if os.Getenv("SMOKE_WALK") != "1" {
		return []walkAView{{390, 844, "dark"}}
	}

	var out []walkAView

	for _, s := range []string{"light", "dark"} {
		out = append(out, walkAView{390, 844, s}, walkAView{768, 1024, s}, walkAView{1280, 800, s})
	}

	return out
}

// walkANotCovered says plainly that something was not walked.
func walkANotCovered(t *testing.T, v walkAView, what string) {
	t.Helper()
	t.Logf("NOT COVERED: %s: %s", v, what)
}

// walkA is one tab walking in one variant.
type walkA struct {
	*tab
	v walkAView
	// ws is what the sidebar must say on every page of the app: a team or plan.
	ws string
	// stress is set while an unbroken stress string is on the pages, and is
	// said with every defect seen then.
	stress string
}

// template names the page shown the same way whichever address, id or number
// led to it, so that one defect is one defect.
func (p *walkA) template() string {
	path, tab, _ := strings.Cut(p.at(), "?")
	// The invite, remove and leave forms answer on the Team tab.
	if strings.HasPrefix(path, "/app/team/") {
		tab = "tab=team"
	}

	if h := heading(path); h != "" {
		return h + " " + tab
	}

	return path
}

// walkADefect is one defect, however many variants and states show it.
type walkADefect struct {
	first string
	views map[string]bool
	n     int
}

var walkADefects = struct {
	sync.Mutex
	m map[string]*walkADefect
}{m: map[string]*walkADefect{}}

// defect records a product defect. Each is reported once, by walkAReport.
func (p *walkA) defect(key, state, detail string) {
	p.t.Helper()

	msg := state + ": " + detail
	if p.stress != "" {
		msg += " [" + p.stress + "]"
	}

	walkADefects.Lock()

	d := walkADefects.m[key]
	if d == nil {
		d = &walkADefect{first: msg, views: map[string]bool{}}
		walkADefects.m[key] = d
	}

	seen := d.n
	d.views[p.v.String()] = true
	d.n++

	walkADefects.Unlock()

	if seen == 0 {
		p.capture(p.v.String()+" "+state, "fail", "PRODUCT BUG: "+msg, false)
	}
}

// page is the path of the page shown, with its tab.
func (p *walkA) at() string {
	u, err := url.Parse(p.str(`location.href`))
	if err != nil {
		return ""
	}

	if t := u.Query().Get("tab"); t != "" {
		return u.Path + "?tab=" + t
	}

	return u.Path
}

func walkAOpen(t *testing.T, v walkAView) *walkA {
	t.Helper()

	opts := []tabOption{func(c *tabConfig) { c.width, c.height = v.w, v.h }}
	if v.w < 500 {
		opts = []tabOption{phone()}
	}

	p := open(t, opts...)
	p.run("colour scheme "+v.scheme, waitFor, command(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
		Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: v.scheme}},
	}))

	return &walkA{tab: p, v: v}
}

// walkACookie gives the tab a session another tab signed in to.
func (p *walkA) walkACookie(value string) {
	p.t.Helper()
	p.run("set the session cookie", waitFor, command(network.SetCookie, network.SetCookieParams{
		Name: sessionCookie, Value: value, URL: baseURL + "/", HTTPOnly: walkATrue(),
	}))
}

var walkAFindings = struct {
	sync.Mutex
	m map[string]map[string]bool
}{m: map[string]map[string]bool{}}

// walkAProbe looks at what is on screen. In an open side panel it looks at the
// panel only: the page behind it cannot be used.
const walkAProbe = `(function () {
	var out = [], W = document.documentElement.clientWidth, phoneW = W < 500;
	var panel = [...document.querySelectorAll(".panel")].find(e => e.classList.contains("open") || e.matches(":target"));
	var root = panel || document.body;
	function name(e) {
		var s = e.tagName.toLowerCase();
		if (e.id) s += "#" + e.id.replace(/-[0-9]+$/, "-N");
		if (typeof e.className === "string" && e.className.trim()) s += "." + e.className.trim().split(/\s+/).slice(0, 3).join(".");
		var t = (e.getAttribute("aria-label") || e.innerText || e.value || "").replace(/\s+/g, " ").trim();
		return s + " «" + t.slice(0, 50) + "»";
	}
	function shown(e) {
		if (!e.checkVisibility({checkOpacity: true, checkVisibilityCSS: true})) return false;
		var r = e.getBoundingClientRect();
		return r.width > 1 && r.height > 1 && !e.closest(".sr");
	}
	function scroller(e) {
		for (var p = e.parentElement; p && p !== document.body; p = p.parentElement) {
			var o = getComputedStyle(p).overflowX;
			if (o === "auto" || o === "scroll" || (o === "hidden" && !p.matches(".app"))) return p;
		}
		return null;
	}
	var all = [...root.querySelectorAll("*")].filter(e => !e.closest("svg") || e.tagName === "svg").filter(shown);
	var side = document.querySelector(".side");
	all.forEach(function (e) {
		var r = e.getBoundingClientRect(), st = getComputedStyle(e);
		if (side && side.contains(e) && getComputedStyle(side).visibility === "hidden") return;
		if ((r.right > W + 1 || r.left < -1) && !scroller(e) && !(e.parentElement && e.parentElement.getBoundingClientRect().right > W + 1))
			out.push(["offscreen", name(e), Math.round(r.left) + ".." + Math.round(r.right) + " of " + W]);
		var ox = e.scrollWidth - e.clientWidth, oy = e.scrollHeight - e.clientHeight;
		if (e.clientWidth > 0 && ox > 1 && (st.overflowX === "hidden" || st.overflowX === "clip") && e.tagName !== "INPUT")
			out.push([st.textOverflow === "ellipsis" ? "ellipsis" : "clipped", name(e), "x by " + ox]);
		if (e.clientHeight > 0 && oy > 3 && (st.overflowY === "hidden" || st.overflowY === "clip"))
			out.push(["clipped", name(e), "y by " + oy]);
		if (ox > 1 && (st.overflowX === "auto" || st.overflowX === "scroll"))
			out.push(["hscroll", name(e), "content " + e.scrollWidth + " in " + e.clientWidth]);
		var cell = e.closest("td, dd, .pane, .drawer, .stat, .ws, .me, .choice");
		if (cell && cell !== e && !scroller(e) && e.children.length === 0 && (e.innerText || "").trim()) {
			var c = cell.getBoundingClientRect();
			if (r.right > c.right + 1) out.push(["spills", name(e), "past its " + cell.tagName.toLowerCase() + "." + cell.className + " by " + Math.round(r.right - c.right)]);
		}
	});
	// The skip link waits above the screen until the keyboard reaches it: what
	// scrolls off passes behind it, and nobody sees either.
	var waits = e => e.matches(".skip") && e.getBoundingClientRect().bottom <= 0;
	var controls = all.filter(e => e.matches("a[href], button, input:not([type=hidden]), select, textarea, summary") && !e.matches(".scrim, .menu-scrim") && !waits(e));
	// The part of a box that its scrolling ancestors let through.
	function seen(e) {
		var r = e.getBoundingClientRect(), o = {left: r.left, top: r.top, right: r.right, bottom: r.bottom};
		for (var p = e.parentElement; p && p !== document.body; p = p.parentElement) {
			if (getComputedStyle(p).overflowY === "visible") continue;
			var c = p.getBoundingClientRect();
			o.left = Math.max(o.left, c.left); o.right = Math.min(o.right, c.right); o.top = Math.max(o.top, c.top); o.bottom = Math.min(o.bottom, c.bottom);
		}
		return o;
	}
	function box(e) { var l = e.matches("input[type=checkbox], input[type=radio]") && e.closest("label"); return (l || e).getBoundingClientRect(); }
	function inline(e) { return e.tagName === "A" && getComputedStyle(e).display === "inline" && e.parentElement.innerText.trim().length > e.innerText.trim().length + 3; }
	if (phoneW) controls.forEach(function (e) {
		var r = box(e);
		if (!inline(e) && (r.height < 43.5 || r.width < 43.5)) out.push(["small-target", name(e), Math.round(r.width) + "x" + Math.round(r.height)]);
	});
	for (var i = 0; i < controls.length; i++) for (var j = i + 1; j < controls.length; j++) {
		var a = controls[i], b = controls[j];
		if (a.contains(b) || b.contains(a) || inline(a) || inline(b)) continue;
		var x = seen(a), y = seen(b);
		var w = Math.min(x.right, y.right) - Math.max(x.left, y.left), h = Math.min(x.bottom, y.bottom) - Math.max(x.top, y.top);
		if (w > 2 && h > 2 && !a.closest(".side") === !b.closest(".side") && !a.closest(".toast") && !b.closest(".toast"))
			out.push(["overlap", name(a) + " / " + name(b), Math.round(w) + "x" + Math.round(h)]);
	}
	// A bar that stays on the screen: content passes under it as it scrolls.
	function bar(e) {
		for (var p = e; p && p !== document.body; p = p.parentElement) {
			var s = getComputedStyle(p).position;
			if ((s === "fixed" || s === "sticky") && p.getBoundingClientRect().width >= W * 0.9) return p;
		}
		return null;
	}
	// Text that lies under a control: each line of text against each control
	// that is neither its ancestor nor its descendant.
	all.forEach(function (e) {
		// A control's own words against another control is the overlap check.
		if (e.closest("pre, .toast, .sr, option, select, a[href], button, summary, label")) return;
		// An element that cuts its own text off shows none of it past its box.
		var clip = seen(getComputedStyle(e).overflowX === "visible" ? e.parentElement : e);
		[...e.childNodes].filter(n => n.nodeType === 3 && n.textContent.trim()).forEach(function (n) {
			var range = document.createRange(); range.selectNodeContents(n);
			[...range.getClientRects()].forEach(function (t) {
				controls.forEach(function (c) {
					if (c.contains(e) || e.contains(c) || c.closest(".toast") || !c.closest(".side") !== !e.closest(".side") || !c.closest(".topbar") !== !e.closest(".topbar") || bar(c) !== bar(e)) return;
					// A key hint is drawn inside the field it belongs to.
					if (e.tagName === "KBD" && c.tagName === "INPUT" && c.parentElement === e.parentElement) return;
					var b = seen(c);
					var w = Math.min(t.right, b.right, clip.right) - Math.max(t.left, b.left, clip.left), h = Math.min(t.bottom, b.bottom, clip.bottom) - Math.max(t.top, b.top, clip.top);
					if (w > 4 && h > 4) out.push(["covered", name(c) + " over " + name(e), Math.round(w) + "x" + Math.round(h)]);
				});
			});
		});
	});
	function rgb(s) { var m = s.match(/[\d.]+/g); if (!m) return null; var n = m.map(Number); return [n[0], n[1], n[2], n.length > 3 ? n[3] : 1]; }
	function over(f, b) { return [0, 1, 2].map(i => f[i] * f[3] + b[i] * (1 - f[3])).concat(1); }
	function background(e) {
		var stack = [];
		for (var p = e; p; p = p.parentElement) {
			var c = rgb(getComputedStyle(p).backgroundColor);
			if (c && c[3] > 0) { stack.push(c); if (c[3] === 1) break; }
		}
		var bg = [255, 255, 255, 1];
		while (stack.length) bg = over(stack.pop(), bg);
		return bg;
	}
	function lum(c) { var v = c.slice(0, 3).map(x => { x /= 255; return x <= 0.03928 ? x / 12.92 : Math.pow((x + 0.055) / 1.055, 2.4); }); return 0.2126 * v[0] + 0.7152 * v[1] + 0.0722 * v[2]; }
	all.forEach(function (e) {
		if (![...e.childNodes].some(n => n.nodeType === 3 && n.textContent.trim()) || e.closest("[disabled], option, .av")) return;
		var st = getComputedStyle(e), fg = rgb(st.color); if (!fg) return;
		var bg = background(e); fg = over(fg, bg);
		var l1 = lum(fg), l2 = lum(bg), ratio = (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
		var size = parseFloat(st.fontSize), large = size >= 24 || (size >= 18.6 && Number(st.fontWeight) >= 700);
		if (ratio < (large ? 3 : 4.5)) out.push(["contrast", name(e), ratio.toFixed(2) + " fg " + st.color + " bg rgb(" + bg.slice(0, 3).map(Math.round) + ")"]);
	});
	return JSON.stringify(out);
})()`

var walkAWords = regexp.MustCompile(`\s*«[^»]*»|#[A-Za-z0-9-]+|[0-9]+`)

// walkAShape is an element pair without its words, ids and numbers.
func walkAShape(s string) string { return walkAWords.ReplaceAllString(s, "") }

// look is taken of every page and state: it must be clean and must not
// scroll sideways; the rest is collected for a person to read.
func (p *walkA) look(state string, allow ...string) {
	p.t.Helper()

	where := p.v.String() + " " + state

	// Animations (the toast, the menu) are not what is being looked at.
	p.run(where+": settle", waitFor, script(`document.getAnimations().forEach(a => { try { a.finish() } catch (e) {} })`))

	if n := p.overflow(); n > 0 {
		p.defect("sideways "+p.template(), state, fmt.Sprintf("%s scrolls sideways by %v px", p.at(), n))
	}

	var found [][]string
	if err := json.Unmarshal([]byte(p.str(walkAProbe)), &found); err != nil {
		fatalf(p.t, "%s: the probe: %v", where, err)
	}

	for _, f := range found {
		if f[0] == "covered" {
			_, under, _ := strings.Cut(f[1], " over ")
			p.defect("covered "+p.template()+" "+walkAShape(under), state, "text lies under a control: "+f[1]+" ("+f[2]+")")
		}
	}

	walkAFindings.Lock()

	for _, f := range found {
		key := f[0] + " | " + f[1]
		if walkAFindings.m[key] == nil {
			walkAFindings.m[key] = map[string]bool{}
		}

		walkAFindings.m[key][p.v.String()+" "+state+" ("+f[2]+")"] = true
	}

	walkAFindings.Unlock()

	p.page(p.v.String() + " " + state)
	p.clean(where, allow...)
}

func (p *walkA) visit(state, path string, allow ...string) {
	p.t.Helper()

	want := 200
	if len(allow) > 0 {
		fmt.Sscanf(allow[0], "HTTP %d", &want)
	}

	if st := p.goTo(path); st != want {
		failf(p.t, "%s %s: %s answered HTTP %d, want %d", p.v, state, path, st, want)
	}

	p.landedOn(state, path, want)

	p.look(state, allow...)
}

// walkAMoved is where an address that redirects a signed-in person leads.
var walkAMoved = map[string]string{"/alerts": "/app/alerts", "/account": "/app/settings", "/waitlist": "/pricing"}

var walkAAdminHeadings = map[string]string{
	"/admin": "Operations", "/admin/spend": "Spend", "/admin/config": "Config",
	"/admin/waitlist": "Waitlist", "/admin/free-pro": "Free Pro", "/admin/offers": "Offers", "/admin/owners": "Corrections", "/admin/audit": "Audit log", "/admin/digest": "Weekly email",
	"/app/services": "My services",
}

// landedOn checks that the page shown is the one asked for, not the sign-in
// page or another: its path, its heading and, in the app, the sidebar's team.
func (p *walkA) landedOn(state, path string, status int) {
	p.t.Helper()

	want, _, _ := strings.Cut(path, "#")
	want, _, _ = strings.Cut(want, "?")

	if to := walkAMoved[want]; to != "" {
		want = to
	}

	got, _, _ := strings.Cut(p.at(), "?")
	got, _, _ = strings.Cut(got, "#")

	// With own services on, the checks of one's own calls live under them.
	if want == "/app/checks" && got == "/app/services" {
		want = got
	}

	if got != want {
		failf(p.t, "%s %s: %s landed on %s, want %s", p.v, state, path, got, want)
	}

	h1 := p.str(`document.querySelector("h1").textContent.trim()`)
	title := heading(want)

	if status == 200 && walkAAdminHeadings[want] != "" {
		title = walkAAdminHeadings[want]
	}

	if h1 == "" || h1 == "Sign in" || (title != "" && h1 != title) {
		failf(p.t, "%s %s: %s has the heading %q, want %q", p.v, state, path, h1, title)
	}

	if p.ws != "" && (want == "/app" || strings.HasPrefix(want, "/app/")) {
		if ws := p.workspace(); !strings.Contains(ws, p.ws) {
			failf(p.t, "%s %s: the sidebar says %q, want %q", p.v, state, ws, p.ws)
		}
	}
}

// workspace is the team and plan the sidebar names.
func (p *walkA) workspace() string {
	p.t.Helper()

	return p.str(`document.querySelector(".side .ws").textContent.replace(/\s+/g, " ").trim()`)
}

// press clicks a button that loads a page and looks at what came back.
func (p *walkA) press(state, sel string, allow ...string) {
	p.t.Helper()

	st := p.clickThrough(p.v.String()+" "+state, sel)

	want := 200
	if len(allow) > 0 {
		fmt.Sscanf(allow[0], "HTTP %d", &want)
	}

	if st != want {
		failf(p.t, "%s %s: HTTP %d (h1 %q, alert %q), want %d", p.v, state, st, p.h1(), p.alert(), want)
	}

	p.look(state, allow...)
}

// reveal opens a side panel by its link and looks at it.
func (p *walkA) reveal(state, link, panel string) {
	p.t.Helper()

	p.click(p.v.String()+" "+state, link)
	p.until(state+": the panel opens", `document.querySelector(`+q(panel)+`).getBoundingClientRect().width > 0`)
	p.look(state)
}

// says checks the text of the page.
func (p *walkA) says(state, want string) {
	p.t.Helper()

	if got := p.body(); !strings.Contains(got, want) {
		failf(p.t, "%s %s: the page does not say %q", p.v, state, want)
	}
}

// walkAClearProbe looks at each element of a selector whose text or box
// leaves the pane or drawer it is in, and each button that lies over the text
// of another cell of its row. What a wider screen can scroll to inside its
// own box is reachable and is not reported; on a phone, where the tables are
// cards, it is.
const walkAClearProbe = `(function (sel) {
	var out = [], n = 0, phoneW = document.documentElement.clientWidth < 500;
	function rects(e) {
		var all = [], walk = document.createTreeWalker(e, NodeFilter.SHOW_TEXT), t;
		while ((t = walk.nextNode())) { if (!t.textContent.trim()) continue; var r = document.createRange(); r.selectNodeContents(t); all.push.apply(all, r.getClientRects()); }
		return all;
	}
	function scrolls(e, holder) {
		for (var p = e.parentElement; p && p !== holder; p = p.parentElement) {
			var o = getComputedStyle(p).overflowX;
			if ((o === "auto" || o === "scroll") && p.scrollWidth > p.clientWidth + 1 && p.getBoundingClientRect().right <= holder.getBoundingClientRect().right + 1) return true;
		}
		return false;
	}
	document.querySelectorAll(sel).forEach(function (e) {
		if (!e.checkVisibility({checkVisibilityCSS: true})) return;
		n++;
		var holder = e.closest(".ropt, .drawer, .pane"), h = holder.getBoundingClientRect(), label = e.innerText.replace(/\s+/g, " ").trim().slice(0, 40);
		var sec = (e.closest("section[id], .panel[id]") || {}).id || "";
		sec = sec.replace(/-[0-9]+$/, "");
		var past = Math.max(0, ...[e.getBoundingClientRect()].concat(rects(e)).map(r => r.right - h.right));
		var inScroll = scrolls(e, holder);
		if (past > 4 && (phoneW || !inScroll)) out.push(["runs past in " + sec, "«" + label + "» runs " + Math.round(past) + "px past its " + holder.className + (inScroll ? " (reached only by scrolling sideways inside it)" : "")]);
		if (!e.matches("button, a.bt")) return;
		var b = e.getBoundingClientRect(), cell = e.closest("td");
		cell && [...cell.parentElement.cells].filter(c => c !== cell).forEach(function (c) {
			if (rects(c).some(r => Math.min(r.right, b.right) - Math.max(r.left, b.left) > 2 && Math.min(r.bottom, b.bottom) - Math.max(r.top, b.top) > 2))
				out.push(["button over text in " + sec, "«" + label + "» lies over the text «" + c.innerText.replace(/\s+/g, " ").trim().slice(0, 40) + "»"]);
		});
	});
	return JSON.stringify({n: n, out: out});
})`

// clear asserts that what sel names can be read and pressed where it is.
// Nothing matching sel, or a probe that throws, fails.
func (p *walkA) clear(state, sel string) {
	p.t.Helper()

	raw, err := eval[string](p.tab, walkAClearProbe+`(`+q(sel)+`)`)
	if err != nil {
		fatalf(p.t, "%s %s: the probe of %s: %v", p.v, state, sel, err)
	}

	var got struct {
		N   int
		Out [][]string
	}

	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		fatalf(p.t, "%s %s: the probe of %s: %v", p.v, state, sel, err)
	}

	if got.N == 0 {
		failf(p.t, "%s %s: nothing to look at matches %s", p.v, state, sel)
	}

	for _, f := range got.Out {
		p.defect("clear "+p.template()+" "+f[0], state, f[1])
	}
}

// noticed checks the toast a finished task leaves.
func (p *walkA) noticed(state, want string) {
	p.t.Helper()

	if got := p.notice(); !strings.HasPrefix(got, want) {
		failf(p.t, "%s %s: the notice is %q, want %q", p.v, state, got, want)
	}
}

// ask presses a remove button, looks at the question, cancels it, asks again
// and confirms.
func (p *walkA) ask(state, sel string) {
	p.t.Helper()

	p.press(state+", are you sure", p.reach(sel))

	if !p.has("#ask") {
		fatalf(p.t, "%s %s: no question was asked", p.v, state)
	}

	p.clickThrough(state+": Cancel", `#ask .df a`)

	if p.has("#ask") {
		failf(p.t, "%s %s: Cancel did not close the question", p.v, state)
	}

	p.clickThrough(state, p.reach(sel))
	p.press(state+", done", `#ask button[type="submit"]`)
}

// sidebar opens the sidebar where it is folded away.
func (p *walkA) sidebar() {
	p.t.Helper()

	// The menu's button is in the top bar on a tablet, and is "More" in the
	// bottom bar on a phone.
	open := `a.menu-open`
	if p.is(`document.querySelector('.bbar a[href="#menu"]').getBoundingClientRect().width > 0`) {
		open = `.bbar a[href="#menu"]`
	}

	if p.is(`document.querySelector(` + q(open) + `).getBoundingClientRect().width > 0`) {
		p.click(p.v.String()+" open menu", open)
		p.until("the menu opens", `getComputedStyle(document.querySelector(".side")).visibility === "visible" && document.querySelector(".side").getBoundingClientRect().left >= 0`)
		p.look("menu open")
	}
}

// walkAReport fails the test once for each defect, then writes what the probe
// collected, one line a finding.
func walkAReport(t *testing.T) {
	walkADefects.Lock()

	keys := make([]string, 0, len(walkADefects.m))
	for k := range walkADefects.m {
		keys = append(keys, k)
	}

	sort.Strings(keys)

	for _, k := range keys {
		d := walkADefects.m[k]

		views := make([]string, 0, len(d.views))
		for v := range d.views {
			views = append(views, v)
		}

		sort.Strings(views)
		t.Errorf("PRODUCT BUG: %s (seen %d times, in %s)", d.first, d.n, strings.Join(views, ", "))
	}

	walkADefects.Unlock()

	walkAFindings.Lock()
	defer walkAFindings.Unlock()

	var lines []string

	for key, where := range walkAFindings.m {
		var at []string
		for w := range where {
			at = append(at, w)
		}

		sort.Strings(at)

		n := len(at)
		if n > 6 {
			at = at[:6]
		}

		lines = append(lines, fmt.Sprintf("%s | %d: %s", key, n, strings.Join(at, "; ")))
	}

	sort.Strings(lines)

	shots.Lock()
	dir := shotDir()
	shots.Unlock()

	_ = os.WriteFile(filepath.Join(dir, "walk-app-findings.txt"), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

func walkATrue() *bool { b := true; return &b }
