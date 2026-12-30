package web

import (
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
)

// LastProblem is the newest problem of a service, in the words an alert has
// (alertPicture): one that is open now before one that is over. It is nil
// where there is none whose words we can stand by; since is then the day from
// which we have read the service and hold no problem of it at all, or zero.
func LastProblem(s *engine.Snapshot, serviceID uint32, now time.Time) (p *account.Problem, since time.Time) {
	var last *incident.Incident

	seen := false

	for _, inc := range s.Incidents {
		if inc.ServiceID != serviceID {
			continue
		}

		seen = true

		if inc.Detail.LongRunning || inc.LevelUnknown() || inc.StartedAt.After(now) {
			continue
		}

		if last == nil || going(inc) > going(last) || going(inc) == going(last) && inc.StartedAt.After(last.StartedAt) {
			last = inc
		}
	}

	if last == nil {
		if seen {
			return nil, time.Time{}
		}

		return nil, readSince(s, serviceID, now)
	}

	level := last.Level()

	p = &account.Problem{Name: last.ServiceName, Level: level, State: level.Label(), Has: statusClause(level), Open: going(last) == 2, Recovering: last.Recovering(), From: "Measured by our own calls"}
	if last.FromOfficial() {
		p.From = "From their status page"
	}
	if t := strings.TrimRight(last.Detail.OfficialTitle, ". "); !strings.EqualFold(t, p.State) {
		p.Title = t
	}

	// The service's own page then says "recovering", and no level.
	if p.Recovering {
		p.State, p.Has = "Recovering", "is recovering"
	}

	// One that was there before we began to look was not seen at its start.
	if !last.Detail.AlreadyOpen {
		p.Seen = last.StartedAt

		if at, known := last.Began(); known && last.FromOfficial() && !last.StartByUs() && !at.After(p.Seen) {
			p.Began = at
		}
	}

	if !last.Open() && last.HasDuration() {
		p.Length = incident.Human(last.ShownDuration(now))
	}

	return p, time.Time{}
}

// going is 2 for a problem that is going on, 1 for one that is recovering and
// 0 for one that is over.
func going(inc *incident.Incident) int {
	switch {
	case inc.Recovering():
		return 1
	case inc.Open():
		return 2
	}

	return 0
}

// problemsHeld is how far back the snapshot's problems go for certain.
const problemsHeld = 89 * 24 * time.Hour

// readSince is our first reading of a service, but no earlier than the
// problems go back. It is zero where "no problem since" must not be said: there
// is no reading, nothing of ours could have shown one (Blind), a problem shows
// that is not confirmed yet, or a long-running regional event is held.
func readSince(s *engine.Snapshot, serviceID uint32, now time.Time) time.Time {
	for _, inc := range s.LongRunning {
		if inc.ServiceID == serviceID {
			return time.Time{}
		}
	}

	for _, v := range s.Services {
		if v.Def.ID != serviceID || v.Since.IsZero() || Blind(v) || unconfirmed(v) || v.LongRunning != nil {
			continue
		}

		if from := now.Add(-problemsHeld); v.Since.Before(from) {
			return from
		}

		return v.Since
	}

	return time.Time{}
}

// ShortSource is SourceNote in two or three words, for a row of a list: there a
// sentence would stand once in every row.
func ShortSource(v *engine.Service) string {
	switch {
	case v.Source == engine.SourceMeasured && v.EndpointOnly:
		return "API checks only"
	case v.Source == engine.SourceMeasured && v.MeasuredVia != "":
		return "Via " + v.MeasuredVia
	case v.Source == engine.SourceMeasured:
		return "Our own calls"
	case v.Source == engine.SourceOfficial:
		return "Their status page"
	}

	return ""
}
