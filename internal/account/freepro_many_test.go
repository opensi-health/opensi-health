package account

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// manyRig is an instance where people wait for Pro and root@example.com can
// give it to several at once.
type manyRig struct{ *writeRig }

func newManyRig(t *testing.T, places int) *manyRig {
	t.Helper()

	return &manyRig{newWriteRig(t, func(d *Deps) { d.FreeProLimit = places })}
}

func (r *manyRig) press(form url.Values) (string, error) {
	r.t.Helper()
	form.Set("csrf", r.as.CSRF)

	ex := exchange(r.admin, form)
	ex.Path = freeProPath

	out, err := r.req(r.h.AdminFreeProPost, ex, "")

	return bodyOf(out), err
}

func (r *manyRig) page(to string) string {
	r.t.Helper()

	u, err := url.Parse(to)
	if err != nil {
		r.t.Fatal(err)
	}

	ex := exchange(r.admin, nil)
	ex.Path, ex.Query = u.Path, u.Query()

	do := r.h.AdminFreePro
	if u.Path == waitlistPathAdmin {
		do = r.h.AdminWaitlist
	}

	out, err := r.req(do, ex, "")
	if err != nil {
		r.t.Fatalf("%s: %v", to, err)
	}

	return bodyOf(out)
}

const waitlistPathAdmin = "/admin/waitlist"

// ask opens the question for the rows, or with none for everybody.
func (r *manyRig) ask(ids ...string) string {
	r.t.Helper()

	form := url.Values{"do": {"many"}, "list": {FeaturePlanPro}, "id": ids}
	if len(ids) == 0 {
		form.Set("scope", "all")
	}

	page, err := r.press(form)
	if err != nil {
		r.t.Fatal(err)
	}

	return page
}

// answer is what the page sends with a press on do, with changes to it.
func (r *manyRig) answer(page, do string, kv ...string) url.Values {
	r.t.Helper()

	form := next(r.t, page, "many", do)

	_, last, _ := strings.Cut(page, `name="last" type="date"`)
	_, last, _ = strings.Cut(last, ` value="`)
	last, _, _ = strings.Cut(last, `"`)
	form.Set("last", last)
	form.Set("note", "On the waitlist")

	if _, words, ok := strings.Cut(page, `name="words" rows="4"`); ok {
		_, words, _ = strings.Cut(words, ">\n")
		words, _, _ = strings.Cut(words, "</textarea>")
		form.Set("words", htmlText(words))
	}

	if strings.Contains(page, `name="send" value="1" checked`) {
		form.Set("send", "1")
	}

	for i := 0; i+1 < len(kv); i += 2 {
		form.Set(kv[i], kv[i+1])
	}

	return form
}

// give presses the last button and gives where it leads.
func (r *manyRig) give(form url.Values) string {
	r.t.Helper()

	page, err := r.press(form)
	if err != nil {
		r.t.Fatal(err)
	}

	to, ok := strings.CutPrefix(page, "redirect ")
	if !ok {
		r.t.Fatalf("the press leads nowhere: %s", page)
	}

	return to
}

func (r *manyRig) have() (out []string) {
	for _, f := range r.repo.free {
		if f.EndedAt.IsZero() {
			out = append(out, f.Email)
		}
	}

	return out
}

func (r *manyRig) mailed() (out []string) {
	for _, m := range r.mail.sent {
		if strings.HasPrefix(m.Subject, "Pro is yours") {
			out = append(out, m.To)
		}
	}

	return out
}

// budget lets n emails go in a day.
func (r *manyRig) budget(n int) *int {
	left := n
	r.h.Outbox.ToList = func(context.Context) (func(), bool) {
		if left == 0 {
			return nil, false
		}

		left--

		return func() { left++ }, true
	}
	r.h.Outbox.Left = func(context.Context, bool) int { return left }
	r.h.Outbox.ADay = func(context.Context) int { return n }

	return &left
}

func addresses(n int) (out []string) {
	for i := range n {
		out = append(out, fmt.Sprintf("person%02d@example.com", i+1))
	}

	return out
}

