package smoke

// Every task a signed-out visitor can do, performed at each width and colour
// scheme, with a picture and a layout check of the state it ends in.

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

type walkVTask struct {
	name string
	do   func(t *testing.T, p *tab, v walkVVariant, n int)
}

// walkVSee waits for a state, then checks and photographs it.
func walkVSee(t *testing.T, p *tab, v walkVVariant, step, js string) {
	t.Helper()

	p.until(step+" at "+v.tag(), js)
	walkVLook(t, p, v, step)
}

// walkVVisible clicks the first element of sel that is on the screen.
func walkVClickShown(p *tab, step, sel string) {
	p.t.Helper()
	p.until(step+": a visible "+sel, `[...document.querySelectorAll(`+q(sel)+`)].some(e => e.checkVisibility())`)
	p.str(`(document.querySelectorAll("[data-walk]").forEach(e => e.removeAttribute("data-walk")), [...document.querySelectorAll(` + q(sel) + `)].find(e => e.checkVisibility()).setAttribute("data-walk", "1"), "")`)
	p.click(step, `[data-walk="1"]`)
}

// walkVSlug is a different service for each variant and use, so that no
// visitor limit and no earlier report is what a task meets.
func walkVSlug(t *testing.T, n int) string {
	s := discover(t)

	return s.slugs[n%len(s.slugs)]
}

// walkVCategories is the list of categories on /tools that can be seen.
func walkVCategories(p *tab) string {
	if p.is(`!!document.querySelector("nav.side")?.checkVisibility()`) {
		return `nav.side`
	}

	return `[aria-label="Category"]`
}

// walkVPress presses the button a mailed link's page asks for, where it has
// one. Opening such a link may act by itself instead.
func walkVPress(p *tab, what string) {
	const button = `form[method="post"][action^="/newsletter/"] button[type="submit"]`

	if p.is(`!!document.querySelector(` + q(button) + `)`) {
		p.clickThrough(what, button)
	}
}

