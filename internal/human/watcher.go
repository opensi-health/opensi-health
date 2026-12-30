package human

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/store"
)

const (
	anytime   = "any"
	saturday  = "sat"
	morning   = "nine"
	preferred = "sat-nine"
)

func matches(schedule string, t time.Time) bool {
	t = t.In(ist)
	sat := t.Weekday() == time.Saturday
	nine := t.Hour() == 9 && t.Minute() <= 45
	return schedule == anytime || schedule == saturday && sat || schedule == morning && nine || schedule == preferred && (sat || nine)
}

func (s slot) key(user uint64) [32]byte {
	return sha256.Sum256(fmt.Appendf(nil, "%d/%s/%s", user, s.Doctor, s.Start.In(ist).Format(time.DateTime)))
}

// freeBucket is where the one free email of an account is counted.
const freeBucket = "free"

func allowance(now, expires time.Time) (string, int) {
	if now.Before(expires) {
		return now.In(ist).Format(time.DateOnly), 10
	}
	return freeBucket, 1
}

// plan is what a person may still be sent. An admin on a trial has what a pass
// gives: after one free email there would be nothing left to try.
func (h *Handler) plan(ctx context.Context, user uint64, now time.Time) (expires time.Time, bucket string, limit int, used []int, err error) {
	if h.only != nil {
		expires = now.AddDate(0, 0, 1)
	} else if expires, err = h.db.HumanExpiry(ctx, user, h.accounts.Billing.DodoTesting()); err != nil {
		return
	}
	bucket, limit = allowance(now, expires)
	used, err = h.db.HumanUsed(ctx, user, bucket)
	return
}

// feedError is a scan that failed. Its text names nobody, so it is logged whole;
// any other error may quote a row and is logged by its type.
type feedError struct{ error }

// mailError is an email that did not go out.
type mailError struct{ error }

func (e mailError) Unwrap() error { return e.error }

// Tick is the only upstream entry point. A page visit only signals demand.
// The database lease also limits calls across restarts and replicas.
func (h *Handler) Tick(job *gofr.Context) {
	ctx, cancel := context.WithTimeout(job, 105*time.Second)
	defer cancel()
	err := h.tick(ctx)
	var (
		feed feedError
		mail mailError
	)
	switch {
	case errors.As(err, &mail):
		job.Logger.Errorf("human: could not send an appointment email (%T)", mail.error)
	case errors.As(err, &feed):
		job.Logger.Errorf("human: could not read the appointment source: %v", feed)
	case err != nil:
		job.Logger.Errorf("human: appointment update failed (%T)", err)
	}
}

// last puts the reading that the database holds on the page.
func (h *Handler) last(ctx context.Context) (old snapshot, failures, minutes int, err error) {
	raw, failures, minutes, err := h.db.HumanFeed(ctx)
	if err == nil && len(raw) > 0 {
		err = json.Unmarshal(raw, &old)
	}
	if err == nil {
		h.view.Store(&view{old, failures > 0, minutes, true})
	}
	return
}

func (h *Handler) tick(ctx context.Context) error {
	now := time.Now()
	old, failures, minutes, err := h.last(ctx)
	if err != nil {
		return err
	}
	if err = h.db.TidyHuman(ctx, now); err != nil {
		return err
	}
	if minutes == 0 {
		return nil
	}
	var watches []store.HumanWatch
	if h.mails() {
		watches, err = h.db.HumanAudience(ctx, h.accounts.Billing.DodoTesting(), now, now.In(ist).Format(time.DateOnly))
		if err != nil {
			return err
		}
	}
	if watches, err = h.heard(ctx, watches, now); err != nil {
		return err
	}
	if len(watches) == 0 && (now.Unix()-h.visited.Load() > 600 || now.Sub(old.Checked) < quiet) {
		return nil
	}
	ok, err := h.db.ClaimHumanScan(ctx)
	if err != nil || !ok {
		return err
	}

	src := source{client: h.client, standIn: h.standIn, about: h.about()}
	limited, stop := context.WithTimeout(ctx, 52*time.Second)
	fresh, err := src.scan(limited, now, old)
	stop()
	if err != nil {
		// The page says why, also after a restart.
		old.Refused = src.refused
		h.view.Store(&view{old, true, minutes, true})
		raw, bad := json.Marshal(old)
		if bad != nil {
			return bad
		}
		if save := h.db.FinishHumanScan(ctx, raw, true, backoff(failures, src.pause)); save != nil {
			return save
		}
		return feedError{err}
	}
	raw, err := json.Marshal(fresh)
	if err != nil {
		return err
	}
	if err = h.db.FinishHumanScan(ctx, raw, false, spacing); err != nil {
		return err
	}
	h.view.Store(&view{fresh, false, minutes, true})
	return h.dispatch(ctx, fresh, watches)
}

// about is a page of ours that is there for whoever reads the provider's log.
func (h *Handler) about() string {
	if h.only != nil {
		return "/contact"
	}
	return "/human"
}

// heard are the watches that count: of somebody whose page this no longer is,
// none does, so they cause no reading and no email. Nor do those of an admin who
// was sent all that a day holds, which HumanAudience knows of a pass alone.
func (h *Handler) heard(ctx context.Context, watches []store.HumanWatch, now time.Time) ([]store.HumanWatch, error) {
	if h.only == nil {
		return watches, nil
	}
	var (
		out  []store.HumanWatch
		user uint64
		room bool
	)
	for _, w := range watches {
		if !h.only(w.Email) {
			continue
		}
		if w.UserID != user {
			_, _, limit, used, err := h.plan(ctx, w.UserID, now)
			if err != nil {
				return nil, err
			}
			user, room = w.UserID, len(used) < limit
		}
		if room {
			out = append(out, w)
		}
	}
	return out, nil
}

