package account

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// letterFake is the reports, in memory.
type letterFake struct {
	rows   []store.Issue
	mailed map[uint64]time.Time
	log    map[uint64]time.Time
	logged uint64
}

func (f *letterFake) IssuesToMail(_ context.Context, since time.Time, limit int) ([]store.Issue, error) {
	var out []store.Issue

	for _, i := range f.rows {
		if f.mailed[i.ID].IsZero() && i.Closed.IsZero() && !i.At.Before(since) && len(out) < limit {
			out = append(out, i)
		}
	}

	return out, nil
}

func (f *letterFake) TakeIssueMail(_ context.Context, ids []uint64, at time.Time) (n int, err error) {
	for _, id := range ids {
		if f.mailed[id].IsZero() {
			f.mailed[id] = at
			n++
		}
	}

	return n, nil
}

func (f *letterFake) ReleaseIssueMail(_ context.Context, ids []uint64, at time.Time) error {
	for _, id := range ids {
		if f.mailed[id].Equal(at) {
			delete(f.mailed, id)
		}
	}

	return nil
}

func (f *letterFake) LogIssueMail(_ context.Context, at time.Time) (uint64, error) {
	f.logged++
	f.log[f.logged] = at

	return f.logged, nil
}

func (f *letterFake) UnlogIssueMail(_ context.Context, id uint64) error {
	delete(f.log, id)

	return nil
}

func (f *letterFake) IssueMailsSince(_ context.Context, since time.Time) (n int, err error) {
	for _, at := range f.log {
		if !at.Before(since) {
			n++
		}
	}

	return n, nil
}

func letterRig(t *testing.T) (*ownerRig, *Letters, *letterFake) {
	t.Helper()

	r := newOwnerRig(t)
	f := &letterFake{mailed: map[uint64]time.Time{}, log: map[uint64]time.Time{}}

	return r, NewLetters(r.h, f, "hello@site.example", func(about string) string { return "About " + about }), f
}

// add is messages of signed-in senders: all the day's emails are for them.
func (f *letterFake) add(n int, at time.Time) {
	for range n {
		id := uint64(len(f.rows) + 1)
		f.rows = append(f.rows, store.Issue{ID: id, At: at, About: "question", Text: "Hello", Email: fmt.Sprintf("p%d@example.com", id), Known: true, Direct: true})
	}
}