func walkVTasks() []walkVTask {
	thanked := `[...document.querySelectorAll('[role="status"]')].some(e => e.textContent.includes("your report is counted"))`

	return []walkVTask{
		{"menu", func(t *testing.T, p *tab, v walkVVariant, n int) {
			p.goTo("/")

			if p.is(`!!document.querySelector('nav[aria-label="Main, mobile"] a[href="/tools"]')?.checkVisibility()`) {
				// A bar that is always on the screen.
				p.clickThrough("bar: Tools", `nav[aria-label="Main, mobile"] a[href="/tools"]`)
			} else if p.is(`!!document.querySelector("details.mobile-nav")?.checkVisibility()`) {
				p.click("open the menu", "details.mobile-nav summary")
				walkVSee(t, p, v, "task menu open", `document.querySelector("details.mobile-nav").open`)
				p.clickThrough("menu: Tools", `nav[aria-label="Main, mobile"] a[href="/tools"]`)
			} else {
				p.clickThrough("header: Tools", `nav[aria-label="Main"] a[href="/tools"]`)
			}

			walkVSee(t, p, v, "task menu to tools", `location.pathname === "/tools"`)
		}},
		{"search", func(t *testing.T, p *tab, v walkVVariant, n int) {
			p.goTo("/")
			p.click("home search", "#provider-search")
			p.fill("home search", "#provider-search", "cloud")
			// Press elsewhere first: on a phone the list of suggestions lies
			// over the button.
			p.click("close the suggestions", "h1")
			p.clickThrough("home search: Check status", `form[action="/tools"] button[type="submit"]`)
			walkVSee(t, p, v, "task search results",
				`location.pathname === "/tools" && location.search === "?q=cloud" && [...document.querySelectorAll("#matches a")].some(a => a.textContent.includes("Cloudflare"))`)
			p.goTo("/tools")
			p.fill("tools search", "#tools-q", "zzznothing")
			p.clickThrough("tools search: Find", `form[action="/tools"] button[type="submit"]`)
			walkVSee(t, p, v, "task search finds nothing",
				`location.search === "?q=zzznothing" && !document.querySelector("#matches") && /(No service matches|We don’t track) “zzznothing”/.test(document.body.innerText)`)
		}},
		{"filter", func(t *testing.T, p *tab, v walkVVariant, n int) {
			p.goTo("/tools")
			// Chips, or a side menu in their place on a wide screen.
			chip := walkVCategories(p) + ` a:nth-of-type(2)`
			p.click("category chip", chip)
			walkVSee(t, p, v, "task category chosen",
				`location.pathname.startsWith("/tools/") && document.querySelector(`+q(chip+"[aria-current]")+`) && document.querySelector("#live a")`)

			// The first category long enough to have a second page.
			paged, err := eval[string](p, `(async function () {
				for (const a of document.querySelectorAll('[aria-label="Category"] a')) {
					const h = await (await fetch(a.href)).text();
					if (h.includes('rel="next"')) return new URL(a.href).pathname;
				}
				return "";
			})()`)
			if err != nil {
				failf(t, "read the categories: %v", err)
			}

			if paged == "" {
				walkVNotCovered(t, "the second page of a category: no category of the sample catalog has one")
			} else {
				p.goTo(paged)
				p.click("next page", `nav[aria-label="Pages"] a[rel="next"]`)
				walkVSee(t, p, v, "task category page two", `location.search.includes("page=2") && document.querySelector('a[rel="prev"]')`)
			}

			p.goTo("/tools")
			p.click("open Is it down", "#down-checks summary")
			walkVSee(t, p, v, "task is it down list open", `document.querySelector("#down-checks").open`)
		}},
		{"tabs", func(t *testing.T, p *tab, v walkVVariant, n int) {
			s := discover(t)

			for _, pg := range []struct{ path, label string }{
				{"/fastest-llm-api", "Gateway"}, {"/status/" + s.slug, "Range"},
				{"/status/" + s.slug + "/" + s.model, "Range"}, {"/fastest-llm-api", "Region"},
			} {
				p.goTo(pg.path)
				sel := `[aria-label="` + pg.label + `"].seg a:not([aria-current])`

				was := p.location()
				p.click(pg.path+" "+pg.label+" tab", sel)
				walkVSee(t, p, v, "task tab "+pg.label+" on "+pg.path, `location.href !== `+q(baseURL+was))
			}
		}},
		{"report-home", func(t *testing.T, p *tab, v walkVVariant, n int) {
			p.goTo("/")
			p.click("hero: Report a problem", `a[href="#report"]`)
			walkVSee(t, p, v, "task report panel open", `document.querySelector("#report").checkVisibility()`)
			i := strconv.Itoa(n % 4)
			slug := p.str(`[...document.querySelectorAll('#report form[action^="/report/"]')].filter(f => !f.closest("details"))[` + i + `].getAttribute("action").slice(8)`)
			p.click("report "+slug, "#report-ask-"+slug+" button")
			walkVSee(t, p, v, "task reported from home", thanked)

			// The count beside the answer stays inside the panel and reads
			// as a line or two, not a word to a line.
			if bad := p.str(`[...document.querySelectorAll("#report-ask-` + slug + `")].map(function (e) {
				var c = e.parentElement.querySelector("[data-reports]"); if (!c) return "";
				var r = c.getBoundingClientRect(), box = document.querySelector("#report").getBoundingClientRect();
				return r.right > box.right - 1 || r.height > 60 ? "the count is " + Math.round(r.width) + "x" + Math.round(r.height) + "px and ends " + Math.round(r.right - box.right) + "px past the panel" : "";
			}).join("")`); bad != "" {
				walkVBug(t, "report count", "home report at %s: %s", v.tag(), bad)
			}

			// Taking it back, where the answer offers that.
			if p.has("#report-ask-" + slug + ` form[action$="/undo"] button`) {
				p.click("undo", "#report-ask-"+slug+` form[action$="/undo"] button`)
				walkVSee(t, p, v, "task report on home undone", `document.body.innerText.includes("taken back")`)
			} else {
				failf(t, "home report at %s: no Undo after reporting %s", v.tag(), slug)
			}
		}},
		{"report-isdown", func(t *testing.T, p *tab, v walkVVariant, n int) {
			slug := walkVSlug(t, n+7)
			p.goTo("/is-" + slug + "-down")

			p.click("I’m having a problem", `form[hx-post="/report/`+slug+`"] button`)
			walkVSee(t, p, v, "task reported from is-down", thanked)

			if !p.has(`form[action="/report/` + slug + `/undo"] button`) {
				failf(t, "/is-%s-down at %s: no Undo after reporting", slug, v.tag())
				return
			}

			p.click("undo", `form[action="/report/`+slug+`/undo"] button`)
			walkVSee(t, p, v, "task report on is-down undone", `document.body.innerText.includes("taken back")`)
		}},
		{"report-find", func(t *testing.T, p *tab, v walkVVariant, n int) {
			p.goTo("/")
			p.click("hero: Report a problem", `a[href="#report"]`)
			p.fill("report another", "#report-q", "a")
			p.clickThrough("report another: Find", `#report-search button[type="submit"]`)
			walkVSee(t, p, v, "task report find results",
				`location.pathname === "/report" && document.body.innerText.includes("Services that match “a”") && document.querySelector('[id^="report-find-"] button')`)
			p.click("report a found service", `[id^="report-find-"] button`)
			walkVSee(t, p, v, "task reported from search", thanked)
		}},
		{"suggest", func(t *testing.T, p *tab, v walkVVariant, n int) {
			p.goTo("/tools")
			p.fill("suggest", "#suggest-name", unique("Walk service"))
			p.clickThrough("suggest", `form[action="/suggest"] button[type="submit"]`)
			walkVSee(t, p, v, "task suggested", `location.search.includes("suggested=1")`)
		}},
		{"newsletter", func(t *testing.T, p *tab, v walkVVariant, n int) {
			addr := email("walk-news")
			p.goTo("/")

			// The weekly email may be folded under the alerts block.
			const fold = `#weekly-box:not([open]) > summary`
			if p.is(`!!document.querySelector(` + q(fold) + `)`) {
				p.click("open the weekly email", fold)
			}

			p.fill("newsletter", "#alert-email", addr)
			p.clickThrough("newsletter", `form[action="/newsletter"] button[type="submit"]`)
			walkVSee(t, p, v, "task newsletter check inbox", `document.body.innerText.includes("Check your inbox")`)
			confirm := mail(t, addr, "/newsletter/confirm?token=")
			p.goTo(confirm)
			walkVPress(p, "confirm the weekly email")
			walkVSee(t, p, v, "task newsletter confirmed", `document.body.innerText.includes("You are subscribed")`)
			p.goTo(strings.Replace(confirm, "/newsletter/confirm?", "/newsletter/unsubscribe?", 1))
			walkVPress(p, "stop the weekly email")
			walkVSee(t, p, v, "task newsletter unsubscribed", `document.body.innerText.includes("You are unsubscribed")`)
		}},
		// run.sh never runs this task: its default server has these features
		// live, and --coming-soon runs TestComingSoon alone. It runs only
		// with `go test` by hand against a coming-soon server.
		{"waitlist", func(t *testing.T, p *tab, v walkVVariant, n int) {
			if os.Getenv("SMOKE_COMING_SOON") != "1" {
				walkVNotCovered(t, "joining the waitlist: nothing is coming soon on this server")
				return
			}

			s := discover(t)

			for _, path := range []string{"/waitlist?feature=plan_pro", "/waitlist?feature=alerts&service=" + s.slug, "/waitlist?feature=weekly_email"} {
				p.goTo(path)
				walkVLook(t, p, v, "task waitlist form "+path)
				p.fill("waitlist", "#waitlist-email", email("walk-wait"))
				p.click("join the waitlist", `form[action="/waitlist"] button[type="submit"]`)
				walkVSee(t, p, v, "task waitlist joined "+path, `document.body.innerText.includes("on the list")`)
				p.clean(path)
			}
		}},
		{"tooltip", func(t *testing.T, p *tab, v walkVVariant, n int) {
			if v.width >= 500 {
				return // a tap is how a phone user meets a tooltip
			}

			s := discover(t)

			// look reports a tooltip a tap has opened that is wider than the
			// screen.
			look := func(where string) {
				t.Helper()

				if !p.is(`document.querySelector("[data-tip]:hover, [data-tip]:focus-visible")`) {
					return
				}

				p.shot("task tooltip after a tap " + where + " " + v.tag())

				if over := p.overflow(); over > 0 {
					walkVBug(t, "tooltip", "%s at %s: the tooltip a tap opens is wider than the screen (the page scrolls sideways by %vpx)", where, v.tag(), over)
				}
			}

			// Choosing a category puts a tile under the finger.
			p.goTo("/tools")
			p.run("tap a category", waitFor, chromedp.Tap(chromedp.CSS(walkVCategories(p)+` a:nth-of-type(2)`)))
			p.until("the category is shown", `location.pathname.startsWith("/tools/")`)
			time.Sleep(300 * time.Millisecond)
			look("on /tools after choosing a category")

			// Tips that are not on a link: a tap shows them and goes nowhere.
			tapped := 0

			for _, path := range []string{"/", "/status/" + s.slug, "/is-" + s.slug + "-down", "/tools/" + s.category} {
				p.goTo(path)

				for i := range 3 {
					found := p.str(`(function () {
						document.querySelectorAll("[data-walk]").forEach(e => e.removeAttribute("data-walk"));
						var all = [...document.querySelectorAll("[data-tip]")].filter(e => !e.closest("a,button") && e.checkVisibility());
						var e = all[[0, Math.floor(all.length / 2), all.length - 1][` + strconv.Itoa(i) + `]];
						if (e) e.setAttribute("data-walk", "1");
						return e ? "1" : "";
					})()`)
					if found == "" {
						break
					}

					p.run("tap a tip", waitFor, chromedp.Tap(chromedp.CSS(`[data-walk="1"]`)))
					time.Sleep(150 * time.Millisecond)
					look("on " + path)

					tapped++
				}
			}

			if tapped == 0 {
				walkVNotCovered(t, "tooltips by tap: no tip outside a link on these pages")
			}
		}},
		{"contribute", func(t *testing.T, p *tab, v walkVVariant, n int) {
			p.goTo("/contribute")

			if n%2 == 0 {
				p.click("help with the code", `input[value="code"]`)
			}

			p.fill("contribute", "#contribute-email", email("walk-give"))
			p.fill("contribute", "#contribute-provider", "OpenAI")
			p.fill("contribute", "#contribute-note", "A test offer.")
			p.clickThrough("send my offer", `form[action="/contribute/send"] button[type="submit"]`)
			walkVSee(t, p, v, "task contribute sent", `document.body.innerText.includes("We have your offer")`)
		}},
		{"signin", func(t *testing.T, p *tab, v walkVVariant, n int) {
			addr := email("walk-signin")
			p.goTo("/signin")
			p.fill("sign in", "#signin-email", addr)
			p.clickThrough("email me a link", `form[action="/signin"] button[type="submit"]`)
			walkVSee(t, p, v, "task sign-in link requested", `document.body.innerText.includes("Check your inbox")`)

			// An icon is drawn as an outline, not a black block. The page may
			// have none.
			if fill := p.str(`[...document.querySelectorAll("main svg.i, .ic-tile svg")].map(s => getComputedStyle(s).fill).filter(f => f !== "none").join(" ")`); fill != "" {
				walkVBug(t, "envelope", "check your inbox at %s: an icon is filled %s", v.tag(), fill)
			}

			// The link, used once and then opened again, as from the mail a
			// second time. An expired link gets the same page.
			link := mail(t, addr, "/auth/magic?token=")
			p.useLink(addr, link)

			again := walkVOpen(t, v)
			if st := again.goTo(link); st != 400 {
				failf(t, "used sign-in link at %s: HTTP %d, want 400", v.tag(), st)
			}

			walkVSee(t, again, v, "task used sign-in link", `document.body.innerText.includes("expired or was already used")`)
			again.clean("used sign-in link at "+v.tag(), "HTTP 400")
		}},
		{"disclosures", func(t *testing.T, p *tab, v walkVVariant, n int) {
			s := discover(t)

			shut := `[...document.querySelectorAll("details:not(.mobile-nav) > summary")].filter(e => e.checkVisibility() && !e.parentElement.open)`

			for _, path := range []string{"/", "/pricing", "/is-" + s.slug + "-down", "/reports/" + s.month} {
				p.goTo(path)

				// Opening one can bring others into view: open the first
				// shut one until none is left.
				opened := 0

				for p.num(shut+`.length`) > 0 && opened < 60 {
					p.str(`(document.querySelectorAll("[data-walk]").forEach(e => e.removeAttribute("data-walk")), ` + shut + `[0].setAttribute("data-walk", "1"), "")`)
					p.click(path+": open a fold", `[data-walk="1"]`)
					opened++
				}

				if opened == 0 {
					// The report's one fold is for narrow screens.
					if !strings.HasPrefix(path, "/reports/") || v.width < 641 {
						failf(t, "%s at %s: no fold to open", path, v.tag())
					}

					continue
				}

				walkVSee(t, p, v, "task all folds open on "+path, shut+`.length === 0`)
			}
		}},
		{"chart", func(t *testing.T, p *tab, v walkVVariant, n int) {
			s := discover(t)
			p.goTo("/status/" + s.slug)

			sel := "#ttft .chart[data-chart]"
			x, y := p.point("chart", sel, 0.95, 0.5)
			p.mouseTo("point at the chart", x, y)
			p.until("chart value shown", `document.querySelector("#ttft .chart").classList.contains("chart-on")`)
			p.shot("task chart value " + v.tag())
		}},
	}
}

