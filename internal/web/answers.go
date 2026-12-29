package web

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// reportsAside follows the list of what a status comes from.
const reportsAside = " We also count problem reports from visitors, which never set a status."

// An answer says no more than was read (I98). "X is working", "X is
// degraded" and "X is down" are said on our own word only, and that word
// needs model calls of ours, enough of them in the last 24 hours
// (engine.MinFigureCalls). Otherwise the answer says whose page reports what,
// what our checks showed, or that we could not read the page.

// callsSpeak reports whether our model calls are enough to speak of the
// service in our own name.
func callsSpeak(v *engine.Service) bool {
	return measuredByUs(v) && !reachOnly(v) && v.HasUptime
}

// working reports whether the answer may say the service is working: it is
// operational, and every one of enough recent calls of ours succeeded.
func working(v *engine.Service) bool {
	return v.Status == status.Operational && v.Measured == status.Operational && callsSpeak(v) && v.Uptime24h >= 1
}

// ownSays reports whether a bad status is said in the service's name: our
// calls found it, and there are enough of them.
func ownSays(v *engine.Service) bool {
	return v.Status.Bad() && v.Source == engine.SourceMeasured && callsSpeak(v)
}

// pageSays reports whether the answer is the word of the official page.
func pageSays(v *engine.Service) bool {
	return v.HasO && v.Official == v.Status && v.Status != status.NoData && !working(v) && !ownSays(v)
}

// pageName is the possessive of who publishes the official page a service is
// read from: "OpenAI’s".
func pageName(v *engine.Service) string { return v.Def.OfficialOwner() + "’s" }

// forPart names what the page's word is about, joined by the word given
// (" with Replicate"), when we read only a part of the page. Its other parts
// may be in trouble, so "no problem" alone would be untrue of the page. It is
// empty for a page read whole.
func forPart(v *engine.Service, join, name string) string {
	if part := v.Def.OfficialPart(); part != "" {
		return " " + join + " " + part
	}

	if v.Def.OfficialPartOnly() {
		return " " + join + " " + theName(name)
	}

	return ""
}

// stillOpen is said of a page whose parts are green while it lists an
// incident: "no problem" alone would read as if the incident were over.
const stillOpen = "shows no problem now, and still lists an incident as open"

// unmonitored reports whether the official page was read and gives no status,
// because its owner monitors none of the parts it lists.
func unmonitored(v *engine.Service) bool {
	return v.HasO && v.Official == status.NoData && v.Unmonitored
}

// Blind reports whether nothing we have could have shown an incident of the
// service: its status page monitors none of the parts it lists, and no check
// of ours reaches it. An empty incident list then says nothing about whether
// there was one, and no page or answer lets it.
func Blind(v *engine.Service) bool {
	return unmonitored(v) && v.Measured == status.NoData && len(KnownDays(v.Days)) == 0
}

// BlindNote is said in place of "no incidents" of a Blind service.
func BlindNote(v *engine.Service) string {
	return capital(pageName(v)) + " status page doesn’t monitor the parts it lists, so an empty list here does not mean there was no incident."
}

// blindHope is the one thing that would still show: a problem that the
// provider writes on its page itself.
func blindHope(v *engine.Service) string {
	return "We would see a problem only if " + v.Def.OfficialOwner() + " posts one there itself."
}

// blindWhy is the reason under "No data" of a Blind service.
func blindWhy(v *engine.Service) string {
	return capital(noReading(v)) + ". " + blindHope(v)
}

// noReading is what is said of a page that gave no status: it was not read,
// or it monitors nothing.
func noReading(v *engine.Service) string {
	if unmonitored(v) {
		return pageName(v) + " status page doesn’t monitor the parts it lists"
	}

	return "we couldn’t read " + pageName(v) + " status page"
}

// stillListed reports whether the official page shows no problem while an
// incident read from it is open and still on its list. One that is recovering
// is no longer listed, and one read from the page's headline alone never was.
func stillListed(v *engine.Service) bool {
	if v.Official != status.Operational || !v.PageLists {
		return false
	}

	listed := func(inc *incident.Incident) bool {
		return inc != nil && inc.Open() && inc.FromOfficial() && inc.Listed() && !inc.Recovering()
	}

	return listed(v.Open) || slices.ContainsFunc(v.AlsoOpen, listed)
}