// From the ticks to the emails: the list offers whom it can, the question says
// who gets it and shows the email, and nothing happens before the last press.
func TestFreeProToManyProIsGivenToEverybodyOnTheWaitlist(t *testing.T) {
	r := newManyRig(t, 10)
	r.joins(FeaturePlanPro, addresses(4)...)
	r.joins(FeatureAPI, "else@example.com")

	if _, err := r.h.FreePros.Give(t.Context(), "person02@example.com", "", "", r.clk.now().AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}

	r.repo.pay = []string{"person03@example.com"}

	list := r.page("/admin/waitlist?feature=plan_pro")
	if got := strings.Count(list, `form="bulk-form"`); got != 3 {
		t.Errorf("%d people can be ticked, want the 3 without a free Pro", got)
	}

	if !strings.Contains(list, "Select all 3") || !strings.Contains(list, `data-total="3"`) {
		t.Error("the list does not offer all of them")
	}

	page := r.ask()

	for _, want := range []string{
		"Give Pro free to 2 people?", "<li>person01@example.com</li><li>person04@example.com</li>",
		"2 people are left out", "person02@example.com has Pro for free already", "person03@example.com pays for Pro",
		"Places: 9 free now, 7 after this.", `value="2027-01-04"`, "Pro is yours, free through 4 January 2027", "All 2 emails go out now.",
		"Give Pro and send 2 emails",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the question does not say %q", want)
		}
	}

	if len(r.have()) != 1 || len(r.mailed()) != 0 {
		t.Fatal("a question gave something")
	}

	to := r.give(r.answer(page, "many-give"))
	if want := []string{"person02@example.com", "person01@example.com", "person04@example.com"}; !slices.Equal(r.have(), want) {
		t.Errorf("Pro is with %v, want %v", r.have(), want)
	}

	if want := []string{"person01@example.com", "person04@example.com"}; !slices.Equal(r.mailed(), want) {
		t.Errorf("emails went to %v, want %v", r.mailed(), want)
	}

	if done := r.page(to); !strings.Contains(done, "Pro is given to 2 people.") || !strings.Contains(done, "All 2 emails are sent") {
		t.Errorf("%s does not say what was done", to)
	}

	if f := r.repo.free[1]; f.Note != "On the waitlist" || f.EndsAt != time.Date(2027, 1, 5, 0, 0, 0, 0, time.UTC) || f.MailUntil != f.EndsAt {
		t.Errorf("stored as %+v", f)
	}

	for _, row := range r.repo.launch.rows {
		if told := !row.NotifiedAt.IsZero(); told != slices.Contains(r.mailed(), row.Email) {
			t.Errorf("%s: the waitlist says told %v", row.Email, told)
		}
	}
}

// What the operator pressed on is what happens, or it is shown again.
func TestFreeProToManyNothingIsGivenThatWasNotShown(t *testing.T) {
	r := newManyRig(t, 10)
	r.joins(FeaturePlanPro, addresses(3)...)
	page := r.ask()

	shownAgain := func(what string, form url.Values, want ...string) string {
		t.Helper()

		page, err := r.press(form)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}

		for _, w := range append(want, "Nothing was given yet") {
			if !strings.Contains(page, w) {
				t.Errorf("%s: the page does not say %q", what, w)
			}
		}

		if len(r.have()) != 0 || len(r.mailed()) != 0 {
			t.Fatalf("%s: something was given", what)
		}

		return page
	}

	shownAgain("other words", r.answer(page, "many-give", "words", "Thank you, <b>all</b>."), "Thank you, &lt;b&gt;all&lt;/b&gt;.")
	shownAgain("another day", r.answer(page, "many-give", "last", "2026-12-31"), "free through 31 December 2026")

	r.joins(FeaturePlanPro, "late@example.com")
	page = shownAgain("somebody joined", r.answer(page, "many-give"), "Give Pro free to 4 people?", "late@example.com")

	// Without the email, by the switch alone.
	form := r.answer(page, "many-give")
	form.Del("send")
	page = shownAgain("no email", form, "No email goes out.", "Give Pro to 4 people")

	if to := r.give(r.answer(page, "many-give")); !strings.Contains(r.page(to), "Pro is given to 4 people.") || len(r.have()) != 4 || len(r.mailed()) != 0 {
		t.Errorf("without an email: %v, mailed %v", r.have(), r.mailed())
	}

	// Two of those ticked, one of whom left.
	r = newManyRig(t, 10)
	ids := r.joins(FeaturePlanPro, addresses(3)...)
	_, _ = r.repo.LeaveWaitlist(t.Context(), "person02@example.com")
	page = r.ask(ids[1], ids[2])

	if !strings.Contains(page, "Give Pro free to 1 person?") || !strings.Contains(page, "1 person you ticked left the waitlist since.") || strings.Contains(page, "person01@") {
		t.Error("the question is not about the one who is left")
	}

	// Nobody, a list that is not for Pro, and a press by somebody else.
	for _, form := range []url.Values{
		{"do": {"many"}, "list": {FeaturePlanPro}}, {"do": {"many"}, "list": {FeatureAlerts}, "scope": {"all"}},
	} {
		if _, err := r.press(form); err == nil {
			t.Errorf("%v was answered", form)
		}
	}

	cookie, s := r.signIn("ada@example.com")
	ex := exchange(cookie, url.Values{"csrf": {s.CSRF}, "do": {"many"}, "list": {FeaturePlanPro}, "scope": {"all"}})
	ex.Path = freeProPath

	if out, _ := r.req(r.h.AdminFreeProPost, ex, ""); strings.Contains(bodyOf(out), "person") {
		t.Error("a member reads the waitlist")
	}
}