// Nothing a visitor typed gets into a header but the address to answer at,
// and no address they typed becomes a link.
func TestN5ACopyOfAMessageCanBeAnsweredAndCarriesNoTrick(t *testing.T) {
	r, l, f := letterRig(t)
	now := r.h.d.Now()
	evil := "Subject: hi\r\nBcc: all@evil.example\nSee https://evil.example/x?a=1 or www.evil.example, <b>now</b>. Version 1.2 is fine."

	f.rows = []store.Issue{
		{ID: 1, At: now, About: "custom", Page: "/pricing", Text: evil, Email: "Ann.Lee@Example.com", Known: true},
		{ID: 2, At: now, About: "question", Text: "Hi", Email: "ann@example.com\r\nBcc: x@evil.example"},
		{ID: 3, At: now, About: "question", Text: "Hi", Email: "ann@bücher.example"},
		{ID: 4, At: now, About: "question", Text: "Hi"},
		{ID: 5, At: now, About: "security", Text: "The hole is here", Email: "eve@example.com"},
		{ID: 6, At: now, About: "question", Page: "/www.evil.example/x", Text: "cafe\u0301.example evil\u3002example", Email: "www.evil.example/x@a.bc"},
	}

	if n, err := l.Send(context.Background(), nil); n != 6 || err != nil {
		t.Fatalf("sent %d, %v", n, err)
	}

	// Signed-in senders and security go first; here they are read by number.
	slices.SortFunc(r.mail.sent, func(a, b Message) int { return strings.Compare(a.Key, b.Key) })

	for i, want := range []string{"ann.lee@example.com", "", "", "", "eve@example.com", "www.evil.example/x@a.bc"} {
		m := r.mail.sent[i]
		if m.To != "hello@site.example" || m.ReplyTo != want || m.Subject != fmt.Sprintf("About %s (#%d)", f.rows[i].About, i+1) || m.Key != fmt.Sprintf("letter-%d", i+1) {
			t.Errorf("message %d: to %q, answer to %q, subject %q, key %q", i+1, m.To, m.ReplyTo, m.Subject, m.Key)
		}

		for _, part := range []string{m.Text, m.HTML} {
			if !strings.Contains(part, "/admin/issues") || strings.Contains(part, "/admin/issues?state=waiting") != (f.rows[i].Email != "") || strings.Contains(part, "https://evil") || strings.Contains(part, "evil.example/x") || strings.Contains(part, "<b>now") && part == m.HTML {
				t.Errorf("message %d says %q", i+1, part)
			}
		}
	}

	first := r.mail.sent[0]
	for _, want := range []string{"https[:]//evil[.]example/x?a=1 or www[.]evil[.]example", "Version 1.2 is fine", "From: Ann.Lee@Example.com (signed in with it)", "Page: /pricing", "Answer this email and it goes to them"} {
		if !strings.Contains(first.Text, want) {
			t.Errorf("the copy lacks %q: %s", want, first.Text)
		}
	}

	if !strings.Contains(r.mail.sent[3].Text, "They left no address") || strings.Contains(r.mail.sent[3].Text, "Answer this email") {
		t.Errorf("without an address: %s", r.mail.sent[3].Text)
	}

	if s := r.mail.sent[4]; strings.Contains(s.Text+s.HTML, "The hole") || strings.Contains(s.Text+s.HTML, "[.] here") {
		t.Errorf("a security report's text is in the mail: %s", s.Text)
	}

	if m := r.mail.sent[2]; !strings.Contains(m.Text, "From: ann@bücher.example\n") || !strings.Contains(m.Text, "Write to that address") {
		t.Errorf("an address to copy: %s", m.Text)
	}

	// Each goes out once.
	if n, err := l.Send(context.Background(), nil); n != 0 || err != nil {
		t.Errorf("sent %d again, %v", n, err)
	}
}

// However many write, no more than LettersDay emails go out in a day, and a
// flood leaves the next day's emails to the messages of that day.
func TestN5CopiesOfMessagesHaveADailyLimit(t *testing.T) {
	r, l, f := letterRig(t)
	ctx := context.Background()

	step := func(add, want int, last string) {
		t.Helper()

		f.add(add, r.h.d.Now())

		if n, err := l.Send(ctx, nil); n != want || err != nil {
			t.Errorf("with %d more, %d emails went out: %v; want %d", add, n, err, want)
		}

		if got := r.mail.last().Subject; !strings.HasPrefix(got, last) {
			t.Errorf("the last email is %q, want %q", got, last)
		}
	}

	step(LettersDay-3, LettersDay-3, "About question")
	step(200, 1, "200 more messages are on the list")
	step(2, 2, "About question")
	step(150, 0, "About question")

	// What the day left over is one email of the next.
	r.clk.add(24 * time.Hour)
	step(0, 1, "150 more messages")
	step(LettersDay-1, LettersDay-1, "About question")
	step(1, 0, "About question")

	// Removing the messages frees no email.
	f.rows, f.mailed = nil, map[uint64]time.Time{}
	step(1, 0, "About question")
}

