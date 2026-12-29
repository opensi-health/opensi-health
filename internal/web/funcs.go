package web

import (
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Charts are inline SVG generated here, so every page is complete without
// JavaScript and without a charting library.

// MS formats a latency: "410 ms", or an em dash when there is none.
func MS(d time.Duration) string {
	if d <= 0 {
		return "—"
	}

	if d >= 10*time.Second {
		return fmt.Sprintf("%.0f s", d.Seconds())
	}

	return fmt.Sprintf("%d ms", d.Milliseconds())
}

// Ago formats how long ago t was: "23 seconds ago", "1 min ago".
func Ago(t, now time.Time) string {
	if t.IsZero() {
		return "never"
	}

	d := now.Sub(t)

	switch {
	case d < 2*time.Second:
		return "just now"
	case d < 90*time.Second:
		return fmt.Sprintf("%d seconds ago", int(d.Seconds()))
	case d < 90*time.Minute:
		return fmt.Sprintf("%d min ago", int(d.Minutes()+0.5))
	case d < 36*time.Hour:
		return fmt.Sprintf("%d hours ago", int(d.Hours()+0.5))
	}

	return fmt.Sprintf("%d days ago", int(d.Hours()/24+0.5))
}

// Span words a length of time: "60 s", "5 min", "2 h". It is the one place a
// configured duration becomes text; Go's own "1m0s" never reaches a page.
func Span(d time.Duration) string {
	switch {
	case d < 2*time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	case d < 2*time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d%time.Hour == 0:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}

	return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
}

// Every formats a probe interval: "every 60 s", "every 3 min".
func Every(d time.Duration) string { return "every " + Span(d) }

// Num writes a count with its thousands grouped: "10,000". Anything that is
// not a whole number is printed as it is, so a word such as "unlimited"
// passes through.
func Num(v any) string {
	var n int64

	switch x := v.(type) {
	case int:
		n = int64(x)
	case int64:
		n = x
	case uint64:
		n = int64(x) //nolint:gosec // counts shown on a page
	case uint32:
		n = int64(x)
	default:
		return fmt.Sprint(v)
	}

	s := fmt.Sprintf("%d", n)
	sign := ""

	if n < 0 {
		sign, s = "-", s[1:]
	}

	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}

	return sign + s
}

// Count is a number with the thing it counts: "1 service", "1,204 services".
func Count(n int, one, many string) string { return Num(n) + " " + plural(n, one, many) }

// Spark returns polyline points for a 200x40 sparkline. Latency is drawn
// with slow at the top; success with failure at the top, so that in both
// cases a line that climbs means trouble, as on the design canvas.
func Spark(vals []float64, kind string) string {
	xs, ys, _ := sparkPoints(vals, kind)

	var b strings.Builder

	for i := range xs {
		fmt.Fprintf(&b, "%.0f,%.1f ", xs[i], ys[i])
	}

	return strings.TrimSpace(b.String())
}

// Chart is the TTFT chart of a status page.
type Chart struct {
	Has      bool
	P50, P95 string
	Top, Mid string // axis labels
	// Few draws each measured time as a dot, with no p50 or p95 line and
	// no legend for them: the model has fewer than engine.MinSpeedCalls
	// answered calls in the last 24 hours, too few for a line or a
	// percentile.
	Few bool
	// Dots is the measured times as an SVG path of zero-length segments,
	// drawn as round dots by a round line cap.
	Dots string
}

// ttftEnds are the two ends of a TTFT chart, as its axis names them: the first
// point and now.
func ttftEnds(pts []engine.Pt, now time.Time) (t0, t1 time.Time) {
	t0, t1 = pts[0].At, pts[len(pts)-1].At
	if now.After(t1) {
		t1 = now
	}

	return t0, t1
}

