package vendor

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"errors"
	"html"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// errFormat means a list was fetched but is not in the format it should be.
var errFormat = errors.New("vendor: unrecognised incident list")

// Parse reads a page's incident list in one of the catalog's formats. page is
// the host its records are kept under, base the address of the status page
// people read, and now the time it was read (see Source).
func Parse(format string, body []byte, page, base string, now time.Time) ([]Incident, error) {
	var (
		list []Incident
		err  error
	)

	switch format {
	case "statuspage", "incidentio":
		list, err = parseStatuspage(body, base)
	case "rss", "instatus": // an Instatus page's history is a feed
		list, err = parseFeed(body)
		if format == "instatus" {
			list = instatusIDs(list, base)
		}
	case "gworkspace", "gcloud":
		list, err = parseGoogle(body, base)
	case "awshealth":
		list, err = parseAWS(body)
	case "betterstack":
		list, err = parseBetterStack(body, base)
	default:
		return nil, errFormat
	}

	if err != nil {
		return nil, err
	}

	out := list[:0]

	for _, i := range list {
		// A record with no name of its own could not be told from another.
		if i.VendorID == "" || len(i.VendorID) > idMax || i.Title == "" {
			continue
		}

		i.Page, i.Origin, i.FirstReadAt, i.ReadAt = page, OriginRead, now, now
		i.URL = httpsOnly(i.URL)
		i.readImpact()

		out = append(out, i)
	}

	return out, nil
}

// idMax is the longest identifier of a record.
const idMax = 255

// instatusIDs gives the records of an Instatus history the ids of the page's
// summary, which the status is read from: the last part of the incident's
// link, or its address.
func instatusIDs(list []Incident, base string) []Incident {
	for n := range list {
		i := &list[n]

		u, err := url.Parse(i.URL)
		if err != nil || strings.Trim(u.Path, "/") == "" {
			continue
		}

		id := path.Base(u.Path)
		i.Also = append(i.Also, i.VendorID, strings.TrimRight(base, "/")+"/"+id)
		i.VendorID = id
	}

	return list
}

func httpsOnly(link string) string {
	if u, err := url.Parse(link); err != nil || u.Scheme != "https" || u.Host == "" {
		return ""
	}

	return link
}

// at reads a time in RFC 3339; zero for anything else.
func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
	if err != nil {
		return time.Time{}
	}

	return t.UTC()
}

func first(vals ...string) string {
	for _, v := range vals {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}

	return ""
}

func addPart(parts []string, name string) []string {
	name = strings.TrimSpace(name)
	if name == "" || slices.ContainsFunc(parts, func(p string) bool { return strings.EqualFold(p, name) }) {
		return parts
	}

	return append(parts, name)
}

var (
	breakRE = regexp.MustCompile(`(?i)<br\s*/?>|</(?:p|div|li|h[1-6]|small|strong|b)>`)
	paraRE  = regexp.MustCompile(`(?i)<br\s*/?>|</(?:p|div|li|h[1-6])>`)
	tagRE   = regexp.MustCompile(`<[^>]*>`)
	blankRE = regexp.MustCompile(`[ \t\r\f\v\x{00a0}]+`)
	linesRE = regexp.MustCompile(` ?\n(?: ?\n)+ ?`)
)

// words is what a person reads of a piece of HTML or of plain text: no
// markup, one space between words, paragraphs kept.
func words(s string) string {
	s = paraRE.ReplaceAllString(s, "\n")
	s = html.UnescapeString(tagRE.ReplaceAllString(s, ""))

	return tidy(linkRE.ReplaceAllString(s, "$1"))
}

// linkRE finds a Markdown link: its words are kept.
var linkRE = regexp.MustCompile(`\[([^\]\n]+)\]\((?:https?://|mailto:)[^)\s]+\)`)

func tidy(s string) string {
	s = blankRE.ReplaceAllString(s, " ")
	s = linesRE.ReplaceAllString(s, "\n\n")

	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, " \n", "\n"), "\n ", "\n"))
}

// --- Statuspage and incident.io ---------------------------------------------

