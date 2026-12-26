package official

import (
	"bytes"
	"encoding/xml"
	"html"
	"io"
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

	// named is the page's own id of the incident, where the link ends in it
	// and the page files the incident once for each part it touched (inGroup).
	named string
	// noEnd: the entry's date is not known to be when its incident ended.
	noEnd bool
}

func (i feedItem) text() string {
	return i.Title + " " + plain(i.Description+" "+i.Summary+" "+i.Content)
}

// link is the entry's link.
func (i feedItem) link() string {
	return firstNonEmpty(strings.TrimSpace(i.Link.Text), i.Link.Href)
}

// incidentLink is what names the incident: the page's own id, or the link
// (probe.FeedLink).
func (i feedItem) incidentLink() string {
	if i.named != "" {
		return i.named
	}

	id, _ := probe.FeedLink(i.link())

	return id
}

// ownLink reports whether the entry's link is one incident's own, and not
// the page's front that every entry points at.
func (i feedItem) ownLink() bool {
	_, own := probe.FeedLink(i.link())

	return own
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
	// Work a service runs on a schedule, which can fail like any other:
	// "Scheduled jobs failing".
	scheduledWorkRE = regexp.MustCompile(`\bscheduled (jobs?|tasks?|runs?|actions?|workflows?|triggers?|functions?|queries|messages?|reports?)\b`)
	// Words of a major outage in a title. "Outage" there, and "downtime" where
	// nothing beside it says that it was planned or small, are a part of the
	// service at most: providers title their smallest incidents so.
	majorTitleRE = regexp.MustCompile(`\b(service disruption|unavailable|down)\b`)
	outageRE     = regexp.MustCompile(`\boutage\b`)
	downtimeRE   = regexp.MustCompile(`^downtime$|\bdowntime,? (due to|caused by)\b`)
	smallRE      = regexp.MustCompile(`\b(scheduled|planned|brief|limited|minimal|partial|some|intermittent|zero|no|without)\b`)
	// A title in the provider's own words for less than an outage.
	lesserTitleRE = regexp.MustCompile(`\b(degraded|degradation|slow|slowness|latency)\b`)
	// A title that says part of what it offers does not work.
	partTitleRE = regexp.MustCompile(`^some\b.*\b(cannot|can['’]t|unable to)\b|\bnot starting\b`)
	// A title that names no part of the service, its names aside.
	genericRE = regexp.MustCompile(`^(?:\W|\b(?:the|our|a|of|with|on|all|service|platform|api|issues?|errors?|incident|disruption|` +
		`investigating|outage|unavailable|down|major|elevated|increased|everything|cloud|is|are|currently|services|` +
		`completely|fully|full|total|complete|again|for all (?:users|customers)|(?:in|across) all regions)\b)*$`)
	// "Down" of the past, or in another sense: nothing is said to be out now.
	notOutRE = regexp.MustCompile(`\b(was|were|yesterday|last (night|week))\b|` +
		`\b(slow(s|ed|ing)?|shut(s|ting)?|scal(e|es|ed|ing)|wind(s|ing)?|wound|break(s|ing)?|broken|cool(s|ed|ing)?) down\b`)
	apiRE = regexp.MustCompile(`\bapi\b`)
	// "Down to normal levels" says nothing is down.
	downToRE = regexp.MustCompile(`\bdown (to|by)\b`)
	// After "and" or "but", words that take the outage back or narrow it.
	takenRE = regexp.MustCompile(`\b(and|but)\b.*\b(only|working|works|again|back|available|brought)\b`)
	// Words of something being out, of whatever it is.
	looseRE = regexp.MustCompile(`\b(unavailable|unavailability|inaccessible|outage|service disruption|(is|are|went|been|now|completely) down)\b`)
	// Beside them in one sentence: that it did not happen, that it is another's
	// or only maybe, and that it is over ("will be fixed" is not).
	deniedRE = regexp.MustCompile(`\b(not|never|no longer)\b|n['’]t\b`)
	elseRE   = regexp.MustCompile(`\bupstream\b|\bunavailable or (incomplete|delayed|slow)\b`)
	overRE   = regexp.MustCompile(`\b(has been|have been|was|were|is now|are now) (fully )?(resolved|fixed|restored|recovered|mitigated)\b|` +
		`\b(back to normal|operating normally)\b`)
	limitRE = regexp.MustCompile(`\b(some|small number|few|certain|may|might|briefly|intermittent|intermittently|regions?|subset|partial|partially|` +
		`one model|except|dashboard|console|docs)\b`)
	sentenceEndRE = regexp.MustCompile(`[.!?;]+(\s|$)`)
	partialRE     = regexp.MustCompile(`\b(partial outage|partially|elevated errors?|increased errors?|error rates?)\b`)
)