// TTFTChart lays out a p50/p95 chart in an 800x220 box.
func TTFTChart(pts []engine.Pt, now time.Time) Chart {
	if len(pts) < 2 {
		return Chart{}
	}

	var top float64
	for _, p := range pts {
		top = math.Max(top, p.P95)
	}

	// Round the axis up to a tidy number.
	scale := niceCeil(top * 1.15)

	var p50, p95, dots strings.Builder

	t0, t1 := ttftEnds(pts, now)
	span := t1.Sub(t0).Seconds()

	for _, p := range pts {
		x := 800 * p.At.Sub(t0).Seconds() / span
		fmt.Fprintf(&p50, "%.0f,%.1f ", x, 219-p.P50/scale*218)
		fmt.Fprintf(&p95, "%.0f,%.1f ", x, 219-p.P95/scale*218)
		fmt.Fprintf(&dots, "M%.0f %.1fh0 ", x, 219-p.P50/scale*218)
	}

	return Chart{Has: true, P50: strings.TrimSpace(p50.String()), P95: strings.TrimSpace(p95.String()), Dots: strings.TrimSpace(dots.String()),
		Top: fmt.Sprintf("%.0f ms", scale), Mid: fmt.Sprintf("%.0f ms", scale/2)}
}

func niceCeil(v float64) float64 {
	if v <= 0 {
		return 100
	}

	mag := math.Pow(10, math.Floor(math.Log10(v)))

	for _, m := range []float64{1, 2, 4, 5, 8, 10} {
		if v <= m*mag {
			return m * mag
		}
	}

	return 10 * mag
}

// Bar is one bar of the 24-hour report chart.
type Bar struct {
	Height int // percent
	Tip    string
	Now    bool
}

// ReportBars scales the hourly report counts.
func ReportBars(hourly [24]int) []Bar {
	top := 10
	for _, n := range hourly {
		if n > top {
			top = n
		}
	}

	out := make([]Bar, 0, 24)

	for i, n := range hourly {
		h := int(math.Round(float64(n) / float64(top) * 100))
		if n > 0 && h < 3 {
			h = 3
		}

		// An hour with no reports draws no bar, so there is nothing to
		// point at and nothing to say.
		tip := ""
		if n > 0 {
			tip = Count(n, "report", "reports")
		}

		out = append(out, Bar{Height: h, Tip: tip, Now: i == 23})
	}

	return out
}

// IncidentChart is the success-rate chart of an incident page.
type IncidentChart struct {
	Has            bool
	Line           string
	ShadeX, ShadeW float64
	HasAck         bool
	AckX           float64
	From, To       string
	Alt            string
}

// SuccessChart lays out an incident's success rate in an 800x180 box, with
// the incident shaded and the vendor's acknowledgement marked.
func SuccessChart(inc *incident.Incident, now time.Time) IncidentChart {
	s := inc.Detail.Series

	// The series of an incident opened from the official page is a step
	// drawn from the page's status, not a success rate: there is no chart.
	if len(s) < 2 || inc.FromOfficial() || apartStart(inc) {
		return IncidentChart{}
	}

	t0, t1 := s[0].At, s[len(s)-1].At
	span := t1.Sub(t0).Seconds()

	if span <= 0 {
		return IncidentChart{}
	}

	x := func(t time.Time) float64 {
		return math.Max(0, math.Min(800, 800*t.Sub(t0).Seconds()/span))
	}

	var b strings.Builder
	for _, p := range s {
		fmt.Fprintf(&b, "%.0f,%.1f ", x(p.At), 179-p.Success*177)
	}

	end := inc.ResolvedAt
	if inc.Open() {
		end = now
	}

	// The line also draws what is no worst point to tell: one failed call.
	low := inc.Detail.MinSuccess
	if !inc.FromOfficial() {
		for _, p := range s {
			low = min(low, p.Success)
		}
	}

	c := IncidentChart{
		Has: true, Line: strings.TrimSpace(b.String()), ShadeX: x(inc.StartedAt), From: t0.UTC().Format("15:04 UTC"),
		To:  t1.UTC().Format("15:04 UTC"),
		Alt: fmt.Sprintf("Success rate dropped to %.0f percent", low*100),
	}
	c.ShadeW = x(end) - c.ShadeX

	if inc.ServerCheck() {
		c.Alt = strings.Replace(c.Alt, "Success rate", "The share of checks answered", 1)
	}

	switch {
	case inc.ServerCheck() && low >= 1:
		// The points are model calls that were answered, not the checks that
		// failed.
		return IncidentChart{}
	case low >= 1 && inc.Open():
		// Opened on latency: every call still succeeded.
		c.Alt = "Success rate stayed at 100 percent"
	case low >= 1:
		c.Alt = "Success rate stayed at 100 percent; the incident ended after " + incident.Human(inc.Duration(now))
	case !inc.Open():
		c.Alt += " and recovered after " + incident.Human(inc.Duration(now))
	}

	if !inc.OfficialStartedAt.IsZero() && !inc.OfficialStartedAt.Before(t0) && !inc.OfficialStartedAt.After(t1) {
		c.HasAck, c.AckX = true, x(inc.OfficialStartedAt)
	}

	return c
}