func parseStatuspage(body []byte, base string) ([]Incident, error) {
	type component struct {
		Name string `json:"name"`
	}

	var doc struct {
		Page *struct {
			URL string `json:"url"`
		} `json:"page"`
		Incidents *[]struct {
			ID         string      `json:"id"`
			Name       string      `json:"name"`
			Status     string      `json:"status"`
			Impact     string      `json:"impact"`
			StartedAt  string      `json:"started_at"`
			ResolvedAt string      `json:"resolved_at"`
			Components []component `json:"components"`
			Updates    []struct {
				Status    string      `json:"status"`
				Body      string      `json:"body"`
				CreatedAt string      `json:"created_at"`
				DisplayAt string      `json:"display_at"`
				Affected  []component `json:"affected_components"`
			} `json:"incident_updates"`
		} `json:"incidents"`
	}

	if json.Unmarshal(body, &doc) != nil || doc.Page == nil || doc.Incidents == nil {
		return nil, errFormat
	}

	// The page names its own address; the catalog's is used when it does not.
	home := first(httpsOnly(doc.Page.URL), base)

	var out []Incident

	for _, d := range *doc.Incidents {
		i := Incident{VendorID: d.ID, Title: d.Name, Level: level(d.Impact)}

		if d.ID != "" {
			i.URL = strings.TrimRight(home, "/") + "/incidents/" + url.PathEscape(d.ID)
		}

		for _, c := range d.Components {
			i.Parts = addPart(i.Parts, c.Name)
		}

		for _, u := range d.Updates {
			i.Updates = append(i.Updates, Update{
				At: at(first(u.DisplayAt, u.CreatedAt)), State: strings.ToLower(u.Status), Text: words(u.Body),
			})

			for _, c := range u.Affected {
				i.Parts = addPart(i.Parts, c.Name)
			}
		}

		i.settle(at(d.StartedAt), at(d.ResolvedAt))
		out = append(out, i)
	}

	return out, nil
}

// level is a vendor's word for how bad an incident is. "none" is the word of
// a page that did not say.
func level(s string) string {
	if s = strings.ToLower(strings.TrimSpace(s)); s == "none" {
		return ""
	}

	return s
}

// --- Google Workspace and Google Cloud --------------------------------------

func parseGoogle(body []byte, base string) ([]Incident, error) {
	var list []struct {
		ID       string `json:"id"`
		Begin    string `json:"begin"`
		End      string `json:"end"`
		Desc     string `json:"external_desc"`
		Impact   string `json:"status_impact"`
		URI      string `json:"uri"`
		Affected []struct {
			ID           string `json:"id"`
			Title        string `json:"title"`
			CurrentTitle string `json:"current_title"`
		} `json:"affected_products"`
		Updates []struct {
			When   string `json:"when"`
			Text   string `json:"text"`
			Status string `json:"status"`
		} `json:"updates"`
	}

	if json.Unmarshal(body, &list) != nil || list == nil {
		return nil, errFormat
	}

	var out []Incident

	for _, d := range list {
		i := Incident{VendorID: d.ID, Title: headline(d.Desc), Level: level(d.Impact)}

		if d.URI != "" && !strings.Contains(d.URI, ":") {
			i.URL = strings.TrimRight(base, "/") + "/" + strings.TrimLeft(d.URI, "/")
		}

		for _, a := range d.Affected {
			i.Parts = addPart(i.Parts, first(a.CurrentTitle, a.Title))
			i.PartIDs = addPart(i.PartIDs, a.ID)
		}

		for _, u := range d.Updates {
			i.Updates = append(i.Updates, Update{At: at(u.When), State: googleState(u.Status), Text: unmark(u.Text)})
		}

		// "Incident began at ... and ended at ...": the page's own words for
		// begin and end. An end closes the incident before a post says so.
		begin, end := at(d.Begin), at(d.End)
		i.settle(time.Time{}, time.Time{})

		if i.ResolvedAt.IsZero() {
			i.ResolvedAt = end
		}

		if !begin.IsZero() {
			i.ImpactStart, i.ImpactFrom = begin, FromPage
			if end.After(begin) {
				i.ImpactEnd = end
			}
		}

		out = append(out, i)
	}

	return out, nil
}

func googleState(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, "_", " "))
}

