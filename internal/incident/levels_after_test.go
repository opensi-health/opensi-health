package incident

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/status"
)

// L1: ours, dated from what only our calls saw while the page's incident was
// closing, holds no level for that time: what they found until it opened is not
// recorded.
func TestL1ATakenOverStartHasNoLevelOfItsOwn(t *testing.T) {
	k := newKept()
	for i := range 3 {
		k.step(world{page: status.Major, calls: status.Major}, true, i)
	}

	for i := 3; i < 16; i++ {
		k.step(world{page: status.Operational, calls: status.Partial}, true, i)
	}

	ours := k.ours()
	if len(ours) != 1 || ours[0].StartedAt != at(3) || ours[0].Severity != status.Partial {
		t.Fatalf("ours %+v", ours)
	}

	o := ours[0]
	if opened := o.Detail.Timeline[len(o.Detail.Timeline)-1].At; opened.Sub(o.StartedAt) <= takenSlack {
		t.Fatalf("opened %s after its start: the test wants a long wait", opened.Sub(o.StartedAt))
	}

	got := LevelsIn([]*Incident{&o}, at(0), at(60), at(20), nil)
	if got.Known || got.Worst != status.Partial || o.OneLevel() || o.LevelWord() != "Partial outage now" && o.LevelWord() != "Partial outage at its worst" {
		t.Errorf("%+v, %q", got, o.LevelWord())
	}
}

// L1: a level read after a time without a reading of the incident is not given
// that time, whether it changed or not.
func TestL1ALevelNotReadForAWhileIsNotGuessed(t *testing.T) {
	for _, after := range []status.Status{status.Partial, status.Major} {
		for _, lists := range []bool{true, false} {
			k := newKept()
			for i := range 4 {
				k.step(world{page: status.Major, calls: status.Major}, lists, i)
			}

			for i := 4; i < 40; i++ {
				k.step(world{page: status.NoData, calls: status.NoData}, lists, i)
			}

			for i := 40; i < 43; i++ {
				k.step(world{page: after, calls: after}, lists, i)
			}

			for _, inc := range k.stored {
				got := LevelsIn([]*Incident{&inc}, at(0), at(60), at(43), nil)
				if got.Known || inc.OneLevel() || !inc.Detail.LevelGap {
					t.Errorf("%s after, lists %v: %+v, gap %v", after, lists, got, inc.Detail.LevelGap)
				}
			}
		}
	}
}

// L1: whatever the page and our calls do, with restarts: where the record is
// taken to hold the levels, each minute has the level the incident was shown
// at then, and a day's levels add up to its total, no longer than the day.
func TestL1LevelsAreTheOnesShownAtTheTime(t *testing.T) {
	levels := []status.Status{status.Operational, status.Degraded, status.Partial, status.Major, status.NoData}
	known, unknown, wrong := 0, 0, 0

	for seed := range 4000 {
		r := rand.New(rand.NewPCG(uint64(seed), 1))
		lists := r.IntN(2) == 0
		k := newKept()
		shown := map[uint64]map[int]status.Status{}

		var w world

		end := 60 + r.IntN(240)
		for i, hold := 0, 0; i < end; i, hold = i+1, hold-1 {
			if hold <= 0 {
				w = world{page: levels[r.IntN(len(levels))], calls: levels[r.IntN(len(levels))], ids: uint8(r.IntN(4))}
				hold = 1 + r.IntN(20)
			}

			if r.IntN(150) == 0 {
				k.restart()
			}

			k.step(w, lists, i)

			for id, inc := range k.stored {
				if level, ok := inc.LevelNow(); ok {
					if shown[id] == nil {
						shown[id] = map[int]status.Status{}
					}

					shown[id][i] = level
				}
			}
		}

		var all []*Incident

		for id, inc := range k.stored {
			all = append(all, &inc)

			spans, ok := inc.levels(at(end), nil)
			if !ok {
				unknown++
				continue
			}

			known++

			for min, level := range shown[id] {
				n := slices.IndexFunc(spans, func(s levelSpan) bool { return !at(min).Before(s.From) && at(min).Before(s.To) })
				if n >= 0 && spans[n].Level != level {
					if wrong++; wrong <= 5 {
						t.Errorf("seed %d, minute %d: %s was shown, the record says %s\n%s", seed, min, level, spans[n].Level, timeline(inc))
					}
				}
			}
		}

		day := at(0).Truncate(24 * time.Hour)
		for _, d := range []time.Time{day, day.Add(24 * time.Hour)} {
			got := LevelsIn(all, d, d.Add(24*time.Hour), at(end), nil)

			var sum time.Duration
			for _, s := range got.Shares {
				sum += s.Time
			}

			if got.Known && sum != got.Total || got.Total > 24*time.Hour {
				t.Errorf("seed %d: the levels add up to %s of %s", seed, sum, got.Total)
			}
		}
	}

	t.Logf("known %d, unknown %d, wrong minutes %d", known, unknown, wrong)
}

// L1: an incident that runs over midnight gives each day its own levels.
func TestL1ADayAtMidnightHoldsItsOwnLevels(t *testing.T) {
	midnight := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	from := midnight.Add(-2 * time.Hour)
	inc := closedAs(status.Major, status.Operational, from, midnight.Add(3*time.Hour), turned(midnight.Add(time.Hour), "a partial outage"))
	inc.Detail.OpenedLevel = "major-outage"

	for d, want := range map[time.Time]string{
		midnight.Add(-24 * time.Hour): "major outage for 2 h",
		midnight:                      "major outage for 1 h and partial outage for 2 h",
	} {
		if got := LevelsIn([]*Incident{inc}, d, d.Add(24*time.Hour), midnight.Add(5*time.Hour), nil).Words(); got != want {
			t.Errorf("%s: %q, want %q", d.Format("2 Jan"), got, want)
		}
	}
}
