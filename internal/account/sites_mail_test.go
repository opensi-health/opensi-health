package account

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	wordrule "github.com/opensi-health/opensi-health/internal/wording"
)

// operatorMails keeps when the operators were written to, as the store does.
type operatorMails map[string]operatorSend

type operatorSend struct {
	at time.Time
	n  int
}

func (m operatorMails) OperatorMailAt(_ context.Context, kind string) (time.Time, int, error) {
	return m[kind].at, m[kind].n, nil
}

func (m operatorMails) TakeOperatorMail(_ context.Context, kind string, last, now time.Time) (bool, error) {
	if !m[kind].at.Equal(last) {
		return false, nil
	}

	m[kind] = operatorSend{at: now}

	return true, nil
}

func (m operatorMails) SentOperatorMail(_ context.Context, kind string, now time.Time, n int) error {
	if m[kind].at.Equal(now) {
		m[kind] = operatorSend{at: now, n: n}
	}

	return nil
}

func (m operatorMails) ReleaseOperatorMail(_ context.Context, kind string, last, now time.Time, lastN int) error {
	if m[kind].at.Equal(now) {
		m[kind] = operatorSend{at: last, n: lastN}
	}

	return nil
}

// A send that stopped before it ended is made again the next day, with nothing
// new to say.
func TestI171ASendThatDidNotEndIsMadeAgain(t *testing.T) {
	r := newOwnerRig(t)
	r.h.d.AdminEmails = []string{"root@example.com"}

	w := SitesWaiting{Unsure: 1, Newest: r.clk.now()}
	kept := operatorMails{}
	s := NewSitesMail(r.h, kept, func() SitesWaiting { return w })

	r.clk.add(time.Minute)
	// Claimed, and nothing came after.
	if _, err := kept.TakeOperatorMail(context.Background(), sitesMailKind, time.Time{}, r.clk.now()); err != nil {
		t.Fatal(err)
	}

	for _, step := range []struct {
		after time.Duration
		want  int
	}{{time.Hour, 0}, {SitesMailGap, 1}, {SitesMailGap, 0}} {
		r.clk.add(step.after)

		if n, err := s.Send(context.Background()); n != step.want || err != nil {
			t.Fatalf("%d sent, %v; want %d", n, err, step.want)
		}
	}

	if !strings.Contains(r.mail.last().Subject, "website waits") {
		t.Error(r.mail.last().Subject)
	}
}

func TestI171OperatorsHearOfWaitingAppsOnceADay(t *testing.T) {
	r := newOwnerRig(t)
	r.h.d.AdminEmails = []string{"root@example.com"}

	var w SitesWaiting

	kept := operatorMails{}
	s := NewSitesMail(r.h, kept, func() SitesWaiting { return w })
	sends := func(why string, want int) {
		t.Helper()

		r.mail.sent = nil
		if _, err := s.Send(context.Background()); err != nil || r.mail.count() != want {
			t.Fatalf("%s: %d emails, %v; want %d", why, r.mail.count(), err, want)
		}
	}

	sends("nothing waits", 0)

	w = SitesWaiting{Other: 1, Newest: r.clk.now()}
	sends("one waits", 1)

	r.clk.add(time.Hour)
	w = SitesWaiting{Harmful: 1, Other: 1, Newest: r.clk.now()}
	sends("another on the same day", 0)

	// A restart changes nothing about that.
	s = NewSitesMail(r.h, kept, func() SitesWaiting { return w })
	sends("the same day, after a restart", 0)

	r.clk.add(SitesMailGap)
	sends("the next day", 1)

	if m := r.mail.last(); !strings.Contains(m.Subject, "harmful") || !strings.Contains(m.Text, "Also waiting: 1 other report.") {
		t.Errorf("%s\n%s", m.Subject, m.Text)
	}

	r.clk.add(SitesMailGap)
	sends("a harmful one still waits", 1)

	// Nothing new, and nothing that can't wait: a week later.
	w.Harmful = 0
	r.clk.add(SitesMailGap)
	sends("nothing new", 0)
	r.clk.add(sitesRemind)
	sends("a week later", 1)

	w = SitesWaiting{}
	r.clk.add(sitesRemind)
	sends("all of it is settled", 0)

	// One that failed is tried again, and does not count as the day's.
	w = SitesWaiting{Names: 1, Newest: r.clk.now()}
	r.mailr.err = errors.New("timeout")
	r.mail.sent = nil

	if n, err := s.Send(context.Background()); n != 0 || err == nil {
		t.Fatalf("%d, %v", n, err)
	}

	r.mailr.err = nil
	sends("at once after a failure", 0)
	r.clk.add(ownerRetry)
	sends("a while after a failure", 1)

	// The day's emails are used up.
	r.clk.add(SitesMailGap)
	w.Newest = r.clk.now()
	s.Budget = func(context.Context) (func(), bool) { return nil, false }
	sends("no email is left", 0)
}

func sitesMails() []Message {
	var out []Message

	for _, w := range []SitesWaiting{{Harmful: 1}, {Harmful: 2}, {Other: 1}, {Other: 3}, {Names: 1}, {Names: 2}, {Harmful: 1, Other: 2, Names: 1}, {Other: 1, Names: 1}, {Unsure: 1}, {Unsure: 2}, {Names: 1, Unsure: 2}, {Harmful: 1, Unsure: 1}} {
		out = append(out, sitesMail("root@example.com", w, "https://health.example/admin/sites"))
	}

	return out
}

func TestTheEmailAboutWaitingAppsReadsWell(t *testing.T) {
	for _, m := range sitesMails() {
		for _, fault := range wordrule.Repeats(m.Subject, m.HTML) {
			t.Errorf("%s: %s", m.Subject, fault)
		}

		for _, slip := range wordrule.Slips(m.Subject + "\n" + m.Text + "\n" + m.HTML) {
			t.Errorf("%s: %q", m.Subject, slip)
		}

		if got := buttonURL(t, m.HTML); got != "https://health.example/admin/sites" || !strings.Contains(m.Text, got) {
			t.Errorf("%s: the button goes to %q", m.Subject, got)
		}
	}
}
