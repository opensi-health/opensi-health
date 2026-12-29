package account

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// /admin/free-pro: who has Pro for free, and giving, changing and ending it.
// Nothing is given and no email leaves without a press on a page that shows
// what will happen, the email whole. An address is never in the page's own
// address: a row is named by its number.

const (
	freeProPath     = "/admin/free-pro"
	pageFreePro     = "app_free_pro"
	freeProMailDays = 7 // the days of alert emails that the page counts
)

// freeProDone is what the page says after a change. The address carries the
// key, never text.
var freeProDone = map[string]string{
	"given":   "Pro is given. No email was sent.",
	"mailed":  "Pro is given, and the email is on its way.",
	"unsent":  "Pro is given, but the email could not be sent. Press “Email” in the list to try again.",
	"used":    "Pro is given, but today’s emails are used up, so none was sent. Press “Email” in the list tomorrow.",
	"changed": "Saved.",
	"ended":   "Ended. The account is on the Free plan, unless it pays.",
	"sent":    "The email is on its way.",
	"places":  "Saved. The new number counts from now on.",
}

var errFreeProNoMail = httpx.TooMany("Today’s emails are used up. Nothing was sent. Please try again tomorrow.")

// freeProRow is one of them as the operators see it.
type freeProRow struct {
	ID                   uint64
	Email, Note, Words   string
	Given, Since, Last   string
	LastValue            string // the last day as a date field takes it
	Ended                string
	Mailed               string
	Waits, Early, Unused bool
	// CanMail: an email can go out, and none named this last day yet.
	CanMail bool
}

func (h *Handlers) freeProRow(f store.FreePro) freeProRow {
	r := freeProRow{
		ID: f.ID, Email: f.Email, Note: f.Note, Words: f.Words, Given: shortDay(f.CreatedAt), Last: shortDay(throughDay(f.EndsAt)),
		LastValue: throughDay(f.EndsAt).Format(time.DateOnly), Waits: f.StartedAt.IsZero(),
		CanMail: h.caps.Mail && f.EndedAt.IsZero() && !f.MailUntil.Equal(f.EndsAt),
	}

	if !r.Waits {
		r.Since = shortDay(f.StartedAt)
	}

	if !f.MailedAt.IsZero() {
		r.Mailed = shortDay(f.MailedAt)
	}

	if !f.EndedAt.IsZero() {
		r.Ended, r.Early, r.Unused = shortDay(f.EndedAt), f.EndedBy == store.FreeProByAdmin, r.Waits
	}

	return r
}

// freeProForm is the form as it was typed.
type freeProForm struct {
	Email, Last, Note string
	// Words go into the email. Send says that one goes out.
	Words string
	Send  bool
}

// freeProSpan is a length that the form offers, with the last day it leads to.
type freeProSpan struct {
	Name, Last string
}

// freeProReview is what the operator is asked before Pro is given.
type freeProReview struct {
	freeProForm
	Day  string
	Mail *Message
}

// freeProMessage is the email about a free Pro, the same for the page that
// shows it and for the sending. from is the operator who gives it, or "".
func (h *Handlers) freeProMessage(ctx context.Context, from string, f store.FreePro) Message {
	l := freeProLetter{
		Asked: h.Waitlist.OnList(ctx, f.Email, FeaturePlanPro)[FeaturePlanPro],
		From:  from, Reply: h.Outbox.contact, First: h.firstWithPro(), SignIn: h.d.BaseURL + signinPath,
	}

	// Without a name the email starts with its first line.
	if u, ok, err := h.d.Store.UserByEmail(ctx, f.Email); err == nil && ok {
		l.Name = firstName(u.Name)
	}

	return freeProMail(f, l)
}

// AdminFreePro is GET /admin/free-pro. do=give opens the form, filled in from
// a row of the waitlist with waitlist=ID; do=change, do=mail and do=end ask
// about the one that id names. Opening a page changes nothing.
func (h *Handlers) AdminFreePro(ctx *gofr.Context) (any, error) {
	s, out, err := h.signedIn(ctx)
	if s == nil {
		return out, err
	}

	if !h.IsAdmin(s) {
		return h.notHere(ctx)
	}

	q := httpx.From(ctx).Query
	data := map[string]any{"Done": freeProDone[q.Get("done")]}

	if q.Get("done") == "many" {
		n, _ := strconv.Atoi(q.Get("n"))
		data["Done"] = doneMany(min(n, freeProPlacesMax))
		data["Letter"], _ = strconv.ParseUint(q.Get("mails"), 10, 64)
	}

	switch do := q.Get("do"); do {
	case "":
	case "give":
		form := freeProForm{Last: h.d.Now().UTC().AddDate(0, freeProMonths, 0).Format(time.DateOnly), Send: h.caps.Mail}

		if id, _ := strconv.ParseUint(q.Get("waitlist"), 10, 64); id > 0 {
			// The row itself is the newest one below the number after it.
			rows, _, err := h.d.Store.WaitlistList(ctx, "", id+1, 1)
			if err != nil {
				return h.freeProPage(ctx, s, data, err)
			}

			if len(rows) == 1 && rows[0].ID == id {
				form.Email, form.Note = rows[0].Email, "On the waitlist"
			}
		}

		data["Form"] = &form
	case "change", "mail", "end":
		f, err := h.openFreePro(ctx, q.Get("id"))
		if err != nil {
			return h.freeProPage(ctx, s, data, err)
		}

		h.askFreePro(ctx, s, data, do, f)
	default:
		return h.notHere(ctx)
	}

	return h.freeProPage(ctx, s, data, nil)
}

