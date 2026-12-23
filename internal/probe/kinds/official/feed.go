package official

import (
	"bytes"
	"encoding/xml"
	"html"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// A feed is a history of updates, not a statement of the current state, so
// the state has to be read off the newest entry. Two limits keep an old
// entry from being reported forever when a vendor never posts a closing one.
const (
	incidentStale    = 7 * 24 * time.Hour
	maintenanceStale = 24 * time.Hour
)

// feed is an RSS 2.0 channel or an Atom feed; one struct decodes both.
type feed struct {
	XMLName xml.Name
	Items   []feedItem `xml:"channel>item"`
	Entries []feedItem `xml:"entry"`
}

type feedItem struct {
	Title       string   `xml:"title"`
	Description string   `xml:"description"`
	Summary     string   `xml:"summary"`
	Content     string   `xml:"content"`
	Categories  []string `xml:"category"`
	PubDate     string   `xml:"pubDate"`
	Updated     string   `xml:"updated"`
	Published   string   `xml:"published"`
	GUID        string   `xml:"guid"`
	ID          string   `xml:"id"`
	Link        struct {
		Href string `xml:"href,attr"`
		Text string `xml:",chardata"`
	} `xml:"link"`
}

func (i feedItem) text() string {
	return i.Title + " " + plain(i.Description+" "+i.Summary+" "+i.Content)
}

// link is the entry's link.
func (i feedItem) link() string {
	return firstNonEmpty(strings.TrimSpace(i.Link.Text), i.Link.Href)
}

// incidentLink is the link without the fragment that, after a path of its
// own, names one update of the incident.
func (i feedItem) incidentLink() string {
	u, err := url.Parse(i.link())
	if err != nil || strings.Trim(u.Path, "/") == "" {
		return i.link()
	}

	u.Fragment = ""

	return u.String()
}

// ownLink reports whether the entry's link is one incident's own, and not
// the page's front that every entry points at.
func (i feedItem) ownLink() bool {
	u, err := url.Parse(i.link())

	return err == nil && (strings.Trim(u.Path, "/") != "" || u.Fragment != "" || u.RawQuery != "")
}

// key ties together the updates of one incident: they share its link, or,
// where the link is the page's front or there is none, its title.
func (i feedItem) key() string {
	if i.ownLink() {
		return i.incidentLink()
	}

	return strings.TrimSpace(spaceRE.ReplaceAllString(i.Title, " "))
}

var feedDates = []string{
	time.RFC1123Z, time.RFC1123, time.RFC3339, time.RFC822Z, time.RFC822,
	"Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 MST", "Mon, 02 Jan 2006 15:04:05 Z",
}

func (i feedItem) when() time.Time {
	for _, raw := range []string{i.PubDate, i.Updated, i.Published} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}

		for _, layout := range feedDates {
			if t, err := time.Parse(layout, raw); err == nil {
				return atZone(t)
			}
		}
	}

	return time.Time{}
}

// zoneHours are the zone names a feed's date may carry, with their offsets
// from UTC (RFC 822). Go reads a name it does not know as UTC.
var zoneHours = map[string]int{"EST": -5, "EDT": -4, "CST": -6, "CDT": -5, "MST": -7, "MDT": -6, "PST": -8, "PDT": -7}

// atZone is a parsed date in UTC, with the offset of its zone name applied.
func atZone(t time.Time) time.Time {
	if name, offset := t.Zone(); offset == 0 {
		t = t.Add(-time.Duration(zoneHours[name]) * time.Hour)
	}

	return t.UTC()
}

var (
	tagRE   = regexp.MustCompile(`<[^>]*>`)
	spaceRE = regexp.MustCompile(`\s+`)

	// Words that close an incident when they appear in a title, and the
	// stricter phrases that close one from the body. The body is held to
	// whole phrases because an open incident often says "will be resolved".
	resolvedTitleRE = regexp.MustCompile(`\b(resolved|operating normally|operational|recovered|restored|completed)\b`)
	resolvedBodyRE  = regexp.MustCompile(`\b(status: resolved|status: completed|(has|have) been (resolved|restored|mitigated|completed)|` +
		`(is|are) (now )?(resolved|fully operational)|incident (is )?resolved|operating normally|back to normal|` +
		`(has|have) (fully )?recovered|maintenance (is|has been) complete(d)?)\b` +
		// Datadog's pages open the newest update with its status: "Resolved - ...".
		`|(^|\s)(resolved|completed) - `)
	maintenanceRE = regexp.MustCompile(`\b(maintenance|scheduled)\b`)
	majorRE       = regexp.MustCompile(`\b(major outage|full outage|service disruption|outage|unavailable|down)\b`)
	partialRE     = regexp.MustCompile(`\b(partial outage|partially|elevated errors?|increased errors?|error rates?)\b`)
)

// plain strips markup from an entry body so that keywords are matched against
// the words a person would read.
func plain(s string) string {
	s = html.UnescapeString(tagRE.ReplaceAllString(html.UnescapeString(s), " "))

	return spaceRE.ReplaceAllString(s, " ")
}

