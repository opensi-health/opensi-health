package sched

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/probe"
)

const dailyCatalog = `
- slug: daily
  name: Daily
  category: llm-api
  intervals: { inference: 24h }
  monitors:
    - kind: llm.openai
      base_url: https://api.daily.test/v1
      key_env: DAILY_KEY
      models: [{ id: small, tier: cheap }]
`

func dailyBundle(t *testing.T) *config.Bundle {
	t.Helper()

	b, err := (&config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(costYAML)},
		"catalog/test.yaml": {Data: []byte(dailyCatalog)},
	}, Kinds: kinds}).Load()
	if err != nil {
		t.Fatal(err)
	}

	return b
}

// A check that is set to run once a day costs money on each call. A burst
// must not turn it into a call a minute: an incident at the provider is when
// a burst starts, and it would spend a month of calls in half an hour.
func TestACheckSetToADayIsNeverBurst(t *testing.T) {
	b := dailyBundle(t)
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	m := monitor(b, "daily", catalog.ModeInference, "small")

	s, _ := newSched(t, b, &now, map[string]string{"DAILY_KEY": "k"}, nil)
	s.MarkRun([]uint32{m.ID}, now)

	s.Adaptive().Trigger(m.ServiceID, "official_incident", now, b.Cost.Adaptive)

	if !s.Adaptive().Active(m.ServiceID, now.Add(time.Minute), b.Cost.Adaptive) {
		t.Fatal("the fixture started no burst")
	}

	if every, ok := s.Effective(m, now.Add(time.Minute)); !ok || every != 24*time.Hour {
		t.Errorf("interval during a burst = %v %v, want 24h", every, ok)
	}

	calls := 0

	for i := 1; i <= 60; i++ {
		for _, j := range s.Plan(now.Add(time.Duration(i) * time.Minute)) {
			if j.m.ID == m.ID {
				calls++
			}
		}
	}

	// The one call of the day may fall inside the hour; a burst would be 60.
	if calls > 1 {
		t.Errorf("%d calls in the hour of a burst, want at most the one of the day", calls)
	}
}

// When the one call of the day fails, the provider may be down, and one
// failed call must not be the answer for a day. The check is tried again
// after 5 minutes, then 15, then 60, and then waits for the next day. A good
// answer stops the retries. An answer about our own key starts none.
func TestAFailedDailyCheckIsRetriedOnAFixedLadder(t *testing.T) {
	start := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	// run plays the minutes after one failed call at start and returns the
	// minutes, counted from start, at which the check was planned again.
	// answer says what each planned call returns.
	run := func(first probe.ErrClass, answer func(n int) probe.ErrClass) []int {
		t.Helper()

		b := dailyBundle(t)
		now := start
		m := monitor(b, "daily", catalog.ModeInference, "small")

		s, _ := newSched(t, b, &now, map[string]string{"DAILY_KEY": "k"}, nil)
		s.MarkRun([]uint32{m.ID}, start)
		s.observe(m, probe.Result{MonitorID: m.ID, Class: first, At: start})

		var at []int

		for i := 1; i <= 6*60; i++ {
			when := start.Add(time.Duration(i) * time.Minute)

			// The regular call of the day is not a retry: stop before it.
			if len(Offsets(m.ID, 24*time.Hour, when.Unix()/60, false)) > 0 {
				if i < 90 {
					t.Fatalf("the regular call falls at minute %d, inside the ladder; move the start", i)
				}

				break
			}

			for _, j := range s.Plan(when) {
				if j.m.ID != m.ID {
					continue
				}

				at = append(at, i)
				s.observe(m, probe.Result{MonitorID: m.ID, Class: answer(len(at)), At: when})
			}
		}

		return at
	}

	always := func(c probe.ErrClass) func(int) probe.ErrClass { return func(int) probe.ErrClass { return c } }

	// The provider stays down: three retries, 5, 15 and 60 minutes apart.
	if got := run(probe.Timeout, always(probe.ServerError)); len(got) != 3 || got[0] != 5 || got[1] != 20 || got[2] != 80 {
		t.Errorf("retries after a failure at minutes %v, want [5 20 80]", got)
	}

	// The first retry is answered well: no second one.
	if got := run(probe.ServerError, always(probe.OK)); len(got) != 1 || got[0] != 5 {
		t.Errorf("retries when the first one succeeds at minutes %v, want [5]", got)
	}

	// The key is refused: that says nothing about the provider. No retry.
	if got := run(probe.AuthError, always(probe.AuthError)); len(got) != 0 {
		t.Errorf("retries after a refused key at minutes %v, want none", got)
	}

	// A 429, or a reply cut off before any word, is not stored: without a
	// retry the day would hold no result of the check at all (I43).
	for _, c := range []probe.ErrClass{probe.RateLimited, probe.Inconclusive} {
		if got := run(c, always(probe.OK)); len(got) != 1 || got[0] != 5 {
			t.Errorf("retries after %v at minutes %v, want [5]", c, got)
		}

		if got := run(c, always(c)); len(got) != 3 || got[0] != 5 || got[1] != 20 || got[2] != 80 {
			t.Errorf("retries after %v that keeps coming at minutes %v, want [5 20 80]", c, got)
		}
	}

	// A good call starts no retry.
	if got := run(probe.OK, always(probe.OK)); len(got) != 0 {
		t.Errorf("retries after a good call at minutes %v, want none", got)
	}
}

