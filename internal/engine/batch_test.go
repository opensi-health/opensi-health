package engine

import (
	"math/rand/v2"
	"reflect"
	"testing"
	"time"
)

// AddMinutes must leave every grain as AddMinute would, one minute at a time.
func TestAddMinutesIsAddMinuteForMany(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	from := time.Date(2026, 9, 1, 11, 37, 0, 0, time.UTC)
	to := from.Add(75 * time.Hour) // three days and three hours
	one, many := NewHistory(), NewHistory()

	var batch []MonitorMinute

	for at := from; at.Before(to); at = at.Add(time.Minute) {
		for id := uint32(1); id <= 3; id++ {
			if r.IntN(5) == 0 {
				continue
			}

			n := r.Uint32N(4)
			b := Bucket{At: at, N: n, OK: r.Uint32N(n + 1), P50: r.Uint32N(900), P95: r.Uint32N(2000), T50: r.Uint32N(900), T95: r.Uint32N(3000), T99: r.Uint32N(5000)}
			one.AddMinute(id, b)
			batch = append(batch, MonitorMinute{Monitor: id, Bucket: b})
		}

		if at.Minute() == 0 {
			many.AddMinutes(batch)
			batch = batch[:0]
		}
	}

	many.AddMinutes(batch)

	for _, grain := range []string{Grain1m, Grain1h, Grain1d} {
		for id := uint32(1); id <= 3; id++ {
			want := one.Span(id, grain, from.Add(-48*time.Hour), to.Add(48*time.Hour))
			got := many.Span(id, grain, from.Add(-48*time.Hour), to.Add(48*time.Hour))

			if len(want) == 0 || !reflect.DeepEqual(got, want) {
				t.Fatalf("monitor %d, grain %s: %d buckets, want %d, and the same ones", id, grain, len(got), len(want))
			}
		}
	}
}

// A view that is kept must be dropped by everything that changes a count.
func TestCrowdViewFollowsEveryChange(t *testing.T) {
	now := time.Date(2026, 10, 4, 15, 2, 0, 0, time.UTC)
	c := NewCrowd()

	want := func(step string, at time.Time, lastHour int) {
		t.Helper()

		if got := c.View(7, at).LastHour; got != lastHour {
			t.Fatalf("after %s: %d reports in the last hour, want %d", step, got, lastHour)
		}
	}

	want("nothing", now, 0)
	c.Add(7, 3, now)
	want("Add", now, 3)
	c.Remove(7, now)
	want("Remove", now, 2)
	c.Load(7, now.Add(-10*time.Minute), 5)
	want("Load", now, 7)
	want("a later five minutes", now.Add(time.Hour), 0)
	want("going back", now, 7)
	c.Drain(now.Add(30 * 24 * time.Hour))
	want("Drain forgot the week", now, 0)
}