// readingClause is what was read of a service, under name, as a clause with
// no "yes" or "no" before it: "OpenAI’s status page reports no problem".
func readingClause(v *engine.Service, name string) string {
	name = theName(name)

	switch {
	case v.Status == status.Operational:
		except := ""
		if v.LongRunning != nil {
			except = ", " + exceptRegions(longRegionsOf(v))
		}

		switch {
		case working(v):
			return name + " is working" + except
		case pageSays(v) && stillListed(v):
			return pageName(v) + " status page " + stillOpen + except
		case pageSays(v):
			return pageName(v) + " status page reports no problem" + forPart(v, "with", name) + except
		case v.HasO:
			// The page gave no status: nothing of ours stands in for it.
			return noReading(v)
		case measuredHow(v) == howCalls:
			return "our calls to " + name + " show no problem" + except
		}

		return "our checks of " + name + " show no problem" + except
	case v.Status.Bad():
		switch {
		case ownSays(v) && v.Status == status.Major:
			return name + " is down"
		case ownSays(v):
			return name + " " + statusClause(v.Status)
		case pageSays(v):
			return pageName(v) + " status page reports a problem" + forPart(v, "with", name)
		case measuredHow(v) == howCalls:
			if m := loneModel(v); m != "" && !serverFails(v) {
				name = m
			}

			return "our calls to " + name + " show " + statusNoun(v.Status)
		}

		return "our checks of " + name + " show " + statusNoun(v.Status)
	case v.HasO:
		return noReading(v)
	}

	return "we can’t tell right now"
}

// capital starts a clause that opens a line with a capital letter. A name
// keeps its own spelling: only "we", "our", "the" and "on" are raised.
func capital(s string) string {
	for _, w := range []string{"we ", "our ", "the ", "on "} {
		if strings.HasPrefix(s, w) {
			r, n := utf8.DecodeRuneInString(s)

			return string(unicode.ToUpper(r)) + s[n:]
		}
	}

	return s
}

// ReadAt says when the reading behind an answer was taken, as a time that
// stays true in a file kept for later: "status page read 4 Oct 14:58 UTC".
// It is empty when nothing was read.
func ReadAt(v *engine.Service) string {
	const layout = "2 Jan 15:04 UTC"

	// Beside an answer that only says the page reports a problem, the level
	// we show it as is said too.
	level := ""
	if pageSays(v) && v.Status.Bad() {
		level = "shown here as " + v.Status.Shown() + ", "
	}

	switch {
	case v.Source == engine.SourceMeasured && !pageSays(v) && !v.LastCheck.IsZero():
		// The answer is ours, so the time is that of our own check.
		return "last check " + readAt(v).UTC().Format(layout)
	case v.HasO && v.Official != status.NoData && !v.OfficialAt.IsZero():
		return level + "status page read " + v.OfficialAt.UTC().Format(layout)
	case v.Measured != status.NoData && !v.LastCheck.IsZero():
		return "last check " + readAt(v).UTC().Format(layout)
	}

	return ""
}

// cardAgo is Ago in short units, for the card.
var cardAgo = strings.NewReplacer(" seconds ", " s ", " hours ", " h ", " days ", " d ")

// embedLine is the line of the embedded card under the service's name. The
// card is 360 by 90 pixels on the pages that hold it, which is room for two
// lines of about 40 characters.
func embedLine(v *engine.Service, now time.Time) string {
	line := v.Status.Label()

	switch {
	case v.Status == status.Operational && !working(v):
		except := ""
		if v.LongRunning != nil {
			except = ", " + exceptRegions("")
		}

		switch {
		case pageSays(v) && stillListed(v):
			line = "Status page shows no problem now, incident still listed"
		case pageSays(v):
			line = "Status page reports no problem" + except
		case v.HasO:
			line = capital(noReading(v))
		case measuredHow(v) == howCalls:
			line = "Our calls show no problem" + except
		default:
			line = "Our checks show no problem" + except
		}
	case v.Status.Bad() && pageSays(v):
		line = "Status page reports a problem · shown as " + v.Status.Shown()
	case v.Status == status.NoData && unmonitored(v):
		line = "Its status page doesn’t monitor the parts it lists"
	case v.Status == status.NoData && v.HasO:
		line = "Status page not read"
	}

	if pageSays(v) && !v.OfficialAt.IsZero() {
		line += " · read " + cardAgo.Replace(Ago(v.OfficialAt, now))
	} else if v.HasUptime && !reachOnly(v) {
		line += fmt.Sprintf(" · %s uptime, 24 h", engine.Pct(v.Uptime24h))
	}

	return line
}

// Unread is how many services have an official status page that we could not
// read just now. Nothing about them is said to be fine (I98).
func Unread(s *engine.Snapshot) int { return UnreadIn(s, "") }

// UnreadIn is Unread for one category, or for all with "".
func UnreadIn(s *engine.Snapshot, cat catalog.Category) int {
	n := 0

	for _, v := range s.Services {
		if (cat == "" || v.Def.Category == cat) && present(v) && !noSource(v) && v.HasO && v.Official == status.NoData && !unmonitored(v) {
			n++
		}
	}

	return n
}

// unreadLine is "we couldn’t read 2 status pages", or nothing.
func unreadLine(s *engine.Snapshot) string {
	n := Unread(s)
	if n == 0 {
		return ""
	}

	return "we couldn’t read " + Count(n, "status page", "status pages")
}

