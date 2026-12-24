package official

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// How many regions must be disrupted for AWS to read as more than a problem
// in some regions. A disruption of the "Global" region is a partial outage.
const (
	awsMajorRegions   = 10
	awsPartialRegions = 3
)

// awsNumber is a number AWS writes sometimes as one and sometimes in quotes.
type awsNumber int64

func (n *awsNumber) UnmarshalJSON(b []byte) error {
	v, err := strconv.ParseInt(strings.Trim(string(b), `"`), 10, 64)
	if err != nil {
		return errFormat
	}

	*n = awsNumber(v)

	return nil
}

type awsEvent struct {
	ARN     string     `json:"arn"`
	Date    awsNumber  `json:"date"`
	Region  string     `json:"region_name"`
	Status  *awsNumber `json:"status"`
	Service string     `json:"service_name"`
	Summary string     `json:"summary"`
	Log     []awsEntry `json:"event_log"`
}

type awsEntry struct {
	Summary   string     `json:"summary"`
	Status    *awsNumber `json:"status"`
	Timestamp awsNumber  `json:"timestamp"`
}

// latest is the newest entry of the event's log.
func (e awsEvent) latest() (awsEntry, bool) {
	var best awsEntry

	for i, l := range e.Log {
		if i == 0 || l.Timestamp >= best.Timestamp {
			best = l
		}
	}

	return best, len(e.Log) > 0
}

// resolved reports whether the event, or the newest entry of its log, has
// status 0.
func (e awsEvent) resolved() bool {
	l, ok := e.latest()

	return *e.Status == 0 || (ok && l.Status != nil && *l.Status == 0)
}

// parseAWSHealth reads the current events of AWS's health dashboard
// (health.aws.amazon.com/public/currentevents): one entry per service and
// region, with status 3 a disruption, 2 a degradation and 1 information. A
// disruption in one or two regions is not AWS being down: how bad it reads
// goes by how many regions are disrupted, and the title names one.
//
// An event open for more than LongRunningAfter in a named region is read
// apart, into the Long* fields, unless the old disruptions are so wide that
// they are what AWS is like right now.
func parseAWSHealth(body []byte, now time.Time) (probe.OfficialState, error) {
	var list []awsEvent

	text, ok := decodeText(body)
	if !ok || json.Unmarshal(text, &list) != nil || list == nil {
		return probe.OfficialState{}, errFormat
	}

	var (
		current, long []awsEvent
		ended         []probe.Ended
		places        = map[string]time.Time{}
		wide          = map[string]bool{}
	)

	for _, e := range list {
		if e.Status == nil || e.Region == "" {
			return probe.OfficialState{}, errFormat
		}

		if probe.TestTitle(e.Summary) {
			continue
		}

		if e.resolved() {
			if x, ok := e.ended(now); ok {
				ended = append(ended, x)
			}

			continue
		}

		if e.Date > 0 && e.Region != "Global" && isOld(e.started(), now) {
			long = append(long, e)
			seenAt(places, e.Region, e.started())

			if *e.Status >= 3 {
				wide[e.Region] = true
			}

			continue
		}

		current = append(current, e)
	}

	if len(wide) >= awsMajorRegions {
		current, long = append(current, long...), nil
	}

	out := probe.OfficialState{State: probe.OfficialOperational, Description: "No open events"}

	if len(current) > 0 {
		out.State, out.IncidentTitle, out.IncidentStarted = awsSummary(current)
		out.Description = out.IncidentTitle

		var said []string
		for _, e := range current {
			said = append(said, strconv.Itoa(int(*e.Status)))
		}

		out.IncidentImpact = marks(said)
	}

	var notices []probe.Notice

	for _, e := range current {
		notices = append(notices, e.notice())
	}

	out.Listed, out.Notices, out.Ended = true, probe.PackNotices(notices), probe.PackEnded(ended)

	if len(long) > 0 {
		slices.SortStableFunc(long, func(a, b awsEvent) int { return a.started().Compare(b.started()) })

		each := make([]probe.Notice, 0, len(long))

		for _, e := range long {
			n := e.notice()
			n.Region = e.Region
			each = append(each, n)
		}

		out.LongState, _, _ = awsSummary(long)
		out.LongTitle, out.LongStarted, out.LongNotices = each[0].Title, each[0].Started, probe.PackNotices(each)
		out.LongRegions = longRegions(places)

		if len(current) == 0 {
			out.Description = "No other open events"
		}
	}

	return out, nil
}

