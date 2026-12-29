package engine

import (
	"math"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/status"
)

// closer is the burst interval of a model check that is also made more closely
// while there is a problem, else 0: adaptive checks are on, it is not one that
// runs rarely on purpose, and the burst interval is shorter than its own. Both
// are taken as the schedule keeps them (sched.Whole).
func closer(b *config.Bundle, m *catalog.Monitor) time.Duration {
	a := b.Cost.Adaptive
	burst := sched.Whole(a.BurstEvery.D())
	if !a.Enabled || b.Sparse(m) || sched.Whole(b.Interval(m)) <= burst {
		return 0
	}

	return burst
}

// StatedEvery is the interval a page states for one model's calls: the
// model's own, else its tier's on the profile.
func StatedEvery(m *Model, p config.Profile) time.Duration {
	if m.Monitor.Every > 0 {
		return m.Monitor.Every
	}

	if m.Monitor.Tier == catalog.TierFlagship {
		return p.Flagship.D()
	}

	return p.Inference.D()
}

// RealCall reports whether a model's latest result is a call of ours that
// really ran: it has a status, its key is here, the operator has not
// switched it off, and the simulator did not make it up. Sample data stands
// in for calls on a preview; it is not a call.
func RealCall(m *Model) bool {
	return m != nil && m.Monitor != nil && !m.Sample && !m.NotMonitored && m.Status != status.NoData && !m.Monitor.Off()
}

// BudgetHolds reports whether the daily budget holds a whole day of the real
// calls at the intervals the pages state for them (StatedEvery), each at the
// most it can cost (sched.Ceiling). A model reached directly and through a
// gateway is one model, counted once. While it does not hold, the scheduler
// stops these calls part way through the day, so "every 5 min" would be
// false: the pages then say that no model calls run (I29).
func BudgetHolds(s *Snapshot, cost *config.Cost) bool {
	p := cost.Active()
	seen := map[uint32]bool{}
	day, any := 0.0, false

	for _, v := range s.Services {
		for _, m := range v.Models {
			if !RealCall(m) || seen[m.Monitor.ID] {
				continue
			}

			seen[m.Monitor.ID] = true
			any = true

			every := StatedEvery(m, p)
			if every <= 0 {
				return false
			}

			perDay := math.Ceil(float64(24*time.Hour) / float64(every))
			day += sched.Ceiling(m.Monitor, cost) * perDay
		}
	}

	return any && cost.Cost.DailyBudgetUSD > 0 && day <= cost.Cost.DailyBudgetUSD*(1+1e-9)
}