// callsPhrase is how often the calls of ours that really run are made to a
// service's models: "one small call to Claude Haiku 5.5 every 5 min", or "one
// model call to each of 2 models every 24 h". The intervals are the ones the scheduler runs
// (engine.Model.Every: the check's own in the catalog or PROBE_INTERVALS,
// else its tier's on the profile), as todayLine says them for the site. It is
// "" when no call runs. Every page that says how often one service is called
// says it from here (I32).
func callsPhrase(v *engine.Service) string {
	if v.CallsUnpaid {
		return ""
	}

	var lo, hi time.Duration

	n, name, also := 0, "", ""

	for _, m := range v.Models {
		if !realCall(m) || m.Every <= 0 {
			continue
		}

		name = m.Name

		if lo == 0 || m.Every < lo {
			lo = m.Every
		}

		hi = max(hi, m.Every)
		n++

		if d := closerCall(m); d > 0 {
			also = duringProblem(d)
		}
	}

	switch {
	case n == 0:
		return ""
	case n == 1:
		return "one small call to " + name + " " + Every(lo) + also
	case lo == hi:
		return "one model call to each of " + Count(n, "model", "models") + " " + Every(lo) + also
	}

	return "model calls every " + Span(lo) + " to " + Span(hi) + also
}

// duringProblem follows how often a model is called, where it is also called
// more closely while there is a problem: every is how often at most then. The
// day's budget can end that. It is "" for 0.
func duringProblem(every time.Duration) string {
	switch every {
	case 0:
		return ""
	case time.Minute:
		return " (up to every minute during a problem)"
	}

	return " (up to every " + Span(every) + " during a problem)"
}

// closerCall is the interval a model is called at most closely during a
// problem, else 0. One called an hour apart or less often never is.
func closerCall(m *engine.Model) time.Duration {
	if m.Every >= config.SparseFrom {
		return 0
	}

	return m.Closer
}

// closerIn is duringProblem of a model of one of the providers that is called
// more closely then, else "".
func closerIn(calls map[*engine.Service]bool) string {
	for v := range calls {
		for _, m := range v.Models {
			if d := closerCall(m); d > 0 && realCall(m) {
				return duringProblem(d)
			}
		}
	}

	return ""
}

// loneCalls is callsPhrase for a service whose calls can't speak for it: only
// one of its models is called, or none more than once a day. Else it is "".
// Such calls are not "real calls" to the service all day (I44, I167).
func loneCalls(v *engine.Service) string {
	if v.OneModel {
		return callsPhrase(v)
	}

	for _, m := range v.Models {
		if realCall(m) && m.Every < 24*time.Hour {
			return ""
		}
	}

	return callsPhrase(v)
}

// lastCall is our last call to a service of loneCalls: "Our last call to Claude
// Haiku 5.5", or "Our last daily model calls to the Claude API".
func lastCall(v *engine.Service) string {
	n, daily, name := 0, "", ""

	for _, m := range v.Models {
		if realCall(m) && m.Every > 0 {
			n++
			name = m.Name

			if m.Every == 24*time.Hour {
				daily = "daily "
			}
		}
	}

	if n == 1 {
		return "Our last " + daily + "call to " + name
	}

	return "Our last " + daily + "model " + plural(n, "call", "calls") + " to " + theName(calledName(v))
}

// lastCalls reports whether every such call was answered the last time and
// the API server, checked beside them, answers too.
func lastCalls(v *engine.Service) bool {
	if !v.Reached || v.Measured != status.Operational {
		return false
	}

	n := 0

	for _, m := range v.Models {
		if !realCall(m) || m.Every <= 0 {
			continue
		}

		// One missed call changes no status, and it got no answer.
		if m.Status != status.Operational || m.Window.N == 0 || m.Window.OK < m.Window.N || m.Window.Ours > 0 {
			return false
		}

		n++
	}

	return n > 0
}

// loneModel is the one model we call of the several a service has, or "". What
// our calls find is said of it by its name (I167).
func loneModel(v *engine.Service) string {
	if !v.OneModel {
		return ""
	}

	for _, m := range v.Models {
		if realCall(m) {
			return m.Name
		}
	}

	return ""
}

// calledName is what our own calls and checks reach. The product line of a
// provider with an app names the app too, and we do not call the app.
func calledName(v *engine.Service) string {
	what := v.Def.Product
	if what == "" {
		what = v.Def.Name
	}

	if len(v.Def.Also) > 0 {
		what = v.Def.ShortName()
	}

	if e := v.Def.Excludes(); e != nil && e.Called {
		what = e.Name
	}

	return what
}

// howChecked answers "How does OpenSI Health check X?": what is read, by whom
// it is published and what the readers' reports are for.
func howChecked(v *engine.Service) string {
	return "The status comes from " + checkedBy(v) + "." + reportsAside
}

// nowSays opens a sentence with the answer, without the "yes", "partly" or
// "no" that answers another question.
func nowSays(answer string) string {
	for _, word := range []string{"Partly: ", "Yes, ", "No, "} {
		if rest, ok := strings.CutPrefix(answer, word); ok {
			return "Right now " + rest
		}
	}

	return answer
}