// notice is the event as one incident of the page: its own title and start.
// AWS gives the start in seconds since 1970, which is UTC.
func (e awsEvent) notice() probe.Notice {
	state, title, started := awsSummary([]awsEvent{e})

	return probe.Notice{
		ID: e.id(), Title: title, Name: strings.TrimSpace(e.Summary), Started: started,
		Impact: markOf(strconv.Itoa(int(*e.Status))), State: state,
	}
}

// id is AWS's id of the event, or else one made of what stays the same
// through it: the service, the region and the date.
func (e awsEvent) id() string {
	if e.ARN != "" {
		return e.ARN
	}

	return probe.NoticeKey(e.Service+" "+e.Region, e.started())
}

// ended is a resolved event, by the time of the log entry that resolved it.
func (e awsEvent) ended(now time.Time) (probe.Ended, bool) {
	l, ok := e.latest()
	if !ok || l.Timestamp <= 0 {
		return probe.Ended{}, false
	}

	end := time.Unix(int64(l.Timestamp), 0).UTC()
	if now.Sub(end) > endedRecently || !end.After(e.started()) {
		return probe.Ended{}, false
	}

	return probe.Ended{ID: e.id(), Title: e.Service + " in " + e.Region + ": " + strings.TrimSpace(e.Summary), Started: e.started(), End: end}, true
}

// started is when the event began; zero when AWS gives no date.
func (e awsEvent) started() time.Time {
	if e.Date <= 0 {
		return time.Time{}
	}

	return time.Unix(int64(e.Date), 0).UTC()
}

// awsSummary is the state, the title and the start of a set of open events:
// how bad by the number of regions disrupted, the title and start of the
// newest.
func awsSummary(events []awsEvent) (state, title string, started time.Time) {
	var newest awsEvent

	disrupted := map[string]bool{}

	for i, e := range events {
		if i == 0 || e.Date > newest.Date {
			newest = e
		}

		if *e.Status >= 3 {
			disrupted[e.Region] = true
		}
	}

	state = probe.OfficialDegraded

	switch {
	case len(disrupted) >= awsMajorRegions:
		state = probe.OfficialMajor
	case len(disrupted) >= awsPartialRegions || disrupted["Global"]:
		state = probe.OfficialPartial
	}

	// The event's own summary ("Region Availability") is its title; the
	// newest line of its log is not.
	what := newest.Summary
	if l, ok := newest.latest(); ok && strings.TrimSpace(what) == "" {
		what = l.Summary
	}

	more := ""

	switch n := len(events) - 1; {
	case n == 1:
		more = " (and 1 more event)"
	case n > 1:
		more = " (and " + strconv.Itoa(n) + " more events)"
	}

	head := newest.Service + " in " + newest.Region + ": " + strings.TrimSpace(what)

	return state, clip(head, titleLimit-len(more)) + more, newest.started()
}

// decodeText turns a document into UTF-8. AWS serves its events as UTF-16
// with a byte order mark; a UTF-8 one, marked or not, is taken too.
func decodeText(b []byte) ([]byte, bool) {
	var order binary.ByteOrder

	switch {
	case bytes.HasPrefix(b, []byte{0xFE, 0xFF}):
		order = binary.BigEndian
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}):
		order = binary.LittleEndian
	default:
		return bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF}), true
	}

	b = b[2:]
	if len(b)%2 != 0 {
		return nil, false
	}

	units := make([]uint16, len(b)/2)
	for i := range units {
		units[i] = order.Uint16(b[2*i:])
	}

	return []byte(string(utf16.Decode(units))), true
}