// Somebody who is not signed in can't use up the day: some of its emails are
// kept for signed-in senders, billing and security. The last says what follows.
func TestSomeOfTheDaysCopiesAreKept(t *testing.T) {
	r, l, f := letterRig(t)
	ctx := context.Background()

	write := func(about string, known bool) (sent int, text string) {
		t.Helper()

		f.rows = append(f.rows, store.Issue{ID: uint64(len(f.rows) + 1), At: r.h.d.Now(), About: about, Text: "Hello", Known: known, Direct: true})

		n, err := l.Send(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}

		if n == 0 {
			return 0, ""
		}

		return n, r.mail.last().Text
	}

	const (
		others  = "Later on 4 Oct (UTC), only messages from signed-in people, and reports about billing or security, are emailed."
		private = "Later on 4 Oct (UTC), only messages from signed-in people are emailed."
		none    = "This is the last email about messages on 4 Oct (UTC)."
	)

	for i := 1; i <= 20; i++ {
		n, text := write("question", false)
		if (n == 1) != (i <= lettersOthers) || strings.Contains(text, others) != (i == lettersOthers) || strings.Contains(text, none) {
			t.Errorf("message %d without signing in: %d sent, %q", i, n, text)
		}
	}

	// Anonymous billing and security reports stop one short of the day.
	for i, about := range []string{"billing", "security", "billing"} {
		n, text := write(about, false)
		if (n == 1) != (i < 2) || strings.Contains(text, private) != (i == 1) || strings.Contains(text, none) {
			t.Errorf("anonymous %s %d: %d sent, %q", about, i, n, text)
		}
	}

	if n, text := write("question", true); n != 1 || !strings.Contains(text, none) {
		t.Errorf("a signed-in sender after them: %d sent, %q", n, text)
	}

	if n, _ := write("billing", true); n != 0 || r.mail.count() != LettersDay {
		t.Errorf("%d emails in the day", r.mail.count())
	}
}

// oneText is a mail service that knows an email by its key. It fails as a lost
// answer does while down, and notes a key that comes with another text.
type oneText struct {
	down  bool
	seen  map[string]string
	tries []string
	twice []string
}

func (m *oneText) Send(_ context.Context, msg Message) error {
	text := msg.Subject + msg.ReplyTo + msg.Text + msg.HTML
	if old, ok := m.seen[msg.Key]; ok && old != text {
		m.twice = append(m.twice, msg.Key)
	}

	m.seen[msg.Key] = text
	m.tries = append(m.tries, msg.Key)

	if m.down {
		return errors.New("timeout")
	}

	return nil
}

// An email whose answer was lost is tried again as it was, whatever has
// happened since, and counts once in the day.
func TestAnEmailIsTriedAgainAsItWas(t *testing.T) {
	for _, change := range []string{"nothing", "a new message", "one closed", "the next day"} {
		for _, many := range []bool{false, true} {
			r, l, f := letterRig(t)
			m := &oneText{seen: map[string]string{}, down: true}
			r.h.Mailer = m
			ctx := context.Background()

			// The first try is the day's 7th, or 10th, and says so.
			n, want := 1, "letter-1"
			used := lettersOthers - 1

			if many {
				n, want, used = 3, "letter-1-3-3", LettersDay-1
			}

			for range used {
				_, _ = f.LogIssueMail(ctx, r.h.d.Now())
			}

			f.add(n, r.h.d.Now())

			if _, err := l.Send(ctx, nil); err == nil {
				t.Fatal("a send that failed says nothing")
			}

			switch change {
			case "a new message":
				f.add(1, r.h.d.Now())
			case "one closed":
				if !many {
					continue
				}

				f.rows[1].Closed = r.h.d.Now()
			case "the next day":
				r.clk.add(24 * time.Hour)
			}

			m.down = false

			r.clk.add(ownerRetry)

			if _, err := l.Send(ctx, nil); err != nil {
				t.Fatal(err)
			}

			if len(m.tries) < 2 || m.tries[1] != want || len(m.twice) != 0 {
				t.Errorf("%s, many %v: tried %q, with two texts %q", change, many, m.tries, m.twice)
			}

			counted := len(f.log) - used
			if change == "a new message" && !many || change == "the next day" {
				counted--
			}

			if counted != 1 || f.mailed[1].IsZero() {
				t.Errorf("%s, many %v: counted %d times, noted %v", change, many, counted, f.mailed)
			}
		}
	}
}