// askFreePro puts the question about one of them on the page.
func (h *Handlers) askFreePro(ctx context.Context, s *Session, data map[string]any, do string, f store.FreePro) {
	row := h.freeProRow(f)

	switch do {
	case "change":
		// Words that went out already are not said a second time.
		if !f.MailedAt.IsZero() {
			row.Words = ""
		}

		data["Change"] = &row
	case "end":
		data["End"] = &row
	case "mail":
		if row.CanMail {
			m := h.freeProMessage(ctx, fullName(s.Name), f)
			data["Email"], data["EmailTo"] = &m, &row
		}
	}
}

// openFreePro reads the one an ID names, while it is not over.
func (h *Handlers) openFreePro(ctx context.Context, raw string) (store.FreePro, error) {
	id, _ := strconv.ParseUint(raw, 10, 64)
	if id == 0 {
		return store.FreePro{}, errFreeProGone
	}

	f, ok, err := h.FreePros.repo.FreeProByID(ctx, id)
	if err != nil {
		return f, err
	}

	if !ok || !f.EndedAt.IsZero() || !f.EndsAt.After(h.d.Now()) {
		return f, errFreeProGone
	}

	return f, nil
}

func (h *Handlers) freeProPage(ctx *gofr.Context, s *Session, data map[string]any, failure error) (any, error) {
	today := h.d.Now().UTC()

	data["Title"], data["Limit"], data["From"], data["CanMail"] = "Free Pro", h.FreePros.limit, h.d.EmailFrom, h.caps.Mail
	data["Min"], data["Max"] = today.Format(time.DateOnly), today.AddDate(0, 0, freeProMaxDays).Format(time.DateOnly)
	data["WordsMax"] = freeProWordMax
	data["NoteMax"], data["MailDays"], data["MailDay"], data["PlacesMax"] = freeProNoteMax, freeProMailDays, SiteMails, freeProPlacesMax
	// Until they are read. What can’t be read takes no form away.
	data["Rows"], data["Room"] = []freeProRow{}, true

	data["Spans"] = []freeProSpan{
		{"1 month", today.AddDate(0, 1, 0).Format(time.DateOnly)},
		{strconv.Itoa(freeProMonths) + " months", today.AddDate(0, freeProMonths, 0).Format(time.DateOnly)},
		{"6 months", today.AddDate(0, 6, 0).Format(time.DateOnly)},
		{"1 year", today.AddDate(1, 0, 0).Format(time.DateOnly)},
	}

	places, err := h.FreePros.places(ctx)
	if err != nil {
		return h.page(ctx, pageFreePro, s, data, err)
	}

	data["Limit"] = places

	open, err := h.FreePros.repo.FreeProOpen(ctx)
	if err != nil {
		return h.page(ctx, pageFreePro, s, data, err)
	}

	ended, err := h.FreePros.repo.FreeProEnded(ctx, freeProList)
	if err != nil {
		return h.page(ctx, pageFreePro, s, data, err)
	}

	mails, err := h.FreePros.repo.FreeProEmails(ctx, today.AddDate(0, 0, -freeProMailDays))
	if err != nil {
		return h.page(ctx, pageFreePro, s, data, err)
	}

	letter, _ := data["Letter"].(uint64)

	if data["Mailing"], err = h.giftMails(ctx, letter); err != nil {
		return h.page(ctx, pageFreePro, s, data, err)
	}

	var rows, over []freeProRow

	waits := 0

	for _, f := range open {
		r := h.freeProRow(f)
		rows = append(rows, r)

		if r.Waits {
			waits++
		}
	}

	for _, f := range ended {
		over = append(over, h.freeProRow(f))
	}

	data["Rows"], data["Over"], data["Waits"], data["Mails"] = rows, over, waits, mails
	data["Room"] = len(rows) < places

	if len(rows) >= places {
		data["Full"] = freeProFull(len(rows), places)
	}

	return h.page(ctx, pageFreePro, s, data, failure)
}