// plain strips markup from an entry body so that keywords are matched against
// the words a person would read.
func plain(s string) string {
	s = html.UnescapeString(tagRE.ReplaceAllString(html.UnescapeString(s), " "))

	return spaceRE.ReplaceAllString(s, " ")
}

// whose is what a feed's words may call the whole of the service it is read
// for: its names, and "the API" unless it is no API.
type whose struct {
	names []string
	noAPI bool
}

// companies are those a notice may name beside its own service, the longer
// of two names first.
var companies = func() *regexp.Regexp {
	it := `(github|gitlab|aws|amazon|google cloud|gcp|google|microsoft|azure|cloudflare|openai|anthropic|vercel|stripe|slack|twilio|` +
		`supabase|clerk|auth0|okta|datadog|heroku|fastly|akamai|docker|npm|pypi|hugging face)`

	return regexp.MustCompile(`\b` + it + `(?:['’]s)?(?: api| services?)? (?:is|are|was|were|has|have|went|continues|reports?|reported|down|unavailable|` +
		`experienc\w+|outage|incident)\b|\boutage (?:at|with|on|of|from) (?:our )?` + it + `\b`)
}()

// stated matches a title that is as a whole a plain statement of an outage of
// the whole service.
func (w whose) stated() *regexp.Regexp {
	all := []string{"platform"}
	if !w.noAPI {
		all = append(all, "api")
	}

	for _, n := range w.names {
		all = append(all, regexp.QuoteMeta(strings.ToLower(n)))
	}

	return regexp.MustCompile(`^(?:major|full|total|complete) outage(?: of (?:the |our )?(?:` + strings.Join(all, "|") + `))?$`)
}

// theirs reports whether a title speaks of another company's outage.
func (w whose) theirs(title string) bool {
	return outageRE.MatchString(title) && w.elsewhere(title)
}

// elsewhere reports whether what is out, by these words, is another company's
// or the status page.
func (w whose) elsewhere(s string) bool {
	if strings.Contains(s, "status page") {
		return true
	}

	m := companies.FindStringSubmatch(s)
	if m == nil {
		return false
	}

	it := m[1] + m[2]

	return !slices.ContainsFunc(w.names, func(n string) bool {
		n = strings.ToLower(n)

		return named(n).MatchString(it) || named(it).MatchString(n)
	})
}

// named matches a name where it stands as words of its own.
func named(n string) *regexp.Regexp {
	return regexp.MustCompile(`(^|[^\pL\pN])` + regexp.QuoteMeta(n) + `($|[^\pL\pN])`)
}

// generic reports whether a title names no part of the service. To what is no
// API, "the API" is a part.
func (w whose) generic(title string) bool {
	// The longer of two names first: "claude.ai" before "claude".
	names := slices.Clone(w.names)
	slices.SortStableFunc(names, func(a, b string) int { return len(b) - len(a) })

	for _, n := range names {
		title = named(strings.ToLower(n)).ReplaceAllString(title, "$1 $2")
	}

	return genericRE.MatchString(title) && (!w.noAPI || !apiRE.MatchString(title))
}