// More people than places: those who joined first get them, and the page says
// what becomes of the others.
func TestFreeProToManyTheFirstOnTheListGetThePlaces(t *testing.T) {
	r := newManyRig(t, 3)
	r.joins(FeaturePlanPro, addresses(5)...)
	page := r.ask()

	for _, want := range []string{"Give Pro free to 3 people?", "There is no place for 2 more people: they stay on the waitlist and get no email.", "Places: 3 free now, 0 after this."} {
		if !strings.Contains(page, want) {
			t.Errorf("the question does not say %q", want)
		}
	}

	r.give(r.answer(page, "many-give"))

	if want := addresses(5)[:3]; !slices.Equal(r.have(), want) || !slices.Equal(r.mailed(), want) {
		t.Fatalf("Pro is with %v, mailed %v", r.have(), r.mailed())
	}

	page = r.ask()
	if !strings.Contains(page, "Nobody can get Pro free now") || !strings.Contains(page, "No place is left for these 2 people.") || strings.Contains(page, "many-give") {
		t.Error("with no place left the page still offers to give")
	}

	// An operator allows one more on the Free Pro page.
	if err := r.h.FreePros.repo.SetFreeProPlaces(t.Context(), 4, time.Now()); err != nil {
		t.Fatal(err)
	}

	if page = r.ask(); !strings.Contains(page, "Places: 1 free now, 0 after this.") || !strings.Contains(page, "There is no place for 1 more person: they stay") {
		t.Error("the page does not count by the number an operator set")
	}

	// A press that no page offers.
	if _, err := r.press(url.Values{"do": {"many-give"}, "list": {FeaturePlanPro}, "scope": {"all"}, "last": {"2026-12-31"}, "form": {strings.Repeat("ab", 16)}}); err != nil || len(r.have()) != 3 {
		t.Errorf("a press alone gave it to %v, %v", r.have(), err)
	}
}

// Pressed twice, at once or later, it is given once and each hears once.
func TestFreeProToManyPressedTwiceIsGivenOnce(t *testing.T) {
	r := newManyRig(t, 10)
	r.joins(FeaturePlanPro, addresses(3)...)

	form := r.answer(r.ask(), "many-give")
	first := r.give(form)
	again := r.give(form)

	if len(r.have()) != 3 || len(r.mailed()) != 3 || !strings.Contains(first, "mails=") || !strings.Contains(again, "mails=") {
		t.Errorf("Pro is with %v, mailed %v (%s, %s)", r.have(), r.mailed(), first, again)
	}

	// After a restart of the server the form is known by its emails.
	r.h.forms = onceForms{}

	if r.give(form); len(r.have()) != 3 || len(r.mailed()) != 3 {
		t.Error("a press after a restart gave it again")
	}

	// A failure gives nobody anything, and the same page can be pressed again.
	r = newManyRig(t, 10)
	r.joins(FeaturePlanPro, addresses(3)...)
	form = r.answer(r.ask(), "many-give")
	r.repo.giveFails = store.ErrFreeProChanged

	if _, err := r.press(form); err == nil || !strings.Contains(err.Error(), "Nothing was given") || len(r.mailed()) != 0 {
		t.Errorf("a failure says %v, mailed %v", err, r.mailed())
	}

	r.repo.giveFails = nil

	if r.give(form); len(r.have()) != 3 || len(r.mailed()) != 3 {
		t.Errorf("after a failure: %v, mailed %v", r.have(), r.mailed())
	}
}

