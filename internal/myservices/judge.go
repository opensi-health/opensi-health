// Package myservices checks the websites and endpoints a team adds for
// itself, on a runner of its own, and holds the rules for them. What it knows
// is the team's alone: no public page, feed, search or count reads it, and
// nothing here writes a name or an address to a log.
//
// A check of a website says "Answering" or "Not answering". It never says
// that a product is up, and it is never the source of a status.
package myservices

import (
	"bytes"
	"net/http"
	"strconv"
	"time"

	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

// State is what a service's checks add up to.
type State uint8

// The states, as stored.
const (
	Waiting State = iota // no reading yet
	Answering
	NotAnswering
	NoReading // it turns our checker away
)

// The rules of a state.
const (
	// AnswersToEnd is how many answers in a row end a failure.
	AnswersToEnd = 2
	// UnreadToSay is how many refusals in a row make the state NoReading.
	UnreadToSay = 3
	// RetryEvery is the pause after a first failure, until the count is
	// reached, and after a first answer.
	RetryEvery = time.Minute
	// GiveUpAfter is how long a service may fail before it is paused.
	GiveUpAfter = 30 * 24 * time.Hour
)

// Why a service is paused.
const (
	PausedByTeam  = "team"
	PausedFailing = "failing"
)

// Reasons beside netguard's own.
const (
	WrongStatus netguard.Reason = "wrong_status"
	TextMissing netguard.Reason = "text_missing"
	TurnedAway  netguard.Reason = "turned_away"
	ErrorStatus netguard.Reason = "error_status"
)

// Why says why a check failed, or could not tell, in words. code is the
// status the service answered with, or 0.
func Why(reason string, code int) string {
	switch r := netguard.Reason(reason); r {
	case WrongStatus:
		return "It answered with " + strconv.Itoa(code) + ", not the status you expect."
	case TextMissing:
		return "It answered, but the text you expect was not in the first 256 KB."
	case TurnedAway:
		return "It refused our checker (" + strconv.Itoa(code) + "), so we can't tell whether it works."
	case ErrorStatus:
		return "It answered with an error (" + strconv.Itoa(code) + ")."
	default:
		return r.Text()
	}
}

// ask is what a check of the service needs to read.
func ask(s store.Service) netguard.Ask {
	if s.ExpectText == "" {
		return netguard.Ask{}
	}

	return netguard.Ask{Body: netguard.MaxBody}
}

// judge reads one answer against what the team expects of the service.
func judge(s store.Service, a netguard.Answer) (netguard.Verdict, netguard.Reason) {
	switch {
	case a.Reason == netguard.Stopped, a.Reason == netguard.NotAllowed:
		return netguard.NoReading, a.Reason
	case a.Reason != netguard.Answered:
		return netguard.Failed, a.Reason
	case a.Challenged:
		// A page that sorts people from programs says nothing of the service.
		return netguard.NoReading, TurnedAway
	}

	if s.ExpectStatus != 0 {
		if a.Code != s.ExpectStatus {
			return netguard.Failed, WrongStatus
		}
	} else if v := a.Verdict(); v == netguard.NoReading {
		return v, TurnedAway
	} else if v == netguard.Failed {
		return v, ErrorStatus
	}

	if s.ExpectText != "" {
		if a.Code < http.StatusOK || a.Code >= http.StatusMultipleChoices {
			return netguard.Failed, WrongStatus
		}

		if !bytes.Contains(a.Body, []byte(s.ExpectText)) {
			return netguard.Failed, TextMissing
		}
	}

	return netguard.OK, netguard.Answered
}

// change is what a reading does beside the state itself.
type change struct {
	// retry asks for the next check after RetryEvery.
	retry bool
	// opened and closed are the start of a failure and its end; cut says
	// that the end is only that of our watching.
	opened, closed, cut bool
	// failing and recovered are what the team is told.
	failing, recovered bool
	// started and ended bound the failure told about.
	started, ended time.Time
	// giveUp: it has failed for GiveUpAfter.
	giveUp bool
}

// step moves a service's state on by one reading made at now.
func step(l *store.ServiceLive, failAfter int, v netguard.Verdict, reason netguard.Reason, a netguard.Answer, now time.Time) change {
	var c change

	l.LastAt, l.Reason, l.Code, l.MS = now, string(reason), a.Code, int(a.Took/time.Millisecond)

	become := func(s State, since time.Time) {
		if State(l.State) != s {
			l.State, l.Since = uint8(s), since
		}
	}

	switch v {
	case netguard.OK:
		l.Unread, l.Fails, l.FirstFail = 0, 0, time.Time{}

		if State(l.State) != NotAnswering && l.ToldSince.IsZero() {
			become(Answering, now)

			return c
		}

		// It was failing: one answer may be luck, two end it, from the first.
		if l.Oks++; l.Oks == 1 {
			l.FirstOK = now
		}

		if l.Oks < AnswersToEnd {
			c.retry = true

			return c
		}

		c.closed = State(l.State) == NotAnswering
		c.recovered, c.started, c.ended = !l.ToldSince.IsZero(), l.ToldSince, l.FirstOK

		become(Answering, l.FirstOK)

		l.Oks, l.FirstOK, l.ToldSince = 0, time.Time{}, time.Time{}
	case netguard.Failed:
		l.Unread, l.Oks, l.FirstOK = 0, 0, time.Time{}

		if State(l.State) == NotAnswering {
			c.giveUp = now.Sub(l.Since) >= GiveUpAfter

			return c
		}

		if l.Fails++; l.Fails == 1 || l.FirstFail.IsZero() {
			l.FirstFail = now
		}

		if l.Fails < failAfter {
			c.retry = true

			return c
		}

		c.opened, c.failing, c.started = true, true, l.FirstFail
		l.State, l.Since, l.ToldSince = uint8(NotAnswering), l.FirstFail, l.FirstFail
		l.Fails, l.FirstFail = 0, time.Time{}
	default:
		// It says nothing either way: a streak of failures or answers is
		// neither ended nor added to.
		l.Unread = min(l.Unread+1, UnreadToSay)

		if l.Unread == UnreadToSay && State(l.State) != NoReading {
			c.closed, c.cut = State(l.State) == NotAnswering, true
			c.ended = now

			become(NoReading, now)

			l.Fails, l.Oks, l.FirstFail, l.FirstOK = 0, 0, time.Time{}, time.Time{}
		}
	}

	return c
}