var (
	headRE = regexp.MustCompile(`(?m)^\s*#+\s*(?:#+\s*)?`)
	hardRE = regexp.MustCompile(`(?m)[ \t\\]*\\[ \t]*$`) // a line break written as a backslash
	escRE  = regexp.MustCompile(`\\([\\.\-_*#()\[\]!])`)
)

// unmark takes the marks of Markdown headings and bold off a text and leaves
// its words.
func unmark(s string) string {
	s = strings.ReplaceAll(headRE.ReplaceAllString(s, ""), "**", "")
	s = hardRE.ReplaceAllString(escRE.ReplaceAllString(linkRE.ReplaceAllString(s, "$1"), "$1"), "")

	return tidy(s)
}

// headline is the first line of a text that says something: it opens with a
// "**Title:**" or "**Summary:**" heading.
func headline(desc string) string {
	for _, line := range strings.Split(unmark(desc), "\n") {
		for _, head := range []string{"Title", "Summary", "Description"} {
			if rest, ok := strings.CutPrefix(line, head); ok {
				line = strings.TrimLeft(rest, ": ")
			}
		}

		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}

	return ""
}

// --- AWS Health --------------------------------------------------------------

func parseAWS(body []byte) ([]Incident, error) {
	var list []struct {
		Arn     string      `json:"arn"`
		Date    json.Number `json:"date"`
		Region  string      `json:"region_name"`
		Service string      `json:"service_name"`
		Summary string      `json:"summary"`
		Log     []struct {
			Summary   string      `json:"summary"`
			Message   string      `json:"message"`
			Status    json.Number `json:"status"`
			Timestamp json.Number `json:"timestamp"`
		} `json:"event_log"`
	}

	text, ok := utf8Of(body)
	if !ok || json.Unmarshal(text, &list) != nil || list == nil {
		return nil, errFormat
	}

	var out []Incident

	for _, d := range list {
		i := Incident{VendorID: d.Arn, Parts: addPart(nil, d.Service)}
		if i.VendorID == "" {
			i.VendorID = probe.NoticeKey(d.Service+" "+d.Region, epoch(d.Date))
		}

		what := d.Summary

		for _, l := range d.Log {
			// A status of 0 closes an event; the others say how bad it is.
			state := "update"
			if l.Status == "0" {
				state = "resolved"
			}

			// A title in the log says more than the event's own ("Region
			// Availability").
			what = first(l.Summary, what)

			i.Updates = append(i.Updates, Update{At: epoch(l.Timestamp), State: state, Text: words(l.Message)})
		}

		i.Title = first(d.Service, "AWS") + " in " + d.Region + ": " + strings.TrimSpace(what)
		i.settle(epoch(d.Date), time.Time{})

		for n := range i.Updates {
			if i.Updates[n].State == "update" {
				i.Updates[n].State = ""
			}
		}

		out = append(out, i)
	}

	return out, nil
}

func epoch(n json.Number) time.Time {
	v, err := strconv.ParseInt(n.String(), 10, 64)
	if err != nil || v <= 0 {
		return time.Time{}
	}

	return time.Unix(v, 0).UTC()
}

// utf8Of turns a document into UTF-8: AWS serves UTF-16 with a byte order
// mark.
func utf8Of(b []byte) ([]byte, bool) {
	var order binary.ByteOrder

	switch {
	case bytes.HasPrefix(b, []byte{0xFE, 0xFF}):
		order = binary.BigEndian
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}):
		order = binary.LittleEndian
	default:
		return bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF}), true
	}

	if b = b[2:]; len(b)%2 != 0 {
		return nil, false
	}

	units := make([]uint16, len(b)/2)
	for i := range units {
		units[i] = order.Uint16(b[2*i:])
	}

	return []byte(string(utf16.Decode(units))), true
}

// --- Better Stack --------------------------------------------------------------