// The day's emails: a part goes now, the rest on the next days, and everybody
// has Pro from the start.
func TestFreeProToManyEmailsAreSpreadOverTheDays(t *testing.T) {
	r := newManyRig(t, 10)
	left := r.budget(2)
	r.joins(FeaturePlanPro, addresses(5)...)
	page := r.ask()

	if want := "2 emails go out now, the other 3 after 5 Oct 2026, 00:00 UTC, at most 2 a day."; !strings.Contains(page, want) {
		t.Errorf("the question does not say %q: %s", want, page[strings.Index(page, `id="pace"`):][:300])
	}

	to := r.give(r.answer(page, "many-give"))

	if len(r.have()) != 5 || len(r.mailed()) != 2 {
		t.Fatalf("Pro is with %d, %d were mailed", len(r.have()), len(r.mailed()))
	}

	if p := r.page(to); !strings.Contains(p, "2 of 5 emails sent") || !strings.Contains(p, "The next go after 5 Oct 2026, 00:00 UTC, at most 2 a day") {
		t.Error("the page does not say how far the emails are")
	}

	r.run()

	if len(r.mailed()) != 2 {
		t.Error("more went out than the day has")
	}

	// One of those who wait is told from the list: their email does not go a
	// second time. Another one's free Pro ends, a third pays.
	if _, err := r.press(url.Values{"do": {"mail"}, "id": {idText(r.repo.free[2].ID)}}); err != nil {
		t.Fatal(err)
	}

	if _, err := r.press(url.Values{"do": {"end"}, "id": {idText(r.repo.free[3].ID)}}); err != nil {
		t.Fatal(err)
	}

	*left = 2
	r.clk.add(24 * time.Hour)
	r.run()
	r.run()

	if want := append(addresses(5)[:3:3], "person05@example.com"); !slices.Equal(r.mailed(), want) {
		t.Errorf("emails went to %v, want %v", r.mailed(), want)
	}

	if m := r.state("person04@example.com"); m.State != store.WrittenFailed || m.Why != store.WrittenOver {
		t.Errorf("the one that ended: %s %s", m.State, m.Why)
	}

	if m := r.state("person03@example.com"); m.State != store.WrittenSent {
		t.Errorf("the one that was told from the list: %s %s", m.State, m.Why)
	}
}