// Those for whom emails are kept go first. The one email for a flood says so
// where it is the last, and its key holds how many it stands for.
func TestTheEmailForManyNamesHowMany(t *testing.T) {
	r, l, f := letterRig(t)
	ctx := context.Background()

	f.add(LettersDay+2, r.h.d.Now())

	for i := range f.rows {
		f.rows[i].Known = false
	}

	f.add(1, r.h.d.Now())

	if n, err := l.Send(ctx, nil); n != 2 || err != nil {
		t.Fatalf("%d sent, %v", n, err)
	}

	if first, m := r.mail.sent[0], r.mail.last(); first.Key != "letter-13" || m.Key != "letter-1-12-12" {
		t.Errorf("keys %q, %q", first.Key, m.Key)
	}

	// With one closed between them the same ends stand for another number.
	f.mailed, f.log = map[uint64]time.Time{}, map[uint64]time.Time{}
	f.rows[5].Closed = r.h.d.Now()

	if n, err := l.Send(ctx, nil); n != 2 || err != nil || r.mail.last().Key != "letter-1-12-11" {
		t.Fatalf("%d sent, %v, %q", n, err, r.mail.last().Key)
	}

	f.add(LettersDay, r.h.d.Now())

	for range LettersDay - 3 {
		_, _ = f.LogIssueMail(ctx, r.h.d.Now())
	}

	if n, err := l.Send(ctx, nil); n != 1 || err != nil || !strings.Contains(r.mail.last().Text, "Later messages that day are only on the list.") || !strings.Contains(r.mail.last().HTML, "only on the list") {
		t.Errorf("the day's last: %d %v %q", n, err, r.mail.last().Text)
	}
}

func TestACopyThatFailsIsTriedAgain(t *testing.T) {
	r, l, f := letterRig(t)
	ctx := context.Background()
	taken := 0
	l.Budget = func(context.Context) (func(), bool) { taken++; return func() { taken-- }, taken <= 90 }

	f.add(2, r.h.d.Now())

	r.mailr.err = &Refused{Status: 500}

	if n, err := l.Send(ctx, nil); n != 0 || err == nil || taken != 0 || len(f.mailed) != 0 {
		t.Fatalf("refused: %d %v, %d of the day's emails gone, %v noted", n, err, taken, f.mailed)
	}

	// The next one doesn't wait for the one that failed.
	r.mailr.err = nil

	if n, err := l.Send(ctx, nil); n != 1 || err != nil || r.mail.last().Key != "letter-2" {
		t.Fatalf("the other one: %d %v", n, err)
	}

	r.clk.add(ownerRetry)

	if n, err := l.Send(ctx, nil); n != 1 || err != nil || r.mail.last().Key != "letter-1" {
		t.Fatalf("again: %d %v", n, err)
	}

	// An address the mail service does not take costs the answer, not the copy.
	r.mailr.err = nil
	r.h.Mailer = pickyMailer{r.mailr}

	f.add(1, r.h.d.Now())

	if n, err := l.Send(ctx, nil); n != 1 || err != nil || r.mail.last().ReplyTo != "" || !strings.Contains(r.mail.last().Text, "Write to that address") {
		t.Fatalf("without the address: %d %v %+v", n, err, r.mail.last())
	}

	r.h.Mailer = r.mailr

	// After the last try it stays on the list alone.
	f.add(1, r.h.d.Now())

	r.mailr.err = &Refused{Status: 422}
	tries := 0

	for range 200 {
		if _, err := l.Send(ctx, nil); err != nil {
			tries++
		}

		r.clk.add(ownerRetry)
	}

	if tries != ownerTries || f.mailed[4].IsZero() {
		t.Errorf("%d tries, noted %v", tries, f.mailed[4])
	}

	// With the day's emails used up nothing is claimed.
	r.mailr.err = nil
	l.Budget = func(context.Context) (func(), bool) { return nil, false }

	f.add(1, r.h.d.Now())

	if n, err := l.Send(ctx, nil); n != 0 || err != nil || !f.mailed[5].IsZero() {
		t.Errorf("without an email left: %d %v %v", n, err, f.mailed[5])
	}
}

// pickyMailer takes no address to answer at.
type pickyMailer struct{ Mailer }

func (m pickyMailer) Send(ctx context.Context, msg Message) error {
	if msg.ReplyTo != "" {
		return &Refused{Status: http.StatusUnprocessableEntity}
	}

	return m.Mailer.Send(ctx, msg)
}