func parseBetterStack(body []byte, base string) ([]Incident, error) {
	type ref struct {
		ID     string `json:"status_page_resource_id"`
		Status string `json:"status"`
	}

	var doc struct {
		Data     *json.RawMessage `json:"data"`
		Included []struct {
			ID         string `json:"id"`
			Type       string `json:"type"`
			Attributes struct {
				Title       string `json:"title"`
				ReportType  string `json:"report_type"`
				StartsAt    string `json:"starts_at"`
				EndsAt      string `json:"ends_at"`
				State       string `json:"aggregate_state"`
				Name        string `json:"public_name"`
				Message     string `json:"message"`
				PublishedAt string `json:"published_at"`
				Affected    []ref  `json:"affected_resources"`
			} `json:"attributes"`
			Relationships struct {
				Updates struct {
					Data []struct {
						ID string `json:"id"`
					} `json:"data"`
				} `json:"status_updates"`
			} `json:"relationships"`
		} `json:"included"`
	}

	if json.Unmarshal(body, &doc) != nil || doc.Data == nil {
		return nil, errFormat
	}

	names, updates := map[string]string{}, map[string]int{}

	for n, it := range doc.Included {
		switch it.Type {
		case "status_page_resource":
			names[it.ID] = it.Attributes.Name
		case "status_update":
			updates[it.ID] = n
		}
	}

	var out []Incident

	for _, it := range doc.Included {
		if it.Type != "status_report" {
			continue
		}

		a := it.Attributes
		i := Incident{VendorID: it.ID, Title: a.Title, Maintenance: a.ReportType == "maintenance"}

		if it.ID != "" {
			kind := "/incident/"
			if i.Maintenance {
				kind = "/maintenance/"
			}

			i.URL = strings.TrimRight(base, "/") + kind + url.PathEscape(it.ID)
		}

		parts := func(list []ref) {
			for _, r := range list {
				i.Parts = addPart(i.Parts, names[r.ID])
				i.PartIDs = addPart(i.PartIDs, r.ID)
			}
		}

		parts(a.Affected)

		for _, r := range it.Relationships.Updates.Data {
			n, ok := updates[r.ID]
			if !ok {
				continue
			}

			u := doc.Included[n].Attributes
			i.Updates = append(i.Updates, Update{At: at(u.PublishedAt), State: partState(u.Affected), Text: words(u.Message)})
			parts(u.Affected)

			if lv := worstPart(i.Level, u.Affected); lv != "" {
				i.Level = lv
			}
		}

		// The report says whether it is over; no field says when, unless it
		// has an end. The last update is then the one that closed it.
		i.settle(at(a.StartsAt), time.Time{})
		i.ResolvedAt = time.Time{}

		if strings.EqualFold(a.State, "resolved") {
			i.ResolvedAt = at(a.EndsAt)
			if n := len(i.Updates); i.ResolvedAt.IsZero() && n > 0 {
				i.ResolvedAt = i.Updates[n-1].At
			}
		}

		out = append(out, i)
	}

	return out, nil
}

// partState is "resolved" for an update that sets every part it names back,
// else "": Better Stack gives an update no state of its own.
func partState[T any](list []T) string {
	b, _ := json.Marshal(list)

	var refs []struct {
		Status string `json:"status"`
	}

	if json.Unmarshal(b, &refs) != nil || len(refs) == 0 {
		return ""
	}

	for _, r := range refs {
		if r.Status != "resolved" {
			return ""
		}
	}

	return "resolved"
}

func worstPart[T any](was string, list []T) string {
	b, _ := json.Marshal(list)

	var refs []struct {
		Status string `json:"status"`
	}

	if json.Unmarshal(b, &refs) != nil {
		return was
	}

	rank := map[string]int{"degraded": 1, "downtime": 2}
	for _, r := range refs {
		if rank[r.Status] > rank[was] {
			was = r.Status
		}
	}

	return was
}

// --- RSS and Atom --------------------------------------------------------------

type feedItem struct {
	Title       string   `xml:"title"`
	Description string   `xml:"description"`
	Summary     string   `xml:"summary"`
	Content     string   `xml:"content"`
	Encoded     string   `xml:"encoded"`
	Categories  []string `xml:"category"`
	PubDate     string   `xml:"pubDate"`
	Updated     string   `xml:"updated"`
	Published   string   `xml:"published"`
	GUID        string   `xml:"guid"`
	ID          string   `xml:"id"`
	Link        []struct {
		Href string `xml:"href,attr"`
		Text string `xml:",chardata"`
	} `xml:"link"`
}