// The mail service fails in each way it can: nobody hears twice, and nobody is
// forgotten.
func TestFreeProToManyAnEmailOfSeveralIsNeitherLostNorSentTwice(t *testing.T) {
	setup := func(t *testing.T) (*manyRig, *writeMail) {
		t.Helper()

		r := newManyRig(t, 10)
		m := &writeMail{}
		r.h.Outbox.mail, r.h.Mailer = m, m
		r.joins(FeaturePlanPro, "ada@example.com", "bob@example.com")

		return r, m
	}

	to := func(sent []Message) (out []string) {
		for _, m := range sent {
			out = append(out, m.To)
		}

		return out
	}

	t.Run("no answer", func(t *testing.T) {
		r, m := setup(t)
		m.answer = func(Message) error { return context.DeadlineExceeded }
		r.give(r.answer(r.ask(), "many-give"))

		// It may have arrived: the button in the list stays away.
		if ada := r.repo.free[0]; ada.MailUntil != ada.EndsAt {
			t.Fatal("an email that may have arrived is offered again")
		}

		m.answer = nil
		r.clk.add(writeBackoff)
		r.run()

		if want := []string{"ada@example.com", "bob@example.com"}; !slices.Equal(to(m.sent), want) {
			t.Fatalf("sent to %v", to(m.sent))
		}

		if m.asked[0].Key == "" || m.asked[0].Key != m.asked[1].Key || m.asked[0].Text != m.asked[1].Text {
			t.Error("the second try is not the first one's email under its key")
		}

		if r.repo.launch.rows[0].NotifiedAt.IsZero() {
			t.Error("the waitlist still owes her a word")
		}
	})

	t.Run("no answer, and another text by then", func(t *testing.T) {
		r, m := setup(t)
		m.answer = func(Message) error { return context.DeadlineExceeded }
		r.give(r.answer(r.ask(), "many-give"))

		// Ada read it, signed in, and is known by her name now.
		_, s := r.signIn("ada@example.com")
		u := r.repo.users[s.UserID]
		u.Name = "Ada Lovelace"
		r.repo.users[s.UserID] = u
		first := m.asked[0]

		m.asked, m.answer = nil, nil
		r.clk.add(writeBackoff)
		r.run()

		i := slices.IndexFunc(m.asked, func(x Message) bool { return x.To == "ada@example.com" && strings.HasPrefix(x.Text, "Hi Ada") })
		if i < 0 || m.asked[i].Key != first.Key || m.asked[i].Text == first.Text {
			t.Fatalf("asked again with %+v after %q", m.asked, first.Key)
		}
	})

	t.Run("cut short at the second try", func(t *testing.T) {
		r, m := setup(t)
		m.answer = func(Message) error { return context.DeadlineExceeded }
		r.give(r.answer(r.ask(), "many-give"))
		r.clk.add(writeBackoff)

		// It was taken once more, and the server stopped before the claim moved.
		for _, x := range r.repo.written.mails {
			if !x.Unsure.IsZero() {
				x.Taken = r.clk.now()
			}
		}

		m.answer = nil
		r.run()

		if want := []string{"ada@example.com", "bob@example.com"}; !slices.Equal(to(m.sent), want) {
			t.Fatalf("sent to %v", to(m.sent))
		}
	})

	t.Run("ended, and given again without an email", func(t *testing.T) {
		r, m := setup(t)
		r.budget(0)
		r.give(r.answer(r.ask(), "many-give"))

		if len(m.asked) != 0 {
			t.Fatal("an email went out with none left")
		}

		r.clk.add(time.Hour)

		for _, f := range r.repo.free {
			f.EndedAt = r.clk.now()
		}

		if _, err := r.h.FreePros.Give(t.Context(), "ada@example.com", "", "", r.clk.now().AddDate(0, 1, 0)); err != nil {
			t.Fatal(err)
		}

		r.budget(10)
		r.clk.add(24 * time.Hour)
		r.run()

		if len(m.asked) != 0 {
			t.Fatalf("asked for %+v", m.asked)
		}
	})

	t.Run("turned away", func(t *testing.T) {
		r, m := setup(t)
		m.answer = func(msg Message) error {
			if msg.To == "ada@example.com" {
				return refusal(422, "validation_error")
			}

			return nil
		}
		r.give(r.answer(r.ask(), "many-give"))

		if want := []string{"bob@example.com"}; !slices.Equal(to(m.sent), want) {
			t.Fatalf("one address that is refused stops the other: %v", to(m.sent))
		}

		// It surely did not arrive, so it can go from the list, and then not
		// again from here.
		m.answer = nil
		r.clk.add(time.Minute)

		if _, err := r.press(url.Values{"do": {"mail"}, "id": {idText(r.repo.free[0].ID)}}); err != nil {
			t.Fatal(err)
		}

		if n, err := r.repo.SendWrittenAgain(t.Context(), r.state("ada@example.com").Message, 0, r.clk.now()); err != nil || n != 1 {
			t.Fatalf("again: %d, %v", n, err)
		}

		r.run()

		if want := []string{"bob@example.com", "ada@example.com"}; !slices.Equal(to(m.sent), want) {
			t.Errorf("sent to %v", to(m.sent))
		}
	})

	t.Run("the server stopped", func(t *testing.T) {
		r, m := setup(t)
		m.answer = func(Message) error { return refusal(429, "rate_limit_exceeded") }
		r.give(r.answer(r.ask(), "many-give"))

		if len(m.sent) != 0 || !r.repo.free[0].MailedAt.IsZero() {
			t.Fatal("an email that was turned away counts as sent")
		}

		m.answer = nil
		r.clk.add(2 * time.Minute)
		r.run()

		if len(m.sent) != 2 {
			t.Errorf("sent to %v after the mail service was asked again", to(m.sent))
		}
	})
}

// Each one stands in the audit log as a single one does, with no address.
func TestFreeProToManyEachGiftIsInTheAuditLog(t *testing.T) {
	r := newManyRig(t, 10)
	r.h.FreePros.audit = r.h.d.Audit
	r.joins(FeaturePlanPro, "ada@example.com", "bob@example.com")
	r.give(r.answer(r.ask(), "many-give"))

	var said []string

	for _, row := range r.audit.rows {
		if row.Action != ActSignin {
			said = append(said, describe(row))
		}
	}

	want := `Gave Pro for free to “a***@example.com”.|Gave Pro for free to “b***@example.com”.|Emailed “a***@example.com” about their free Pro.|Emailed “b***@example.com” about their free Pro.`
	if got := strings.Join(said, "|"); got != want {
		t.Errorf("the log says\n%s\nwant\n%s", got, want)
	}
}

// Who gives it is in every email, also in one that goes out days later.
func TestFreeProToManyTheEmailSaysWhoGivesIt(t *testing.T) {
	for _, c := range [][3]string{
		{"Thank you.\n\nSee you.", "Ada Lovelace", "Ada Lovelace"}, {"", "Ada Lovelace", "Ada Lovelace"}, {"Hello", "", ""}, {"", "", ""},
	} {
		if got := giftFrom(giftBody(c[0], c[1])); got != c[2] {
			t.Errorf("%q by %q: from %q", c[0], c[1], got)
		}
	}
}
