package account

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// /admin/write: the one page an operator writes to people from. Opening it
// sends nothing, a press on Preview neither: it shows the email whole and who
// gets it, and only the press after that sends. An address is never in the
// page's own address: people, texts and messages are named by their number.

const (
	writePath = "/admin/write"
	pageWrite = "app_write"
	// writeList is the texts on one page of the list.
	writeList = 25
	// writeWait is how long a press waits for its emails to go. The rest go
	// with the minute's mail.
	writeWait = 8 * time.Second
)

var errWrittenGone = httpx.NotFound("That email is not on the list any more.")

// writeForm is what the page is writing, as it was typed.
type writeForm struct {
	List          string // the waitlist it goes to
	Issue         uint64 // or the message it answers
	To            []uint64
	Subject, Body string
	// Token names one preview. However often it is sent, it is one text.
	Token string
}

// writePerson is one person a text can go to.
type writePerson struct {
	ID     uint64
	Email  string
	Joined string
	// Had is the last email they had from this list, or "".
	Had string
	On  bool
}

// writeView is the form with what stands around it.
type writeView struct {
	writeForm
	Name  string // of the list
	About string // what it is about, in a sentence
	// Fresh are those with no email from the list yet, Told the others.
	Fresh, Told []writePerson
	// More: there are people on the list that are not shown.
	More bool
	// Only says who is left out because they were promised one email, or "".
	Only string
	// Nobody: there is no one on the list to write to.
	Nobody bool
	// Asked and Quote are of the message it answers.
	Asked  *store.Issue
	Day    string
	Quote  []string
	Secret bool // the message is about security: its words stay off the email
}

// writePreview is the email before it goes, and who gets it.
type writePreview struct {
	writeView
	People []string
	Mail   Message
	// Now is how many can go now, and Later how many wait, until After at
	// least. ADay is how many go in a day at most, where not all of them do.
	Now, Later, ADay int
	After            string
	// Sure: the last question, before an email to more than one person.
	Sure bool
}

// writtenView is one text on the list, or on its own page.
type writtenView struct {
	store.Written
	Day, What string
	Others    int // people besides the first
	Rows      []writtenRow
	// Again is how many can be sent again with one press.
	Again int
	// Halt: the emails that wait can be stopped.
	Halt bool
}

type writtenRow struct {
	ID                 uint64
	Email, State, Tone string
	Text               string
	Again, Unsure      bool
}

// writeStamp is a time on these pages.
const writeStamp = "2 Jan 2006, 15:04"

// AdminWrite is GET /admin/write. list=KEY and issue=ID open the form, id=ID
// one text that was sent; without them it lists those.
func (h *Handlers) AdminWrite(ctx *gofr.Context) (any, error) {
	s, out, err := h.signedIn(ctx)
	if s == nil {
		return out, err
	}

	if !h.IsAdmin(s) {
		return h.notHere(ctx)
	}

	q := httpx.From(ctx).Query

	switch {
	case q.Has("list"), q.Has("issue"):
		f := writeForm{List: q.Get("list")}
		f.Issue, _ = strconv.ParseUint(q.Get("issue"), 10, 64)

		if id, err := strconv.ParseUint(q.Get("to"), 10, 64); err == nil && id != 0 {
			f.To = []uint64{id}
		}

		v, err := h.writeView(ctx, f, true)
		if err != nil {
			return h.writePage(ctx, s, nil, err)
		}

		return h.writePage(ctx, s, map[string]any{"Write": v}, nil)
	case q.Has("id"):
		id, _ := strconv.ParseUint(q.Get("id"), 10, 64)

		return h.writtenPage(ctx, s, id, nil)
	}

	before, _ := strconv.ParseUint(q.Get("before"), 10, 64)

	list, more, err := h.Outbox.repo.WrittenList(ctx, before, writeList)
	if err != nil {
		return h.writePage(ctx, s, nil, err)
	}

	views := make([]writtenView, 0, len(list))
	for _, w := range list {
		views = append(views, writtenOf(w))
	}

	data := map[string]any{"List": views, "Paged": before != 0}
	if more {
		data["Older"] = list[len(list)-1].ID
	}

	return h.writePage(ctx, s, data, nil)
}

func (h *Handlers) writePage(ctx *gofr.Context, s *Session, data map[string]any, failure error) (any, error) {
	if data == nil {
		data = map[string]any{}
	}

	data["Title"], data["From"], data["Contact"] = "Emails", h.d.EmailFrom, h.Outbox.contact
	data["SubjectMax"], data["BodyMax"], data["Most"], data["Tries"] = writeSubjectMax, writeBodyMax, writeMost, writeTries

	if data["Problem"] == nil {
		data["Problem"] = h.Outbox.Problem(false)
	}

	return h.page(ctx, pageWrite, s, data, failure)
}

