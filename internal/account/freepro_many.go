package account

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Pro given for free to several people of a waitlist with one press. They are
// ticked on /admin/waitlist, and one page asks: who gets it and who doesn't,
// until when, and the email whole. The press after that gives it to all of
// them at once or to nobody, and stores an email for each. The emails go out
// with what operators write (Outbox), a part of the day's at a time, each once
// for a last day however often it is tried.

// giveMany is that question as it was typed.
type giveMany struct {
	List string
	// All is everybody on the list, else IDs are the rows that were ticked.
	All bool
	IDs []uint64

	Last, Note, Words string
	Send              bool

	// Token names one question: however often it is answered, it is given once.
	Token string
	// Seen names what the page showed: who gets it, until when and the email.
	Seen string
}

// passedBy is somebody who was ticked and gets nothing, with the reason.
type passedBy struct {
	Email, Why string
}

// giveManyView is the question with what stands around it.
type giveManyView struct {
	giveMany
	Name string // of the list
	// People get it, those who joined the list first at the top.
	People  []string
	Skipped []passedBy
	// Wait is how many get none because the places are used up, and Left how
	// many of those ticked are not on the list any more.
	Wait, Left int
	// Open is how many places are free now, and Rest how many are then.
	Open, Rest int
	Day        string
	// Mail is the email of the first of them. NoMail is why none can be sent.
	Mail   *Message
	NoMail string
	mailPace
	// Changed: the page is not what the operator pressed on.
	Changed bool
}

var (
	errNobodyTicked = httpx.BadRequest("Nobody is ticked. Go back to the waitlist and tick at least one person.")
	errNobodyGets   = httpx.Error{Code: http.StatusConflict, Message: "Nothing was given: the list or the places changed just now. Look at it again."}
)

// readGiveMany reads the form. A question that was only just opened has the
// usual last day, and writes to them where this server can.
func (h *Handlers) readGiveMany(form map[string][]string, fresh bool) giveMany {
	get := func(k string) string {
		if v := form[k]; len(v) > 0 {
			return v[0]
		}

		return ""
	}

	in := giveMany{
		List: get("list"), All: get("scope") == "all", Last: get("last"), Note: get("note"), Words: get("words"),
		Send: get("send") != "", Token: get("form"), Seen: get("seen"),
	}

	for _, raw := range form["id"] {
		if id, err := strconv.ParseUint(raw, 10, 64); err == nil && id != 0 && !slices.Contains(in.IDs, id) {
			in.IDs = append(in.IDs, id)
		}
	}

	if fresh {
		in.Last, in.Note = h.d.Now().UTC().AddDate(0, freeProMonths, 0).Format(time.DateOnly), "On the waitlist"
		in.Send = h.giftProblem() == ""
	}

	if raw, err := hex.DecodeString(in.Token); err != nil || len(raw) != 16 {
		in.Token, in.Seen = httpx.Token(16), ""
	}

	return in
}

// giftProblem is why these emails can't be sent from here, or "".
func (h *Handlers) giftProblem() string { return h.Outbox.Problem(true) }

