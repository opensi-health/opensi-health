// Package incident opens, updates and resolves incidents from the status the
// engine computes, and works out how far ahead of the vendor's own status
// page we were.
package incident

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Point is one sample of the success-rate chart on the incident page.
type Point struct {
	At      time.Time `json:"at"`
	Success float64   `json:"success"` // 0..1
}

// Entry is one line of the incident timeline.
type Entry struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
	// Tone picks the dot colour: bad, ok, official or info.
	Tone string `json:"tone"`
	// Cause is the provider a line names as the cause, so that hiding the
	// cause takes the line with it.
	Cause string `json:"cause,omitempty"`
}

// Timeline tones.
const (
	ToneBad      = "bad"
	ToneOK       = "ok"
	ToneOfficial = "official"
	ToneInfo     = "info"
)

// LongRunningAfter is how long an event in named regions is open before it is
// followed apart from what is wrong right now (Detail.LongRunning). A
// provider's page can hold one open for months, and the provider is not down
// for all of that time.
const LongRunningAfter = 14 * 24 * time.Hour

// Detail is everything about an incident beyond its header. It is stored in
// the `affected` JSON column.
type Detail struct {
	Models      []string `json:"models,omitempty"`  // affected model names
	Healthy     []string `json:"healthy,omitempty"` // models that stayed up
	Regions     []string `json:"regions,omitempty"`
	Timeline    []Entry  `json:"timeline,omitempty"`
	Series      []Point  `json:"series,omitempty"`
	MinSuccess  float64  `json:"min_success"`  // lowest success rate seen, 0..1
	PeakReports int      `json:"peak_reports"` // highest user reports per hour
	Sample      bool     `json:"sample,omitempty"`
	// Source is "official" for an incident opened from the provider's status
	// page alone: nothing in it was measured by us.
	Source string `json:"source,omitempty"`
	// OfficialTitle is what the provider's page called the incident, for
	// one we learned of from that page: "Service Degradation for <model>".
	// It is the provider's text, cut to officialTitleMax characters.
	OfficialTitle string `json:"official_title,omitempty"`
	// Model is the one model an incident we learned of from the provider's
	// page is about, for a provider that files an incident per model. Its
	// severity was capped at degraded: one model is not the service.
	Model string `json:"model,omitempty"`
	// OfficialResolvedAt is when the provider's page says the incident
	// ended. It is used as the end of an incident we learned of from that
	// page, and never for one we measured.
	OfficialResolvedAt time.Time `json:"official_resolved_at,omitzero"`
	// DurationSource says where the duration shown for an incident we
	// learned of from the provider's page comes from, once it is resolved:
	// DurationImpact for the window of impact the provider stated in its own
	// update (ImpactStart to ImpactEnd), DurationPosted for the time from
	// when it posted the incident to when it marked it resolved. It is empty
	// for an incident we measured.
	DurationSource string    `json:"duration_source,omitempty"`
	ImpactStart    time.Time `json:"impact_start,omitzero"`
	ImpactEnd      time.Time `json:"impact_end,omitzero"`
	// Other is set on an incident of another product on the provider's
	// status page: the page named the components it is on, and none of them
	// is this service. It holds the page's owner ("Anthropic"). Such an
	// incident is listed, and never counts against the service: not in its
	// status, uptime, incident counts or report totals.
	Other string `json:"other,omitempty"`
	// ByPage is set on an incident read from a status page shared by
	// several products before the page was split by product: it counts
	// against the service, though the page did not say which product it
	// was on.
	ByPage bool `json:"by_page,omitempty"`
	// Impact is the highest mark the vendor's page gave an incident read
	// from it (probe.ImpactMinor or ImpactHigher), ImpactUnmarked when it
	// gave none. An incident stored before the mark was kept has "".
	Impact string `json:"vendor_impact,omitempty"`
	// PageMark is the highest mark the status page itself gave the incident:
	// probe.ImpactMinor or probe.ImpactHigher, and ImpactUnmarked where it
	// gave none. An incident opened before this was kept has "" for good: the
	// page may have marked it higher than it does now. Impact also goes higher
	// for what our own checks find, so it is not the provider's word.
	PageMark string `json:"page_mark,omitempty"`
	// Parts is the parts of the provider's product that its page named on
	// an incident read from it.
	Parts []string `json:"affected_parts,omitempty"`
	// MoreParts is how many more it named than are kept (probe.PartsMax), at
	// the least.
	MoreParts int `json:"more_parts,omitempty"`
	// AlreadyOpen is set on an incident the provider's page already reported
	// at our first reading of the service. StartedAt is then our reading, and
	// says nothing of when it began.
	AlreadyOpen bool `json:"already_open,omitempty"`
	// VendorStarted is the provider's own start time of an incident read from
	// its page; zero when it gives none.
	VendorStarted time.Time `json:"vendor_started_at,omitzero"`
	// VendorID is the provider's id of the incident (probe.Notice.ID). It is
	// "" for a measured one, and for one stored before the id was kept.
	VendorID string `json:"vendor_id,omitempty"`
	// Headline is the page's own headline when the incident opened, when the
	// page had one and listed nothing else.
	Headline string `json:"vendor_headline,omitempty"`
	// VendorName is the provider's own name of the incident, where
	// OfficialTitle adds to it.
	VendorName string `json:"vendor_name,omitempty"`
	// Periods are the earlier stretches of an incident the provider opened
	// again after closing it, and ReopenedAt is when the latest one began.
	Periods    []Period  `json:"periods,omitempty"`
	ReopenedAt time.Time `json:"reopened_at,omitzero"`
	// StillBad is set on an incident that closed while the service still had
	// a problem, and StillBy says who shows it: StillListed, StillPage or
	// StillCalls.
	StillBad bool   `json:"still_bad,omitempty"`
	StillBy  string `json:"still_by,omitempty"`
	// StillModel is the model to name where StillBy is StillCalls and one
	// model of several that we call fails (Lone).
	StillModel string `json:"still_model,omitempty"`
	// CallsFrom, on a page's incident, is the first reading at which only our
	// calls failed. The incident they open after it is dated from then.
	CallsFrom time.Time `json:"calls_from,omitzero"`
	// PageFirst is set on an incident opened for a problem the page reported
	// before we opened it: no lead over the page is claimed.
	PageFirst bool `json:"page_first,omitempty"`
	// Lone is set on an incident our calls found while the one model we call
	// of several was all that failed: its title and alerts name it.
	Lone string `json:"lone,omitempty"`
	// PageOwner is whose status page it was read from, where the page is not
	// the service's own: "OpenAI" for one of its products.
	PageOwner string `json:"page_owner,omitempty"`
	// Untold is set on an incident that opened with no alert: the page
	// already listed it when we began to follow its incidents one by one. It
	// is cleared when the incident gets worse than it was then.
	Untold bool `json:"untold,omitempty"`
	// Vendor is what the vendor's list of incidents says of its times and
	// where it is (vendor.go). Nil until a record is found.
	Vendor *Vendor `json:"vendor,omitempty"`
	// LongRunning is set on a long-running regional event: open for more
	// than LongRunningAfter in named regions. It is listed, and never counts
	// against the service: not in its status, uptime, incident counts, report
	// totals or the colour of a day. No alert is sent for it.
	LongRunning bool `json:"long_running,omitempty"`
	// LongRegions says in words where a long-running event is.
	LongRegions string `json:"long_regions,omitempty"`
	// RecoveringSince is the first reading with no problem of an open
	// incident. The incident stays open for ResolveAfter from then; a problem
	// that comes back clears it. Zero while the problem is there.
	RecoveringSince time.Time `json:"recovering_since,omitzero"`
	// RecoverySaved: RecoveringSince is stored whenever it changes. Rows
	// without this may hold one that a problem has ended since.
	RecoverySaved bool `json:"recovery_saved,omitempty"`
	// Cause is the provider the service's own status page names as the
	// cause, with its words. Mentions are sentences that name a provider and
	// no more, and Denials the providers the page has ruled out.
	Cause    *Cause    `json:"cause,omitempty"`
	Mentions []Mention `json:"mentions,omitempty"`
	Denials  []Denial  `json:"denials,omitempty"`
	// LevelNow is the level an open incident is shown at now (Incident.Current)
	// as it is stored: a slug of status.Status. It is written on saving and
	// read on loading (KeepLevel, ReadLevel), and means nothing between them.
	LevelNow string `json:"level_now,omitempty"`
	// OpenedLevel and ReopenedLevel are the levels it opened at, and was last
	// opened again at, as slugs: no line of the timeline changes to them, and
	// LevelNews needs them.
	OpenedLevel   string `json:"opened_level,omitempty"`
	ReopenedLevel string `json:"reopened_level,omitempty"`
	// Unsent are the times of the lines about a change of level that nobody
	// was alerted to, so that LevelNews does not count them as told.
	Unsent []time.Time `json:"unsent_lines,omitempty"`
	// LevelGap is set where the incident was read again after a time without a
	// reading of it: how bad it was in that time is not known.
	LevelGap bool `json:"level_gap,omitempty"`
	// Reach is set on an incident that opened on our checks that the API
	// server answers, with no model call of ours failing (ServerCheck).
	Reach bool `json:"reach,omitempty"`
}

