package web

import (
	"fmt"
	"html/template"
	"strings"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The new look: the parts in web/templates/look_parts.html, styled by
// web/static/look.css. A page in lookPages loads that stylesheet in place of
// app.css and stands in "look-layout"; every other page is as it was. The
// two stylesheets are never on one page.

// lookPages are the templates written for the new look. To move a page here,
// write its "content" with the parts of look_parts.html and with no <main> of
// its own (the frame has it), then add its name. A page not named here keeps
// the old frame and app.css, and works as before.
var lookPages = map[string]bool{
	"problem_days": true, "down_or_me": true, uptimeCounted: true,
	"tools": true, "home": true, "weekly": true, "report_find": true, "status": true, "isdown": true, "outages": true,
	"soon": true, "model": true, "latency": true, "uptime": true, "errors": true, "incidents": true,
	"incident": true, "report": true, "pricing": true, "docs_api": true, "error": true, "compare": true, "compare_pick": true,
	"alternatives": true, "fastest": true, "drift": true, "about": true, "privacy": true, "terms": true,
	"refund": true, "methodology": true, "contribute": true, "ai": true, "ai_app": true, "usecase": true, "guide": true, "howto_index": true,
	"app_waitlist": true, "app_signin": true, "app_signin_sent": true, "app_password": true, "app_passkeys": true, "app_github": true, "app_consent": true, "app_claim": true, "app_connected": true, "app_connect": true, "app_owner": true, "app_watch": true, "map": true, "impact": true, "report_issue": true,
	"add": true, "site": true, "site_owner": true, "bot": true,
	"app_human": true, "app_sponsor": true, "app_sponsor_order": true,
}

// lookFuncs is what those templates need from Go.
func lookFuncs() template.FuncMap {
	return template.FuncMap{
		"floor":     categoryFloor,
		"sk":        statusKey,
		"statusOf":  status.Parse,
		"glyph":     glyph,
		"dot":       dot,
		"pad":       padDays,
		"stripSVG":  stripSVG,
		"sub":       func(a, b int) int { return a - b },
		"daysLabel": daysLabel,
	}
}

// categoryFloor is the floor of the 3D view a category stands on. It picks the
// colour of a service's mark.
func categoryFloor(c catalog.Category) string {
	switch c {
	case catalog.CatInfra:
		return "cloud"
	case catalog.CatLLM, catalog.CatGateway, catalog.CatInference:
		return "model"
	}

	return "app"
}

// statusKey is a status as the stylesheet names it.
func statusKey(s status.Status) string {
	switch s {
	case status.Operational:
		return "ok"
	case status.Degraded:
		return "deg"
	case status.Partial:
		return "part"
	case status.Major:
		return "maj"
	}

	return "none"
}

// glyphs are the status shapes: tick, triangle, half, cross, dashed ring. The
// mark inside takes the ground's colour, so it reads in both themes.
var glyphs = map[string]string{
	"ok":   `<circle cx="10" cy="10" r="8.5" fill="currentColor"/><path d="m6.3 10.3 2.5 2.5 5-5.3" fill="none" stroke="var(--card)" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"/>`,
	"deg":  `<path d="M10 1.8c.6 0 1.1.3 1.4.8l7 12.6c.6 1.1-.2 2.4-1.4 2.4H3c-1.2 0-2-1.3-1.4-2.4l7-12.6c.3-.5.8-.8 1.4-.8z" fill="currentColor"/><path d="M10 7v4.2M10 14v.01" stroke="var(--card)" stroke-width="1.9" stroke-linecap="round"/>`,
	"part": `<circle cx="10" cy="10" r="7.5" fill="none" stroke="currentColor" stroke-width="2"/><path d="M10 2.5a7.5 7.5 0 0 1 0 15z" fill="currentColor"/>`,
	"maj":  `<rect x="1.5" y="1.5" width="17" height="17" rx="4.5" fill="currentColor"/><path d="m6.8 6.8 6.4 6.4M13.2 6.8l-6.4 6.4" stroke="var(--card)" stroke-width="1.9" stroke-linecap="round"/>`,
	"none": `<circle cx="10" cy="10" r="7.5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-dasharray="3 2.7"/>`,
}

// glyph is a status as a shape. It is decoration: the word stands beside it.
func glyph(s status.Status) template.HTML {
	k := statusKey(s)

	return template.HTML(`<svg class="g ` + k + `" viewBox="0 0 20 20" aria-hidden="true">` + glyphs[k] + `</svg>`) //nolint:gosec // fixed markup from the table above
}

// dot is the shape of a status pill of the signed-in pages, from the pill's
// class ("pill-ok", "pill-major") or a status's slug.
func dot(pill string) template.HTML {
	switch strings.TrimPrefix(pill, "pill-") {
	case "ok", "operational":
		return glyph(status.Operational)
	case "degraded":
		return glyph(status.Degraded)
	case "partial", "partial-outage":
		return glyph(status.Partial)
	case "major", "major-outage":
		return glyph(status.Major)
	}

	return glyph(status.NoData)
}

// notWatched is what a day before our first reading says. It is never green.
const notWatched = "not watched yet"

// padDays gives a strip of exactly n days: the last n, and before the first
// day we watched, days with no data. The strip then lines up with its dates.
func padDays(days []engine.Day, n int) []engine.Day {
	if n <= 0 {
		return nil
	}

	if len(days) >= n {
		return days[len(days)-n:]
	}

	out := make([]engine.Day, n-len(days), n)

	for i := range out {
		out[i].Status = status.NoData
		out[i].Tip = strings.ToUpper(notWatched[:1]) + notWatched[1:]

		if len(days) > 0 {
			out[i].Date = days[0].Date.AddDate(0, 0, i-len(out))
			out[i].Tip = out[i].Date.UTC().Format("2 Jan") + " · " + notWatched
		}
	}

	return append(out, days...)
}

// daysLabel says in words what a strip of the last n days says in colours:
// "Last 30 days: 1 day with a partial outage at worst, 3 days degraded, 25 with no data".
func daysLabel(days []engine.Day, n int) string {
	count := map[status.Status]int{}
	for _, d := range padDays(days, n) {
		count[d.Status]++
	}

	var said []string

	for _, s := range []status.Status{status.Major, status.Partial, status.Degraded} {
		if c := count[s]; c > 0 {
			// It need not have lasted all of the day, nor be sure to have been in it.
			at := " " + s.Shown()
			if s > status.Degraded {
				at = " with " + s.Shown() + " at worst"
			}

			said = append(said, DaySpan(c)+at)
		}
	}

	if len(said) == 0 {
		said = append(said, "no problem recorded")
	}

	if c := count[status.NoData]; c > 0 {
		said = append(said, fmt.Sprintf("%d with no data", c))
	}

	return "Last " + DaySpan(n) + ": " + strings.Join(said, ", ")
}

// stripTops is where a day's bar starts, of 22: the worse the day, the taller.
var stripTops = []struct {
	key string
	top float64
}{{"none", 11}, {"ok", 11}, {"deg", 6.6}, {"part", 3.3}, {"maj", 0}}

// stripSVG is a small strip of the last n days as one drawing: a path for
// each status, not an element for each day. A list of every service stays
// light.
func stripSVG(days []engine.Day, n int) template.HTML {
	padded := padDays(days, n)

	var b strings.Builder

	fmt.Fprintf(&b, `<svg class="strip" viewBox="0 0 %g 22" preserveAspectRatio="none" role="img" aria-label="%s">`,
		float64(n)*6-1.5, template.HTMLEscapeString(daysLabel(days, n)))

	for _, t := range stripTops {
		var d strings.Builder

		for i, day := range padded {
			if statusKey(day.Status) == t.key {
				fmt.Fprintf(&d, "M%d %gh4.5V22h-4.5z", i*6, t.top)
			}
		}

		if d.Len() > 0 {
			fmt.Fprintf(&b, `<path class="%s" d="%s"/>`, t.key, d.String())
		}
	}

	b.WriteString("</svg>")

	return template.HTML(b.String()) //nolint:gosec // numbers and fixed words; the label is escaped above
}
