package smoke

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/heapprofiler"
	cdppage "github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

const (
	o3d = `document.querySelector("[data-o3d]")`
	// The view is mounted and has drawn: the script keeps the scene on it.
	mounted3D = `!!(` + o3d + ` && ` + o3d + `.o3d && ` + o3d + `.o3d.scene.size)`
	// How many colours a coarse sample of the canvas holds.
	colours3D = `(() => { const c = document.querySelector(".o3d-stage canvas"), d = c.getContext("2d").getImageData(0, 0, c.width, c.height).data, s = new Set();
		for (let i = 0; i < d.length; i += 4 * 97) s.add(d[i] + "," + d[i+1] + "," + d[i+2]); return s.size; })()`
	// The service the panel shows, or "" at the start.
	heading3D = `(() => { const v = document.querySelector(".o3d-view"); return v.hidden ? "" : v.querySelector("h2").textContent; })()`
	// The links in the panel, and those the page as served holds for an id.
	panel3D = `[...document.querySelectorAll(".o3d-view [data-link]")].map(r => r.dataset.from + ">" + r.dataset.to).sort().join(" ")`
	served  = `fetch(location.pathname).then(r => r.text()).then(t => [...new DOMParser().parseFromString(t, "text/html").querySelectorAll("[data-o3d] [data-link]")]
		.filter(r => r.dataset.to === %ID || r.dataset.from === %ID).map(r => r.dataset.from + ">" + r.dataset.to).sort().join(" "))`
)

// links3D checks that the panel's rows for id are the page's links of id.
func links3D(t *testing.T, p *tab, where, id string) {
	t.Helper()

	want, err := eval[string](p, strings.ReplaceAll(served, "%ID", q(id)))
	if err != nil {
		t.Fatalf("%s: %v", where, err)
	}

	if got := p.str(panel3D); got != want || want == "" {
		failf(t, "%s: the panel holds [%s], the page's links of %s are [%s]", where, got, id, want)
	}
}

// TestMap3D: the picture draws, the panel holds a service's links, search
// finds an app by its name, Escape goes back, and nothing is refused.
func TestMap3D(t *testing.T) {
	for where, opts := range map[string][]tabOption{"1280": nil, "390": {phone()}} {
		for _, path := range []string{"/map", "/affected-by/aws"} {
			at := path + " at " + where
			p := open(t, opts...)
			p.watchCSP()

			p.see(at, p.goTo(path), 200, "")
			p.until(at+": the view mounts", mounted3D)
			p.run(at, waitFor, chromedp.ScrollIntoView(chromedp.CSS(".o3d-stage canvas")))

			if !p.soon(colours3D+` > 30`, 5*time.Second) {
				failf(t, "%s: the canvas is blank: %v colours", at, p.num(colours3D))
			}

			// The canvas takes the view's own colours, not those of the lists, in
			// the theme of the page: light first, as this browser is, then dark.
			names := o3d + `.o3d.scene.theme.text + " " + ` + o3d + `.o3d.scene.theme.text2`
			if got := p.str(names); got != "#17262a #4d5f5c" {
				failf(t, "%s: in the light theme the names on the canvas are %s", at, got)
			}

			p.run(at+": a dark device", waitFor, command(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
				Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "dark"}},
			}))

			if !p.soon(names+` === "#f1f8f5 #b9cbc6"`, 5*time.Second) {
				failf(t, "%s: the names on the canvas are %s", at, p.str(names))
			}

			// A provider's page opens on its provider.
			want := ""
			if path != "/map" {
				want = "AWS"

				links3D(t, p, at+" as opened", "aws")

				// Another service down at the same time shows no trouble beside
				// it, unless one of the two names the other as the cause.
				got := p.str(`(() => { const s = ` + o3d + `.o3d.scene, n = s.w.by.anthropic, l = n.link.find(l => l.to === "aws"), was = [n.state, l.nm];
					n.state = "major-outage"; l.nm = false; const alone = s.stateOf(n);
					l.nm = true; const named = s.stateOf(n);
					[n.state, l.nm] = was; return alone + " " + named; })()`)
				if got != "past major-outage" {
					failf(t, "%s: beside AWS a service that is down shows %q alone and named", at, got)
				}

				p.click(at, ".o3d-view .o3d-back")
			}

			p.until(at+": the start of the panel", heading3D+` === ""`)

			if want != "" && !strings.HasSuffix(p.location(), "#all") {
				failf(t, "%s: All services is at %s", at, p.location())
			}

			// Search finds an app by its own name.
			p.run(at+": search", waitFor, chromedp.SendKeys(chromedp.CSS(".o3d-search input"), "ChatGPT"))

			if got := p.str(`[...document.querySelectorAll(".o3d-search [role=option] b")].map(b => b.textContent).join()`); !strings.Contains(got, "OpenAI") {
				failf(t, "%s: searching ChatGPT offers %q", at, got)
			}

			p.run(at+": pick", waitFor, chromedp.KeyEvent(kb.Enter))
			p.until(at+": OpenAI is picked", heading3D+` === "OpenAI"`)
			links3D(t, p, at+" picked", "openai")
			p.until(at+": the other one is drawn", colours3D+` > 30`)

			if over := p.overflow(); over > 0 {
				bug(t, "%s: the page scrolls sideways by %vpx", at, over)
			}

			p.page("3d " + strings.Trim(strings.ReplaceAll(path, "/", " "), " ") + " " + where)

			p.run(at+": Escape", waitFor, chromedp.Focus(chromedp.CSS(".o3d-stage")), chromedp.KeyEvent(kb.Escape))
			p.until(at+": Escape goes back", heading3D+` === ""`)

			if b := p.blocked(); b != "" {
				failf(t, "%s: the policy refused %s", at, b)
			}

			p.clean(at)
		}
	}
}