// SourceOfficial is the Source of an incident we learned of from the
// provider's status page.
const SourceOfficial = "official"

// Where the duration of an incident we learned of from the provider's page
// comes from (Detail.DurationSource).
const (
	DurationImpact = "impact"
	DurationPosted = "posted"
	// DurationRead: the page's list gave no end, so the end is our own
	// reading: when the page no longer listed the incident.
	DurationRead = "read"
)

// Who shows the problem that is left when an incident closes (Detail.StillBy).
const (
	StillListed = "listed" // the page lists another open incident
	StillPage   = "page"   // the page reports a problem
	StillCalls  = "calls"  // only our own calls see one
)

// ourReadingsWas is that label as texts stored before it changed have it.
const ourReadingsWas = "(by our own readings)"

// ourReadingsLabel follows the duration of a resolved incident read from the
// provider's page whose start the page did not give, or we did not keep.
const ourReadingsLabel = "(from our first reading)"

// asPostedLabel follows the duration of an incident that runs from when the
// provider posted it to when it marked it resolved.
const asPostedLabel = "(as posted)"

// officialFirstLine starts the first timeline line of such an incident. It
// identifies the ones stored before Source was recorded.
const officialFirstLine = "The official status page reports "

// officialListsLine starts it where the page names the incident.
const officialListsLine = "The official status page lists an incident: "

