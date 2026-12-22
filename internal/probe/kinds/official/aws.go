package official

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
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
func parseAWSHealth(body []byte) (probe.OfficialState, error) {
	var list []awsEvent

	text, ok := decodeText(body)
	if !ok || json.Unmarshal(text, &list) != nil || list == nil {
		return probe.OfficialState{}, errFormat
	}

	var (
		newest    awsEvent
		open      int
		disrupted = map[string]bool{}
	)

	for _, e := range list {
		if e.Status == nil || e.Region == "" {
			return probe.OfficialState{}, errFormat
		}

		if e.resolved() {
			continue
		}

		if open == 0 || e.Date > newest.Date {
			newest = e
		}

		open++

		if *e.Status >= 3 {
			disrupted[e.Region] = true
		}
	}

	if open == 0 {
		return probe.OfficialState{State: probe.OfficialOperational, Description: "No open events"}, nil
	}

	out := probe.OfficialState{State: probe.OfficialDegraded}

	switch {
	case len(disrupted) >= awsMajorRegions:
		out.State = probe.OfficialMajor
	case len(disrupted) >= awsPartialRegions || disrupted["Global"]:
		out.State = probe.OfficialPartial
	}

	what := newest.Summary
	if l, ok := newest.latest(); ok && strings.TrimSpace(l.Summary) != "" {
		what = l.Summary
	}

	more := ""

	switch n := open - 1; {
	case n == 1:
		more = " (and 1 more event)"
	case n > 1:
		more = " (and " + strconv.Itoa(n) + " more events)"
	}

	head := newest.Service + " in " + newest.Region + ": " + strings.TrimSpace(what)
	out.IncidentTitle = clip(head, titleLimit-len(more)) + more
	out.Description = out.IncidentTitle

	if newest.Date > 0 {
		out.IncidentStarted = time.Unix(int64(newest.Date), 0).UTC()
	}

	return out, nil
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