// writeView puts around a form what it is about. fresh is a form that was only
// just opened: everybody who has had no email yet is ticked, or only the one
// person it was opened for, and an answer has its subject.
func (h *Handlers) writeView(ctx context.Context, f writeForm, fresh bool) (*writeView, error) {
	v := &writeView{writeForm: f}

	if f.Issue != 0 {
		i, ok, err := h.Outbox.issue(ctx, f.Issue)

		switch {
		case err != nil:
			return nil, err
		case !ok:
			return nil, httpx.NotFound("That message is gone, or its sender left no address.")
		case !i.Answered.IsZero():
			return nil, httpx.BadRequest("That message is answered already.")
		}

		v.List, v.Asked, v.Day, v.Quote, v.Secret = "", &i, i.At.UTC().Format(writeStamp), quoted(i), i.About == letterSecurity

		if fresh {
			v.Subject = "Your message to OpenSI Health"
		}

		return v, nil
	}

	lists, err := h.adminLists(ctx)
	if err != nil {
		return nil, err
	}

	if !slices.ContainsFunc(lists, func(c waitCountView) bool { return c.Key == f.List }) {
		return nil, httpx.NotFound("There is no such waitlist to write to.")
	}

	feature, _ := FeatureOf(f.List)
	v.Name, v.About = feature.Name, waitsFor[f.List]

	told, err := h.Outbox.repo.WrittenToList(ctx, f.List)
	if err != nil {
		return nil, err
	}

	untold, err := h.Outbox.repo.WaitlistPeople(ctx, f.List, true, writeMost)
	if err != nil {
		return nil, err
	}

	others, err := h.Outbox.repo.WaitlistPeople(ctx, f.List, false, writeMost)
	if err != nil {
		return nil, err
	}

	promised, err := h.Outbox.repo.WaitlistPromised(ctx)
	if err != nil {
		return nil, err
	}

	v.Only, v.Nobody = onlyOne(promised[f.List]), len(untold) == 0 && len(others) == 0

	v.More = len(untold) == writeMost || len(others) == writeMost

	// Whoever is named and not among those shown is shown too.
	var missing []uint64

	for _, id := range f.To {
		if is := func(r store.WaitlistRow) bool { return r.ID == id }; !slices.ContainsFunc(untold, is) && !slices.ContainsFunc(others, is) {
			missing = append(missing, id)
		}
	}

	named, err := h.Outbox.repo.WaitlistPicked(ctx, f.List, missing)
	if err != nil {
		return nil, err
	}

	person := func(r store.WaitlistRow, all bool) writePerson {
		return writePerson{
			ID: r.ID, Email: r.Email, Joined: shortDay(r.CreatedAt), Had: hadMail(r, told[r.Email]), On: all || slices.Contains(f.To, r.ID),
		}
	}

	for _, r := range untold {
		v.Fresh = append(v.Fresh, person(r, fresh && len(f.To) == 0))
	}

	for _, r := range append(named, others...) {
		v.Told = append(v.Told, person(r, false))
	}

	if fresh && len(f.To) > 0 && len(missing) > len(named) {
		return nil, httpx.NotFound("That person is not written to: they left the waitlist, were promised one email only, or have Pro for free.")
	}

	return v, nil
}

// onlyOne says why n people of a list are not written to, or "" where n is 0.
func onlyOne(n int) string {
	if n == 0 {
		return ""
	}

	was := " were"
	if n == 1 {
		was = " was"
	}

	return countWord(n, "person", "people") + was + " promised one email, when it is ready. They get that one, and nothing before it."
}

// hadMail is the last email somebody had from a waitlist: one written here,
// or the notice that the feature is ready.
func hadMail(r store.WaitlistRow, w store.WrittenTo) string {
	at := w.At
	if r.NotifiedAt.After(at) {
		at = r.NotifiedAt
	}

	switch {
	case w.State == store.WrittenWaiting || w.State == store.WrittenSending:
		return "one is on its way"
	case !at.IsZero():
		return "emailed " + shortDay(at)
	case w.State == store.WrittenFailed:
		return "the last one failed"
	}

	return ""
}