func TestWalkVisitorTasks(t *testing.T) {
	need(t)

	if !walkVFull() {
		t.Skip("set SMOKE_WALK=1 to walk the visitor's tasks")
	}

	t.Cleanup(func() { walkVWrite(t) })

	for i, v := range walkVVariants() {
		t.Run(v.tag(), func(t *testing.T) {
			t.Parallel()

			for _, task := range walkVTasks() {
				t.Run(task.name, func(t *testing.T) {
					p := walkVOpen(t, v)
					task.do(t, p, v, i)
					p.clean(task.name + " at " + v.tag())
				})
			}
		})
	}
}

// TestWalkVisitorCopy presses copy buttons at each variant, one tab after
// another: there is one clipboard, and what was on it is put back.
func TestWalkVisitorCopy(t *testing.T) {
	need(t)

	if !walkVFull() {
		t.Skip("set SMOKE_WALK=1 to walk the visitor's tasks")
	}

	s := discover(t)

	// The developer's own clipboard, where Chrome shares it (as
	// TestCopyButtons does).
	if saved, ok := pasteboard(); ok {
		t.Cleanup(func() {
			cmd := exec.Command("pbcopy")
			cmd.Stdin = strings.NewReader(saved)
			_ = cmd.Run()
		})
	}

	for _, v := range walkVVariants() {
		t.Run(v.tag(), func(t *testing.T) {
			p := walkVOpen(t, v)
			p.allowClipboard()
			p.goTo("/")

			before := p.str(`navigator.clipboard.readText()`)
			t.Cleanup(func() { _, _ = eval[string](p, `navigator.clipboard.writeText(`+q(before)+`).then(() => "")`) })

			for _, path := range []string{"/docs/api", "/status/" + s.slug, "/incidents/" + s.incident, "/guides/mcp", "/guides/api-key"} {
				p.goTo(path)

				// A phone may leave a block out, its copy button with it.
				if p.is(`(function () { var all = [...document.querySelectorAll("button[data-copy]")]; return all.length > 0 && !all.some(e => e.checkVisibility()) })()`) {
					walkVNotCovered(t, "copy on "+path+" at "+v.tag()+": the page shows no copy button at this width")
					continue
				}

				walkVClickShown(p, path+": copy", "button[data-copy]")

				want := p.str(`document.querySelector('[data-walk="1"]').getAttribute("data-copy")`)

				walkVSee(t, p, v, "task copied on "+path, `/copied/i.test(document.querySelector('[data-walk="1"]').textContent)`)

				got, err := eval[string](p, `navigator.clipboard.readText()`)
				if err != nil || got == "" || (want != "" && got != want) {
					failf(t, "%s at %s: the clipboard holds %q (%v), want %q", path, v.tag(), got, err, want)
				}
			}

			p.clean("copy at " + v.tag())
		})
	}
}