// ImpactUnmarked is the Detail.Impact of an incident read from a page that
// marked it with nothing.
const ImpactUnmarked = "unmarked"

// Minor reports whether the vendor itself marks an incident read from its
// page as minor, and never marked it higher. Such an incident is listed, and
// opens and alerts like any other; it colours no day and is not counted in a
// report's ranking.
func (i *Incident) Minor() bool {
	return i.Detail.Impact == probe.ImpactMinor && i.FromOfficial() && i.Detail.Other == "" && !i.Detail.LongRunning
}

// SeverityWord is the word for how bad an incident got, its record. For
// one the provider marks minor (Minor) it is the provider's mark, named as
// theirs: it is not a level of ours.
func (i *Incident) SeverityWord() string {
	if i.Minor() {
		return "Minor (provider’s mark)"
	}

	return i.Severity.Label()
}

// LevelNow is how bad an open incident is now: none of one that is over, that
// had no problem at its last reading, or whose level now is not known.
func (i *Incident) LevelNow() (status.Status, bool) {
	return i.Current, i.Open() && !i.Recovering() && i.Current.Bad()
}

// Level is what a list shows an incident as: an open one as it is now, one
// that is over at its worst. Of an open one whose level now is not known it is
// the worst, which the words then say (LevelWord).
func (i *Incident) Level() status.Status {
	if i.Open() && i.Current.Bad() {
		return i.Current
	}

	return i.Severity
}

// LevelUnknown reports whether an incident is open and how bad it is now is not
// known: it was stored without, and nothing has been read since.
func (i *Incident) LevelUnknown() bool { return i.Open() && i.Current == status.NoData }

