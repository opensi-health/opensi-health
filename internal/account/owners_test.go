package account

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/proof"
	"github.com/opensi-health/opensi-health/internal/store"
)

// ownerFake keeps claims and corrections as the tables do.
type ownerFake struct {
	users    *fakeRepo
	claims   []*store.OwnerClaim
	requests []*ownerRow
	next     uint64
	mails    map[uint64]time.Time
	writes   int
}

type ownerRow struct {
	store.OwnerRequest
	claim  uint64
	mailed time.Time
}

func (f *ownerFake) find(keep func(*store.OwnerClaim) bool) (store.OwnerClaim, bool, error) {
	for _, c := range f.claims {
		if keep(c) {
			return *c, true, nil
		}
	}

	return store.OwnerClaim{}, false, nil
}

func (f *ownerFake) OwnerClaimOf(_ context.Context, user uint64, service uint32) (store.OwnerClaim, bool, error) {
	return f.find(func(c *store.OwnerClaim) bool { return c.UserID == user && c.ServiceID == service })
}

func (f *ownerFake) OwnerClaimByStop(_ context.Context, stop string) (store.OwnerClaim, bool, error) {
	return f.find(func(c *store.OwnerClaim) bool { return c.Stop == stop })
}

func (f *ownerFake) StartOwnerClaim(ctx context.Context, user uint64, service uint32, domain, token, stop string, _ time.Time) error {
	f.writes++

	if _, ok, _ := f.OwnerClaimOf(ctx, user, service); ok {
		return nil
	}

	f.next++
	f.claims = append(f.claims, &store.OwnerClaim{ID: f.next, UserID: user, Email: f.users.users[user].Email, ServiceID: service, Domain: domain, Token: token, Stop: stop})

	return nil
}

func (f *ownerFake) with(id uint64, do func(*store.OwnerClaim)) {
	f.writes++

	for _, c := range f.claims {
		if c.ID == id {
			do(c)
		}
	}
}

func (f *ownerFake) ProveOwner(_ context.Context, id uint64, by string, now time.Time) error {
	f.with(id, func(c *store.OwnerClaim) { c.ProvedAt, c.ProvedBy = now, by })

	return nil
}

func (f *ownerFake) DropOwnerClaim(_ context.Context, user uint64, service uint32) (bool, error) {
	f.writes++
	n := len(f.claims)
	f.claims = slices.DeleteFunc(f.claims, func(c *store.OwnerClaim) bool { return c.UserID == user && c.ServiceID == service })

	return len(f.claims) < n, nil
}

func (f *ownerFake) ProvedOwners(context.Context) ([]store.ProvedOwner, error) {
	var out []store.ProvedOwner

	for _, c := range f.claims {
		if !c.ProvedAt.IsZero() {
			out = append(out, store.ProvedOwner{ServiceID: c.ServiceID, Domain: c.Domain, At: c.ProvedAt})
		}
	}

	return out, nil
}

func (f *ownerFake) AskOwnerCode(_ context.Context, id uint64, remind, now time.Time) (ok bool, _ error) {
	f.with(id, func(c *store.OwnerClaim) {
		if ok = c.CodeAsked.IsZero(); ok {
			c.CodeAsked, c.RemindAt, c.MailOff = now, remind, false
		}
	})

	return ok, nil
}

func (f *ownerFake) StopOwnerMail(_ context.Context, stop string) (ok bool, _ error) {
	f.writes++

	for _, c := range f.claims {
		if c.Stop == stop {
			c.MailOff, c.RemindAt, ok = true, time.Time{}, true

			for _, r := range f.requests {
				if r.claim == c.ID && r.State != store.RequestOpen && r.mailed.IsZero() {
					r.mailed = r.Answered
				}
			}
		}
	}

	return ok, nil
}

func (f *ownerFake) due(keep func(*store.OwnerClaim) bool) ([]store.OwnerClaim, error) {
	var out []store.OwnerClaim

	for _, c := range f.claims {
		if !c.MailOff && keep(c) {
			out = append(out, *c)
		}
	}

	return out, nil
}

func (f *ownerFake) OwnerCodesDue(context.Context, int) ([]store.OwnerClaim, error) {
	return f.due(func(c *store.OwnerClaim) bool { return !c.CodeAsked.IsZero() && c.CodeSent.IsZero() })
}

func (f *ownerFake) OwnerRemindersDue(_ context.Context, now time.Time, _ int) ([]store.OwnerClaim, error) {
	return f.due(func(c *store.OwnerClaim) bool {
		return !c.RemindAt.IsZero() && !c.RemindAt.After(now) && c.Reminded.IsZero() && !c.CodeSent.IsZero()
	})
}

func (f *ownerFake) mark(kind string, id uint64, at time.Time) (ok bool) {
	set := func(t *time.Time) {
		if ok = at.IsZero() || t.IsZero(); ok {
			*t = at
		}
	}

	for _, c := range f.claims {
		switch {
		case c.ID == id && kind == store.OwnerCode:
			set(&c.CodeSent)
		case c.ID == id && kind == store.OwnerReminder:
			set(&c.Reminded)
		}
	}

	for _, r := range f.requests {
		if r.ID == id && kind == store.OwnerAnswer {
			set(&r.mailed)
		}
	}

	return ok
}

func (f *ownerFake) TakeOwnerMail(_ context.Context, kind string, id uint64, now time.Time) (bool, error) {
	return f.mark(kind, id, now), nil
}

