package probe

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Notice is one incident a status page holds open that counts for the
// service. OfficialState carries a list of them packed into a string.
type Notice struct {
	// ID is the page's own id of the incident. Where the format gives none it
	// is NoticeKey of its title and start.
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Started time.Time `json:"started,omitzero"`
	// Redated is set where the page keeps one entry for the incident and may
	// date it anew at each update, so that a later Started is not its start.
	Redated bool `json:"redated,omitempty"`
	// Name is the provider's own name of it, where Title adds to it (the
	// parts or places it names). "" when they are the same.
	Name string `json:"name,omitempty"`
	// Region is where a long-running regional event is, in words.
	Region string `json:"region,omitempty"`
	// Impact is the page's mark of it (ImpactMinor, ImpactHigher or ""), and
	// State that impact as one of the Official* constants, "" for none.
	Impact string `json:"impact,omitempty"`
	State  string `json:"state,omitempty"`
	// Parts is the parts of the page it names.
	Parts []string `json:"parts,omitempty"`
	// Status is the page's word for the latest update ("monitoring").
	Status string `json:"status,omitempty"`
	// Model is the one model it is about, on a page that files an incident
	// per model.
	Model string `json:"model,omitempty"`
	// Updates is what the page wrote about it, oldest first.
	Updates []Said `json:"updates,omitempty"`
	// Earlier are the stretches before the page closed it and opened it
	// again, and Since when the latest one began.
	Earlier []Span    `json:"earlier,omitempty"`
	Since   time.Time `json:"since,omitzero"`
}

// Span is one stretch of an incident.
type Span struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// Ended is an incident the page says is over, by the page's own end time.
type Ended struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Started time.Time `json:"started,omitzero"`
	End     time.Time `json:"ended"`
	// ImpactStart and ImpactEnd are the window of impact the provider stated.
	ImpactStart time.Time `json:"impact_start,omitzero"`
	ImpactEnd   time.Time `json:"impact_end,omitzero"`
	Updates     []Said    `json:"updates,omitempty"`
	// Earlier and Since are as in Notice.
	Earlier []Span    `json:"earlier,omitempty"`
	Since   time.Time `json:"since,omitzero"`
}

// keyMark starts an ID made by NoticeKey.
const keyMark = "key:"

// NoticeKey is the ID of an incident of a page that gives none: its title,
// in lower case with single spaces, and the start the page gives.
func NoticeKey(title string, started time.Time) string {
	at := ""
	if !started.IsZero() {
		at = strconv.FormatInt(started.Unix(), 10)
	}

	return keyMark + strings.Join(strings.Fields(strings.ToLower(strings.TrimRight(title, "."))), " ") + "@" + at
}

// FeedLink is what names an incident of a feed where its entries link to it:
// the link, without the fragment that names one update of it after a path of
// its own. own is false for a link to the page's front, which every entry may
// carry: it names no incident.
func FeedLink(link string) (id string, own bool) {
	u, err := url.Parse(link)
	if err != nil {
		return link, false
	}

	if strings.Trim(u.Path, "/") == "" {
		return link, u.Fragment != "" || u.RawQuery != ""
	}

	u.Fragment = ""

	return u.String(), true
}

// SameID reports whether two ids given for incidents of one page name one
// incident: they are equal, or one is a link that ends in the other, by which
// an incident was kept before its page's own id was read.
func SameID(a, b string) bool {
	if a == b {
		return true
	}

	ends := func(link, id string) bool {
		return id != "" && !strings.Contains(id, "/") && !MadeKey(id) && strings.HasPrefix(link, "https://") && strings.HasSuffix(link, "/"+id)
	}

	return ends(a, b) || ends(b, a)
}

// MadeKey reports whether the ID was made by us and not given by the page.
func MadeKey(id string) bool { return strings.HasPrefix(id, keyMark) }

var testRE = regexp.MustCompile(`(?i)^\W*(this is (only )?a )?test([ -](incident|event|notification))?\W*(please ignore\W*)?$`)

// TestTitle reports whether a page titled an entry as a test of the page
// ("Test incident"). No such entry is an incident.
func TestTitle(title string) bool { return testRE.MatchString(strings.TrimSpace(title)) }

// bounded keeps the newest SaidMax updates, cut to SaidRunes.
func bounded(ups []Said) []Said { return UnpackWords(Words{Updates: ups}.Pack()).Updates }

// PackNotices gives the notices as a string; "" for none.
func PackNotices(list []Notice) string {
	if len(list) == 0 {
		return ""
	}

	out := append([]Notice(nil), list...)
	for i := range out {
		out[i].Updates = bounded(out[i].Updates)
	}

	b, _ := json.Marshal(out) // strings and times always marshal

	return string(b)
}

// UnpackNotices reads what PackNotices wrote.
func UnpackNotices(s string) []Notice {
	var out []Notice

	if s == "" || json.Unmarshal([]byte(s), &out) != nil {
		return nil
	}

	return out
}

// PackEnded gives the ended incidents as a string; "" for none.
func PackEnded(list []Ended) string {
	if len(list) == 0 {
		return ""
	}

	out := append([]Ended(nil), list...)
	for i := range out {
		out[i].Updates = bounded(out[i].Updates)
	}

	b, _ := json.Marshal(out)

	return string(b)
}

// UnpackEnded reads what PackEnded wrote.
func UnpackEnded(s string) []Ended {
	var out []Ended

	if s == "" || json.Unmarshal([]byte(s), &out) != nil {
		return nil
	}

	return out
}