// JSONLD renders structured data as a script tag. encoding/json escapes
// <, > and & by default, so the payload cannot close the tag.
func JSONLD(v any) template.HTML {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}

	return template.HTML(`<script type="application/ld+json">` + string(b) + `</script>`) //nolint:gosec // json.Marshal escapes HTML
}

// LeadMinutes is the lead of an incident in whole minutes, or 0.
func LeadMinutes(inc *incident.Incident) int {
	if d, ok := inc.Lead(); ok {
		return int(d.Round(time.Minute) / time.Minute)
	}

	return 0
}

// IncidentMeta is the small line under an incident's title.
func IncidentMeta(inc *incident.Incident, now time.Time) string {
	var parts []string

	if inc.Detail.Sample {
		parts = append(parts, "Sample")
	}

	if n := len(inc.Detail.Regions); n == 1 {
		parts = append(parts, "1 region")
	} else if n > 1 {
		parts = append(parts, fmt.Sprintf("%d regions", n))
	}

	switch {
	case apartStart(inc):
		// Counted from the provider's start, when it gives one.
		state := "resolved"
		if inc.Recovering() {
			state = "recovering"
		} else if inc.Open() {
			state = "ongoing"
		}

		parts = append(parts, state)

		if fromVendor(inc) {
			parts = append(parts, incident.Human(inc.ShownDuration(now))+" "+vendorStart(inc))
		}
	case inc.Recovering():
		parts = append(parts, "recovering", incident.Human(inc.ShownDuration(now)))
	case inc.Open():
		parts = append(parts, "ongoing", incident.Human(inc.ShownDuration(now))+" so far")
	default:
		parts = append(parts, "resolved in "+inc.DurationText(now))
	}

	return strings.Join(parts, " · ")
}

// Summary is an incident's summary as of now. The stored one is written when
// the incident changes, so the "ongoing for" of an open incident would lag
// behind every other duration on the page; it is worked out again here. So
// is that of one read from the official page, whose stored summary may give
// its posted-to-resolved time without saying so: it was written before the
// duration said where it comes from (I36).
//
// A closed one of ours keeps its stored summary (incident.StoredSummary).
func Summary(inc *incident.Incident, now time.Time) string {
	if inc.Open() || inc.FromOfficial() {
		return incident.Summarise(inc, now)
	}

	return inc.StoredSummary()
}

// undated is Summary on the incident's own page, whose small line gives the
// start (startedLine).
func undated(inc *incident.Incident, now time.Time) string {
	if inc.FromOfficial() {
		return incident.SummariseUndated(inc, now)
	}

	return Summary(inc, now)
}

// LeadNote says where an incident comes from and which signal was first. A
// row of every incident list and the incident's own page both say it, so the
// two never disagree (I30). An incident read from a status page shared by
// several products before the page was split by product says so: it came
// from that page, and the product it was about is not known.
func LeadNote(inc *incident.Incident) string {
	if inc.Detail.ByPage {
		return byPageNote
	}

	if inc.FromOfficial() {
		// The page is how we learned of it: there is no "first".
		return "From the official page"
	}

	if inc.Detail.PageFirst {
		return "Official page was first"
	}

	if m := LeadMinutes(inc); m > 0 {
		return fmt.Sprintf("%d min before official", m)
	}

	if inc.OfficialStartedAt.IsZero() {
		return "Not on official page"
	}

	// Ahead by less than half a minute: not a lead, and not the page first.
	if _, ok := inc.Lead(); ok {
		return "Same minute as official page"
	}

	return "Official page was first"
}

