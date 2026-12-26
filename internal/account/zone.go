package account

import (
	_ "embed"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// The time zone a person reads times in. Everything is stored and sent in
// UTC; only the signed-in pages, the operators' among them, are written in the
// reader's zone. The public site, alerts and emails stay in UTC.

// utcZone is how the list names UTC. It is stored as "".
const utcZone = "UTC"

//go:embed zones.txt
var zoneList string

// zoneNames are the zones offered: UTC, then the names of the IANA zone.tab
// in order. zones.txt is that file's third column, sorted.
var zoneNames = append([]string{utcZone}, strings.Fields(zoneList)...)

// zoneAliases are the older names some browsers still give for a zone
// (Chrome says Asia/Calcutta), by the name the list has.
var zoneAliases = map[string]string{
	"Africa/Asmera": "Africa/Asmara", "America/Buenos_Aires": "America/Argentina/Buenos_Aires",
	"America/Catamarca": "America/Argentina/Catamarca", "America/Coral_Harbour": "America/Atikokan",
	"America/Cordoba": "America/Argentina/Cordoba", "America/Godthab": "America/Nuuk",
	"America/Indianapolis": "America/Indiana/Indianapolis", "America/Jujuy": "America/Argentina/Jujuy",
	"America/Louisville": "America/Kentucky/Louisville", "America/Mendoza": "America/Argentina/Mendoza",
	"Asia/Calcutta": "Asia/Kolkata", "Asia/Katmandu": "Asia/Kathmandu", "Asia/Rangoon": "Asia/Yangon",
	"Asia/Saigon": "Asia/Ho_Chi_Minh", "Atlantic/Faeroe": "Atlantic/Faroe", "Europe/Kiev": "Europe/Kyiv",
	"Pacific/Enderbury": "Pacific/Kanton", "Pacific/Ponape": "Pacific/Pohnpei", "Pacific/Truk": "Pacific/Chuuk",
	"Etc/UTC": utcZone, "Etc/GMT": utcZone, "GMT": utcZone,
}

// ErrTimeZone answers a zone that is not on the list.
var ErrTimeZone = httpx.BadRequest("Pick a time zone from the list.")

// zoneCache holds the zones that were loaded, by name. Only names of the
// list are kept, so a request cannot fill it.
var zoneCache sync.Map

// zoneOf loads a zone of the list. ok is false for any other name.
func zoneOf(name string) (*time.Location, bool) {
	if l, ok := zoneCache.Load(name); ok {
		return l.(*time.Location), true
	}

	if !slices.Contains(zoneNames, name) {
		return nil, false
	}

	l, err := time.LoadLocation(name)
	if err != nil {
		return nil, false
	}

	zoneCache.Store(name, l)

	return l, true
}

// CleanZone is a time zone as it is stored: "" for UTC, otherwise a name of
// the list. An older name of a zone is taken for its present one.
func CleanZone(name string) (string, error) {
	name = strings.TrimSpace(name)
	if to, ok := zoneAliases[name]; ok {
		name = to
	}

	if name == "" || name == utcZone {
		return "", nil
	}

	if _, ok := zoneOf(name); !ok {
		return "", ErrTimeZone
	}

	return name, nil
}

// zoneOption is one line of the time zone select. Also is the older name a
// browser may know the zone by.
type zoneOption struct {
	Value, Label, Also string
	On                 bool
}

func zoneOptions(current string) []zoneOption {
	if current == "" {
		current = utcZone
	}

	also := map[string]string{}
	for old, name := range zoneAliases {
		if name != utcZone {
			also[name] = old
		}
	}

	out := make([]zoneOption, len(zoneNames))
	for i, n := range zoneNames {
		out[i] = zoneOption{Value: n, Label: strings.ReplaceAll(n, "_", " "), Also: also[n], On: n == current}
	}

	return out
}

// location is the zone a session's times are written in. A zone the program
// no longer knows reads as UTC.
func (s *Session) location() *time.Location {
	if s == nil || s.TimeZone == "" {
		return time.UTC
	}

	if l, ok := zoneOf(s.TimeZone); ok {
		return l
	}

	return time.UTC
}

// ZoneName is the zone the pages are written in, for a reader.
func (s *Session) ZoneName() string {
	l := s.location()
	if l == time.UTC {
		return utcZone
	}

	return strings.ReplaceAll(l.String(), "_", " ")
}

// TimesAre says which zone the times of a page are in.
func (s *Session) TimesAre() string {
	if n := s.ZoneName(); n != utcZone {
		return "Times are in your time zone, " + n + "."
	}

	return "Times are UTC."
}

// When is a moment as a signed-in page shows it, in the reader's zone and
// with the zone's name: "2 Jan 15:04 IST".
func (s *Session) When(t time.Time) string {
	t = t.In(s.location())

	return t.Format("2 Jan 15:04 ") + zoneMark(t)
}

// Day is a date as a signed-in page shows it, in the reader's zone. The zero
// time is "never".
func (s *Session) Day(t time.Time) string {
	if t.IsZero() {
		return "never"
	}

	return t.In(s.location()).Format("2 Jan 2006")
}

// zoneMark is the short name of a time's zone. Where a zone has none, Go
// gives digits alone ("+0545"), which are written as an offset from UTC.
func zoneMark(t time.Time) string {
	name, offset := t.Zone()
	if name != "" && name[0] != '+' && name[0] != '-' {
		return name
	}

	if offset == 0 {
		return utcZone
	}

	return utcZone + t.Format("-07:00")
}