// LevelWord is the word a list says of an incident: the provider's own mark of
// a minor one, or else its Level. A list gives how long it lasted beside it, so
// of one that was not that bad all along it says "at its worst" when it is over,
// and "now" of the level while it goes on.
//
// One with no problem at its last reading has no level now: its word is that of
// its worst, beside "recovering". One that was never worse than degraded is
// said as that alone: there was nothing lower to be at.
func (i *Incident) LevelWord() string {
	switch {
	case i.Minor():
		return i.SeverityWord()
	case i.Severity == status.Degraded:
		return i.Severity.Label()
	case i.LevelUnknown(), (!i.Open() || i.Recovering()) && !i.OneLevel():
		return i.Severity.Label() + " at its worst"
	case i.Recovering():
		return i.SeverityWord()
	case i.Open() && !i.OneLevel():
		return i.Level().Label() + " now"
	}

	return i.Level().Label()
}

// ShownLine is the one sentence that says what we show an incident as. Its
// summary and timeline on the page, the line of one already open and the
// alerts all say it from here:
//
//	We show it as a major outage.
//	We show it as degraded now, a major outage at its worst.
//	The provider marks it minor; we show it as degraded.
//
// Of one that is over, or had no problem at its last reading, it says "showed",
// and of one whose level now is not known, or that was not that bad all along,
// "showed it as a major outage at its worst". Lists give LevelWord.
func (i *Incident) ShownLine() string {
	level := i.Severity.Shown()
	if i.Open() && i.Current.Bad() && i.Current != i.Severity {
		level = i.Current.Shown() + " now, " + level + " at its worst"
	}

	show := "show"

	switch {
	case i.LevelUnknown():
		show = "showed"
		if i.Severity != status.Degraded {
			level += " at its worst"
		}
	case i.quiet():
		show, level = "showed", i.Severity.Shown()
		if !i.OneLevel() && i.Severity != status.Degraded {
			level += " at its worst"
		}
	}

	if i.Minor() {
		return "The provider marks it minor; we " + show + " it as " + level + "."
	}

	return "We " + show + " it as " + level + "."
}

// StoredSummary is the stored summary of a closed incident of ours, as it may
// be said now: one that was not at its worst all along is not said to have
// "had" that level. Only the opening words of our own are changed, "Acme had a
// major outage", to the ones Summarise writes today.
func (i *Incident) StoredSummary() string {
	if i.Open() || i.FromOfficial() || i.Severity <= status.Degraded || i.OneLevel() {
		return i.Summary
	}

	rest, ok := strings.CutPrefix(i.Summary, i.ServiceName+" had a "+strings.ToLower(i.Severity.Label()))
	if !ok || !strings.HasPrefix(rest, ";") && !strings.HasPrefix(rest, ".") {
		return i.Summary
	}

	return i.ServiceName + " had a problem, " + i.Severity.Shown() + " at its worst" + rest
}

// Listed reports whether the provider's page lists the incident as one, under
// an id or a name of its own. Another was read from the page's headline or
// the state of a part, and no text says that the page lists it.
func (i *Incident) Listed() bool {
	title := i.Detail.OfficialTitle

	return i.Detail.VendorID != "" || title != "" && !strings.EqualFold(title, titled(i.Detail.Headline))
}

// quiet reports whether nothing of the incident shows now: it is over, or
// had no problem at its last reading. Its texts are in the past tense.
func (i *Incident) quiet() bool { return !i.Open() || i.Recovering() }

// statusAsShown matches a sentence of a stored text that says what an
// incident is shown as, without the provider's mark.
var statusAsShown = regexp.MustCompile(`We (show|showed) it as (degraded|a partial outage|a major outage)\.`)

// barelyShown matches a level as such texts were first written: "Degraded",
// "major outage".
var barelyShown = regexp.MustCompile(`\b([Ww]e (?:now )?show(?:ed)? it as )(Degraded|(?:[Pp]artial|[Mm]ajor) outage)\b`)

// barelyWorst is the second level of such a text.
var barelyWorst = regexp.MustCompile(`( it as [a-z ]+ now, )((?:partial|major) outage at its worst)`)

// straightMark finds the two sentences of ours that had a straight apostrophe.
var straightMark = regexp.MustCompile(`(^The provider|It does not count against .+)'s (update puts|status\.)`)

// respell writes the levels in the stored texts of an incident as ShownLine
// does, and our apostrophes as the pages do. It reports whether it changed one.
func respell(inc *Incident) bool {
	return retext(inc, func(s string) string {
		s = barelyShown.ReplaceAllStringFunc(s, func(m string) string {
			found := barelyShown.FindStringSubmatch(m)
			if found[2] == "Degraded" {
				return found[1] + "degraded"
			}

			return found[1] + "a " + strings.ToLower(found[2])
		})

		return straightMark.ReplaceAllString(barelyWorst.ReplaceAllString(s, "${1}a ${2}"), "${1}’s ${2}")
	})
}