// errNoRoom is a day whose emails about appointments are used up.
var errNoRoom = errors.New("no appointment email is left today")

// tooMany is how many emails in a row may fail before the rest wait for the next
// minute: the mail service is then the trouble, not one address.
const tooMany = 3

// notice is how long before it starts a time is still worth an email: nobody
// gets to the hospital for one that is about to begin.
const notice = 2 * time.Hour

// refusedAddress reports an email the mail service will never take, whatever the
// next one meets.
func refusedAddress(err error) bool {
	var r *account.Refused
	return errors.As(err, &r) && (r.Status == http.StatusBadRequest || r.Status == http.StatusUnprocessableEntity)
}

func (h *Handler) dispatch(ctx context.Context, fresh snapshot, watches []store.HumanWatch) error {
	docs := map[string]doctor{}
	for _, d := range fresh.Doctors {
		docs[d.ID] = d
	}
	var first error
	failed := 0
	for len(watches) > 0 && failed < tooMany && ctx.Err() == nil {
		n := 1
		for n < len(watches) && watches[n].UserID == watches[0].UserID {
			n++
		}
		err := h.deliver(ctx, watches[:n], docs, fresh.Slots)
		if errors.Is(err, errNoRoom) {
			return first
		}
		// One person's trouble keeps nobody else's email back.
		switch {
		case err == nil:
			failed = 0
		case !refusedAddress(err):
			failed++
		}
		if first == nil {
			first = err
		}
		watches = watches[n:]
	}
	return first
}

// opening is a time that is due to somebody, and the watch that asked for it.
type opening struct {
	slot
	rule store.HumanWatch
}

// due are the times that suit the watches of one person, the earliest first. The
// one free email is for news, and so is what an admin on a trial gets: a time that opened after its watch was saved. The
// two weeks that we read also move on, and bring times that were perhaps open all
// along. Those are news only once nothing is left of what was listed when the
// watch was saved: before that the person could have had an earlier one.
func due(rules []store.HumanWatch, docs map[string]doctor, slots []slot, news bool, now time.Time) []opening {
	suits := func(w store.HumanWatch, s slot) bool {
		return !s.Start.Before(now.Add(notice)) && (w.Target == s.Doctor || w.Target == specialtyTarget+docs[s.Doctor].Specialty) && matches(w.Schedule, s.Start)
	}
	seen := make([]bool, len(rules))
	for i, w := range rules {
		seen[i] = slices.ContainsFunc(slots, func(s slot) bool { return suits(w, s) && !s.openedAfter(w.Since) })
	}
	var out []opening
	for _, s := range slots {
		for i, w := range rules {
			if suits(w, s) && (!news || s.openedAfter(w.Since) && !(s.Entered && seen[i])) {
				out = append(out, opening{s, w})
				break
			}
		}
	}
	return out
}

// deliver sends one person one email with every opening that is due to them now:
// who follows a whole specialty would otherwise get ten in a minute.
func (h *Handler) deliver(ctx context.Context, rules []store.HumanWatch, docs map[string]doctor, slots []slot) error {
	user := rules[0].UserID
	expires, bucket, limit, used, err := h.plan(ctx, user, time.Now())
	if err != nil || len(used) >= limit {
		return err
	}
	// The places that are left today. A claim that was taken back leaves a gap.
	var left []int
	for n := 1; n <= limit; n++ {
		if !slices.Contains(used, n) {
			left = append(left, n)
		}
	}
	var (
		open     []slot
		keys     [][32]byte
		giveBack func()
	)
	for _, o := range due(rules, docs, slots, bucket == freeBucket || h.only != nil, time.Now()) {
		now := time.Now()
		if current, _ := allowance(now, expires); len(open) == len(left) || bucket != current {
			break
		}
		if giveBack == nil {
			var ok bool
			if giveBack, ok = h.budget.TakeAppointment(ctx); !ok {
				return errNoRoom
			}
		}
		key := o.key(user)
		var claimed bool
		if claimed, err = h.db.ClaimHumanMail(ctx, o.rule, key, bucket, left[len(open)], now); err != nil {
			break
		}
		if claimed {
			open, keys = append(open, o.slot), append(keys, key)
		}
	}
	if len(open) == 0 {
		if giveBack != nil {
			giveBack()
		}
		return err
	}
	// An email that is on its way is finished, and what became of it is written
	// down, even if the server is stopping.
	after, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if err == nil {
		if err = h.accounts.Mailer.Send(after, openingsMail(rules[0].Email, h.base, docs, open, bucket == freeBucket)); err != nil {
			err = mailError{err}
		}
	}
	if err == nil {
		at := time.Now()
		if err = h.db.SentHumanMail(after, user, keys, at); err != nil {
			// Unwritten, it would go again in ten minutes.
			err = h.db.SentHumanMail(after, user, keys, at)
		}
		return err
	}
	giveBack()
	if release := h.db.ReleaseHumanMail(after, user, keys); release != nil {
		return release
	}
	return err
}
