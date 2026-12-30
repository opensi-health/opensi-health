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
		"kicon":     kitIcon,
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

// kitIcons are the glyphs of @struq/icons (MIT), the one icon family of the
// struq-ui kit the public pages are built on, by the names those pages use.
// The signed-in app keeps its own set (icons). "gift" has no kit glyph yet.
var kitIcons = map[string]string{
	"help":       `<g stroke="var(--icon-base, currentColor)"><circle cx="12" cy="12" r="9.9"/><path d="M8.97 9.58A3.03 3.03 0 1 1 12 12.61V14.42"/><line x1="12" x2="12" y1="17.45" y2="17.45"/></g>`,
	"home":       `<g stroke="var(--icon-base, currentColor)"><path d="M4.85 12V19.15a1.65 1.65 0 0 0 1.65 1.65h11a1.65 1.65 0 0 0 1.65-1.65V12"/><path d="M9.8 20.8v-5.5h4.4v5.5"/></g><g stroke="var(--icon-accent, currentColor)"><path d="M2.1 10.9L12 2.65 21.9 10.9"/></g>`,
	"globe":      `<g stroke="var(--icon-base, currentColor)"><circle cx="12" cy="12" r="9.9"/><line x1="2.1" x2="21.9" y1="12" y2="12"/></g><g stroke="var(--icon-accent, currentColor)"><path d="M12 2.1a3.5 9.9 0 0 1 0 19.8a3.5 9.9 0 0 1 0-19.8"/></g>`,
	"bell":       `<g stroke="var(--icon-base, currentColor)"><path d="M4.5 16.5c1.5-1.5 2-3.5 2-7.5a5.5 5.5 0 0 1 11 0c0 4 0.5 6 2 7.5Z"/></g><g stroke="var(--icon-accent, currentColor)"><path d="M9 18.75a3 3 0 0 0 6 0"/></g>`,
	"send":       `<g stroke="var(--icon-base, currentColor)"><line x1="12" x2="12" y1="20.96" y2="5.28"/></g><g stroke="var(--icon-accent, currentColor)"><path d="M8.64 8.64L12 5.28 15.36 8.64"/></g>`,
	"pulse":      `<g stroke="var(--icon-base, currentColor)"><path d="M2 12h6.5"/><path d="M12.5 12 15 20l2.5-8H22"/></g><g stroke="var(--icon-accent, currentColor)"><path d="M8.5 12 10.5 3.5 12.5 12"/></g>`,
	"key":        `<g stroke="var(--icon-base, currentColor)"><circle cx="7.52" cy="15.92" r="5.04"/><line x1="11.1" x2="20.4" y1="12.34" y2="3.04"/></g><g stroke="var(--icon-accent, currentColor)"><line x1="15.92" x2="18.38" y1="7.52" y2="9.98"/><line x1="18.5" x2="20.96" y1="4.94" y2="7.41"/></g>`,
	"card":       `<g stroke="var(--icon-base, currentColor)"><rect width="20" height="14" x="2" y="5" rx="2"/></g><g stroke="var(--icon-accent, currentColor)"><line x1="2" x2="22" y1="10" y2="10"/><line x1="6" x2="10" y1="15" y2="15"/></g>`,
	"gear":       `<g stroke="var(--icon-base, currentColor)"><path d="M10.35 4.48L10.35 3.2A1.1 1.1 0 0 1 11.45 2.1L12.55 2.1A1.1 1.1 0 0 1 13.65 3.2L13.65 4.48A7.7 7.7 0 0 1 16.15 5.51L17.06 4.61A1.1 1.1 0 0 1 18.61 4.61L19.39 5.39A1.1 1.1 0 0 1 19.39 6.94L18.49 7.85A7.7 7.7 0 0 1 19.52 10.35L20.8 10.35A1.1 1.1 0 0 1 21.9 11.45L21.9 12.55A1.1 1.1 0 0 1 20.8 13.65L19.52 13.65A7.7 7.7 0 0 1 18.49 16.15L19.39 17.06A1.1 1.1 0 0 1 19.39 18.61L18.61 19.39A1.1 1.1 0 0 1 17.06 19.39L16.15 18.49A7.7 7.7 0 0 1 13.65 19.52L13.65 20.8A1.1 1.1 0 0 1 12.55 21.9L11.45 21.9A1.1 1.1 0 0 1 10.35 20.8L10.35 19.52A7.7 7.7 0 0 1 7.85 18.49L6.94 19.39A1.1 1.1 0 0 1 5.39 19.39L4.61 18.61A1.1 1.1 0 0 1 4.61 17.06L5.51 16.15A7.7 7.7 0 0 1 4.48 13.65L3.2 13.65A1.1 1.1 0 0 1 2.1 12.55L2.1 11.45A1.1 1.1 0 0 1 3.2 10.35L4.48 10.35A7.7 7.7 0 0 1 5.51 7.85L4.61 6.94A1.1 1.1 0 0 1 4.61 5.39L5.39 4.61A1.1 1.1 0 0 1 6.94 4.61L7.85 5.51A7.7 7.7 0 0 1 10.35 4.48Z"/></g><g stroke="var(--icon-accent, currentColor)"><circle cx="12" cy="12" r="3.3"/></g>`,
	"ext":        `<g stroke="var(--icon-base, currentColor)"><path d="M10.88 5.28H4.83a1.79 1.79 0 0 0-1.79 1.79v12.1a1.79 1.79 0 0 0 1.79 1.79h12.1a1.79 1.79 0 0 0 1.79-1.79V13.12"/><line x1="10.88" x2="20.96" y1="13.12" y2="3.04"/><path d="M14.24 3.04h6.72v6.72"/></g>`,
	"book":       `<g stroke="var(--icon-base, currentColor)"><path d="M2.12 8.88L12 4.72 21.88 8.88 12 13.04Z"/><line x1="21.88" x2="21.88" y1="8.88" y2="14.6"/></g><g stroke="var(--icon-accent, currentColor)"><path d="M5.76 13.04v3.12c0 1.77 2.81 3.12 6.24 3.12s6.24-1.35 6.24-3.12v-3.12"/></g>`,
	"plus":       `<g stroke="var(--icon-base, currentColor)"><line x1="12" x2="12" y1="4.16" y2="19.84"/><line x1="4.16" x2="19.84" y1="12" y2="12"/></g>`,
	"x":          `<g stroke="var(--icon-base, currentColor)"><line x1="5.28" x2="18.72" y1="5.28" y2="18.72"/><line x1="18.72" x2="5.28" y1="5.28" y2="18.72"/></g>`,
	"chevron":    `<g stroke="var(--icon-base, currentColor)"><path d="M9.2 6.4L14.8 12 9.2 17.6"/></g>`,
	"menu":       `<g stroke="var(--icon-base, currentColor)"><line x1="3.04" x2="20.96" y1="5.28" y2="5.28"/><line x1="3.04" x2="20.96" y1="12" y2="12"/><line x1="3.04" x2="20.96" y1="18.72" y2="18.72"/></g>`,
	"check":      `<g stroke="var(--icon-base, currentColor)"><path d="M4.16 12.56L9.2 17.6 19.84 6.4"/></g>`,
	"out":        `<g stroke="var(--icon-base, currentColor)"><path d="M9.8 2.1H5.4a2.2 2.2 0 0 0-2.2 2.2v15.4a2.2 2.2 0 0 0 2.2 2.2h4.4"/></g><g stroke="var(--icon-accent, currentColor)"><g><line x1="9.8" x2="20.25" y1="12" y2="12"/><path d="M16.95 8.7L20.25 12 16.95 15.3"/></g></g>`,
	"mail":       `<g stroke="var(--icon-base, currentColor)"><rect width="19.8" height="15.4" x="2.1" y="4.3" rx="2.2"/><line x1="2.98" x2="9.25" y1="18.82" y2="13.1"/><line x1="21.02" x2="14.75" y1="18.82" y2="13.1"/></g><g stroke="var(--icon-accent, currentColor)"><path d="M2.98 6.28L12 12.55 21.02 6.28"/></g>`,
	"gauge":      `<g stroke="var(--icon-base, currentColor)"><path d="M3.71 18.16a9.52 9.52 0 1 1 16.58 0"/><line x1="12" x2="12" y1="5.84" y2="7.52"/><line x1="5.95" x2="7.18" y1="9.31" y2="10.43"/><line x1="18.05" x2="16.82" y1="9.31" y2="10.43"/></g><g stroke="var(--icon-accent, currentColor)"><line x1="12" x2="16.03" y1="14.24" y2="9.54"/><circle cx="12" cy="14.24" r="1.46"/></g>`,
	"tag":        `<g stroke="var(--icon-base, currentColor)"><path d="M19.56 21.72A2.16 2.16 0 0 0 21.72 19.56V12L12.44 2.72A2.16 2.16 0 0 0 9.4 2.72L2.72 9.4A2.16 2.16 0 0 0 2.72 12.44L12 21.72Z"/><circle cx="10.92" cy="10.92" r="2.16"/></g>`,
	"gift":       `<path d="M4 11h16v9H4zM3 7h18v4H3zM12 7v13M12 7c-1.5 0-4.5-.6-4.5-2.7C7.500 2.500 10.500 2.300 12 7c1.500-4.700 4.500-4.500 4.500-2.700C16.500 6.400 13.500 7 12 7z"/>`,
	"coin":       `<g stroke="var(--icon-base, currentColor)"><line x1="12" x2="12" y1="3.04" y2="20.96"/><path d="M17 5H9.5a3.5 3.5 0 0 0 0 7h5a3.5 3.5 0 0 1 0 7H6"/></g>`,
	"sliders":    `<g stroke="var(--icon-base, currentColor)"><line x1="2.1" x2="21.9" y1="5.4" y2="5.4"/><line x1="2.1" x2="21.9" y1="12" y2="12"/><line x1="2.1" x2="21.9" y1="18.6" y2="18.6"/></g><g stroke="var(--icon-accent, currentColor)"><line x1="16.4" x2="16.4" y1="3.2" y2="7.6"/><line x1="7.6" x2="7.6" y1="9.8" y2="14.2"/><line x1="13.1" x2="13.1" y1="16.4" y2="20.8"/></g>`,
	"list":       `<g stroke="var(--icon-base, currentColor)"><line x1="3.04" x2="4.72" y1="5.28" y2="5.28"/><line x1="8.64" x2="20.96" y1="5.28" y2="5.28"/><line x1="3.04" x2="4.72" y1="12" y2="12"/><line x1="8.64" x2="20.96" y1="12" y2="12"/><line x1="3.04" x2="4.72" y1="18.72" y2="18.72"/><line x1="8.64" x2="20.96" y1="18.72" y2="18.72"/></g>`,
	"shield":     `<g stroke="var(--icon-base, currentColor)"><path d="M12 2.1l7.7 3.08v5.72c0 4.84-3.19 8.69-7.7 11-4.51-2.31-7.7-6.16-7.7-11V5.18z"/></g><g stroke="var(--icon-accent, currentColor)"><g><circle cx="12" cy="10.9" r="1.98"/><line x1="12" x2="12" y1="12.88" y2="15.96"/></g></g>`,
	"search":     `<g stroke="var(--icon-base, currentColor)"><circle cx="10.32" cy="10.32" r="7.28"/><line x1="15.47" x2="20.96" y1="15.47" y2="20.96"/></g><g stroke="var(--icon-accent, currentColor)"><path d="M5.47 11.17A4.93 4.93 0 0 1 11.17 5.47"/></g>`,
	"next":       `<g stroke="var(--icon-base, currentColor)"><line x1="4.16" x2="19.84" y1="12" y2="12"/><path d="M13.12 5.28L19.84 12 13.12 18.72"/></g>`,
	"prev":       `<g stroke="var(--icon-base, currentColor)"><line x1="19.84" x2="4.16" y1="12" y2="12"/><path d="M10.88 5.28L4.16 12 10.88 18.72"/></g>`,
	"arrow-up":   `<g stroke="var(--icon-base, currentColor)"><line x1="12" x2="12" y1="19.84" y2="4.16"/><path d="M5.28 10.88L12 4.16 18.72 10.88"/></g>`,
	"arrow-down": `<g stroke="var(--icon-base, currentColor)"><line x1="12" x2="12" y1="4.16" y2="19.84"/><path d="M5.28 13.12L12 19.84 18.72 13.12"/></g>`,
	"down":       `<g stroke="var(--icon-base, currentColor)"><path d="M6.4 9.2L12 14.8 17.6 9.2"/></g>`,
	"grid":       `<g stroke="var(--icon-base, currentColor)"><rect width="7.84" height="7.84" x="3.04" y="3.04" rx="1.57"/><rect width="7.84" height="7.84" x="13.12" y="3.04" rx="1.57"/><rect width="7.84" height="7.84" x="3.04" y="13.12" rx="1.57"/><rect width="7.84" height="7.84" x="13.12" y="13.12" rx="1.57"/></g>`,
	"layers":     `<g stroke="var(--icon-base, currentColor)"><rect width="6.6" height="5.5" x="2.65" y="2.65" rx="1.32"/><rect width="6.6" height="5.5" x="14.75" y="2.65" rx="1.32"/><rect width="11" height="6.6" x="6.5" y="15.3" rx="1.54"/></g><g stroke="var(--icon-accent, currentColor)"><path d="M5.95 8.15v3.3h12.1v-3.3"/><line x1="12" x2="12" y1="11.45" y2="15.3"/></g>`,
	"alert":      `<g stroke="var(--icon-base, currentColor)"><path d="M10.55 3.52A1.65 1.65 0 0 1 13.45 3.52L21.7 18.92A1.65 1.65 0 0 1 20.25 21.35H3.75A1.65 1.65 0 0 1 2.3 18.92Z"/><line x1="12" x2="12" y1="9.25" y2="14.48"/><line x1="12" x2="12" y1="17.77" y2="17.77"/></g>`,
	"flag":       `<g stroke="var(--icon-base, currentColor)"><path d="M4.3 3.2H19.7A2.2 2.2 0 0 1 21.9 5.4V15.3A2.2 2.2 0 0 1 19.7 17.5H8.7L4.3 21.35V17.5A2.2 2.2 0 0 1 2.1 15.3V5.4A2.2 2.2 0 0 1 4.3 3.2Z"/></g><g stroke="var(--icon-accent, currentColor)"><g><path d="M7.05 13.1A2.75 2.75 0 0 0 9.8 10.35V7.6H7.05"/><path d="M14.2 13.1A2.75 2.75 0 0 0 16.95 10.35V7.6H14.2"/></g></g>`,
	"more":       `<g stroke="var(--icon-base, currentColor)"><path d="M4.16 12h2.24M10.88 12h2.24M17.6 12h2.24"/></g>`,
	"play":       `<g stroke="var(--icon-base, currentColor)"><path d="M6.5 3.6v16.8L19.5 12z"/></g>`,
}

// kitIcon is an inline SVG icon of the public pages; an unknown name is none.
func kitIcon(name string) template.HTML {
	p, ok := kitIcons[name]
	if !ok {
		return ""
	}

	return template.HTML(`<svg class="i" viewBox="0 0 24 24" aria-hidden="true">` + p + `</svg>`) //nolint:gosec // fixed markup from the table above
}