// AdminFreeProPost is POST /admin/free-pro, the operators' presses.
func (h *Handlers) AdminFreeProPost(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	if !h.IsAdmin(s) {
		return h.notHere(ctx)
	}

	form := httpx.From(ctx).Form

	switch form.Get("do") {
	case "edit", "review", "give", "give-mail":
		return h.giveFreePro(ctx, s, form.Get("do"), freeProForm{
			Email: form.Get("email"), Last: form.Get("last"), Note: form.Get("note"), Words: form.Get("words"), Send: form.Get("send") != "",
		})
	case "many", "many-look", "many-give":
		return h.giveToMany(ctx, s, form.Get("do"), form)
	case "change":
		return h.changeFreePro(ctx, s, form.Get("id"), form.Get("last"), form.Get("note"), form.Get("words"))
	case "end":
		return h.endFreePro(ctx, s, form.Get("id"))
	case "places":
		return h.freeProPlaces(ctx, s, form.Get("places"))
	case "mail":
		f, err := h.openFreePro(ctx, form.Get("id"))
		if err == nil {
			err = h.mailFreePro(ctx, s, f.ID)
		}

		if err != nil {
			return h.freeProPage(ctx, s, map[string]any{}, err)
		}

		return redirect(freeProPath + "?done=sent")
	}

	return h.freeProPage(ctx, s, map[string]any{}, httpx.BadRequest("That is not something this page can do."))
}

// freeProPlaces sets how many can have Pro for free at a time.
func (h *Handlers) freeProPlaces(ctx *gofr.Context, s *Session, raw string) (any, error) {
	was, to, err := h.FreePros.setPlaces(ctx, raw)
	if err == nil && was == to {
		return redirect(freeProPath + "?done=places")
	}

	h.audit(ctx, s, ActFreeProPlaces, targetFreePro, 0, fmt.Sprintf("%d to %d", was, to), err)

	var bad httpx.Error

	switch {
	case errors.As(err, &bad):
		return h.freeProPage(ctx, s, map[string]any{"PlacesTyped": strings.TrimSpace(raw), "PlacesErr": bad.Message}, nil)
	case err != nil:
		return h.freeProPage(ctx, s, map[string]any{}, err)
	}

	return redirect(freeProPath + "?done=places")
}

// giveFreePro is the form and the question after it. Only do=give and
// do=give-mail store anything, and they check everything again.
func (h *Handlers) giveFreePro(ctx *gofr.Context, s *Session, do string, in freeProForm) (any, error) {
	in.Email = strings.TrimSpace(in.Email)

	again := func(err error) (any, error) {
		return h.freeProPage(ctx, s, map[string]any{"Form": &in}, err)
	}

	if do == "edit" {
		return again(nil)
	}

	email, ok := NormalizeEmail(in.Email)
	if !ok {
		return again(errFreeProEmail)
	}

	ends, err := h.FreePros.lastDay(in.Last)
	if err != nil {
		return again(err)
	}

	note, err := freeProNote(in.Note)
	if err != nil {
		return again(err)
	}

	words, err := freeProWords(in.Words)
	if err != nil {
		return again(err)
	}

	in.Email, in.Note, in.Words = email, note, words

	if do == "review" {
		if err := h.FreePros.check(ctx, email); err != nil {
			return again(err)
		}

		r := freeProReview{freeProForm: in, Day: longDay(throughDay(ends))}

		if h.caps.Mail && in.Send {
			m := h.freeProMessage(ctx, fullName(s.Name), store.FreePro{Email: email, EndsAt: ends, Words: words})
			r.Mail = &m
		}

		return h.freeProPage(ctx, s, map[string]any{"Review": &r}, nil)
	}

	id, err := h.FreePros.Give(ctx, email, note, words, ends)
	h.audit(ctx, s, ActFreeProGiven, targetFreePro, id, MaskEmail(email), err)

	if err != nil {
		return again(err)
	}

	done := "given"

	if do == "give-mail" {
		done = "mailed"

		if err := h.mailFreePro(ctx, s, id); err != nil {
			h.d.Logger.Errorf("free pro %d: its email: %v", id, err)

			done = "unsent"
			if errors.Is(err, errFreeProNoMail) {
				done = "used"
			}
		}
	}

	return redirect(freeProPath + "?done=" + done)
}