// giveManyView resolves who gets it and composes the first email. With an
// error it still says what it can, for the page that shows both.
func (h *Handlers) giveManyView(ctx context.Context, from string, in giveMany) (*giveManyView, error) {
	v := &giveManyView{giveMany: in, NoMail: h.giftProblem()}

	if in.List != FeaturePlanPro {
		return nil, httpx.NotFound("There is no such waitlist to give Pro from.")
	}

	if v.Send = in.Send && v.NoMail == ""; !in.All && len(in.IDs) == 0 {
		return nil, errNobodyTicked
	}

	feature, _ := FeatureOf(in.List)
	v.Name = feature.Name

	open, err := h.FreePros.repo.FreeProOpen(ctx)
	if err != nil {
		return nil, err
	}

	places, err := h.FreePros.places(ctx)
	if err != nil {
		return nil, err
	}

	v.Open = max(places-len(open), 0)

	ids := in.IDs
	if in.All {
		ids = nil
	}

	list, err := h.FreePros.repo.FreeProHopes(ctx, in.List, ids, payingStatuses)
	if err != nil {
		return nil, err
	}

	if !in.All {
		v.Left = max(len(in.IDs)-len(list), 0)
	}

	for _, p := range list {
		switch {
		case p.Has:
			v.Skipped = append(v.Skipped, passedBy{p.Email, "has Pro for free already"})
		case p.Pays:
			v.Skipped = append(v.Skipped, passedBy{p.Email, "pays for Pro"})
		case len(v.People) == v.Open:
			v.Wait++
		default:
			v.People = append(v.People, p.Email)
		}
	}

	v.Rest = v.Open - len(v.People)

	ends, err := h.FreePros.lastDay(in.Last)
	if err != nil {
		return v, err
	}

	v.Day = longDay(throughDay(ends))

	if v.Note, err = freeProNote(in.Note); err != nil {
		v.Note = in.Note

		return v, err
	}

	if v.Words, err = freeProWords(in.Words); err != nil {
		return v, err
	}

	if v.Send && len(v.People) > 0 {
		m := h.freeProMessage(ctx, from, store.FreePro{Email: v.People[0], EndsAt: ends, Words: v.Words})
		v.Mail, v.mailPace = &m, h.Outbox.pace(ctx, len(v.People), true)
	}

	return v, nil
}

// shows names what the page says will happen. Who presses the button has seen
// just that, or is shown it first.
func (v *giveManyView) shows(from string) string {
	send := ""
	if v.Send {
		send = from + "\x00" + v.Words
	}

	sum := sha256.Sum256([]byte(strings.Join(v.People, "\n") + "\x00" + v.Day + "\x00" + strconv.FormatBool(v.Send) + "\x00" + send))

	return hex.EncodeToString(sum[:16])
}

// giveToMany is the question about several people, and with do=many-give the
// answer to it.
func (h *Handlers) giveToMany(ctx *gofr.Context, s *Session, do string, form map[string][]string) (any, error) {
	in, from := h.readGiveMany(form, do == "many"), fullName(s.Name)

	// A second press on the same question finds what the first one did.
	if do == "many-give" {
		if id, ok, err := h.Outbox.repo.WrittenAs(ctx, in.Token); err != nil {
			return h.freeProPage(ctx, s, map[string]any{}, err)
		} else if ok {
			return redirect(givenPath(0, id))
		}
	}

	v, err := h.giveManyView(ctx, from, in)
	if v == nil {
		return h.freeProPage(ctx, s, map[string]any{}, err)
	}

	again := func(err error) (any, error) {
		v.Seen = v.shows(from)

		return h.freeProPage(ctx, s, map[string]any{"Many": v}, err)
	}

	if err != nil || do != "many-give" || len(v.People) == 0 {
		return again(err)
	}

	if v.Seen != v.shows(from) {
		v.Changed = true

		return again(nil)
	}

	if !h.forms.take(s.UserID, in.Token, h.d.Now()) {
		return redirect(givenPath(0, 0))
	}

	given, letter, err := h.giveAll(ctx, s, v, from)
	if err != nil {
		h.forms.give(s.UserID, in.Token)

		// Who gets it now is another page than the one that was pressed on.
		if fresh, ferr := h.giveManyView(ctx, from, in); ferr == nil {
			v = fresh
		}

		return again(err)
	}

	return redirect(givenPath(len(given), letter))
}