func (i feedItem) link() string {
	for _, l := range i.Link {
		if s := first(l.Text, l.Href); s != "" {
			return s
		}
	}

	return ""
}

var feedDates = []string{
	time.RFC1123Z, time.RFC1123, time.RFC3339, time.RFC822Z, time.RFC822,
	"Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 MST",
}

func (i feedItem) when() time.Time {
	for _, raw := range []string{i.PubDate, i.Published, i.Updated} {
		for _, layout := range feedDates {
			if t, err := time.Parse(layout, strings.TrimSpace(raw)); err == nil {
				return t.UTC()
			}
		}
	}

	return time.Time{}
}

// groupRE reads the product that opens a title on a page shared by several:
// "[Grok API: Chat] API model outage".
var groupRE = regexp.MustCompile(`^\s*\[([^\]]+)\]\s*`)

var (
	levelWords = []string{"outage", "major outage", "major", "critical", "disruption", "partial outage", "partial", "info", "degraded", "degraded performance", "minor"}
	stateWords = []string{"resolved", "completed", "postmortem", "monitoring", "identified", "investigating", "update", "in progress", "verifying", "scheduled"}

	// stampRE finds the time each update in one entry opens with, and the
	// state after it: "Dec 15, 15:57 UTC Resolved - ", "Nov 13, 2026 5:57PM
	// UTC Investigating - ", "Mon, 21 Dec 2026 08:25:42 GMT Resolved". Text
	// is read with a line for each piece of markup. Any zone's name is
	// matched, so that a stamp in a zone not known here is seen as one.
	stampRE = regexp.MustCompile(`(?mi)^\s*(?:(?:mon|tue|wed|thu|fri|sat|sun),\s+(\d{1,2})\s+(` + months + `)\s+(\d{4})|(` + months + `)\s+(\d{1,2}),?(?:\s+(\d{4}))?),?\s+(\d{1,2}):(\d{2})(?::(\d{2}))?\s*([ap]m)?\s*(US/Pacific|US/Eastern|UTC|GMT(?:\+0)?|(?-i:[A-Z]{2,5})(?:[-+−]\d{1,2}(?::?\d{2})?)?)\s*\n+\s*(` + strings.Join(stateWords, "|") + `)\b[ \t]*(?:\n|-|–|$)?`)

	// A title that opens with "Scheduled" is planned work, but not one of work
	// a service runs on a schedule, which can fail: "Scheduled jobs failing".
	scheduledRE     = regexp.MustCompile(`(?i)^scheduled `)
	scheduledWorkRE = regexp.MustCompile(`(?i)^scheduled (jobs?|tasks?|runs?|actions?|workflows?|triggers?|functions?|queries|messages?|reports?)\b`)

	statusRE = regexp.MustCompile(`(?mi)^\s*Status:\s*\n*\s*(\w+)`)
	partsRE  = regexp.MustCompile(`(?mi)^\s*Affected components?:\s*\n*[ \t]*([^\n]+)`)

	// The words that close an incident in a feed that gives its entries no
	// state. An open incident often says "will be resolved", so whole phrases
	// are asked for.
	overRE  = regexp.MustCompile(`(?i)\b(?:(?:has|have|is|are|been) (?:now |fully |all )*(?:resolved|restored|recovered)|(?:is|are|be) (?:now )?back (?:up|to normal|to nominal|online)|back to (?:normal|nominal)\b|operating normally|incident resolved|operations have resumed)\b`)
	stillRE = regexp.MustCompile(`(?i)\b(?:will be|not (?:yet |fully )?(?:resolved|restored)|until|once|should be)\b`)
)