// AdminWritePost is POST /admin/write, the operators' presses.
func (h *Handlers) AdminWritePost(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	if !h.IsAdmin(s) {
		return h.notHere(ctx)
	}

	form := httpx.From(ctx).Form

	if form.Get("do") == "again" {
		id, _ := strconv.ParseUint(form.Get("id"), 10, 64)
		mail, _ := strconv.ParseUint(form.Get("mail"), 10, 64)

		return h.writeAgain(ctx, s, id, mail)
	}

	if form.Get("do") == "halt" {
		id, _ := strconv.ParseUint(form.Get("id"), 10, 64)

		return h.writeHalt(ctx, s, id)
	}

	f := writeForm{List: form.Get("list"), Subject: form.Get("subject"), Body: form.Get("body"), Token: form.Get("form")}
	f.Issue, _ = strconv.ParseUint(form.Get("issue"), 10, 64)

	for _, raw := range form["to"] {
		if id, err := strconv.ParseUint(raw, 10, 64); err == nil && id != 0 && !slices.Contains(f.To, id) {
			f.To = append(f.To, id)
		}
	}

	known := form.Get("do") == "send"
	if raw, err := hex.DecodeString(f.Token); err != nil || len(raw) != 16 || !known {
		f.Token, known = httpx.Token(16), false
	}

	// The same preview sent a second time finds what the first press sent.
	// Asked before anything else: the message it answers is answered by then.
	if known {
		id, ok, err := h.Outbox.repo.WrittenAs(ctx, f.Token)
		if err != nil {
			return h.writePage(ctx, s, nil, err)
		}

		if ok {
			return redirect(writePath + "?id=" + idText(id))
		}
	}

	v, err := h.writeView(ctx, f, false)
	if err != nil {
		return h.writePage(ctx, s, nil, err)
	}

	again := func(err error) (any, error) {
		return h.writePage(ctx, s, map[string]any{"Write": v}, err)
	}

	switch form.Get("do") {
	case "edit":
		return again(nil)
	case "preview", "send":
	default:
		return h.writePage(ctx, s, nil, httpx.BadRequest("That is not something this page can do."))
	}

	if why := h.Outbox.Problem(f.Issue == 0); why != "" {
		return again(httpx.Error{Code: http.StatusConflict, Message: why})
	}

	if v.Subject, v.Body, err = checkText(f.Subject, f.Body); err != nil {
		return again(err)
	}

	p, err := h.preview(ctx, v)
	if err != nil {
		return again(err)
	}

	// Nobody gets an email that the page before did not count: where the list
	// has changed since, it is shown again. More than one person is asked
	// about once more.
	shown := form.Get("n") == strconv.Itoa(len(p.People))
	sure := len(p.People) == 1 || form.Get("sure") == strconv.Itoa(len(p.People))

	if !known || !shown || !sure {
		p.Sure = known && shown

		return h.writePage(ctx, s, map[string]any{"Preview": p}, nil)
	}

	return h.writeSend(ctx, s, p)
}

// preview resolves who a text goes to and composes the first email.
func (h *Handlers) preview(ctx context.Context, v *writeView) (*writePreview, error) {
	p := &writePreview{writeView: *v}
	m := store.WrittenMail{Feature: v.List, IssueID: v.Issue, Subject: v.Subject, Body: v.Body}

	if v.Asked != nil {
		m.Email = v.Asked.Email
		p.People = []string{m.Email}
	} else {
		if len(v.To) == 0 {
			return nil, httpx.BadRequest("Pick at least one person.")
		}

		if len(v.To) > writeMost {
			return nil, httpx.BadRequest("Pick at most " + strconv.Itoa(writeMost) + " people at a time.")
		}

		rows, err := h.Outbox.repo.WaitlistPicked(ctx, v.List, v.To)
		if err != nil {
			return nil, err
		}

		if len(rows) == 0 {
			return nil, httpx.BadRequest("Everybody you picked has left the list, was promised one email only, or has Pro for free. Pick somebody else.")
		}

		p.To = nil

		for _, r := range rows {
			p.To, p.People = append(p.To, r.ID), append(p.People, r.Email)
		}

		m.Email, m.ListID = rows[0].Email, rows[0].ID
	}

	p.Mail = h.Outbox.compose(m, v.Asked)

	p.Now = len(p.People)
	left := h.Outbox.left(ctx, v.Asked == nil)

	until := h.Outbox.resumes(ctx, v.Asked == nil)
	if !until.IsZero() {
		left = 0
	}

	if left >= 0 && left < p.Now {
		if until.IsZero() {
			until = nextDay(h.d.Now())
		}

		p.Now, p.Later, p.After = left, p.Now-left, until.UTC().Format(writeStamp)

		if v.Asked == nil && h.Outbox.ADay != nil {
			if n := h.Outbox.ADay(ctx); n >= 0 && n < p.Later {
				p.ADay = n
			}
		}
	}

	return p, nil
}