// A check that runs every few minutes is not retried on the ladder: its next
// regular call is the retry.
func TestAFrequentCheckHasNoLadder(t *testing.T) {
	b := bundle(t, costYAML)
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	m := monitor(b, "acme", catalog.ModeInference, "small")

	s, _ := newSched(t, b, &now, map[string]string{"ACME_KEY": "k"}, nil)
	s.MarkRun([]uint32{m.ID}, now)
	s.observe(m, probe.Result{MonitorID: m.ID, Class: probe.ServerError, At: now})

	if s.retrying(m.ID) {
		t.Error("a check that runs every 5 minutes was put on the daily retry ladder")
	}
}

// A check the operator switched off is in the catalog and is never run: not
// at start, when a check that has never run is otherwise due at once, and not
// in a burst.
func TestACheckThatIsOffNeverRuns(t *testing.T) {
	b := bundle(t, costYAML)
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	big := monitor(b, "acme", catalog.ModeInference, "big")
	big.Every = catalog.Off

	s, _ := newSched(t, b, &now, map[string]string{"ACME_KEY": "k"}, nil)
	s.Adaptive().Trigger(big.ServiceID, "official_incident", now, b.Cost.Adaptive)

	if every, ok := s.Effective(big, now); ok {
		t.Errorf("a check that is off has an interval: %v", every)
	}

	for i := range 120 {
		for _, j := range s.Plan(now.Add(time.Duration(i) * time.Minute)) {
			if j.m.ID == big.ID {
				t.Fatalf("a check that is off was planned at minute %d", i)
			}
		}
	}
}

// A key that the provider refuses is written to the log once, by the name of
// its setting and never by its value, and once more when it is accepted
// again. Without the line nobody can tell a refused key from a missing one:
// the public pages show neither.
func TestARefusedKeyIsLoggedOnceByName(t *testing.T) {
	b := bundle(t, costYAML)
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	const secret = "sk-test-do-not-log-me"

	var lines []string

	s, _ := newSched(t, b, &now, map[string]string{"ACME_KEY": secret}, nil)
	s.o.Logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	s.o.Infof = s.o.Logf

	small := monitor(b, "acme", catalog.ModeInference, "small")
	live := monitor(b, "acme", catalog.ModeLiveness, "")

	s.observe(live, probe.Result{MonitorID: live.ID, Class: probe.AuthError, HTTP: 401, At: now})
	s.observe(live, probe.Result{MonitorID: live.ID, Class: probe.AuthError, HTTP: 401, At: now.Add(time.Minute)})
	s.observe(small, probe.Result{MonitorID: small.ID, Class: probe.AuthError, HTTP: 401, At: now.Add(time.Minute)})

	if len(lines) != 2 {
		t.Fatalf("%d lines for two monitors refused, want one each: %q", len(lines), lines)
	}

	for _, l := range lines {
		if !strings.Contains(l, "ACME_KEY") || !strings.Contains(l, "401") || !strings.Contains(l, "refused") || !strings.Contains(l, "acme") {
			t.Errorf("the line does not name the setting, the service and the answer: %q", l)
		}

		if strings.Contains(l, secret) {
			t.Errorf("the line holds the key itself: %q", l)
		}
	}

	s.observe(live, probe.Result{MonitorID: live.ID, Class: probe.OK, HTTP: 200, At: now.Add(2 * time.Minute)})

	if len(lines) != 3 || !strings.Contains(lines[2], "ACME_KEY") || !strings.Contains(lines[2], "accepted") {
		t.Errorf("no line when the key is accepted again: %q", lines)
	}

	// A good answer with no refusal before it writes nothing.
	s.observe(live, probe.Result{MonitorID: live.ID, Class: probe.OK, HTTP: 200, At: now.Add(3 * time.Minute)})

	if len(lines) != 3 {
		t.Errorf("a good answer wrote a line: %q", lines)
	}
}