func (f *ownerFake) ReleaseOwnerMail(_ context.Context, kind string, id uint64) error {
	f.mark(kind, id, time.Time{})

	return nil
}

func (f *ownerFake) ForgetOwnerCode(_ context.Context, id uint64) error {
	f.with(id, func(c *store.OwnerClaim) { c.CodeAsked, c.CodeSent, c.RemindAt = time.Time{}, time.Time{}, time.Time{} })

	return nil
}

func (f *ownerFake) LogOwnerMail(_ context.Context, now time.Time) (uint64, error) {
	f.next++
	f.mails[f.next] = now

	return f.next, nil
}

func (f *ownerFake) UnlogOwnerMail(_ context.Context, id uint64) error {
	delete(f.mails, id)

	return nil
}

func (f *ownerFake) OwnerMailsSince(_ context.Context, since time.Time) (n int, _ error) {
	for _, at := range f.mails {
		if !at.Before(since) {
			n++
		}
	}

	return n, nil
}

func (f *ownerFake) OwnersToldAt(context.Context) (at time.Time, _ error) {
	for _, r := range f.requests {
		if r.Told.After(at) {
			at = r.Told
		}
	}

	return at, nil
}

func (f *ownerFake) TellOwnerRequests(_ context.Context, upTo uint64, now time.Time) error {
	for _, r := range f.requests {
		if r.ID <= upTo && r.Told.IsZero() {
			r.Told = now
		}
	}

	return nil
}

func (f *ownerFake) AddOwnerRequest(_ context.Context, claim uint64, field, value, source string, limit int, now time.Time) (bool, error) {
	f.writes++

	c, ok, _ := f.find(func(c *store.OwnerClaim) bool { return c.ID == claim && !c.ProvedAt.IsZero() })
	open := 0

	for _, r := range f.requests {
		if r.claim == claim && r.State == store.RequestOpen {
			open++
		}
	}

	if !ok || open >= limit {
		return false, nil
	}

	f.next++
	f.requests = append(f.requests, &ownerRow{claim: claim, OwnerRequest: store.OwnerRequest{
		ID: f.next, ServiceID: c.ServiceID, Domain: c.Domain, Email: c.Email, Stop: c.Stop, Field: field, Value: value, Source: source,
		State: store.RequestOpen, CreatedAt: now,
	}})

	return true, nil
}

func (f *ownerFake) rows(keep func(*ownerRow) bool) ([]store.OwnerRequest, error) {
	var out []store.OwnerRequest

	for _, r := range f.requests {
		c, _, _ := f.find(func(c *store.OwnerClaim) bool { return c.ID == r.claim })
		if r.MailOff = c.MailOff; keep(r) {
			out = append(out, r.OwnerRequest)
		}
	}

	return out, nil
}

func (f *ownerFake) OwnerRequestsOf(_ context.Context, claim uint64, _ int) ([]store.OwnerRequest, error) {
	return f.rows(func(r *ownerRow) bool { return r.claim == claim })
}

func (f *ownerFake) OwnerRequestsOpen(context.Context, int) ([]store.OwnerRequest, error) {
	return f.rows(func(r *ownerRow) bool { return r.State == store.RequestOpen })
}

func (f *ownerFake) OwnerAnswersDue(context.Context, int) ([]store.OwnerRequest, error) {
	return f.rows(func(r *ownerRow) bool { return r.State != store.RequestOpen && r.mailed.IsZero() && !r.MailOff })
}

func (f *ownerFake) AnswerOwnerRequest(_ context.Context, id uint64, state, answer string, now time.Time) (bool, error) {
	f.writes++

	for _, r := range f.requests {
		if r.ID == id && r.State == store.RequestOpen {
			r.State, r.Answer, r.Answered = state, answer, now

			if c, _, _ := f.find(func(c *store.OwnerClaim) bool { return c.ID == r.claim }); c.MailOff {
				r.mailed = now
			}

			return true, nil
		}
	}

	return false, nil
}

type ownerRig struct {
	*auditRig
	o     *Owners
	repo  *ownerFake
	mailr *ownerMailer
	// onDomain is the value that stands on the domain, and looked how often
	// it was read.
	onDomain string
	looked   int
	domain   string
}

type ownerMailer struct {
	*fakeMailer
	err error
	bad string // an address that always fails
}

func (m *ownerMailer) Send(ctx context.Context, msg Message) error {
	if m.err != nil {
		return m.err
	}

	if msg.To == m.bad && m.bad != "" {
		return errors.New("no such address")
	}

	return m.fakeMailer.Send(ctx, msg)
}

func newOwnerRig(t *testing.T) *ownerRig {
	t.Helper()

	r := &ownerRig{auditRig: newAuditRig(t, 365), domain: "acme.com"}
	r.repo = &ownerFake{users: r.auditRig.repo, mails: map[uint64]time.Time{}}
	r.mailr = &ownerMailer{fakeMailer: r.mail}
	r.h.Mailer = r.mailr

	byID := func(id uint32) (OwnedService, bool) {
		switch id {
		case 7:
			return OwnedService{ID: 7, Slug: "acme", Name: "Acme", Domain: r.domain, Page: "https://status.acme.com"}, true
		case 8:
			return OwnedService{ID: 8, Slug: "guest", Name: "Guest"}, true
		}

		return OwnedService{}, false
	}

	r.o = NewOwners(r.h, OwnersDeps{
		Repo: r.repo, ByID: byID,
		Service: func(slug string) (OwnedService, bool) {
			return byID(map[string]uint32{"acme": 7, "acme-ai": 7, "guest": 8}[slug])
		},
		Look: func(_ context.Context, domain, token string) (proof.Result, error) {
			r.looked++

			if domain == r.domain && r.onDomain == proof.Value(token) {
				return proof.Result{Found: proof.DNS}, nil
			}

			return proof.Result{Record: "We found no such record yet.", File: "There is no file at that address yet."}, nil
		},
	})

	return r
}