// writeSend stores the text with its emails, then sends what can go.
func (h *Handlers) writeSend(ctx *gofr.Context, s *Session, p *writePreview) (any, error) {
	name := "the sender of message #" + idText(p.Issue)
	if p.Asked == nil {
		name = countWord(len(p.People), "person", "people") + " on the waitlist for " + waitsFor[p.List]
	}

	id, added, err := h.Outbox.repo.AddWritten(ctx, store.Written{
		Form: p.Token, Feature: p.List, IssueID: p.Issue, Subject: p.Subject, Body: p.Body,
	}, p.People, h.d.Now())

	switch {
	case errors.Is(err, store.ErrIssueGone):
		err = httpx.NotFound("That message is gone. Nothing was sent.")
	case errors.Is(err, store.ErrIssueAnswered):
		err = httpx.Error{Code: http.StatusConflict, Message: "That message is answered already. Nothing was sent."}
	case errors.Is(err, store.ErrAnswerWaits):
		err = httpx.Error{Code: http.StatusConflict, Message: "Another answer to that message is on its way. Nothing was sent."}
	}

	if added || err != nil {
		h.audit(ctx, s, ActWrote, targetWritten, id, name, err)
	}

	if err != nil {
		return h.writePage(ctx, s, map[string]any{"Preview": p}, err)
	}

	h.writeNow(ctx, id)

	return redirect(writePath + "?id=" + idText(id))
}

// writeNow sends what can go while the operator waits. It goes on when they
// close the page, and what is left goes with the minute's mail.
func (h *Handlers) writeNow(ctx context.Context, message uint64) {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeWait)
	defer cancel()

	if _, err := h.Outbox.Send(sctx, nil, message); err != nil && sctx.Err() == nil {
		h.d.Logger.Errorf("written emails: %v", err)
	}
}

func (h *Handlers) writeAgain(ctx *gofr.Context, s *Session, id, mail uint64) (any, error) {
	w, ok, err := h.Outbox.repo.WrittenByID(ctx, id)
	if err == nil && !ok {
		err = errWrittenGone
	}

	if err != nil {
		return h.writePage(ctx, s, nil, err)
	}

	if why := h.Outbox.Problem(w.IssueID == 0); why != "" {
		return h.writtenPage(ctx, s, id, httpx.Error{Code: http.StatusConflict, Message: why})
	}

	n, err := h.Outbox.repo.SendWrittenAgain(ctx, id, mail, h.d.Now())
	if err == nil && n == 0 {
		err = httpx.Error{Code: http.StatusConflict, Message: "Nothing was sent again: it went out since, or the message is answered."}
	}

	h.audit(ctx, s, ActWroteAgain, targetWritten, id, countWord(n, "email", "emails"), err)

	if err != nil {
		return h.writtenPage(ctx, s, id, err)
	}

	h.writeNow(ctx, id)

	return redirect(writePath + "?id=" + idText(id))
}

// writeHalt stops what waits of a text.
func (h *Handlers) writeHalt(ctx *gofr.Context, s *Session, id uint64) (any, error) {
	n, err := h.Outbox.repo.HaltWritten(ctx, id)
	if err == nil && n == 0 {
		err = httpx.Error{Code: http.StatusConflict, Message: "Nothing was stopped: no email of this text waits any more."}
	}

	h.audit(ctx, s, ActWroteHalt, targetWritten, id, countWord(n, "email", "emails"), err)

	if err != nil {
		return h.writtenPage(ctx, s, id, err)
	}

	return redirect(writePath + "?id=" + idText(id))
}

// writtenPage is one text and how each of its emails stands.
func (h *Handlers) writtenPage(ctx *gofr.Context, s *Session, id uint64, failure error) (any, error) {
	w, ok, err := h.Outbox.repo.WrittenByID(ctx, id)
	if err == nil && !ok {
		err = errWrittenGone
	}

	if err != nil {
		return h.writePage(ctx, s, nil, err)
	}

	mails, err := h.Outbox.repo.WrittenMails(ctx, id)
	if err != nil {
		return h.writePage(ctx, s, nil, err)
	}

	v := writtenOf(w)
	list := w.IssueID == 0
	until := h.Outbox.resumes(ctx, list)

	for _, m := range mails {
		r := h.writtenRow(m, until)
		if r.Again && !r.Unsure && m.Why != store.WrittenHalted {
			v.Again++
		}

		v.Halt = v.Halt || m.State == store.WrittenWaiting

		v.Rows = append(v.Rows, r)
	}

	return h.writePage(ctx, s, map[string]any{"One": &v, "Problem": h.Outbox.Problem(list)}, failure)
}

