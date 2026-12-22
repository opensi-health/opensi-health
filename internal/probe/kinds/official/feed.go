package official

import (
	"bytes"
	"encoding/xml"
	"html"
	"io"
	"regexp"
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

// key ties together the updates of one incident: they share a link.
func (i feedItem) key() string {
	for _, k := range []string{strings.TrimSpace(i.Link.Text), i.Link.Href} {
		if k != "" {
			return k
		}
	}

	return i.Title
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
				return t.UTC()
			}
		}
	}

	return time.Time{}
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

	operational := probe.OfficialState{State: probe.OfficialOperational, Description: "No open incidents"}

	if len(items) == 0 {
		return operational, nil
	}

	newest := items[0]
	for _, it := range items[1:] {
		if it.when().After(newest.when()) {
			newest = it
		}
	}

	text := strings.ToLower(newest.text())
	maintenance := newest.hasCategory("maintenance") ||
		maintenanceRE.MatchString(strings.ToLower(newest.Title))

	stale := incidentStale
	if maintenance {
		stale = maintenanceStale
	}

	at := newest.when()
	resolved := newest.hasCategory("resolved", "completed") ||
		resolvedTitleRE.MatchString(strings.ToLower(newest.Title)) || resolvedBodyRE.MatchString(text)

	if resolved || (!at.IsZero() && now.Sub(at) > stale) {
		// The closing entry may be the one that says what the cause was.
		if resolved && !maintenance && now.Sub(at) <= stale {
			operational.ClosedSaid = feedWords(items, newest).Pack()
		}

		return operational, nil
	}

	// The incident began with its first update, which is the oldest entry
	// that shares the newest one's link.
	started := at

	for _, it := range items {
		if it.key() == newest.key() && !it.when().IsZero() && it.when().Before(started) {
			started = it.when()
		}
	}

	title := strings.TrimSpace(spaceRE.ReplaceAllString(newest.Title, " "))
	out := probe.OfficialState{Description: title, IncidentTitle: title, IncidentStarted: started}
	if !maintenance {
		out.Said = feedWords(items, newest).Pack()
	}

	// The severity the page files the newest entry under is its mark.
	for _, mark := range []string{"outage", "major outage", "major", "disruption", "partial outage", "partial", "info", "degraded", "degraded performance", "minor"} {
		if newest.hasCategory(mark) {
			out.IncidentImpact = markOf(mark)

			break
		}
	}

	// A page that files its entries under a severity is taken at its word
	// before any keyword in the text.
	switch {
	case maintenance:
		out.State = probe.OfficialMaintenance
	case newest.hasCategory("outage", "major outage", "major"):
		out.State = probe.OfficialMajor
	case newest.hasCategory("disruption", "partial outage", "partial"):
		out.State = probe.OfficialPartial
	case newest.hasCategory("info", "degraded", "degraded performance", "minor"):
		out.State = probe.OfficialDegraded
	case partialRE.MatchString(text):
		out.State = probe.OfficialPartial
	case majorRE.MatchString(text):
		out.State = probe.OfficialMajor
	default:
		out.State = probe.OfficialDegraded
	}

	return out, nil
}