func (r *ownerRig) open(cookie, slug string) string {
	r.t.Helper()

	ex := exchange(cookie, nil)
	ex.Path = ownerPath(slug)

	out, err := r.req(r.o.Page, ex, slug)
	if err != nil {
		r.t.Fatalf("GET %s: %v", ex.Path, err)
	}

	return html(r.t, out)
}

func (r *ownerRig) send(cookie, do string, more url.Values) (any, error) {
	form := url.Values{"do": {do}}
	for k, v := range more {
		form[k] = v
	}

	return r.post(r.o.Post, cookie, ownerPath("acme"), form, "acme")
}

var ownerValue = regexp.MustCompile(`opensi-verify=[0-9a-f]{32}`)

// valueOf is the value the page shows somebody.
func (r *ownerRig) valueOf(cookie string) string {
	return ownerValue.FindString(r.open(cookie, "acme"))
}

// prove takes somebody all the way to a proven claim.
func (r *ownerRig) prove(cookie string) {
	r.t.Helper()

	r.onDomain = r.valueOf(cookie)

	out, err := r.send(cookie, "check", nil)
	if err != nil || location(r.t, out) != "/status/acme/owner?done=proved" {
		r.t.Fatalf("check: %v, %v", bodyOf(out), err)
	}
}

func fix(field, value, source string) url.Values {
	return url.Values{"field": {field}, "value": {value}, "source": {source}}
}

// I160: a claim counts once the value given to that person was found on the
// service's own domain, and only for that person.
func TestI160AClaimNeedsTheValueOnTheDomain(t *testing.T) {
	r := newOwnerRig(t)
	ada, _ := r.signIn("ada@example.com")
	bob, _ := r.signIn("bob@example.com")

	if page := r.open("", "acme"); !strings.Contains(page, "/signin?next=%2Fstatus%2Facme%2Fowner") || !strings.Contains(page, "acme.com") {
		t.Errorf("signed out: %s", page)
	}

	value := r.valueOf(ada)
	page := r.open(ada, "acme")

	for _, want := range []string{value, `value="check"`, "_opensi.acme.com", "https://acme.com/.well-known/opensi-health.txt"} {
		if want == "" || !strings.Contains(page, want) {
			t.Errorf("the page doesn't show %q", want)
		}
	}

	for _, do := range []string{"code", "correct", "leave", "drop", "anything"} {
		if out, err := r.send(ada, do, fix("name", "Acme AI", "https://acme.com/about")); statusOf(err) != http.StatusForbidden {
			t.Errorf("%s before a claim: %v, %v", do, bodyOf(out), err)
		}
	}

	out, err := r.send(ada, "check", nil)
	if err != nil || !strings.Contains(html(t, out), "We found no such record yet.") || !strings.Contains(html(t, out), "There is no file") {
		t.Errorf("nothing there yet: %v, %v", bodyOf(out), err)
	}

	if r.repo.writes != 0 {
		t.Errorf("%d writes before anything was found", r.repo.writes)
	}

	if _, _, ok := r.o.Confirmed(7); ok {
		t.Fatal("confirmed without proof")
	}

	r.onDomain = value

	// The value is Ada's: it proves nothing for Bob.
	if out, err := r.send(bob, "check", nil); err != nil || !strings.Contains(html(t, out), "We didn’t find the code") {
		t.Errorf("another person's value: %v, %v", bodyOf(out), err)
	}

	if out, err := r.send(ada, "check", nil); err != nil || location(t, out) != "/status/acme/owner?done=proved" {
		t.Fatalf("check: %v, %v", bodyOf(out), err)
	}

	if d, at, ok := r.o.Confirmed(7); !ok || d != "acme.com" || at.IsZero() {
		t.Errorf("Confirmed = %q, %v, %v", d, at, ok)
	}

	if page := r.open(bob, "acme"); strings.Contains(page, `value="correct"`) || strings.Contains(page, "ada@") {
		t.Errorf("Bob sees Ada's page: %s", page)
	}

	if page := r.open(ada, "acme"); !strings.Contains(page, `value="correct"`) || !strings.Contains(page, "?utm_source=badge") {
		t.Errorf("Ada's page: %s", page)
	}

	// A restart reads the same from the table.
	r.o.proved = nil
	if err := r.o.Load(context.Background()); err != nil {
		t.Fatal(err)
	}

	if _, _, ok := r.o.Confirmed(7); !ok {
		t.Error("a restart forgot the claim")
	}
}