// firstSeen reports whether the start shown for an incident read from the
// provider's page is our own first reading of it: the page gave none, or a
// later one. A row marks such a start with "First seen".
func firstSeen(inc *incident.Incident) bool {
	_, known := inc.Began()

	return inc.FromOfficial() && known && !apartStart(inc) &&
		(inc.StartIsOurs() || inc.Open() && inc.StartByUs())
}

// notPosted is what a row says of an incident whose times are not as posted
// on the provider's page, in a list that has said once that they are. A start
// of ours is marked where it stands (firstSeen). It is "" where they are.
func notPosted(inc *incident.Incident) string {
	if !inc.FromOfficial() {
		return "times by our checks"
	}

	if !inc.Open() && inc.EndIsOurs() {
		return "end is our own reading"
	}

	return ""
}

func funcs() template.FuncMap {
	return template.FuncMap{
		"ms":           MS,
		"icon":         Icon,
		"missingURL":   missingURL,
		"initial":      Initial,
		"pct":          engine.Pct,
		"ago":          Ago,
		"every":        Every,
		"during":       duringProblem,
		"span":         Span,
		"num":          Num,
		"count":        Count,
		"human":        incident.Human,
		"spark":        Spark,
		"sparkHover":   SparkHover,
		"sourceNote":   SourceNote,
		"reportsNote":  ReportsNote,
		"knownDays":    KnownDays,
		"failText":     FailText,
		"daySpan":      DaySpan,
		"figureDays":   FigureDays,
		"figureStrip":  FigureStrip,
		"tipSide":      TipSide,
		"driftHover":   DriftHover,
		"successHover": SuccessHover,
		"chart":        TTFTChart,
		"bars":         ReportBars,
		"successChart": SuccessChart,
		"lead":         LeadMinutes,
		"leadNote":     LeadNote,
		"readAt":       readAt,
		"rowLine":      RowLine,
		"openSince":    openSince,
		"openFrom":     openFrom,
		"siteAsk":      siteAsk,
		"siteFits":     siteFits,
		"nobodyWaits":  nobodyWaits,
		// sentence ends a text with one full stop.
		"sentence":   func(s string) string { return strings.TrimRight(s, ".") + "." },
		"kindWord":   kindWord,
		"capital":    upperFirst,
		"longDays":   func() int { return int(incident.LongRunningAfter / (24 * time.Hour)) },
		"incMeta":    IncidentMeta,
		"summary":    Summary,
		"incTitle":   incident.Title,
		"regionName": incident.RegionName,
		"lower":      strings.ToLower,
		"kindName":   KindName,
		"tie":        Tie,
		"title":      Title,
		"join":       strings.Join,
		// monthLabel is a report's month, 2026-10, in words.
		"monthLabel": func(m string) string {
			t, err := time.Parse("2006-01", m)
			if err != nil {
				return m
			}

			return t.Format("January 2006")
		},
		"date":  func(t time.Time) string { return t.UTC().Format("2 Jan 2006") },
		"clock": func(t time.Time) string { return t.UTC().Format("15:04 UTC") },
		"stamp": func(t time.Time) string { return t.UTC().Format("2 Jan 2006, 15:04 UTC") },
		"iso":   func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
		"score": func(f float64) string { return fmt.Sprintf("%.1f", f) },
		"usd":   usd,
		// sparse: no check at this interval is ever burst. 0 is "not called".
		"sparse": func(d time.Duration) bool { return d == 0 || d >= config.SparseFrom },
		"delta": func(f float64) string {
			if f < 0 {
				return fmt.Sprintf("−%.1f", -f)
			}

			return fmt.Sprintf("+%.1f", f)
		},
		"neg":    func(f float64) bool { return f < 0 },
		"bad":    func(s status.Status) bool { return s.Bad() },
		"nodata": func(s status.Status) bool { return s == status.NoData },
		"cores":  coresOf, "memory": memoryOf, "took": took, "callsOf": callsOf,
		"int":     func(n uint32) int { return int(n) },
		"percent": func(f float64) string { return fmt.Sprintf("%.0f%%", f*100) },
		// meter is a fraction as the width of a bar, 0 to 100.
		"meter": func(f float64) string { return fmt.Sprintf("%.0f", math.Max(0, math.Min(1, f))*100) },
		"add":   func(a, b int) int { return a + b },
		"barWidth": func(p, top time.Duration) int {
			if top <= 0 {
				return 0
			}

			return int(math.Round(float64(p) / float64(top) * 100))
		},
		"dict": func(kv ...any) map[string]any {
			m := map[string]any{}
			for i := 0; i+1 < len(kv); i += 2 {
				m[fmt.Sprint(kv[i])] = kv[i+1]
			}

			return m
		},
		"catLabel":    func(c catalog.Category) string { return c.Label() },
		"catPlural":   func(c catalog.Category) string { return c.Plural() },
		"vendorSaid":  vendorSaid,
		"badgeLabel":  badgeLabel,
		"openLine":    openLine,
		"theName":     theName,
		"readsErrors": readsErrors,
		"badgeCode":   account.BadgeSnippet,
		"openedText":  openedText, "undated": undated, "vendorStart": vendorStart,
		"mutePage":  unmonitored,
		"notPosted": notPosted,
		"toneOf": func(t string) string {
			return map[string]string{"bad": "bg-partial", "ok": "bg-ok", "official": "bg-official", "info": "bg-accent-soft"}[t]
		},
		"hasPrefix": strings.HasPrefix,
		// The M tag, "Measured by us", is said only of a service whose model
		// calls of ours ran: measuredByUs decides, for every page.
		"measuredByUs":   measuredByUs,
		"reachOnly":      reachOnly,
		"reachLine":      reachLine,
		"embedLine":      embedLine,
		"fewNote":        fewNote,
		"fewModelNote":   fewModelNote,
		"reachNote":      func() string { return reachNote },
		"reachTitle":     func() string { return reachTitle },
		"licenceContact": func() string { return licenceContact },
		"licenceURL":     func() string { return licenceURL },
		"figureTitle":    figureTitle,
		"comparedName":   comparedName,
		"figureWord":     figureWord,
		"apiChecked":     apiChecked,
		"incName": func(s *engine.Snapshot, inc *incident.Incident) string {
			name, _ := shownIncident(s, inc)

			return name
		},
		"sampleNote": func(sample bool) string {
			if sample {
				return "Sample data"
			}
			return ""
		},
	}
}