// giveAll gives it to everybody on the page at once, and starts what can start
// and be sent now. The rest is the minute's work.
func (h *Handlers) giveAll(ctx *gofr.Context, s *Session, v *giveManyView, from string) ([]store.FreePro, uint64, error) {
	ends, err := h.FreePros.lastDay(v.Last)
	if err != nil {
		return nil, 0, err
	}

	g := store.FreeProGift{Emails: v.People, Note: v.Note, Words: v.Words, Ends: ends}
	if v.Mail != nil {
		g.Letter = store.Written{Form: v.Token, Feature: store.WrittenGift, Subject: v.Mail.Subject, Body: giftBody(v.Words, from)}
	}

	places, err := h.FreePros.places(ctx)
	if err != nil {
		return nil, 0, err
	}

	given, letter, err := h.FreePros.repo.GiveFreePros(ctx, g, h.d.Now(), places)
	if errors.Is(err, store.ErrFreeProChanged) {
		err = errNobodyGets
	}

	if err != nil {
		h.audit(ctx, s, ActFreeProGiven, targetFreePro, 0, "", err)

		return nil, 0, err
	}

	entries := make([]Entry, len(given))
	for i, f := range given {
		entries[i] = Entry{TeamID: s.TeamID, Actor: s.UserID, Action: ActFreeProGiven, TargetType: targetFreePro, TargetID: idText(f.ID), Detail: Detail{Name: MaskEmail(f.Email)}}
	}

	h.d.Audit.RecordAll(ctx, entries)

	if err := h.FreePros.start(ctx, ""); err != nil {
		h.d.Logger.Errorf("free pro: starting %d of them: %v", len(given), err)
	}

	if letter != 0 {
		h.writeNow(ctx, letter)
	}

	return given, letter, nil
}

// givenPath is where a press leads. The address carries numbers, never text.
func givenPath(n int, letter uint64) string {
	to := freeProPath + "?done=many"
	if n > 0 {
		to += "&n=" + strconv.Itoa(n)
	}

	if letter != 0 {
		to += "&mails=" + idText(letter)
	}

	return to
}

// giftMails is how the emails of one press stand, for the page.
type giftMails struct {
	ID                         uint64
	People, Sent, Wait, Failed int
	// After is when the next can go, where none goes now, and ADay how many
	// go in a day at most.
	After string
	ADay  int
}

// giftMails reads the emails that still wait or failed, newest press first, and
// that of letter whatever became of it.
func (h *Handlers) giftMails(ctx context.Context, letter uint64) ([]giftMails, error) {
	list, _, err := h.Outbox.repo.WrittenList(ctx, 0, writeList)
	if err != nil {
		return nil, err
	}

	var out []giftMails

	for _, w := range list {
		if w.Feature != store.WrittenGift || w.Wait == 0 && w.ID != letter {
			continue
		}

		m := giftMails{ID: w.ID, People: w.People, Sent: w.Sent, Wait: w.Wait, Failed: w.Failed}

		if until := h.Outbox.resumes(ctx, true); w.Wait > 0 && !until.IsZero() {
			m.After = until.UTC().Format(writeStamp)
		}

		if h.Outbox.ADay != nil {
			m.ADay = max(h.Outbox.ADay(ctx), 0)
		}

		out = append(out, m)
	}

	return out, nil
}

// ---- the emails ----

// giftBody is what is kept of the text: the operator's words, and under them
// who gives it.
func giftBody(words, from string) string {
	if from == "" {
		from = "OpenSI Health"
	}

	return strings.TrimSpace(words + "\n\n" + from)
}

// giftFrom reads who gives it from the end of a text.
func giftFrom(body string) string {
	if i := strings.LastIndex(body, "\n"); i >= 0 {
		body = body[i+1:]
	}

	return fullName(strings.TrimSuffix(body, "OpenSI Health"))
}