// arrows3D says of each arrowhead drawn for the picked service: its link,
// whether its tip is nearer to what is used than to the user, and whether it
// points at what is used.
const arrows3D = `(() => { const s = ` + o3d + `.o3d.scene, far = (a, n) => Math.hypot(a.x - n.sx, a.y - n.sy);
	return s.heads.filter(a => !a.faint).map(a => { const used = s.w.by[a.l.to], user = s.w.by[a.l.from];
		return a.l.from + ">" + a.l.to + " " + (far(a, used) < far(a, user)) + " " + (a.dx * (used.sx - a.x) + a.dy * (used.sy - a.y) > 0); }).sort().join(", "); })()`

// astray3D turns the picture to the yaw given, draws it, and lists the heads
// of the picked service's lines that do not point at the used dot, with how
// many lines there are and how many heads.
const astray3D = `(() => { const o = ` + o3d + `.o3d, s = o.scene; s.to.yaw = s.cam.yaw = %v; s.settle();
	s.draw(document.querySelector(".o3d-stage canvas").getContext("2d"), s.size[0], s.size[1], Math.min(devicePixelRatio, 2));
	const lines = s.w.links.filter(l => l.want), heads = s.heads.filter(a => !a.faint), astray = heads.filter(a => { const u = a.l.a, x = u.sx - a.x, y = u.sy - a.y;
		return !((a.dx * x + a.dy * y) / (Math.hypot(x, y) || 1) > 0.25); }).map(a => a.l.from + ">" + a.l.to);
	o.wake(); return lines.length > 0 && heads.length === lines.length && !astray.length ? "" : heads.length + " heads for " + lines.length + " lines, astray: " + astray.join(" "); })()`

// lights3D watches the small lights for some frames: how often one moved
// towards the used end of its line, and how often towards the user.
const lights3D = `new Promise(done => { const s = ` + o3d + `.o3d.scene, last = new Map(); let on = 0, back = 0, n = 0;
	// how far along the line from the used end (0) to the user's
	const at = a => { let best = 0, bd = 1e9; const p = a.l.s;
		for (let i = 0; i < p.length - 1; i++) { const x = p[i + 1][0] - p[i][0], y = p[i + 1][1] - p[i][1], u = Math.max(0, Math.min(1, ((a.x - p[i][0]) * x + (a.y - p[i][1]) * y) / (x * x + y * y || 1))), d = Math.hypot(p[i][0] + x * u - a.x, p[i][1] + y * u - a.y);
			if (d < bd) { bd = d; best = i + u; } }
		return best; };
	(function frame() { const now = new Map(); s.lights.forEach(a => now.set(a.l, at(a)));
		now.forEach((v, l) => { if (last.has(l)) { const d = v - last.get(l); if (d < -0.05) on++; else if (d > 0.05) back++; } });
		last.clear(); now.forEach((v, l) => last.set(l, v));
		if (++n < 90) requestAnimationFrame(frame); else done(on + " " + back); })(); })`