// SourceNote says, in a few words, where a service's headline status comes
// from. Cards show it so a status with no figures beside it is not a blank.
func SourceNote(v *engine.Service) string {
	switch {
	case v.Source == engine.SourceMeasured && v.EndpointOnly:
		// The status stands on the endpoint checks alone: say so, since a
		// card of a model provider is otherwise read as "its models answer".
		return EndpointOnlyNote
	case v.Source == engine.SourceMeasured && v.MeasuredVia != "":
		return "Measured through " + v.MeasuredVia
	case v.Source == engine.SourceMeasured:
		return "Measured by our own calls"
	case v.Source == engine.SourceOfficial:
		return "From the official status page"
	}

	return ""
}

// EndpointOnlyNote is shown for a service whose model calls cannot be judged
// right now, so that its status is not read as a statement about its models.
// It says nothing about why: that is on /admin, for operators.
const EndpointOnlyNote = "We can reach its API. We are not testing its models right now."

// KnownDays trims the uptime strip to the days since the first one with data.
// One day is enough: a single correct bar is shown rather than waiting for a
// history. It returns nil when no day has data.
func KnownDays(days []engine.Day) []engine.Day {
	for i, d := range days {
		if d.Status != status.NoData {
			return days[i:]
		}
	}

	return nil
}