// sendGift sends the email about one free Pro of several. The claim on it is
// the one that the button in the list takes too, so whichever comes first is
// the only one. A claim that may have gone out is kept: only this email, under
// the same key, is tried again.
func (h *Handlers) sendGift(ctx context.Context, m store.WrittenMail) (outcome, error) {
	o, now := h.Outbox, h.d.Now()

	if !m.Unsure.IsZero() && now.Sub(m.Unsure) >= store.WrittenKnown {
		return passedOver, o.repo.WrittenFails(ctx, m.ID, store.WrittenUnsure, false)
	}

	f, ok, err := h.openGift(ctx, m)
	if err != nil {
		return passedOver, err
	}

	if !ok {
		return passedOver, o.repo.WrittenFails(ctx, m.ID, store.WrittenOver, false)
	}

	if pays, err := h.FreePros.pays(ctx, m.Email); err != nil {
		return passedOver, err
	} else if pays {
		return passedOver, o.repo.WrittenFails(ctx, m.ID, store.WrittenPays, false)
	}

	told := f.MailUntil.Equal(f.EndsAt)
	// The claim is ours where the last try left it. While a try has no answer it
	// is never given back, so one from any time since the first of those is ours
	// too: a try that was cut short may not have moved it.
	ours := told && (f.MailedAt.Equal(m.Taken) || !m.Unsure.IsZero() && !f.MailedAt.Before(m.Unsure) && !f.MailedAt.After(m.Taken))

	giveBack := func() {}

	if o.ToList != nil && (!told || ours) {
		if giveBack, ok = o.ToList(ctx); !ok {
			return noneLeft, nil
		}
	}

	won, err := o.repo.TakeWritten(ctx, m.ID, now)
	if err != nil || !won {
		giveBack()

		return passedOver, err
	}

	// From here on what happened is recorded, whatever becomes of the request.
	ctx = context.WithoutCancel(ctx)

	switch {
	case told && !ours:
		// It went out from the list since.
		return passedOver, o.went(ctx, m)
	case ours:
		won, err = h.FreePros.repo.KeepFreeProMail(ctx, f.ID, f.MailedAt, now)
		f.MailedAt, f.MailUntil = time.Time{}, time.Time{}
	default:
		won, err = h.FreePros.repo.ClaimFreeProMail(ctx, f.ID, f.EndsAt, now)
	}

	if err != nil || !won {
		giveBack()

		return passedOver, errors.Join(err, o.repo.WrittenWaits(ctx, m.ID, m.Tries, now.Add(time.Minute), false))
	}

	sctx, cancel := context.WithTimeout(ctx, writeTimeout)
	msg := h.freeProMessage(ctx, giftFrom(m.Body), f)
	// The text may be another at a later try: somebody who read the email signs
	// in and has a name then. The key is not, so it can't arrive twice.
	msg.Key = writtenKey(m)
	sendErr := o.mail.Send(sctx, msg)

	cancel()

	if surelyNot(sendErr) && m.Unsure.IsZero() {
		if err := h.FreePros.repo.ReleaseFreeProMail(ctx, f, now); err != nil {
			h.d.Logger.Errorf("free pro %d: its email could not be given back: %v", f.ID, err)
		}
	}

	did, err := o.settle(ctx, m, sendErr, giveBack)
	if did != wentOut {
		return did, err
	}

	h.d.Audit.Record(ctx, Entry{Action: ActFreeProMailed, TargetType: targetFreePro, TargetID: idText(f.ID), Detail: Detail{Name: MaskEmail(f.Email)}})

	return did, errors.Join(err, h.FreePros.repo.SettleWaitlist(ctx, f.Email, FeaturePlanPro, h.d.Now()))
}

// openGift is the free Pro an email is about, while it lasts. One that was
// given to the same address since is another: it has an email of its own, or
// was given without.
func (h *Handlers) openGift(ctx context.Context, m store.WrittenMail) (store.FreePro, bool, error) {
	open, err := h.FreePros.repo.FreeProOpen(ctx)
	if err != nil {
		return store.FreePro{}, false, err
	}

	for _, f := range open {
		if f.Email == m.Email && f.CreatedAt.Equal(m.Made) && f.EndsAt.After(h.d.Now()) {
			return f, true, nil
		}
	}

	return store.FreePro{}, false, nil
}

// doneMany says what a press on the question did.
func doneMany(n int) string {
	switch {
	case n <= 0:
		return "Pro is given to them."
	case n == 1:
		return "Pro is given to 1 person."
	}

	return fmt.Sprintf("Pro is given to %s people.", grouped(n))
}