// retext puts the stored texts of an incident through fix, and reports
// whether that changed one.
func retext(inc *Incident, fix func(string) string) bool {
	changed := false
	put := func(s string) string {
		out := fix(s)
		changed = changed || out != s

		return out
	}

	inc.Summary = put(inc.Summary)
	inc.Detail.Timeline = slices.Clone(inc.Detail.Timeline)

	for i := range inc.Detail.Timeline {
		inc.Detail.Timeline[i].Text = put(inc.Detail.Timeline[i].Text)
	}

	return changed
}

// followedIn is the line that says where a long-running event is.
var followedIn = regexp.MustCompile(`^(Open for more than \d+ days in )(.+)(: now followed as a long-running regional event\.)$`)

// relocate drops from that line the places that are not this event's: it was
// written while several events were one incident.
func relocate(inc *Incident) bool {
	where := inc.Detail.LongRegions
	if !inc.Detail.LongRunning || where == "" {
		return false
	}

	return retext(inc, func(s string) string {
		found := followedIn.FindStringSubmatch(s)
		if found == nil || !slices.Contains(strings.Split(strings.ReplaceAll(found[2], " and ", ", "), ", "), where) {
			return s
		}

		return found[1] + where + found[3]
	})
}

// restate says the provider's mark in the texts of a minor incident that leave
// it out, and reports whether it changed one.
func restate(inc *Incident) bool {
	if !inc.Minor() {
		return false
	}

	return retext(inc, func(s string) string {
		return statusAsShown.ReplaceAllString(s, "The provider marks it minor; we ${1} it as ${2}.")
	})
}

// FromOfficial reports whether the incident was opened from the provider's
// status page alone. Its series is then a drawn step, not a success rate, and
// no page may call it measured.
func (i *Incident) FromOfficial() bool {
	if i.Detail.Source == SourceOfficial {
		return true
	}

	return len(i.Detail.Timeline) > 0 && strings.HasPrefix(i.Detail.Timeline[0].Text, officialFirstLine)
}

// ServerCheck reports whether all we saw of the incident is that the API
// server did not answer our checks. Those run no model, so no text speaks of
// failed requests or of a success rate.
func (i *Incident) ServerCheck() bool {
	return i.Detail.Reach && len(i.Detail.Models) == 0 && !i.FromOfficial()
}

// OtherLabel is how a list names an incident of another product: "Other
// Anthropic product". It is "" for an incident of the service itself.
func (i *Incident) OtherLabel() string {
	if i.Detail.Other == "" {
		return ""
	}

	return "Other " + i.Detail.Other + " product"
}

// Incident is one period during which a service was not operational.
type Incident struct {
	ID          uint64
	ServiceID   uint32
	Service     string // slug
	ServiceName string
	// Severity is the worst status reached; Current is the status now.
	Severity          status.Status
	Current           status.Status
	StartedAt         time.Time
	ResolvedAt        time.Time // zero while open
	OfficialStartedAt time.Time // zero if the vendor never acknowledged it
	Summary           string
	Detail            Detail
}

// Open reports whether the incident is still going.
func (i *Incident) Open() bool { return i.ResolvedAt.IsZero() }

// Recovering reports whether an open incident had no problem at its last
// reading. The service's status is then operational, and the incident closes
// when that has held for ResolveAfter. Every page that names an open incident
// says "recovering" for it and not "ongoing".
func (i *Incident) Recovering() bool { return i.Open() && !i.Detail.RecoveringSince.IsZero() }

// Began is when the incident began, as far as we can say. One read from the
// provider's page began when the provider says it did, where it gives a start
// that is not after our own reading of it; else at StartedAt. For one that was
// already open when we started watching, and a long-running event, only the
// provider's start will do: known is false when it was already open and the
// page gives none. The order of what the provider says is in vendor.go.
func (i *Incident) Began() (at time.Time, known bool) {
	at, kind := i.start()

	return at, kind != startUnknown
}