// FigureDays and FigureStrip are the engine's: a day that has only an
// incident from the provider's page has a colour on the strip but no figure,
// so it does not lengthen the span a figure states (I33).
func FigureDays(days []engine.Day) int { return engine.FigureDays(days) }

// FigureStrip: see engine.FigureStrip.
func FigureStrip(days []engine.Day) []engine.Day { return engine.FigureStrip(days) }

// DaySpan words a number of days: "1 day", "37 days".
func DaySpan(n int) string {
	if n == 1 {
		return "1 day"
	}

	return fmt.Sprintf("%d days", n)
}

// TipSide keeps the tooltip of a bar near either edge inside the strip.
func TipSide(i, n int) string {
	switch {
	case n < 28 || i < 14:
		// A short strip sits at the left of its card: open to the right.
		return "tip-l"
	case i >= n-14:
		return "tip-r"
	}

	return ""
}

// FailText says what went wrong with one failed check, in plain words.
func FailText(f engine.Failure) string {
	took := fmt.Sprintf("%.1f s", f.Took.Seconds())

	switch f.Class {
	case probe.Timeout:
		return "No answer within " + took
	case probe.Network:
		// A refused connection fails in a few milliseconds: "after 0.0 s"
		// reads as if nothing was tried.
		if took == "0.0 s" {
			return "Could not connect (refused at once)"
		}

		return "Could not connect (gave up after " + took + ")"
	case probe.ServerError:
		return fmt.Sprintf("Server error, HTTP %d", f.HTTP)
	case probe.BadResponse:
		if f.HTTP >= 400 {
			return fmt.Sprintf("Unexpected reply, HTTP %d", f.HTTP)
		}

		return "Answered, but not with what we asked for"
	}

	return f.Class.String()
}

// Tie keeps the two words of "Super Intelligence" on one line: a heading or a
// button must not break between them. The space between them becomes a
// non-breaking one; nothing else about the text changes.
func Tie(s string) string {
	return strings.ReplaceAll(s, "Super Intelligence", "Super Intelligence")
}

// unbroken are the parts of a heading a line must not break in: a date, a
// month with its year, a number with its unit, and "right now?".
var unbroken = regexp.MustCompile(`\b\d{1,2} (?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)[a-z]*(?: \d{4})?\b` +
	`|\b(?:January|February|March|April|May|June|July|August|September|October|November|December) \d{4}\b` +
	`|\b\d[\d.,]* (?:ms|s|min|minutes?|h|hours?|days?|services?)\b|right now\?$|so far$`)

// Title is a page's heading. It wraps between its parts and never inside one:
// a date, a number with its unit, or one of the names it is given. A name
// goes to the next line whole, and is broken only when it is longer than one.
func Title(s string, names ...string) template.HTML {
	s = unbroken.ReplaceAllStringFunc(Tie(s), func(m string) string { return strings.ReplaceAll(m, " ", "\u00a0") })

	// The longest name first, so that one inside another is not taken for it.
	names = slices.DeleteFunc(slices.Clone(names), func(n string) bool { return !strings.Contains(n, " ") })
	slices.SortStableFunc(names, func(a, b string) int { return len(b) - len(a) })

	var out strings.Builder

	for s != "" {
		at, name := len(s), ""

		for _, n := range names {
			if i := strings.Index(s, n); i >= 0 && i < at {
				at, name = i, n
			}
		}

		out.WriteString(template.HTMLEscapeString(s[:at]))

		if name != "" {
			out.WriteString(`<span class="nb">` + template.HTMLEscapeString(name) + `</span>`)
		}

		s = s[at+len(name):]
	}

	return template.HTML(out.String()) //nolint:gosec // every word is escaped above
}