// whole matches a sentence, or the second half of one, that says the whole
// service is out: its subject is all of it, and nothing follows that narrows
// what is out.
func (w whose) whole(title string) *regexp.Regexp {
	all := []string{`(?:the|our) (?:(?:whole|entire) )?platform`, `all (?:of )?(?:our )?services`}
	// "The service" may be the one the title names.
	if w.generic(title) {
		all = append(all, `(?:the|our) (?:(?:whole|entire) )?service`)
	}

	if !w.noAPI {
		all = append(all, `(?:the|our) api`)
	}

	for _, n := range w.names {
		n = regexp.QuoteMeta(strings.ToLower(n))
		all = append(all, `(?:the )?`+n+`(?: api)?`, `all (?:of )?`+n+`(?:['’]s)? services`)
	}

	it := `(?:` + strings.Join(all, "|") + `)`
	outage := `(?:a |an )?(?:(?:total|widespread|complete|major|full) )?(?:outage|service disruption)`
	then := `(?: (?:for all (?:users|customers|requests)|affecting all (?:users|customers|requests|services|workloads)))?` +
		`(?:,? (?:since|due to|because|and|but) .*)?\s*$`

	return regexp.MustCompile(`(?:^|, and | - )(?:since [^,]+, )?(?:` +
		`(?:we|` + it + `) (?:is|are|went|has been|have been) (?:(?:currently|completely|now|fully) )?(?:down|unavailable)` +
		`|(?:we|` + it + `) (?:is|are) (?:currently )?(?:facing|experiencing|suffering) ` + outage + `(?: (?:of|on) ` + it + `)?` +
		`|we are (?:currently )?investigating a (?:total|major|full) outage` +
		`|(?:this|there) is a (?:total|widespread|complete|major|full) outage)` + then)
}

// sentences are those of an entry's body, in lower case.
func (i feedItem) sentences() []string {
	body := strings.ToLower(plain(i.Description + " " + i.Summary + " " + i.Content))

	return sentenceEndRE.Split(strings.TrimSpace(body), -1)
}

