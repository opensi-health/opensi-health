package incident

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/status"
)

func said(kind RemarkKind, upstream, sentence string, min int) Remark {
	return Remark{Kind: kind, Upstream: upstream, Name: strings.ToUpper(upstream), Sentence: sentence, URL: "https://status.acme.test/i/1", At: at(min)}
}

func opened(t *testing.T, remarks ...Remark) (*Manager, Incident) {
	t.Helper()

	m := NewManager()
	o := official(status.Degraded)
	o.Remarks = remarks

	m.Observe(o, at(0))

	evs := m.Observe(o, at(1))
	if len(evs) != 1 || evs[0].Kind != Opened {
		t.Fatalf("events = %s, want one opened", kinds(evs))
	}

	return m, evs[0].Incident
}

func reading(m *Manager, min int, remarks ...Remark) []Event {
	o := official(status.Degraded)
	o.Remarks = remarks

	return m.Observe(o, at(min))
}

func timeline(i Incident) string {
	var b strings.Builder
	for _, e := range i.Detail.Timeline {
		b.WriteString(e.Text + "\n")
	}

	return b.String()
}

func TestACauseThePageNamesIsStoredWithItsSentence(t *testing.T) {
	c := said(RemarkCause, "aws", "This is due to an AWS outage.", 0)
	m, inc := opened(t, c)

	got := inc.Detail.Cause
	if got == nil || got.Upstream != "aws" || got.Sentence != c.Sentence || got.URL != c.URL || !got.At.Equal(c.At) || got.Hidden {
		t.Fatalf("cause = %+v", got)
	}

	if want := "Acme named AWS as the cause: “This is due to an AWS outage.”"; !strings.Contains(timeline(inc), want) {
		t.Errorf("timeline = %q, want %q", timeline(inc), want)
	}

	// The same words read again are no news.
	if evs := reading(m, 2, c); len(evs) != 0 {
		t.Errorf("events on the same words = %s", kinds(evs))
	}

	b, err := json.Marshal(inc.Detail)
	if err != nil || !strings.Contains(string(b), `"cause":{"upstream":"aws"`) {
		t.Errorf("stored detail = %s, %v", b, err)
	}
}

// A cause named later is stored and saved, but it is not an update to send.
func TestACauseNamedLaterIsNotedNotSentAsAnUpdate(t *testing.T) {
	m, _ := opened(t)

	evs := reading(m, 2, said(RemarkCause, "aws", "This is due to an AWS outage.", 2))
	if len(evs) != 1 || evs[0].Kind != Noted || evs[0].Incident.Detail.Cause == nil {
		t.Fatalf("events = %s", kinds(evs))
	}
}

func TestOnlyAnOutrightDenialClearsACause(t *testing.T) {
	c := said(RemarkCause, "aws", "This is due to an AWS outage.", 0)
	m, _ := opened(t, c)

	// A mention, a denial of another provider and an older denial clear nothing.
	reading(m, 2, c, said(RemarkMention, "aws", "AWS has not yet recovered.", 2))
	reading(m, 3, c, said(RemarkDenial, "azure", "This was not caused by Azure.", 3))
	reading(m, 4, said(RemarkDenial, "aws", "This was not caused by AWS.", -5), c)

	if inc, _ := m.Open(7); inc.Detail.Cause == nil {
		t.Fatal("the cause was cleared")
	}

	denial := said(RemarkDenial, "aws", "We have ruled out AWS.", 5)

	evs := reading(m, 5, c, denial)
	if len(evs) != 1 || evs[0].Kind != Noted {
		t.Fatalf("events = %s", kinds(evs))
	}

	inc := evs[0].Incident
	if inc.Detail.Cause != nil || !strings.Contains(timeline(inc), "“We have ruled out AWS.”") {
		t.Fatalf("cause = %+v, timeline = %q", inc.Detail.Cause, timeline(inc))
	}

	// The older sentence is still on the page. It does not come back.
	if evs := reading(m, 6, c, denial); len(evs) != 0 {
		t.Errorf("events = %s", kinds(evs))
	}

	if inc, _ := m.Open(7); inc.Detail.Cause != nil {
		t.Error("the denied cause came back")
	}
}

func TestAMentionIsKeptAndIsNeverACause(t *testing.T) {
	_, inc := opened(t, said(RemarkMention, "aws", "The AWS outage has had an impact on Acme.", 0))

	if inc.Detail.Cause != nil || len(inc.Detail.Mentions) != 1 || inc.Detail.Mentions[0].Upstream != "aws" {
		t.Fatalf("cause = %+v, mentions = %+v", inc.Detail.Cause, inc.Detail.Mentions)
	}

	if strings.Contains(timeline(inc), "as the cause") {
		t.Errorf("timeline = %q", timeline(inc))
	}
}

// A person's Hide holds through the incident's next updates and a restart.
func TestAHiddenCauseStaysHidden(t *testing.T) {
	c := said(RemarkCause, "aws", "This is due to an AWS outage.", 0)
	m, inc := opened(t, c)

	got, ok := m.HideCause(inc.ID)
	if !ok || got.Detail.Cause == nil || !got.Detail.Cause.Hidden || strings.Contains(timeline(got), "as the cause") {
		t.Fatalf("hidden = %v, %+v, %q", ok, got.Detail.Cause, timeline(got))
	}

	// The copy handed out before is not changed under its reader.
	if inc.Detail.Cause.Hidden {
		t.Error("an earlier copy changed")
	}

	m2 := NewManager()
	m2.Restore([]Incident{got})

	for i, mgr := range []*Manager{m, m2} {
		reading(mgr, 2+i, c, said(RemarkMention, "aws", "AWS again.", 2+i))

		now, _ := mgr.Open(7)
		if now.Detail.Cause == nil || !now.Detail.Cause.Hidden || len(now.Detail.Mentions) != 0 || strings.Contains(timeline(now), "as the cause") {
			t.Errorf("manager %d: cause %+v, mentions %+v", i, now.Detail.Cause, now.Detail.Mentions)
		}
	}
}

// The closing update is read after the page has closed the incident.
func TestTheClosingWordsOfTheSameIncidentAreRead(t *testing.T) {
	m := NewManager()
	o := official(status.Degraded)
	o.OfficialStarted, o.OfficialTitle = at(-3), "Hub unavailable"

	m.Observe(o, at(0))
	m.Observe(o, at(1))

	closing := official(status.Operational)
	closing.ClosedRemarks = []Remark{said(RemarkCause, "aws", "Root cause confirmed to global AWS outage.", 4)}

	// Another incident's closing words are not this one's.
	closing.ClosedTitle, closing.ClosedStarted = "Something older", at(-600)

	m.Observe(closing, at(4))

	if inc, _ := m.Open(7); inc.Detail.Cause != nil {
		t.Fatal("an older incident's words were taken")
	}

	closing.ClosedTitle, closing.ClosedStarted = "Resolved: Hub unavailable", at(-3)

	evs := m.Observe(closing, at(5))
	if len(evs) != 1 || evs[0].Incident.Detail.Cause == nil {
		t.Fatalf("events = %s", kinds(evs))
	}
}