// groupRE reads the "[Group: Component]" or "[Group]" that opens the title
// of an entry on a page shared by several products (status.x.ai files
// "[Grok API: Chat] API model outage" and "[Grok Build: Desktop] ...").
var groupRE = regexp.MustCompile(`^\s*\[([^\]:]+)(?::[^\]]*)?\]\s*`)

// group is the product an entry's title names, and the title without it.
// A title that names none has an empty group and is returned as it is.
func group(title string) (string, string) {
	m := groupRE.FindStringSubmatchIndex(title)
	if m == nil {
		return "", title
	}

	return strings.TrimSpace(title[m[2]:m[3]]), strings.TrimSpace(title[m[1]:])
}

// inGroup keeps the entries of one product of a shared page, each with its
// title stripped of the product's name. An entry of another product, or one
// that names no product, is not this service's.
func inGroup(items []feedItem, component string) []feedItem {
	var out []feedItem

	for _, it := range items {
		g, rest := group(it.Title)
		if g == "" || !strings.EqualFold(g, component) {
			continue
		}

		it.Title = rest
		out = append(out, it)
	}

	return out
}

// hasCategory reports whether the entry is filed under any of the names.
func (i feedItem) hasCategory(names ...string) bool {
	for _, c := range i.Categories {
		for _, n := range names {
			if strings.EqualFold(strings.TrimSpace(c), n) {
				return true
			}
		}
	}

	return false
}

// clockSlack is how far a provider's clock may run ahead of ours.
const clockSlack = 10 * time.Minute

// begun drops the entries dated after now. An entry with no date is kept.
func begun(items []feedItem, now time.Time) []feedItem {
	var out []feedItem

	for _, it := range items {
		if !it.when().After(now.Add(clockSlack)) {
			out = append(out, it)
		}
	}

	return out
}

func parseFeed(body []byte, component string, now time.Time) (probe.OfficialState, error) {
	var f feed

	dec := xml.NewDecoder(bytes.NewReader(body))
	dec.Strict = false
	// Feeds declare all sorts of encodings and are UTF-8 or ASCII in practice.
	dec.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }

	if err := dec.Decode(&f); err != nil {
		return probe.OfficialState{}, errFormat
	}

	switch f.XMLName.Local {
	case "rss", "feed", "RDF":
	default:
		return probe.OfficialState{}, errFormat
	}

	items := append(f.Items, f.Entries...)
	if component != "" {
		items = inGroup(items, component)
	}

	// A plan for later is not news of now: a maintenance announced for next
	// month would read as maintenance today, and hide an outage under it.
	items = begun(items, now)

	// An entry the page titles as a test is no incident.
	items = slices.DeleteFunc(items, func(i feedItem) bool { return probe.TestTitle(i.Title) })

	operational := probe.OfficialState{State: probe.OfficialOperational, Description: "No open incidents", Listed: true}

	if len(items) == 0 {
		return operational, nil
	}

	// The newest entry of each incident, the newest incident first.
	var latest []feedItem

	at := map[string]int{}

	for _, it := range items {
		switch j, ok := at[it.key()]; {
		case !ok:
			at[it.key()] = len(latest)
			latest = append(latest, it)
		case it.when().After(latest[j].when()):
			latest[j] = it
		}
	}

	slices.SortStableFunc(latest, func(a, b feedItem) int { return b.when().Compare(a.when()) })

	newest := latest[0]
	out := operational
	head := feedReading(items, newest, now)

	var notices []probe.Notice

	if head.open {
		out = probe.OfficialState{
			State: head.notice.State, Description: head.notice.Title, IncidentTitle: head.notice.Title,
			IncidentStarted: head.notice.Started, IncidentImpact: head.notice.Impact, Listed: true,
		}

		if !head.maintenance {
			out.Said = feedWords(items, newest).Pack()
			notices = append(notices, head.notice)
		}
	} else if head.over {
		// The closing entry may be the one that says what the cause was.
		out.ClosedSaid = feedWords(items, newest).Pack()
	}

	// An earlier incident of its own link that the feed still has as being
	// worked on is open too, whatever the newest entry is about.
	for _, it := range latest[1:] {
		r := feedReading(items, it, now)
		if !r.open || r.maintenance || !it.ownLink() || !workedOnRE.MatchString(strings.ToLower(it.text())) {
			continue
		}

		notices = append(notices, r.notice)

		if severity[r.notice.State] > severity[out.State] {
			out.State = r.notice.State
		}

		if out.IncidentTitle == "" {
			out.IncidentTitle, out.IncidentStarted, out.Description = r.notice.Title, r.notice.Started, r.notice.Title
			out.IncidentImpact = r.notice.Impact
		}
	}

	out.Notices = probe.PackNotices(notices)

	var ended []probe.Ended

	for _, it := range latest {
		if e, ok := feedEnded(items, it, now); ok {
			ended = append(ended, e)
		}
	}

	out.Ended = probe.PackEnded(ended)

	return out, nil
}