// usd writes an amount of money. The daily budget can be a fraction of a
// cent, and "$0.0000" would say that nothing was spent.
func usd(f float64) string {
	switch {
	case f <= 0:
		return "$0"
	case f < 0.0000005:
		return "under $0.000001"
	case f < 0.01:
		return "$" + strings.TrimRight(fmt.Sprintf("%.6f", f), "0")
	case f < 1:
		// A cent is written as one: "$0.10", and a part of it is not lost.
		s := fmt.Sprintf("%.4f", f)

		return "$" + s[:4] + strings.TrimRight(s[4:], "0")
	}

	return fmt.Sprintf("$%.2f", f)
}

// icons are the line icons of the signed-in pages: 24×24 paths, drawn in the
// current text colour by the stylesheet.
var icons = map[string]string{
	"help":    `<circle cx="12" cy="12" r="9"/><path d="M9.6 9.4a2.5 2.5 0 1 1 3.4 2.4c-.7.3-1 .8-1 1.6"/><path d="M12 16.6h.01"/>`,
	"home":    `<path d="M3 11l9-7 9 7"/><path d="M5 10v10h14V10"/>`,
	"bell":    `<path d="M6 8a6 6 0 1 1 12 0c0 7 3 8 3 8H3s3-1 3-8"/><path d="M10 20a2 2 0 0 0 4 0"/>`,
	"send":    `<path d="M22 2L11 13"/><path d="M22 2l-7 20-4-9-9-4z"/>`,
	"pulse":   `<path d="M3 12h4l3-8 4 16 3-8h4"/>`,
	"key":     `<circle cx="8" cy="15" r="4"/><path d="M11 12l9-9M17 6l3 3"/>`,
	"card":    `<rect x="2" y="5" width="20" height="14" rx="2"/><path d="M2 10h20"/>`,
	"gear":    `<circle cx="12" cy="12" r="3"/><path d="M12 2v3M12 19v3M4.9 4.9l2.1 2.1M17 17l2.1 2.1M2 12h3M19 12h3M4.9 19.1L7 17M17 7l2.1-2.1"/>`,
	"ext":     `<path d="M14 4h6v6M20 4l-9 9"/><path d="M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5"/>`,
	"book":    `<path d="M4 4h10a4 4 0 0 1 4 4v12H8a4 4 0 0 1-4-4z"/><path d="M4 16a4 4 0 0 1 4-4h10"/>`,
	"plus":    `<path d="M12 5v14M5 12h14"/>`,
	"x":       `<path d="M6 6l12 12M18 6L6 18"/>`,
	"chevron": `<path d="M6 9l6 6 6-6"/>`,
	"menu":    `<path d="M4 7h16M4 12h16M4 17h16"/>`,
	"check":   `<path d="M5 12l5 5 9-10"/>`,
	"out":     `<path d="M15 4h4a1 1 0 0 1 1 1v14a1 1 0 0 1-1 1h-4M10 17l5-5-5-5M15 12H4"/>`,
	"mail":    `<rect x="3" y="5" width="18" height="14" rx="2"/><path d="M3 7l9 6 9-6"/>`,
	"gauge":   `<path d="M4 18a8 8 0 1 1 16 0"/><path d="M12 18l4-6"/>`,
	"tag":     `<path d="M3.500 4.500v6.700l9.300 9.300 7.700-7.700-9.300-9.300H4.500a1 1 0 0 0-1 1zM8 8h.01"/>`,
	"gift":    `<path d="M4 11h16v9H4zM3 7h18v4H3zM12 7v13M12 7c-1.5 0-4.5-.6-4.5-2.7C7.500 2.500 10.500 2.300 12 7c1.500-4.700 4.500-4.500 4.500-2.700C16.500 6.400 13.500 7 12 7z"/>`,
	"coin":    `<circle cx="12" cy="12" r="9"/><path d="M15 9.5c-.5-1-1.6-1.5-3-1.5-1.7 0-3 .9-3 2s1.3 1.7 3 2 3 .9 3 2-1.3 2-3 2c-1.4 0-2.5-.5-3-1.5M12 6v2M12 16v2"/>`,
	"sliders": `<path d="M4 6h10M18 6h2M4 12h4M12 12h8M4 18h12"/><circle cx="16" cy="6" r="2"/><circle cx="10" cy="12" r="2"/><circle cx="18" cy="18" r="2"/>`,
	"list":    `<path d="M9 6h11M9 12h11M9 18h11"/><circle cx="4.5" cy="6" r="1"/><circle cx="4.5" cy="12" r="1"/><circle cx="4.5" cy="18" r="1"/>`,
	"shield":  `<path d="M12 3l8 3v6c0 5-3.5 8-8 9-4.5-1-8-4-8-9V6z"/>`,
	"search":  `<circle cx="11" cy="11" r="6.5"/><path d="m20 20-4.2-4.2"/>`,
	"next":    `<path d="m9.5 6 6 6-6 6"/>`,
	"prev":    `<path d="m14.5 6-6 6 6 6"/>`,
	"down":    `<path d="m6 9.5 6 6 6-6"/>`,
	"grid":    `<rect x="4" y="4" width="6.5" height="6.5" rx="1.6"/><rect x="13.5" y="4" width="6.5" height="6.5" rx="1.6"/><rect x="4" y="13.5" width="6.5" height="6.5" rx="1.6"/><rect x="13.5" y="13.5" width="6.5" height="6.5" rx="1.6"/>`,
	"layers":  `<ellipse cx="12" cy="6.5" rx="7.5" ry="3"/><path d="M4.5 12c0 1.7 3.4 3 7.5 3s7.5-1.3 7.5-3"/><path d="M4.5 17c0 1.7 3.4 3 7.5 3s7.5-1.3 7.5-3"/>`,
	"alert":   `<path d="M12 4 3.5 19h17z"/><path d="M12 10v4M12 16.6v.01"/>`,
	"flag":    `<path d="M6 20V4.5M6 5h11l-2.5 3.8L17 12.5H6"/>`,
	"play":    `<path d="M8 5.5v13l11-6.5z"/>`,
}