// HasDuration reports whether there is a duration to show: whether we know
// when the incident began.
func (i *Incident) HasDuration() bool {
	_, known := i.Began()

	return known
}

// Duration is the time the incident counts (CountedSpans), to countedEnd. It is never shown for one that is AlreadyOpen or LongRunning: pages
// use ShownDuration and HasDuration.
func (i *Incident) Duration(now time.Time) time.Duration {
	return total(i.CountedSpans(now))
}

// hasImpact reports whether the incident carries a window of impact the
// provider stated, one that can be shown as a duration.
func (i *Incident) hasImpact() bool {
	return i.Detail.DurationSource == DurationImpact && i.Detail.ImpactEnd.After(i.Detail.ImpactStart) && !i.Detail.ImpactStart.IsZero()
}

// ShownDuration is the duration the pages show: the window of impact the
// provider stated, when there is one, and otherwise the time from Began, the
// time between periods left out. It is the time between the two minutes the
// pages show, and is zero when the start is not known (see HasDuration).
func (i *Incident) ShownDuration(now time.Time) time.Duration {
	if !i.HasDuration() {
		return 0
	}

	if from, to, ok := i.window(); ok {
		return total([]Period{{from, to}})
	}

	return total(append(slices.Clone(i.Detail.Periods), Period{i.latestStart(), i.countedEnd(now)}))
}

// AsPosted reports whether the duration shown for a resolved incident is
// the provider's posted-to-resolved time: one we learned of from its page
// that states no window of impact. One with no start of the provider's runs
// from our own reading, and is not that (OurReadings). An open incident's duration is "so far", and an
// incident we measured, one whose end is our own reading and one of several
// periods are not that, so none of them is.
func (i *Incident) AsPosted() bool {
	return i.spanShown() && !i.EndIsOurs() && len(i.Detail.Periods) == 0 && i.startIsVendors()
}

// spanShown reports whether the duration shown for a resolved incident read from
// the provider's page is its whole span, and not a stated window of impact.
func (i *Incident) spanShown() bool {
	_, _, stated := i.window()

	return !i.Open() && i.FromOfficial() && !stated && i.HasDuration()
}

// startIsVendors is false where the start that is shown is our own reading:
// the provider gives none, or a part of its page showed a problem to us before
// the notice was posted.
func (i *Incident) startIsVendors() bool {
	_, kind := i.start()

	return kind == startPage || kind == startStated
}

// StartIsOurs reports whether the duration shown for a resolved incident read
// from the provider's page runs from our own reading.
func (i *Incident) StartIsOurs() bool {
	return i.spanShown() && !i.startIsVendors()
}

// OurReadings reports whether such an incident has no start of the
// provider's at all, so that its duration is "(from our first reading)". Its
// end is the provider's.
func (i *Incident) OurReadings() bool {
	return i.StartIsOurs() && i.pageStart().IsZero() && !i.EndIsOurs() && len(i.Detail.Periods) == 0
}

// DurationLabel says where the duration comes from, in the words that follow
// it: "(as posted)", "(from our first reading)", or "".
func (i *Incident) DurationLabel() string {
	switch {
	case i.AsPosted():
		return asPostedLabel
	case i.OurReadings():
		return ourReadingsLabel
	}

	return ""
}

// moreEvents is the count once put after a long-running event's title when
// the page held several: ours, not the provider's.
var moreEvents = regexp.MustCompile(` \(and \d+ more (event|incident)s?\)”`)

// moreEventsEnd is the same count at the end of a stored title.
var moreEventsEnd = regexp.MustCompile(` \(and \d+ more (event|incident)s?\)$`)

// ownPlaces narrows the places of an open incident that was stored for several
// events to those its title names: the others are followed on their own.
func ownPlaces(regions, title string) string {
	var named []string

	for _, r := range strings.Split(strings.ReplaceAll(regions, " and ", ", "), ", ") {
		if strings.Contains(title, " in "+r+":") || strings.HasSuffix(title, " in "+r+")") {
			named = append(named, r)
		}
	}

	if len(named) == 0 {
		return regions
	}

	return strings.Join(named, " and ")
}