func parseFeed(body []byte) ([]Incident, error) {
	var f struct {
		XMLName xml.Name
		Items   []feedItem `xml:"channel>item"`
		RDF     []feedItem `xml:"item"`
		Entries []feedItem `xml:"entry"`
	}

	dec := xml.NewDecoder(bytes.NewReader(body))
	dec.Strict = false
	dec.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }

	if dec.Decode(&f) != nil {
		return nil, errFormat
	}

	switch f.XMLName.Local {
	case "rss", "feed", "RDF":
	default:
		return nil, errFormat
	}

	var (
		order  []string
		byID   = map[string]*Incident{}
		many   = map[string]bool{} // one entry an update, not one an incident
		latest = map[string]bool{} // only the newest state is given
		// A stamp in a zone not known here: when it was first posted is not
		// known.
		unzoned = map[string]bool{}
	)

	for _, it := range slices.Concat(f.Items, f.RDF, f.Entries) {
		id, also := feedID(it)
		title, part := it.Title, ""

		if m := groupRE.FindStringSubmatchIndex(title); m != nil {
			part, title = strings.TrimSpace(title[m[2]:m[3]]), title[m[1]:]
		}

		inc := byID[id]
		if inc == nil {
			inc = &Incident{VendorID: id, URL: it.link(), Title: words(title)}
			byID[id], order = inc, append(order, id)
		}

		inc.Parts = addPart(inc.Parts, part)
		if also != "" && !slices.Contains(inc.Also, also) {
			inc.Also = append(inc.Also, also)
		}

		for _, c := range it.Categories {
			c = strings.ToLower(strings.TrimSpace(c))
			if slices.Contains(levelWords, c) {
				inc.Level = c
			}

			inc.Maintenance = inc.Maintenance || c == "maintenance"
		}

		if scheduledRE.MatchString(inc.Title) && !scheduledWorkRE.MatchString(inc.Title) || strings.HasPrefix(strings.ToLower(inc.Title), "maintenance:") {
			inc.Maintenance = true
		}

		ups, parts, stamped, last, zoneless := entryUpdates(it)

		// The same incident filed again under another product: the entry says
		// the same, and only its product is new.
		if len(inc.Updates) > 0 && stamped {
			continue
		}

		for _, p := range parts {
			inc.Parts = addPart(inc.Parts, p)
		}

		inc.Updates = append(inc.Updates, ups...)
		many[id], latest[id] = !stamped, last
		unzoned[id] = unzoned[id] || zoneless
	}

	out := make([]Incident, 0, len(order))

	for _, id := range order {
		inc := byID[id]
		inc.settle(time.Time{}, time.Time{})

		inc.partial = many[id] || latest[id]

		if many[id] {
			stateless(inc)
		}

		// The one post known is the newest: it is the first one too only
		// while nothing but an investigation has been posted.
		if unzoned[id] || latest[id] && !inc.Open() {
			inc.PostedAt = time.Time{}
		}

		out = append(out, *inc)
	}

	return out, nil
}

// feedID is what the feed calls the incident of an entry, in the form the
// status reading gives it (probe.Notice.ID): the incident's link, or, where
// the link is the page's front, the entry's own id. A page shared by several
// products files one incident under a link for each, with one guid: the guid
// is then its id, and also the link it goes by for that product.
func feedID(it feedItem) (id, also string) {
	guid := first(it.GUID, it.ID)
	link, own := probe.FeedLink(it.link())

	switch {
	case own && guid != "" && groupRE.MatchString(it.Title):
		return guid, link
	case own:
		return link, ""
	case guid != "":
		return guid, ""
	}

	return probe.NoticeKey(it.Title, it.when()), ""
}