// Icon is an inline SVG icon for the signed-in pages; an unknown name is none.
func Icon(name string) template.HTML {
	p, ok := icons[name]
	if !ok {
		return ""
	}

	return template.HTML(`<svg class="i" viewBox="0 0 24 24" aria-hidden="true">` + p + `</svg>`) //nolint:gosec // fixed markup from the table above
}

// Initial is the first letter of a name, for an avatar: "?" for none.
func Initial(s string) string {
	for _, r := range strings.TrimSpace(s) {
		return strings.ToUpper(string(r))
	}

	return "?"
}

// kindWord is what the calls of one kind of check are, for the operators.
func kindWord(kind string) string {
	switch kind {
	case "http":
		return "Websites opened"
	case "official":
		return "Status pages read"
	}

	name := strings.TrimPrefix(kind, "llm.")
	if name == "openai" {
		name = "OpenAI"
	}

	return "Models called (" + upperFirst(name) + ")"
}

// upperFirst begins a word with a capital letter.
func upperFirst(s string) string {
	if s == "" {
		return s
	}

	return strings.ToUpper(s[:1]) + s[1:]
}

// KindName is how a channel kind is written for people: "slack" → "Slack".
func KindName(kind string) string {
	switch kind {
	case "email":
		return "Email"
	case "slack":
		return "Slack"
	case "discord":
		return "Discord"
	case "webhook":
		return "Webhook"
	}

	return kind
}

// badgeLabel is the word on a service's badge, as the image has it: its slug,
// or its name where the slug names a product the official page leaves out.
func badgeLabel(v *engine.Service) string {
	if v.Def.Unseen(v.Def.Slug) != nil {
		return strings.ToLower(v.Def.Name)
	}

	return v.Def.Slug
}

// said is a timeline entry that ends in a sentence of the provider's page.
type said struct{ Before, Quote string }

// vendorSaid takes such an entry apart, so that the page marks the quote as
// the provider's words. It is nil for an entry that is all our own.
func vendorSaid(text string) *said {
	before, quote, ok := strings.Cut(text, ": “")
	if !ok || !strings.HasSuffix(quote, "”") {
		return nil
	}

	return &said{Before: before + ":", Quote: strings.TrimSuffix(quote, "”")}
}