// I160: a claim is about a domain. When the status page moves to another one
// the claim stops counting, and can be made anew.
func TestI160AClaimEndsWhenThePageMoves(t *testing.T) {
	r := newOwnerRig(t)
	ada, _ := r.signIn("ada@example.com")
	r.prove(ada)

	r.domain = "acme.ai"

	if _, _, ok := r.o.Confirmed(7); ok {
		t.Error("the old domain still confirms the page")
	}

	if _, err := r.send(ada, "correct", fix("name", "Acme AI", "https://acme.com/about")); statusOf(err) != http.StatusForbidden {
		t.Errorf("a correction after the move: %v", err)
	}

	old := r.repo.claims[0]

	// What stood on the old domain proves nothing for the new one.
	if out, err := r.send(ada, "check", nil); err != nil || !strings.Contains(html(t, out), "We didn’t find the code") || len(r.repo.claims) != 1 {
		t.Errorf("the old value: %v", err)
	}

	r.onDomain = r.valueOf(ada)

	if _, err := r.send(ada, "check", nil); err != nil {
		t.Fatal(err)
	}

	if c := r.repo.claims; len(c) != 1 || c[0].Domain != "acme.ai" || c[0].Token == old.Token || c[0].ID == old.ID {
		t.Errorf("claims = %+v", c[0])
	}

	if d, _, _ := r.o.Confirmed(7); d != "acme.ai" {
		t.Errorf("confirmed %q", d)
	}
}

func TestAServiceWithNoDomainOfItsOwnCannotBeClaimed(t *testing.T) {
	r := newOwnerRig(t)
	ada, _ := r.signIn("ada@example.com")

	if page := r.open(ada, "guest"); strings.Contains(page, "<form") || !strings.Contains(page, "can’t check this one by its domain") {
		t.Errorf("page: %s", page)
	}

	if _, err := r.post(r.o.Post, ada, ownerPath("guest"), url.Values{"do": {"check"}}, "guest"); err != nil || len(r.repo.claims) != 0 {
		t.Errorf("check: %v, %d claims", err, len(r.repo.claims))
	}

	ex := exchange(ada, nil)
	ex.Path = ownerPath("nobody")

	if _, err := r.req(r.o.Page, ex, "nobody"); statusOf(err) != http.StatusNotFound {
		t.Errorf("unknown service: %v", err)
	}

	ex.Path = ownerPath("acme-ai")

	if out, err := r.req(r.o.Page, ex, "acme-ai"); err != nil || location(t, out) != ownerPath("acme") {
		t.Errorf("another name: %v", err)
	}
}

func TestOwnerFormsNeedTheTokenOfTheForm(t *testing.T) {
	r := newOwnerRig(t)
	ada, _ := r.signIn("ada@example.com")

	if _, err := r.send(ada, "check", url.Values{"csrf": {"wrong"}}); statusOf(err) != http.StatusForbidden || r.looked != 0 {
		t.Errorf("wrong token: %v, %d looks", err, r.looked)
	}

	if out, err := r.req(r.o.Post, exchange("", url.Values{"do": {"check"}}), "acme"); err != nil || !strings.HasPrefix(location(t, out), "/signin") {
		t.Errorf("signed out: %v", err)
	}
}

func TestOwnerLooksAreLimited(t *testing.T) {
	r := newOwnerRig(t)
	ada, _ := r.signIn("ada@example.com")

	var err error
	for range ownerLooks + 1 {
		_, err = r.send(ada, "check", nil)
	}

	if statusOf(err) != http.StatusTooManyRequests || r.looked != ownerLooks {
		t.Errorf("%v after %d looks", err, r.looked)
	}

	r.clk.add(time.Hour)

	if _, err := r.send(ada, "check", nil); err != nil {
		t.Errorf("an hour later: %v", err)
	}
}