// recount drops that count from a long-running incident's title and from the
// quotes in its texts. The title goes into every summary written later.
func recount(inc *Incident) bool {
	if !inc.Detail.LongRunning {
		return false
	}

	changed := false
	fix := func(s string) string {
		out := moreEvents.ReplaceAllString(s, "”")
		changed = changed || out != s

		return out
	}

	inc.Summary = fix(inc.Summary)
	inc.Detail.Timeline = slices.Clone(inc.Detail.Timeline)

	for i := range inc.Detail.Timeline {
		inc.Detail.Timeline[i].Text = fix(inc.Detail.Timeline[i].Text)
	}

	title := inc.Detail.OfficialTitle
	if moreEventsEnd.MatchString(title) {
		inc.Detail.OfficialTitle, changed = moreEventsEnd.ReplaceAllString(title, ""), true

		if inc.Open() {
			inc.Detail.LongRegions = ownPlaces(inc.Detail.LongRegions, inc.Detail.OfficialTitle)
		}
	}

	if name := moreEventsEnd.ReplaceAllString(inc.Detail.VendorName, ""); name != inc.Detail.VendorName {
		inc.Detail.VendorName, changed = name, true
	}

	return changed
}

// Relabel puts right the texts of a stored incident and reports whether it
// did: a level in an old spelling (respell), places that are not an event's
// own (relocate), "(as posted)" after a duration that runs from our own reading, a
// minor incident's level given without the provider's mark, an end said in our
// own jargon (reclose), our word for a page's state quoted as a title it gave
// (unquote), a page said to list what it does not (unlist), a
// length that is not the one between the two minutes shown (retotal),
// checks of the API server told as model calls (recheck) and a time without a
// problem that may be over (dropRecovery).
func Relabel(inc *Incident) bool {
	restated := respell(inc)
	restated = restate(inc) || restated
	restated = recount(inc) || restated
	restated = unquote(inc) || restated
	restated = relocate(inc) || restated
	restated = reclose(inc) || restated
	restated = unlist(inc) || restated
	restated = retotal(inc) || restated
	restated = recheck(inc) || restated
	restated = dropRecovery(inc) || restated

	if !inc.OurReadings() {
		return restated
	}

	changed := restated
	fix := func(s string) string {
		out := strings.NewReplacer(asPostedLabel, ourReadingsLabel, ourReadingsWas, ourReadingsLabel).Replace(s)
		changed = changed || out != s

		return out
	}

	inc.Summary = fix(inc.Summary)
	inc.Detail.Timeline = slices.Clone(inc.Detail.Timeline)

	for i := range inc.Detail.Timeline {
		inc.Detail.Timeline[i].Text = fix(inc.Detail.Timeline[i].Text)
	}

	return changed
}

// DurationText is the duration the pages show, in words (DurationWords),
// followed by its label (DurationLabel): "27 min (as posted)". A page that
// sets the label apart builds it from DurationWords and DurationLabel. It is "" when the start is not known.
func (i *Incident) DurationText(now time.Time) string {
	if !i.HasDuration() {
		return ""
	}

	text := i.DurationWords(now)
	if label := i.DurationLabel(); label != "" {
		text += " " + label
	}

	return text
}

// Lead is how long before the vendor's page we detected the incident. ok is
// false when the vendor never acknowledged it, or acknowledged it first.
func (i *Incident) Lead() (d time.Duration, ok bool) {
	if i.Detail.PageFirst || i.OfficialStartedAt.IsZero() || !i.OfficialStartedAt.After(i.StartedAt) {
		return 0, false
	}

	return i.OfficialStartedAt.Sub(i.StartedAt), true
}

// EventKind says what happened to an incident.
type EventKind string

const (
	Opened   EventKind = "opened"
	Updated  EventKind = "updated" // severity changed
	Resolved EventKind = "resolved"
	// Noted says that what the incident records changed and nothing else
	// did: it is saved, and no alert is sent for it.
	Noted EventKind = "noted"
)

// Event is emitted by the manager. Incident is a copy: receivers may keep it.
type Event struct {
	Kind     EventKind
	At       time.Time
	Incident Incident
	// Reopened marks the update that opens a closed incident again.
	Reopened bool
	// Marked: an update in which only the provider's mark changed, not the
	// level. It alerts nobody.
	Marked bool
}

// Silent reports whether the event is saved and alerts nobody.
func (e Event) Silent() bool { return e.Kind == Noted || e.Incident.Detail.Untold }