func (h *Handlers) changeFreePro(ctx *gofr.Context, s *Session, rawID, last, rawNote, rawWords string) (any, error) {
	f, err := h.openFreePro(ctx, rawID)
	if err != nil {
		return h.freeProPage(ctx, s, map[string]any{}, err)
	}

	// What was typed stays in the form next to the reason.
	again := func(err error) (any, error) {
		row := h.freeProRow(f)
		row.LastValue, row.Note, row.Words = last, rawNote, rawWords

		return h.freeProPage(ctx, s, map[string]any{"Change": &row}, err)
	}

	ends, err := h.FreePros.lastDay(last)
	if err != nil {
		return again(err)
	}

	note, err := freeProNote(rawNote)
	if err != nil {
		return again(err)
	}

	words, err := freeProWords(rawWords)
	if err != nil {
		return again(err)
	}

	ok, err := h.FreePros.repo.ChangeFreePro(ctx, f.ID, note, words, ends, h.d.Now())
	if err == nil && !ok {
		err = errFreeProGone
	}

	h.audit(ctx, s, ActFreeProMoved, targetFreePro, f.ID, MaskEmail(f.Email), err)

	if err != nil {
		return h.freeProPage(ctx, s, map[string]any{}, err)
	}

	return redirect(freeProPath + "?done=changed")
}

func (h *Handlers) endFreePro(ctx *gofr.Context, s *Session, rawID string) (any, error) {
	f, err := h.openFreePro(ctx, rawID)
	if err != nil {
		return h.freeProPage(ctx, s, map[string]any{}, err)
	}

	_, err = h.FreePros.end(ctx, f.ID, store.FreeProByAdmin)
	h.audit(ctx, s, ActFreeProEnded, targetFreePro, f.ID, MaskEmail(f.Email), err)

	if err != nil {
		return h.freeProPage(ctx, s, map[string]any{}, err)
	}

	return redirect(freeProPath + "?done=ended")
}

// mailFreePro sends the email about one of them, once for each last day. The
// claim comes first, so two presses send one email; a send that fails gives
// the claim back.
func (h *Handlers) mailFreePro(ctx *gofr.Context, s *Session, id uint64) error {
	if !h.caps.Mail {
		return httpx.BadRequest("This server cannot send email.")
	}

	f, ok, err := h.FreePros.repo.FreeProByID(ctx, id)
	if err != nil {
		return err
	}

	if !ok {
		return errFreeProGone
	}

	// The email says that no card is on the account and that Free comes next.
	if pays, err := h.FreePros.pays(ctx, f.Email); err != nil {
		return err
	} else if pays {
		return httpx.Error{Code: http.StatusConflict, Message: "This account pays for Pro now, so the email would not be true for it. No email went out."}
	}

	// It is one of the day's emails, given back when it does not go out.
	giveBack, ok := take(ctx, h.Auth.takeMail)
	if !ok {
		return errFreeProNoMail
	}

	sent := false

	defer func() {
		if !sent {
			giveBack()
		}
	}()

	// The claim holds only while the last day is still the one just read, so
	// no email names a day that was moved in between.
	claimed := h.d.Now()
	won, err := h.FreePros.repo.ClaimFreeProMail(ctx, id, f.EndsAt, claimed)
	if err != nil {
		return err
	}

	if !won {
		if now, ok, err := h.FreePros.repo.FreeProByID(ctx, id); err == nil && ok && !now.EndsAt.Equal(f.EndsAt) {
			return httpx.Error{Code: http.StatusConflict, Message: "The last day was changed just now. No email went out. Look at it again before you send."}
		}

		return httpx.Error{Code: http.StatusConflict, Message: "The email about this last day was sent already."}
	}

	err = h.Mailer.Send(ctx, h.freeProMessage(ctx, fullName(s.Name), f))
	h.audit(ctx, s, ActFreeProMailed, targetFreePro, id, MaskEmail(f.Email), err)

	if err != nil {
		h.d.Logger.Errorf("free pro %d: its email: %v", id, err)

		if rerr := h.FreePros.repo.ReleaseFreeProMail(context.WithoutCancel(ctx), f, claimed); rerr != nil {
			h.d.Logger.Errorf("free pro %d: its email could not be given back: %v", id, rerr)
		}

		return httpx.Error{Code: http.StatusBadGateway, Message: "The mail service did not take the email. Nothing was sent. Please try again."}
	}

	sent = true

	// They have heard from us about Pro: the waitlist owes them nothing more.
	if err := h.FreePros.repo.SettleWaitlist(context.WithoutCancel(ctx), f.Email, FeaturePlanPro, h.d.Now()); err != nil {
		h.d.Logger.Errorf("free pro %d: its waitlist row: %v", id, err)
	}

	return nil
}