// TestMap3DArrows: a picked service's lines carry an arrowhead at the used
// end, pointing at it, with motion reduced too, and the lights run from the
// user to what it uses.
func TestMap3DArrows(t *testing.T) {
	const want = "vercel-ai-gateway>anthropic true true, vercel-ai-gateway>aws true true, vercel-ai-gateway>bedrock true true, " +
		"vercel-ai-gateway>google-cloud true true, vercel-ai-gateway>vercel true true"

	for where, opts := range map[string][]tabOption{"1280": nil, "390": {phone()}} {
		for _, reduce := range []string{"no-preference", "reduce"} {
			at := "arrows at " + where + ", " + reduce
			p := open(t, opts...)
			p.run(at, waitFor, command(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
				Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: reduce}},
			}))
			p.see(at, p.goTo("/map#vercel-ai-gateway"), 200, "Who uses whom")
			p.until(at+": the view mounts", mounted3D)
			p.run(at, waitFor, chromedp.ScrollIntoView(chromedp.CSS(".o3d-stage canvas")))

			if !p.soon(arrows3D+` === `+q(want), 8*time.Second) {
				failf(t, "%s: the arrows are %q", at, p.str(arrows3D))
			}

			if got := p.str(o3d + `.querySelector(".o3d-legend").textContent`); !strings.Contains(got, "An arrow points from a service to what it uses.") {
				failf(t, "%s: the key is %q", at, got)
			}

			got, err := eval[string](p, lights3D)
			if err != nil {
				t.Fatalf("%s: %v", at, err)
			}

			var on, back int
			if _, err := fmt.Sscan(got, &on, &back); err != nil {
				t.Fatalf("%s: %q: %v", at, got, err)
			}

			switch {
			case reduce == "reduce" && on+back != 0:
				failf(t, "%s: lights move: %s", at, got)
			case reduce != "reduce" && (on < 20 || back != 0):
				failf(t, "%s: lights moved %d times to what is used and %d times back", at, on, back)
			}

			p.clean(at)
		}
	}
}

// TestMap3DArrowsAtEveryTurn: however the picture is turned, a head points at
// the dot of what is used, also on a level line seen end-on.
func TestMap3DArrowsAtEveryTurn(t *testing.T) {
	for where, opts := range map[string][]tabOption{"1280": nil, "390": {phone()}} {
		for _, id := range []string{"vercel-ai-gateway", "vercel", "neon", "supabase", "aws", "openrouter"} {
			at := id + " at " + where
			p := open(t, opts...)
			p.run(at, waitFor, command(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
				Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}},
			}))
			p.see(at, p.goTo("/map#"+id), 200, "Who uses whom")
			p.until(at+": the view mounts", mounted3D)
			p.run(at, waitFor, chromedp.ScrollIntoView(chromedp.CSS(".o3d-stage canvas")))
			time.Sleep(500 * time.Millisecond) // the fonts, and the first frames

			// As first shown, then all the way round.
			first := p.num(o3d + `.o3d.scene.cam.yaw`)

			for k := range 16 {
				yaw := first + float64(k)*math.Pi/8
				if got := p.str(fmt.Sprintf(astray3D, yaw)); got != "" {
					failf(t, "%s, turned to %.2f: %s", at, yaw, got)
				}
			}

			p.clean(at)
		}
	}
}

// TestMap3DReducedMotion: with reduced motion the picture stands still.
func TestMap3DReducedMotion(t *testing.T) {
	frame := `document.querySelector(".o3d-stage canvas").toDataURL()`

	for _, reduce := range []string{"reduce", "no-preference"} {
		p := open(t)
		p.run("motion "+reduce, waitFor, command(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
			Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: reduce}},
		}))
		p.see("/map", p.goTo("/map"), 200, "Who uses whom")
		p.until("the view mounts", mounted3D)
		time.Sleep(2500 * time.Millisecond) // past the opening animation and the fonts

		a := p.str(frame)
		time.Sleep(1200 * time.Millisecond)

		if same := a == p.str(frame); same != (reduce == "reduce") {
			failf(t, "%s: two frames 1.2 s apart are the same: %v", reduce, same)
		}

		p.clean("/map " + reduce)
	}
}