// I161: a correction needs a proven claim, a known field and a public source.
// It changes nothing by itself: a person answers it.
func TestI161ACorrectionIsAnsweredByAPerson(t *testing.T) {
	r := newOwnerRig(t)
	ada, _ := r.signIn("ada@example.com")
	root, _ := r.signIn("root@example.com")
	r.prove(ada)

	long := strings.Repeat("é", ownerTextMax)

	for name, form := range map[string]url.Values{
		"no field":       fix("", "x", "https://acme.com/a"),
		"unknown field":  fix("status", "operational", "https://acme.com/a"),
		"no value":       fix("name", "  ", "https://acme.com/a"),
		"long value":     fix("name", long+"é", "https://acme.com/a"),
		"no source":      fix("name", "x", ""),
		"http":           fix("name", "x", "http://acme.com/a"),
		"script":         fix("name", "x", "javascript:alert(1)"),
		"with a login":   fix("name", "x", "https://a:b@acme.com/a"),
		"with a port":    fix("name", "x", "https://acme.com:8443/a"),
		"no domain":      fix("name", "x", "https://localhost/a"),
		"broken by html": fix("name", "x", `https://acme.com/"><b>`),
	} {
		out, err := r.send(ada, "correct", form)
		if statusOf(err) != http.StatusBadRequest {
			t.Errorf("%s: %v", name, err)
		}

		if v := strings.TrimSpace(form.Get("value")); v == "x" && !strings.Contains(html(t, out), ">x</textarea>") {
			t.Errorf("%s: what was typed is gone", name)
		}
	}

	if len(r.repo.requests) != 0 {
		t.Fatalf("%d were stored", len(r.repo.requests))
	}

	if out, err := r.send(ada, "correct", fix("reading", long, "https://status.acme.com/incidents/1")); err != nil || location(t, out) != "/status/acme/owner?done=asked" {
		t.Fatalf("%v, %v", bodyOf(out), err)
	}

	for range ownerOpen - 1 {
		if _, err := r.send(ada, "correct", fix("name", "<b>Acme</b>", "https://acme.com/a")); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := r.send(ada, "correct", fix("name", "x", "https://acme.com/a")); statusOf(err) != http.StatusTooManyRequests {
		t.Errorf("one too many: %v", err)
	}

	// The operators' list is for operators.
	if _, err := r.get(r.o.AdminPage, ada, nil); statusOf(err) != http.StatusNotFound {
		t.Errorf("Ada opens the list: %v", err)
	}

	answer := func(cookie, state, text string, id uint64) (any, error) {
		return r.post(r.o.AdminPost, cookie, ownersAdminPath, url.Values{"id": {idText(id)}, "state": {state}, "answer": {text}}, "")
	}

	first := r.repo.requests[0].ID

	if _, err := answer(ada, "done", "", first); statusOf(err) != http.StatusNotFound || r.repo.requests[0].State != store.RequestOpen {
		t.Errorf("Ada answers herself: %v", err)
	}

	out, err := r.get(r.o.AdminPage, root, nil)
	if err != nil {
		t.Fatal(err)
	}

	page := html(t, out)
	if !strings.Contains(page, "&lt;b&gt;Acme&lt;/b&gt;") || strings.Contains(page, "<b>Acme</b>") || strings.Contains(page, "ada@example.com") {
		t.Errorf("list: %s", page)
	}

	for name, c := range map[string]struct {
		state, text string
		id          uint64
		code        int
	}{
		"no without a reason": {"no", "", first, http.StatusBadRequest},
		"unknown state":       {"open", "x", first, http.StatusBadRequest},
		"no id":               {"done", "x", 0, http.StatusBadRequest},
		"too long":            {"done", long + "x", first, http.StatusBadRequest},
		"gone":                {"done", "x", 999, http.StatusConflict},
	} {
		if _, err := answer(root, c.state, c.text, c.id); statusOf(err) != c.code {
			t.Errorf("%s: %v, want %d", name, err, c.code)
		}
	}

	if out, err := answer(root, "no", "Your page says the same as ours.", first); err != nil || location(t, out) != ownersAdminPath {
		t.Fatalf("%v, %v", bodyOf(out), err)
	}

	if _, err := answer(root, "done", "", first); statusOf(err) != http.StatusConflict {
		t.Errorf("answered twice: %v", err)
	}

	if page := r.open(ada, "acme"); !strings.Contains(page, "Your page says the same as ours.") || !strings.Contains(page, "Not changed.") {
		t.Errorf("Ada doesn't see the answer")
	}

	counts := map[string]int{}
	for _, row := range r.audit.rows {
		counts[row.Action]++
	}

	if counts[ActOwnerAsked] != ownerOpen || counts[ActOwnerAnswered] != 1 {
		t.Errorf("the audit log holds %d corrections and %d answers", counts[ActOwnerAsked], counts[ActOwnerAnswered])
	}
}

// A claim that no longer counts, because the status page moved or stands on
// no domain of the service's own, can still be given up.
func TestAClaimThatNoLongerCountsCanBeGivenUp(t *testing.T) {
	for _, domain := range []string{"acme.ai", ""} {
		r := newOwnerRig(t)
		ada, _ := r.signIn("ada@example.com")

		if page := r.open(ada, "acme"); strings.Contains(page, `value="leave"`) {
			t.Error("a claim to give up before there is one")
		}

		r.prove(ada)
		r.domain = domain

		if page := r.open(ada, "acme"); !strings.Contains(page, `value="leave"`) || !strings.Contains(page, "You showed us acme.com before.") {
			t.Errorf("now on %q: the page has no way to give the claim up", domain)
		}

		if out, err := r.send(ada, "leave", nil); err != nil || !strings.Contains(html(t, out), `value="drop"`) || len(r.repo.claims) != 1 {
			t.Errorf("now on %q: leave: %v", domain, err)
		}

		if _, err := r.send(ada, "drop", nil); err != nil || len(r.repo.claims) != 0 {
			t.Errorf("now on %q: drop: %v, %d claims left", domain, err, len(r.repo.claims))
		}
	}
}

// After a stop, asking for the badge code brings the code and the answers
// that follow, never those that were given in between.
func TestTheCodeBringsNoOldAnswers(t *testing.T) {
	r := newOwnerRig(t)
	ada, _ := r.signIn("ada@example.com")
	root, _ := r.signIn("root@example.com")
	r.prove(ada)

	ask := func() uint64 {
		t.Helper()

		if _, err := r.send(ada, "correct", fix("name", "Acme", "https://acme.com/a")); err != nil {
			t.Fatal(err)
		}

		return r.repo.requests[len(r.repo.requests)-1].ID
	}

	answer := func(id uint64) {
		t.Helper()

		if _, err := r.post(r.o.AdminPost, root, ownersAdminPath, url.Values{"id": {idText(id)}, "state": {"done"}}, ""); err != nil {
			t.Fatal(err)
		}
	}

	answer(ask()) // waits when the emails are stopped

	if _, err := r.req(r.o.Stop, exchange("", url.Values{"token": {r.repo.claims[0].Stop}}), ""); err != nil {
		t.Fatal(err)
	}

	answer(ask()) // given while they are

	if _, err := r.send(ada, "code", nil); err != nil {
		t.Fatal(err)
	}

	toAda := func() (got []string) {
		r.mail.sent = nil

		for r.sendMail() > 0 {
		}

		for _, m := range r.mail.sent {
			if m.To == "ada@example.com" {
				got = append(got, m.Subject)
			}
		}

		return got
	}

	if got := toAda(); len(got) != 1 || !strings.Contains(got[0], "badge") {
		t.Errorf("sent %q, want the badge code alone", got)
	}

	answer(ask())

	if got := toAda(); len(got) != 1 || got[0] != "We changed what you sent for Acme" {
		t.Errorf("sent %q, want the new answer", got)
	}
}

func (r *ownerRig) sendMail() int {
	r.t.Helper()

	n, err := r.o.Send(context.Background(), nil)
	if err != nil {
		r.t.Fatal(err)
	}

	return n
}

// I162: each email of a claim answers something its person did: the code they
// asked for, the one reminder they ticked, the answer to their correction.
// Each has a link that ends them all, and opening the link changes nothing.
func TestI162OwnersGetOnlyTheEmailsTheyAskedFor(t *testing.T) {
	r := newOwnerRig(t)
	ada, _ := r.signIn("ada@example.com")
	r.signIn("root@example.com")
	r.mail.sent = nil

	r.prove(ada)
	r.clk.add(10 * 24 * time.Hour)

	if n := r.sendMail(); n != 0 || r.mail.count() != 0 {
		t.Fatalf("%d emails went out for a claim alone", r.mail.count())
	}

	if _, err := r.send(ada, "code", url.Values{"remind": {"1"}}); err != nil {
		t.Fatal(err)
	}

	if n := r.sendMail(); n != 1 || r.sendMail() != 0 {
		t.Fatalf("%d emails", n)
	}

	m := r.mail.last()
	stop := "https://health.example/owner/stop?token=" + r.repo.claims[0].Stop

	for _, part := range []string{m.Text, m.HTML} {
		if m.To != "ada@example.com" || !strings.Contains(part, stop) || !strings.Contains(part, "/badge/acme.svg") || !strings.Contains(part, "you asked for the badge code") {
			t.Errorf("code email to %s: %s", m.To, part)
		}
	}

	// Once, however often they ask.
	if _, err := r.send(ada, "code", url.Values{"remind": {"1"}}); err != nil || r.sendMail() != 0 {
		t.Errorf("a second code: %v", err)
	}

	r.clk.add(ownerRemindIn - time.Hour)

	if n := r.sendMail(); n != 0 {
		t.Error("the reminder came early")
	}

	r.clk.add(2 * time.Hour)

	if n := r.sendMail(); n != 1 || !strings.Contains(r.mail.last().Subject, "Reminder") {
		t.Errorf("reminder: %d, %q", n, r.mail.last().Subject)
	}

	r.clk.add(365 * 24 * time.Hour)

	if n := r.sendMail(); n != 0 {
		t.Error("a second reminder")
	}

	ada, _ = r.signIn("ada@example.com")
	root, _ := r.signIn("root@example.com")
	r.mail.sent = nil

	if _, err := r.send(ada, "correct", fix("name", "Acme AI", "https://acme.com/about")); err != nil {
		t.Fatal(err)
	}

	// The operators hear of it, once, and not what it says; a restart doesn't
	// repeat it.
	r.sendMail()
	r.o.mail = ownerMail{}
	r.sendMail()

	if m := r.mail.last(); r.mail.count() != 1 || !strings.EqualFold(m.To, "root@example.com") || !strings.Contains(m.Text, "/admin/owners") || strings.Contains(m.Text, "ada@") {
		t.Errorf("%d emails to the operators: %+v", r.mail.count(), m)
	}

	if _, err := r.post(r.o.AdminPost, root, ownersAdminPath, url.Values{"id": {idText(r.repo.requests[0].ID)}, "state": {"done"}}, ""); err != nil {
		t.Fatal(err)
	}

	if n := r.sendMail(); n != 1 || r.mail.last().To != "ada@example.com" || !strings.Contains(r.mail.last().Text, "We made the change you sent for Acme.") {
		t.Errorf("answer: %d, %+v", n, r.mail.last())
	}

	// The link in the email.
	token := r.repo.claims[0].Stop
	ex := exchange("", nil)
	ex.Query = url.Values{"token": {token}}
	writes := r.repo.writes

	out, err := r.req(r.o.StopPage, ex, "")
	if err != nil || !strings.Contains(html(t, out), "Stop the emails") || r.repo.writes != writes || r.repo.claims[0].MailOff {
		t.Fatalf("opening the link: %v, %d writes", err, r.repo.writes-writes)
	}

	if _, err := r.req(r.o.Stop, exchange("", url.Values{"token": {token}}), ""); err != nil || !r.repo.claims[0].MailOff {
		t.Fatalf("the button: %v", err)
	}

	for _, bad := range []string{"", "x", strings.Repeat("0", 32)} {
		if out, err := r.req(r.o.Stop, exchange("", url.Values{"token": {bad}}), ""); statusOf(err) != http.StatusNotFound || strings.Contains(html(t, out), "<form") {
			t.Errorf("token %q: %v", bad, err)
		}
	}

	if _, err := r.send(ada, "correct", fix("about", "More", "https://acme.com/about")); err != nil {
		t.Fatal(err)
	}

	if _, err := r.post(r.o.AdminPost, root, ownersAdminPath, url.Values{"id": {idText(r.repo.requests[1].ID)}, "state": {"done"}}, ""); err != nil {
		t.Fatal(err)
	}

	r.mail.sent = nil

	for r.sendMail() > 0 {
	}

	for _, m := range r.mail.sent {
		if m.To == "ada@example.com" {
			t.Errorf("an email after the stop: %q", m.Subject)
		}
	}
}

// I163: these emails have a small share of the day of their own, on top of
// the shared cap, and one that fails is tried seven times.
func TestI163OwnerEmailsHaveASmallShare(t *testing.T) {
	r := newOwnerRig(t)
	now := r.clk.now()

	add := func(n int) {
		for range n {
			r.repo.next++
			r.repo.claims = append(r.repo.claims, &store.OwnerClaim{
				ID: r.repo.next, UserID: r.repo.next, Email: "o@acme.com", ServiceID: 7, Domain: "acme.com", Stop: "s", ProvedAt: now, CodeAsked: now,
			})
		}
	}

	add(ownerMailCap + 5)

	total := 0
	for range 5 {
		total += r.sendMail()
	}

	if total != ownerMailCap {
		t.Errorf("%d emails in a day, want %d", total, ownerMailCap)
	}

	r.clk.add(24 * time.Hour)

	if n := r.sendMail(); n != 5 {
		t.Errorf("%d the next day, want 5", n)
	}

	// The cap that alerts share is asked for every one, and given back only
	// when the mail service refused.
	spent := 0
	r.o.Budget = func(context.Context) (func(), bool) {
		if spent == 3 {
			return nil, false
		}

		spent++

		return func() { spent-- }, true
	}

	add(1)

	last := r.repo.claims[len(r.repo.claims)-1]
	counted, _ := r.repo.OwnerMailsSince(context.Background(), now)

	r.mailr.err = &Refused{Status: 422}

	// Each try waits longer than the one before; between them nothing is sent.
	for i := range ownerTries {
		if _, err := r.o.Send(context.Background(), nil); err == nil {
			t.Errorf("try %d: no error", i)
		}

		if i < ownerTries-1 {
			if last.CodeAsked.IsZero() || !last.CodeSent.IsZero() {
				t.Errorf("try %d: %+v", i, last)
			}

			r.clk.add(ownerRetry<<i - time.Second)

			if n := r.sendMail(); n != 0 {
				t.Errorf("try %d was repeated early", i)
			}

			r.clk.add(time.Second)
		}
	}

	// Nobody is told that it was sent: the person can ask again.
	if n, _ := r.repo.OwnerMailsSince(context.Background(), now); spent != 0 || n != counted || !last.CodeAsked.IsZero() || !last.CodeSent.IsZero() {
		t.Errorf("refused emails cost %d and %d; the claim is %+v", spent, n-counted, last)
	}

	add(1)

	r.mailr.err = errors.New("timeout")
	if _, err := r.o.Send(context.Background(), nil); err == nil || spent != 1 {
		t.Errorf("%v, %d spent", err, spent)
	}

	r.clk.add(ownerRetry)

	// The same email carries the same key, so it can't arrive twice.
	r.mailr.err = nil

	add(5)

	if n := r.sendMail(); n != 2 || r.mail.sent[r.mail.count()-2].Key != "owner-code-"+idText(r.repo.claims[len(r.repo.claims)-6].ID) {
		t.Errorf("%d emails with 2 left in the day, key %q", n, r.mail.last().Key)
	}
}

// I163: giving up a claim and making it again starts no new count.
func TestI163DroppingAClaimDoesNotResetTheCount(t *testing.T) {
	r := newOwnerRig(t)
	ada, _ := r.signIn("ada@example.com")

	sent, refused := 0, 0

	for range ownerCodes + 1 {
		r.prove(ada)

		if _, err := r.send(ada, "code", nil); statusOf(err) == http.StatusTooManyRequests {
			refused++
		}

		sent += r.sendMail()

		if _, err := r.send(ada, "drop", nil); err != nil {
			t.Fatal(err)
		}
	}

	if n, _ := r.repo.OwnerMailsSince(context.Background(), time.Time{}); sent != ownerCodes || refused != 1 || n != ownerCodes {
		t.Errorf("%d sent, %d refused, %d counted; want %d, 1, %d", sent, refused, n, ownerCodes, ownerCodes)
	}
}

// A notice to the operators that failed is not lost, and one bad address
// keeps it from nobody else.
func TestAFailedNoticeToTheOperatorsComesLater(t *testing.T) {
	r := newOwnerRig(t)
	r.h.d.AdminEmails = []string{"bad@example.com", "root@example.com"}
	ada, _ := r.signIn("ada@example.com")
	r.prove(ada)

	if _, err := r.send(ada, "correct", fix("name", "Acme AI", "https://acme.com/about")); err != nil {
		t.Fatal(err)
	}

	r.mail.sent, r.mailr.err = nil, errors.New("timeout")

	if _, err := r.o.Send(context.Background(), nil); err == nil || !r.repo.requests[0].Told.IsZero() {
		t.Fatalf("a failed notice: %v", err)
	}

	r.clk.add(ownerRetry)

	r.mailr.err, r.mailr.bad = nil, "bad@example.com"

	if _, err := r.o.Send(context.Background(), nil); err == nil || r.mail.count() != 1 || r.mail.last().To != "root@example.com" || r.repo.requests[0].Told.IsZero() {
		t.Errorf("%d notices, %v", r.mail.count(), err)
	}

	if n := r.sendMail(); n != 0 || r.mail.count() != 1 {
		t.Error("the notice came twice")
	}
}

// After the status page moved, somebody else's proof on the new domain is the
// one that shows.
func TestTheProofOnTodaysDomainIsShown(t *testing.T) {
	r := newOwnerRig(t)
	old, now := r.clk.now(), r.clk.now().Add(time.Hour)

	r.repo.claims = []*store.OwnerClaim{
		{ID: 1, UserID: 1, ServiceID: 7, Domain: "acme.com", ProvedAt: old},
		{ID: 2, UserID: 2, ServiceID: 7, Domain: "acme.ai", ProvedAt: now},
	}

	if err := r.o.Load(context.Background()); err != nil {
		t.Fatal(err)
	}

	if d, at, _ := r.o.Confirmed(7); d != "acme.com" || !at.Equal(old) {
		t.Errorf("%q, %v", d, at)
	}

	r.domain = "acme.ai"

	if d, at, _ := r.o.Confirmed(7); d != "acme.ai" || !at.Equal(now) {
		t.Errorf("after the move: %q, %v", d, at)
	}
}

func TestNoOwnerEmailWithoutAMailService(t *testing.T) {
	r := newOwnerRig(t)
	ada, _ := r.signIn("ada@example.com")
	r.prove(ada)
	r.h.caps.Mail = false

	if page := r.open(ada, "acme"); strings.Contains(page, "Email it to me") || strings.Contains(page, "email you") {
		t.Error("the page offers an email nobody can send")
	}

	r.repo.claims[0].CodeAsked = r.clk.now()

	if n := r.sendMail(); n != 0 || !r.repo.claims[0].CodeSent.IsZero() {
		t.Error("an email was marked as sent")
	}
}

func TestGivingUpAClaimAsksFirstAndDeletesIt(t *testing.T) {
	r := newOwnerRig(t)
	ada, _ := r.signIn("ada@example.com")
	r.prove(ada)

	out, err := r.send(ada, "leave", nil)
	if err != nil || !strings.Contains(html(t, out), `value="drop"`) || len(r.repo.claims) != 1 {
		t.Fatalf("leave: %v", err)
	}

	if _, err := r.send(ada, "drop", nil); err != nil || len(r.repo.claims) != 0 {
		t.Fatalf("drop: %v", err)
	}

	if _, _, ok := r.o.Confirmed(7); ok {
		t.Error("the page still says it is confirmed")
	}

	var got []string
	for _, row := range r.audit.rows {
		if strings.HasPrefix(row.Action, "owner.") {
			got = append(got, row.Action+" "+row.TargetType+" "+row.TargetID)
		}
	}

	if want := []string{"owner.prove listed_service 7", "owner.drop listed_service 7"}; !slices.Equal(got, want) {
		t.Errorf("activity = %q, want %q", got, want)
	}
}

// The mail service is given the key of an email that has one, and no header
// for one that has none.
func TestTheMailServiceGetsTheKeyOfAnEmail(t *testing.T) {
	var got []string

	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = append(got, strings.Join(r.Header.Values("Idempotency-Key"), ","))
	}))
	defer srv.Close()

	m := &Resend{Key: "k", From: "a@acme.com", HTTP: srv.Client(), URL: srv.URL}

	for _, key := range []string{"", "owner-code-7"} {
		if err := m.Send(context.Background(), Message{To: "b@acme.com", Key: key}); err != nil {
			t.Fatal(err)
		}
	}

	if want := []string{"", "owner-code-7"}; !slices.Equal(got, want) {
		t.Errorf("keys = %q, want %q", got, want)
	}
}