// severe is how bad the words of an open entry say it is, where its page files
// it under no severity. The whole service is out only where the title says so
// of nothing less than the whole (see generic)
// or a sentence of the text says it of all of it; a looser word of something
// being out is a part of it, and nothing where it is another company's.
func severe(it feedItem, w whose) string {
	title := downToRE.ReplaceAllString(strings.ToLower(strings.TrimSpace(it.Title)), "")
	says := it.sentences()
	for i := range says {
		says[i] = downToRE.ReplaceAllString(says[i], "")
	}

	whole := w.whole(title)
	plainly := func(s string) bool {
		return whole.MatchString(s) && !limitRE.MatchString(s) && !deniedRE.MatchString(s) && !overRE.MatchString(s) && !takenRE.MatchString(s)
	}
	said := slices.ContainsFunc(says, plainly)
	// "Down" or "unavailable" in a title, of something of the service's own.
	out := majorTitleRE.MatchString(title) && !w.elsewhere(title)

	switch {
	case w.theirs(title) && !said:
		return probe.OfficialDegraded
	case partialRE.MatchString(strings.ToLower(it.text())):
		return probe.OfficialPartial
	case said, plainly(title), w.stated().MatchString(title), out && w.generic(title):
		return probe.OfficialMajor
	case outageRE.MatchString(title) && !smallRE.MatchString(title), downtimeRE.MatchString(title) && !smallRE.MatchString(title):
		return probe.OfficialPartial
	case partTitleRE.MatchString(title), out && !deniedRE.MatchString(title) && !notOutRE.MatchString(title):
		return probe.OfficialPartial
	case !lesserTitleRE.MatchString(title) && !w.elsewhere(title) && slices.ContainsFunc(says, func(s string) bool {
		return looseRE.MatchString(s) && !deniedRE.MatchString(s) && !elseRE.MatchString(s) && !overRE.MatchString(s) && !w.elsewhere(s)
	}):
		return probe.OfficialPartial
	}

	return probe.OfficialDegraded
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
//
// Such a page files one incident once for each part it touched ("[Grok: iOS]",
// "[Grok: grok.com]"), with one id and a link of its own for each. It is one
// incident: it goes by the id, and is read from the part that is worst off, by
// rank, the first of equals. So it is over once it is over for every part, at
// the last one's entry. Where the page keeps one entry for each, dated at the
// start, the incident began with the earliest, whichever is read. Once all are
// over, entries of different dates may each have been dated anew at its part's
// end: no one of them is then known to be the end of the whole.
func inGroup(items []feedItem, component string, rank func(feedItem) int) []feedItem {
	var own []feedItem

	newest := map[string]feedItem{} // by link
	links := map[string][]string{}  // by id, in the feed's order
	filed := map[string]int{}       // the entries of an id
	began := map[string]time.Time{} // its earliest date

	for _, it := range items {
		g, rest := group(it.Title)
		if g == "" || !strings.EqualFold(g, component) {
			continue
		}

		it.Title = rest

		if id, link := strings.TrimSpace(it.GUID), it.incidentLink(); id != link && it.ownLink() && probe.SameID(link, id) {
			it.named = id
			filed[id]++

			if at := it.when(); !at.IsZero() && (began[id].IsZero() || at.Before(began[id])) {
				began[id] = at
			}

			was, ok := newest[link]
			if !ok {
				links[id] = append(links[id], link)
			}

			if !ok || it.when().After(was.when()) {
				newest[link] = it
			}
		}

		own = append(own, it)
	}

	worst := map[string]string{} // the link that an id is read from

	for id, all := range links {
		worst[id] = all[0]

		for _, link := range all[1:] {
			a, b := newest[link], newest[worst[id]]
			if ra, rb := rank(a), rank(b); ra > rb || ra == 0 && rb == 0 && a.when().After(b.when()) {
				worst[id] = link
			}
		}
	}

	for i, it := range own {
		if n := len(links[it.named]); n > 1 && n == filed[it.named] && !began[it.named].IsZero() {
			own[i].PubDate = began[it.named].Format(time.RFC3339)
			own[i].noEnd = !slices.ContainsFunc(links[it.named], func(link string) bool { return !feedOver(newest[link]) }) &&
				slices.ContainsFunc(links[it.named], func(link string) bool { return !newest[link].when().Equal(began[it.named]) })
		}
	}

	return slices.DeleteFunc(own, func(it feedItem) bool {
		link, _ := probe.FeedLink(it.link())

		return it.named != "" && link != worst[it.named]
	})
}

// feedRank orders the entries of one incident by how bad each says it is: over,
// maintenance, then open by its level.
func feedRank(it feedItem, now time.Time, w whose) int {
	switch r := feedReading([]feedItem{it}, it, now, w); {
	case !r.open:
		return 0
	case r.maintenance:
		return 1
	default:
		return 2 + severity[r.notice.State]
	}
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

func parseFeed(body []byte, component string, now time.Time, who ...whose) (probe.OfficialState, error) {
	var w whose
	if len(who) > 0 {
		w = who[0]
	}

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

	// A plan for later is not news of now: a maintenance announced for next
	// month would read as maintenance today, and hide an outage under it.
	items := begun(append(f.Items, f.Entries...), now)
	if component != "" {
		items = inGroup(items, component, func(i feedItem) int { return feedRank(i, now, w) })
	}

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
	head := feedReading(items, newest, now, w)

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
		r := feedReading(items, it, now, w)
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
	return it.hasCategory("maintenance") || maintenanceRE.MatchString(scheduledWorkRE.ReplaceAllString(strings.ToLower(it.Title), ""))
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
		// Parts dated apart (inGroup): the reader takes our own reading.
		if newest.noEnd {
			out.End = time.Time{}
		}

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
func feedReading(items []feedItem, newest feedItem, now time.Time, w whose) reading {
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
	default:
		n.State = severe(newest, w)
	}

	out.notice = n

	return out
}
