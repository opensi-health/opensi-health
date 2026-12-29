package account

import (
	"context"
	"errors"
	"time"

	"github.com/opensi-health/opensi-health/internal/sponsor"
	"github.com/opensi-health/opensi-health/internal/store"
)

// What happens to the sponsors' signs with nobody pressing anything: money that
// is owed goes back, the operators hear of a sign that goes up, and each
// sponsor's website is looked at again.

const (
	sponsorLooks = 2                // websites looked at in one run
	refundAsks   = 15 * time.Minute // between two looks at a refund under way
	stuckRefund  = "The 30 days in which Dodo Payments takes a refund are over. Pay it back another way."
)

// Work is the minute job.
func (s *Sponsors) Work(ctx context.Context, stop <-chan struct{}) error {
	if !s.working.TryLock() {
		return nil
	}
	defer s.working.Unlock()

	// What another instance or a request changed since the last minute counts.
	if err := s.Load(ctx); err != nil {
		return err
	}

	return errors.Join(s.payBack(ctx, stop), s.tellLit(ctx), s.lookAtSites(ctx, stop))
}

// payBack sends what is owed, and asks what became of what was sent.
func (s *Sponsors) payBack(ctx context.Context, stop <-chan struct{}) error {
	open, err := s.repo.OpenSponsorRefunds(ctx)
	if err != nil {
		return err
	}

	var failed error

	for _, r := range open {
		if stopped(ctx, stop) {
			break
		}

		switch r.State {
		case store.RefundOwed:
			if !r.NextAt.After(s.now()) {
				err = s.sendOwed(ctx, r)
			}
		case store.RefundAsked, store.RefundSent:
			if now := s.now(); now.Sub(r.PressedAt) > refundAsks && now.Sub(s.looked[r.ID]) > refundAsks {
				s.looked[r.ID] = now
				err = s.lookAtRefund(ctx, r.ID)
			}
		}

		// One in the other mode of Dodo waits until that is back.
		if err != nil && !errors.Is(err, errSponsorMode) && !errors.Is(err, errSponsorPressed) {
			failed = errors.Join(failed, err)
		}

		err = nil
	}

	return failed
}

func (s *Sponsors) sendOwed(ctx context.Context, r store.SponsorRefund) error {
	_, p, err := s.refund(ctx, r.ID)
	if err != nil {
		return err
	}

	if s.now().Before(p.PaidAt.Add(sponsorRefundIn)) {
		return s.pressRefund(ctx, r.ID)
	}

	r.State, r.Note = store.RefundFailed, stuckRefund
	_, err = s.repo.MoveSponsorRefund(ctx, r, []string{store.RefundOwed}, "stuck", s.now())

	return err
}

// tellLit owes the operators the email about a sign that went up on its date. One
// that goes up with its payment has it already.
func (s *Sponsors) tellLit(ctx context.Context) error {
	for _, up := range s.Signs(true) {
		if s.lit[up.ID] {
			continue
		}

		if err := s.repo.OwedSponsorMail(ctx, up.ID, "lit", s.now()); err != nil {
			return err
		}

		s.lit[up.ID] = true
	}

	return nil
}

func (s *Sponsors) lookAtSites(ctx context.Context, stop <-chan struct{}) error {
	set, live := s.book()
	if !set.On {
		return nil
	}

	n, changed := 0, false

	var failed error

	for _, o := range live {
		if n == sponsorLooks || stopped(ctx, stop) {
			break
		}

		if !sponsor.CheckDue(o, s.now()) || s.now().Sub(s.uncounted[o.ID]) < time.Hour {
			continue
		}

		n++

		p := s.lookAgain(ctx, o, s.check.Again)

		if p != nil && p.Fault == sponsor.Unsure {
			s.h.d.Logger.Errorf("sponsors: order %d: could not check %s: %s", o.ID, sponsorHost(o.URL), p.Text)
		}

		// While our own connection is bad a website is not to blame. Nothing is
		// counted, and it is asked again in an hour.
		if p != nil && p.Fault != sponsor.Refused && !s.trusted(s.now()) {
			s.uncounted[o.ID] = s.now()
			continue
		}

		next, mail, over := sponsor.Looked(o, p, s.now())

		ok, err := s.repo.SaveSponsorCheck(ctx, next, o.CheckedAt, mail)
		if err == nil && ok && over {
			err = s.stop(ctx, o.ID, sponsor.Unfit)
		}

		changed = true
		failed = errors.Join(failed, err)
	}

	if changed {
		s.changed(ctx)
	}

	return failed
}