// workedOnRE is the words of an entry whose incident is still being worked on.
var workedOnRE = regexp.MustCompile(`\b(investigating|identified|monitoring)\b`)

// feedOver reports whether an entry says that its incident is over.
func feedOver(it feedItem) bool {
	return it.hasCategory("resolved", "completed") || resolvedTitleRE.MatchString(strings.ToLower(it.Title)) ||
		resolvedBodyRE.MatchString(strings.ToLower(it.text()))
}

// feedMaintenance reports whether an entry is about maintenance.
func feedMaintenance(it feedItem) bool {
	return it.hasCategory("maintenance") || maintenanceRE.MatchString(strings.ToLower(it.Title))
}

// feedBegan is what the entries of one incident say of its start: the date of
// the oldest, which is its first update, and that entry's own id. A feed that
// keeps one entry per incident may date it anew at each update: single is set.
func feedBegan(items []feedItem, newest feedItem) (started time.Time, id string, single bool) {
	started = newest.when()

	var (
		oldest time.Time
		n      int
		guid   string
	)

	for _, it := range items {
		if it.key() != newest.key() {
			continue
		}

		n++

		when := it.when()
		if !when.IsZero() && when.Before(started) {
			started = when
		}

		if id := firstNonEmpty(strings.TrimSpace(it.GUID), strings.TrimSpace(it.ID)); id != "" && (guid == "" || when.Before(oldest)) {
			guid, oldest = id, when
		}
	}

	switch {
	case newest.ownLink():
		id = newest.incidentLink()
	case guid != "":
		id = guid
	default:
		id = probe.NoticeKey(spaceRE.ReplaceAllString(newest.Title, " "), started)
	}

	return started, id, n == 1
}

// feedEnded is a closed incident of the feed, which ended at the date of the
// entry that closed it. With one entry per incident that date may be its
// start: the reader takes it only when it is after the start it has read.
func feedEnded(items []feedItem, newest feedItem, now time.Time) (probe.Ended, bool) {
	at := newest.when()
	if !feedOver(newest) || feedMaintenance(newest) || at.IsZero() || now.Sub(at) > incidentStale {
		return probe.Ended{}, false
	}

	started, id, single := feedBegan(items, newest)
	words := feedWords(items, newest)
	out := probe.Ended{ID: id, Title: words.Title, End: at, Updates: words.Updates}

	if single {
		return out, true
	}

	var marks []mark

	for _, it := range items {
		if when := it.when(); it.key() == newest.key() && !when.IsZero() {
			marks = append(marks, mark{when, feedOver(it)})
		}
	}

	spans, open := spansOf(started, ordered(marks))
	if open {
		return probe.Ended{}, false
	}

	last := len(spans) - 1
	out.Started, out.End = started, spans[last].To

	if last > 0 {
		out.Earlier, out.Since = spans[:last], spans[last].From
	}

	return out, true
}

type reading struct {
	open, over, maintenance bool
	notice                  probe.Notice
}

// feedReading is what the newest entry of one incident says of it.
func feedReading(items []feedItem, newest feedItem, now time.Time) reading {
	text := strings.ToLower(newest.text())
	out := reading{maintenance: feedMaintenance(newest)}

	stale := incidentStale
	if out.maintenance {
		stale = maintenanceStale
	}

	at := newest.when()
	resolved := feedOver(newest)

	if resolved || (!at.IsZero() && now.Sub(at) > stale) {
		out.over = resolved && !out.maintenance && now.Sub(at) <= stale

		return out
	}

	out.open = true

	// The incident began with its first update, which is the oldest entry
	// of it. That entry's own id names the incident where its link does not.
	started, id, single := feedBegan(items, newest)

	title := strings.TrimSpace(spaceRE.ReplaceAllString(newest.Title, " "))
	n := probe.Notice{ID: id, Title: title, Started: started, Redated: single, Updates: feedWords(items, newest).Updates}

	// The severity the page files the newest entry under is its mark.
	for _, mark := range []string{"outage", "major outage", "major", "disruption", "partial outage", "partial", "info", "degraded", "degraded performance", "minor"} {
		if newest.hasCategory(mark) {
			n.Impact = markOf(mark)

			break
		}
	}

	// A page that files its entries under a severity is taken at its word
	// before any keyword in the text.
	switch {
	case out.maintenance:
		n.State = probe.OfficialMaintenance
	case newest.hasCategory("outage", "major outage", "major"):
		n.State = probe.OfficialMajor
	case newest.hasCategory("disruption", "partial outage", "partial"):
		n.State = probe.OfficialPartial
	case newest.hasCategory("info", "degraded", "degraded performance", "minor"):
		n.State = probe.OfficialDegraded
	case partialRE.MatchString(text):
		n.State = probe.OfficialPartial
	case majorRE.MatchString(text):
		n.State = probe.OfficialMajor
	default:
		n.State = probe.OfficialDegraded
	}

	out.notice = n

	return out
}