// TestMap3DWithoutScripts: the same facts are plain lists.
func TestMap3DWithoutScripts(t *testing.T) {
	shown := func(sel string) string {
		return `[...document.querySelectorAll(` + q(sel) + `)].filter(e => e.getBoundingClientRect().height > 0).length`
	}

	// Scripts are off for the page; the test's own questions still run.
	for _, path := range []string{"/map", "/affected-by/aws"} {
		p := open(t, noScript())
		p.see(path, p.goTo(path), 200, "")

		sel := "[data-links] [data-link] summary"
		if path != "/map" {
			sel = "[data-rest] li"
		}

		if n := p.num(shown(sel)); n < 3 {
			failf(t, "%s with no script: %v rows are visible", path, n)
		}

		if n := p.num(shown("[data-nodes] li, .o3d-stage")); n != 0 {
			failf(t, "%s with no script: %v parts of the picture show", path, n)
		}

		if over := p.overflow(); over > 0 {
			bug(t, "%s with no script: the page scrolls sideways by %vpx", path, over)
		}

		p.page("3d no script " + strings.Trim(strings.ReplaceAll(path, "/", " "), " "))
		p.clean(path + " with no script")
	}
}

// counted keeps count of what a mount can leave behind.
const counted = `(function () {
	const live = window.__live = { listeners: new Set(), observers: new Set(), frames: new Set(), old: [] };
	const watched = t => t === window || t === document || (window.MediaQueryList && t instanceof MediaQueryList);
	const add = EventTarget.prototype.addEventListener, remove = EventTarget.prototype.removeEventListener;
	const ids = new WeakMap(); let n = 0;
	const id = o => ids.get(o) || (ids.set(o, ++n), n);
	const key = (t, type, f) => id(t) + " " + type + " " + id(f);
	EventTarget.prototype.addEventListener = function (type, f, o) { if (f && watched(this)) live.listeners.add(key(this, type, f)); return add.call(this, type, f, o); };
	EventTarget.prototype.removeEventListener = function (type, f, o) { if (f && watched(this)) live.listeners.delete(key(this, type, f)); return remove.call(this, type, f, o); };
	for (const name of ["ResizeObserver", "IntersectionObserver", "MutationObserver"]) {
		const O = window[name];
		window[name] = class extends O {
			observe(...a) { live.observers.add(this); return super.observe(...a); }
			disconnect() { live.observers.delete(this); return super.disconnect(); }
		};
	}
	const raf = window.requestAnimationFrame.bind(window), cancel = window.cancelAnimationFrame.bind(window);
	window.requestAnimationFrame = f => { const i = raf(t => { live.frames.delete(i); f(t); }); live.frames.add(i); return i; };
	window.cancelAnimationFrame = i => { live.frames.delete(i); cancel(i); };
})();`