// deletingRepo deletes a person's claims with the account, as the foreign key does.
type deletingRepo struct {
	*fakeRepo
	own *ownerFake
}

func (d deletingRepo) DeleteAccount(ctx context.Context, user uint64, may func(store.Holdings) error) (store.Holdings, bool, error) {
	n := len(d.own.claims)
	h, ok, err := d.fakeRepo.DeleteAccount(ctx, user, may)

	if ok && err == nil {
		d.own.claims = slices.DeleteFunc(d.own.claims, func(c *store.OwnerClaim) bool { return c.UserID == user })
		h.Claims = n - len(d.own.claims)
	}

	return h, ok, err
}

// Once the person who confirmed a service's page has deleted their account,
// the page stops saying so at once.
func TestAClaimGoesWithItsAccount(t *testing.T) {
	r := newOwnerRig(t)
	ada, s := r.signIn("ada@example.com")
	r.prove(ada)
	r.h.Profiles.repo = deletingRepo{fakeRepo: r.repo.users, own: r.repo}

	if _, _, ok := r.o.Confirmed(7); !ok {
		t.Fatal("the page does not say it is confirmed")
	}

	if _, err := r.h.Profiles.DeleteAccount(context.Background(), s.UserID, "ada@example.com"); err != nil {
		t.Fatal(err)
	}

	if _, _, ok := r.o.Confirmed(7); ok {
		t.Error("the page still says it is confirmed")
	}
}