// One message on its last try takes none of the others with it.
func TestALastTryIsOneMessagesOwn(t *testing.T) {
	r, l, f := letterRig(t)
	ctx := context.Background()
	r.mailr.err = errors.New("timeout")

	f.add(1, r.h.d.Now())

	for l.mail.failed["letter-1"].tries < ownerTries-1 {
		_, _ = l.Send(ctx, nil)

		r.clk.add(ownerRetry)
	}

	for !r.h.d.Now().After(l.mail.failed["letter-1"].next) {
		r.clk.add(ownerRetry)
	}

	// The day has one email left, so the old one and the new ones share it.
	for n, _ := f.IssueMailsSince(ctx, r.h.d.Now().Truncate(24*time.Hour)); n < LettersDay-1; n++ {
		_, _ = f.LogIssueMail(ctx, r.h.d.Now())
	}

	f.add(5, r.h.d.Now())

	if _, err := l.Send(ctx, nil); err == nil {
		t.Fatal("a send that failed says nothing")
	}

	if f.mailed[1].IsZero() || len(f.mailed) != 1 {
		t.Errorf("noted as mailed: %v, want the first alone", f.mailed)
	}
}

// Two instances: who does not get every message of an email sends none.
func TestACopyIsSentByOneInstance(t *testing.T) {
	r, l, f := letterRig(t)
	f.add(LettersDay+5, r.h.d.Now())

	other := r.h.d.Now().Add(-time.Second)
	l.repo = racing{f, func() { f.mailed[3] = other }}

	if n, err := l.Send(context.Background(), nil); n != 0 || err != nil || r.mail.count() != 0 || len(f.log) != 0 {
		t.Errorf("%d went out, %v, %d counted", n, err, len(f.log))
	}

	if len(f.mailed) != 1 || !f.mailed[3].Equal(other) {
		t.Errorf("the other instance's message was given back: %v", f.mailed)
	}
}

type racing struct {
	*letterFake
	first func()
}

func (r racing) TakeIssueMail(ctx context.Context, ids []uint64, at time.Time) (int, error) {
	r.first()

	return r.letterFake.TakeIssueMail(ctx, ids, at)
}

func TestNoCopyWhereNoMailLeaves(t *testing.T) {
	live, dev := Capabilities{Mail: true}, Capabilities{Mail: true, Dev: true}

	for _, c := range []struct {
		caps          Capabilities
		contact, want string
	}{
		{live, "Hello@Site.example", "hello@site.example"}, {live, "", ""}, {live, "Site <hello@site.example>", ""}, {dev, "hello@site.example", ""}, {Capabilities{}, "hello@site.example", ""},
	} {
		if got := LettersTo(c.caps, c.contact); got != c.want {
			t.Errorf("%+v %q: %q, want %q", c.caps, c.contact, got, c.want)
		}
	}

	r, _, f := letterRig(t)
	f.add(1, r.h.d.Now())

	// What was written long before mail worked is not sent, nor what is closed.
	f.rows[0].At = r.h.d.Now().Add(-letterAge - time.Minute)
	f.add(1, r.h.d.Now())
	f.rows[1].Closed = r.h.d.Now()

	if n, err := NewLetters(r.h, f, "hello@site.example", func(string) string { return "" }).Send(context.Background(), nil); n != 0 || err != nil {
		t.Errorf("%d went out, %v", n, err)
	}
}

func TestTheMailServiceIsToldWhereAnswersGo(t *testing.T) {
	var got []map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)

		var m map[string]any
		_ = json.Unmarshal(b, &m)

		got = append(got, m)
	}))
	defer srv.Close()

	mailer := &Resend{Key: "k", From: "a@site.example", HTTP: srv.Client(), URL: srv.URL}

	for _, to := range []string{"ann@example.com", ""} {
		if err := mailer.Send(context.Background(), Message{To: "b@site.example", ReplyTo: to}); err != nil {
			t.Fatal(err)
		}
	}

	if _, there := got[1]["reply_to"]; got[0]["reply_to"] != "ann@example.com" || there {
		t.Errorf("sent %v", got)
	}

	if noLinks("a.b.cd.ef e.g. 3.14 a@b.co") != "a.b[.]cd[.]ef e.g. 3.14 a@b[.]co" {
		t.Errorf("noLinks: %q", noLinks("a.b.cd.ef e.g. 3.14 a@b.co"))
	}
}