// entryUpdates is what one entry of a feed says. stamped is set when it holds
// every update of its incident, each with its time; without it the entry is
// one update, posted when it is dated.
//
// latest is set when the entry gives only the newest state of its incident:
// when it was first posted is then not known from it. unzoned is set when a
// stamp names a zone not known here: that update has no time, but for the
// newest one, which has the entry's date.
func entryUpdates(it feedItem) (ups []Update, parts []string, stamped, latest, unzoned bool) {
	raw := first(it.Encoded, it.Description, it.Content, it.Summary)

	// Markup that a feed escaped twice.
	if !strings.Contains(raw, "<") {
		raw = html.UnescapeString(raw)
	}

	// A line for each piece of markup, so that a time or a state stands alone.
	text := html.UnescapeString(tagRE.ReplaceAllString(breakRE.ReplaceAllString(raw, "$0\n"), ""))
	text = blankRE.ReplaceAllString(text, " ")

	marks := stampRE.FindAllStringSubmatchIndex(text, -1)

	if m := partsRE.FindStringSubmatch(text); m != nil && !strings.HasPrefix(strings.TrimSpace(m[1]), "<") {
		for _, p := range strings.Split(m[1], ",") {
			// An empty list is followed by the first update.
			if stampLike(m[1]) {
				break
			}

			parts = addPart(parts, p)
		}
	}

	if len(marks) == 0 {
		u := Update{At: it.when(), Text: words(raw)}

		if m := statusRE.FindStringSubmatchIndex(text); m != nil {
			u.State = strings.ToLower(text[m[2]:m[3]])
			u.Text = tidy(text[m[1]:])

			if n := strings.Index(u.Text, "Affected components:"); n >= 0 {
				u.Text = strings.TrimSpace(u.Text[:n])
			}
		}

		return []Update{u}, parts, u.State != "", u.State != "", false
	}

	posted := it.when()

	for n, m := range marks {
		end := len(text)
		if n+1 < len(marks) {
			end = marks[n+1][0]
		}

		when, zoned := stamp(text, m, posted)
		unzoned = unzoned || !zoned

		ups = append(ups, Update{
			At:    when,
			State: strings.ToLower(text[m[24]:m[25]]),
			Text:  oneStop(tidy(linkRE.ReplaceAllString(strings.TrimLeft(strings.TrimSpace(text[m[1]:end]), "-– "), "$1"))),
		})
	}

	// The entry lists them newest first, and is dated by the newest.
	if unzoned {
		if ups[0].At.IsZero() {
			ups[0].At = posted
		}

		slices.Reverse(ups)
	}

	return ups, parts, true, false, unzoned
}

// oneStop takes off the full stop an Instatus feed adds to a text that has
// one.
func oneStop(s string) string {
	if strings.HasSuffix(s, "..") && !strings.HasSuffix(s, "...") {
		return s[:len(s)-1]
	}

	return s
}

func stampLike(s string) bool {
	return monthDay.MatchString(strings.TrimSpace(s))
}

// stamp is the time an update opens with. One with no year is in the year
// that brings it nearest the entry's date. zoned is false for a zone not known
// here, or one that means nothing on that day; no time is given then.
func stamp(text string, m []int, near time.Time) (at time.Time, zoned bool) {
	group := func(n int) string {
		if m[2*n] < 0 {
			return ""
		}

		return text[m[2*n]:m[2*n+1]]
	}

	num := func(s string) int { v, _ := strconv.Atoi(s); return v }

	day, month, year := num(first(group(1), group(5))), monthOf(first(group(2), group(4))), num(first(group(3), group(6)))
	h, mi, s := num(group(7)), num(group(8)), num(group(9))

	switch strings.ToLower(group(10)) {
	case "am":
		h %= 12
	case "pm":
		h = h%12 + 12
	}

	if day < 1 || day > 31 || month == 0 || h > 23 || mi > 59 || s > 59 {
		return time.Time{}, true
	}

	zone := strings.ToUpper(group(11))
	in := func(y int) (time.Time, bool) {
		loc, ok := zoneAt(zone, time.Date(y, month, day, h, mi, s, 0, time.UTC))
		if !ok {
			return time.Time{}, false
		}

		return time.Date(y, month, day, h, mi, s, 0, loc).UTC(), true
	}

	if year != 0 {
		return in(year)
	}

	if near.IsZero() {
		return time.Time{}, true
	}

	var best time.Time

	for y := near.Year() - 1; y <= near.Year()+1; y++ {
		t, ok := in(y)
		if !ok {
			return time.Time{}, false
		}

		if best.IsZero() || t.Sub(near).Abs() < best.Sub(near).Abs() {
			best = t
		}
	}

	return best, true
}

// stateless closes an incident of a feed that files each update by itself and
// gives none a state, when its newest update says it is over.
func stateless(i *Incident) {
	n := len(i.Updates)
	if n == 0 || i.Maintenance {
		return
	}

	last := i.Updates[n-1]
	if last.State != "" {
		return
	}

	for _, s := range sentences(last.Text) {
		if overRE.MatchString(s) && !stillRE.MatchString(s) {
			i.ResolvedAt = last.At

			return
		}
	}
}