func writtenOf(w store.Written) writtenView {
	v := writtenView{Written: w, Day: w.At.UTC().Format(writeStamp), Others: max(w.People-1, 0), What: "Answer to message #" + idText(w.IssueID)}

	if w.IssueID == 0 {
		f, _ := FeatureOf(w.Feature)
		v.What = "Waitlist: " + f.Name
	}

	return v
}

// writtenRow says how one email stands. until is when the next can go, where
// none goes now.
func (h *Handlers) writtenRow(m store.WrittenMail, until time.Time) writtenRow {
	r := writtenRow{ID: m.ID, Email: m.Email}

	switch m.State {
	case store.WrittenSent:
		r.State, r.Tone, r.Text = "Sent", "ok", m.Sent.UTC().Format(writeStamp)
	case store.WrittenSending:
		r.State, r.Tone = "On its way", "nodata"
	case store.WrittenFailed:
		r.State, r.Tone, r.Again = "Not sent", "major", true

		switch m.Why {
		case store.WrittenRefused:
			r.Text = "The mail service does not take it. Is the address right?"
		case store.WrittenTired:
			r.Text = "The mail service turned it away " + strconv.Itoa(writeTries) + " times."
		case store.WrittenUnsure:
			r.State, r.Tone, r.Unsure = "Not sure", "degraded", true
			r.Text = "It may have arrived: the mail service did not answer. Sent again, it can come twice."
		case store.WrittenLeft:
			r.Text, r.Again = "They left the waitlist before it went out.", false
		case store.WrittenOpen:
			r.Text, r.Again = "The feature opened before it went out.", false
		case store.WrittenHalted:
			r.State, r.Tone, r.Text = "Stopped", "nodata", "An operator stopped it before it went out."
		case store.WrittenOne:
			r.Text, r.Again = "They were promised one email, when it is ready.", false
		case store.WrittenFree:
			r.Text, r.Again = "They have Pro for free now.", false
		}
	default:
		r.State, r.Tone = "Waiting", "nodata"

		switch at := m.Next.UTC(); {
		case until.After(at):
			r.Text = "No email is left for now. The next ones go after " + until.UTC().Format(writeStamp) + " UTC, in this order."
		case at.After(h.d.Now()):
			r.Text = "The next try is after " + at.Format(writeStamp) + " UTC."
		default:
			r.Text = "It goes within minutes."
		}
	}

	return r
}

// countWord is a number with its noun.
func countWord(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}

	return strconv.Itoa(n) + " " + many
}

// ---- leaving the waitlist ----

func (h *Handlers) leavePage(ctx *gofr.Context, data map[string]any, failure error) (any, error) {
	ex := httpx.From(ctx)
	// The page's address holds the link's token.
	ex.SetHeader("Referrer-Policy", "strict-origin")

	data["Leave"], data["Title"], data["Lead"] = true, "Leave the waitlist", "Take your address off the OpenSI Health waitlist."

	return h.page(ctx, pageWaitlist, nil, data, failure)
}

var errLeaveLink = httpx.NotFound("This link no longer works: the address was taken off the waitlist already.")

// WaitlistLeavePage is GET /waitlist/leave?token=: one button.
func (h *Handlers) WaitlistLeavePage(ctx *gofr.Context) (any, error) {
	token := newsletterToken(ctx)

	r, ok, err := h.Outbox.leaver(ctx, token)
	if err == nil && !ok {
		err = errLeaveLink
	}

	if err != nil {
		return h.leavePage(ctx, map[string]any{}, err)
	}

	return h.leavePage(ctx, map[string]any{"Ask": r.Email, "Token": token}, nil)
}

// WaitlistLeave is POST /waitlist/leave. As for the weekly email, the link's
// token alone proves the request: a mail program's own "unsubscribe" button
// posts here from nowhere in particular.
func (h *Handlers) WaitlistLeave(ctx *gofr.Context) (any, error) {
	ok, err := h.Outbox.Leave(ctx, newsletterToken(ctx))
	if err == nil && !ok {
		err = errLeaveLink
	}

	if err != nil {
		return h.leavePage(ctx, map[string]any{}, err)
	}

	return h.leavePage(ctx, map[string]any{"Left": true}, nil)
}