// TestMap3DFollowsTheRefresh is I97: newer lists from the live refresh are
// drawn where the old ones were, with the same service, camera and focus, not
// while the visitor is in the middle of something, and leaving nothing behind.
func TestMap3DFollowsTheRefresh(t *testing.T) {
	p := open(t, fastPoll())
	p.run("count", waitFor, command(cdppage.AddScriptToEvaluateOnNewDocument, cdppage.AddScriptToEvaluateOnNewDocumentParams{Source: counted}))
	p.see("/map", p.goTo("/map#openai"), 200, "Who uses whom")
	p.until("OpenAI is shown", mounted3D+` && `+heading3D+` === "OpenAI"`)

	version := p.str(o3d + `.dataset.version`)
	// The server's data has not moved, so the old section is made to look old.
	stale := func() {
		p.str(`(` + o3d + `.dataset.version = "stale", window.__was = ` + o3d + `, "")`)
	}
	renewed := o3d + ` !== window.__was && ` + o3d + `.dataset.version === ` + q(version) + ` && ` + mounted3D

	// Pressed while the floors are still rising, which used to stop the picture.
	p.run("turn", waitFor, chromedp.Click(chromedp.CSS(`.o3d-btn[aria-label="Turn right"]`)), chromedp.Click(chromedp.CSS(`.o3d-btn[aria-label="Zoom in"]`)))
	p.until("the camera arrives", `["yaw", "pitch", "zoom"].every(k => Math.abs(`+o3d+`.o3d.scene.cam[k] - `+o3d+`.o3d.scene.to[k]) < 0.001)`)

	cam := `["yaw", "pitch", "zoom"].map(k => ` + o3d + `.o3d.scene.cam[k].toFixed(2)).join()`
	before, y := p.str(cam), p.num(`scrollY`)

	stale()
	p.until("the refresh mounts the newer section", renewed)

	if got := p.str(heading3D); got != "OpenAI" {
		failf(t, "after a refresh the panel shows %q", got)
	}

	if got := p.str(cam); got != before {
		failf(t, "after a refresh the camera is %s, was %s", got, before)
	}

	if got := p.str(`document.activeElement.getAttribute("aria-label")`); got != "Zoom in" {
		failf(t, "after a refresh the focus is on %q", got)
	}

	if got := p.num(`scrollY`); got != y {
		failf(t, "after a refresh the page scrolled from %v to %v", y, got)
	}

	links3D(t, p, "after a refresh", "openai")

	// A row that is open is being read: the newer lists wait for it.
	p.click("open a row", ".o3d-view [data-link] summary")
	stale()
	time.Sleep(1500 * time.Millisecond)

	if !p.is(o3d + ` === window.__was && !!document.querySelector(".o3d-view details[open]")`) {
		failf(t, "a refresh closed the row the visitor was reading")
	}

	p.click("close the row", ".o3d-view [data-link] summary")
	p.until("the newer section follows the row", renewed)

	// So is a search being typed.
	p.run("type", waitFor, chromedp.SendKeys(chromedp.CSS(".o3d-search input"), "Cla"))
	stale()
	time.Sleep(1500 * time.Millisecond)

	if got := p.str(`document.querySelector(".o3d-search input").value`); got != "Cla" || !p.is(o3d+` === window.__was`) {
		failf(t, "a refresh took the search: %q", got)
	}

	p.run("leave the search", waitFor, chromedp.Focus(chromedp.CSS(".o3d-stage")))
	p.until("the newer section follows the search", renewed)

	// A hundred refreshes leave what one leaves. The page's own poll is
	// stopped first, so the two counts are of the same page.
	p.str(`(document.querySelector("#live").removeAttribute("hx-get"), "")`)

	many := func(n int) string {
		got, err := eval[string](p, `(async () => {
			const html = await (await fetch(location.pathname)).text();
			for (let i = 0; i < `+strconv.Itoa(n)+`; i++) {
				const was = document.querySelector("[data-o3d]");
				window.__live.old.push(new WeakRef(was)); was.dataset.version = "stale";
				document.body.dispatchEvent(new CustomEvent("htmx:beforeSwap", { bubbles: true, detail: { xhr: { status: 200, responseText: html } } }));
				await new Promise(r => setTimeout(r, 30));
			}
			window.__was = null;
			await new Promise(r => setTimeout(r, 300));
			const l = window.__live;
			return [l.listeners.size, l.observers.size, Math.min(l.frames.size, 1), document.querySelectorAll("[data-o3d]").length, document.querySelectorAll(".o3d-stage").length].join(" ");
		})()`)
		if err != nil {
			t.Fatalf("%d refreshes: %v", n, err)
		}

		return got
	}

	one := many(1)

	var after string
	for range 4 {
		after = many(25)
	}

	if after != one {
		failf(t, "listeners, observers, frames, sections, stages: %s after one refresh, %s after a hundred more", one, after)
	}

	p.run("collect", waitFor, command(heapprofiler.CollectGarbage, cdp.Empty{}))

	if n := p.num(`window.__live.old.filter(r => r.deref()).length`); n > 3 {
		failf(t, "%v of %v old sections are still held", n, p.num(`window.__live.old.length`))
	}

	p.clean("/map refreshed")
}

// TestMap3DProviderPageRefresh: a provider's page refreshes what is above the
// picture and what is below it, and the picture keeps its service.
func TestMap3DProviderPageRefresh(t *testing.T) {
	p := open(t, fastPoll())
	p.see("/affected-by/aws", p.goTo("/affected-by/aws"), 200, "AWS")
	p.until("AWS is shown", mounted3D+` && `+heading3D+` === "AWS"`)

	version := p.str(o3d + `.dataset.version`)
	p.str(`(window.__was = [` + o3d + `, document.querySelector("#live"), document.querySelector("#live-after")], window.__was[0].dataset.version = "stale", "")`)
	p.until("all three are renewed", `window.__was.every(e => !e.isConnected) && `+o3d+`.dataset.version === `+q(version)+` && `+mounted3D)

	if got := p.str(heading3D); got != "AWS" {
		failf(t, "after a refresh the panel shows %q", got)
	}

	if !p.is(`document.querySelectorAll("#live-after").length === 1 && document.querySelector("#live-after").textContent.includes("How we know")`) {
		failf(t, "How we know is not once below the picture")
	}

	p.clean("/affected-by/aws refreshed")
}
