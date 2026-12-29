// Package engine turns probe results into the status of every service. It
// keeps 30 minutes of results per monitor in memory, evaluates a 5-minute
// window against the status rules, fuses the three signals (measured,
// official, crowd) and publishes an immutable Snapshot that page and API
// handlers read. Nothing on this path touches MySQL.
package engine

import (
	"sort"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Tunables of the status rules.
const (
	RingSpan   = 30 * time.Minute
	WindowSpan = 5 * time.Minute

	OperationalSuccess = 0.98
	DegradedSuccess    = 0.90
	PartialSuccess     = 0.50
	BadResponseLimit   = 0.02
	LatencyFactor      = 2.0
	// MajorStreak is how many consecutive windows under PartialSuccess make a
	// major outage.
	MajorStreak = 3
	// MinFailures is how many failed calls a window needs before its success
	// rate is believed. At a lean cadence a window holds one or two results,
	// and a single failed call would otherwise read as "0% success". A slow
	// call counts the same way: it takes two to call a model slow.
	MinFailures = 2
)

// Window is the summary of one monitor over WindowSpan.
type Window struct {
	N       int     // results that say something about the provider
	OK      int     // of those, successes
	BadResp int     // of those, replies that came back wrong
	Ours    int     // results left out because they were ours (401, 402, 403, 429, inconclusive, excused)
	Success float64 // OK / N; 0 when N is 0
	HasTTFT bool
	P50     time.Duration // TTFT percentiles over successes
	P95     time.Duration
	Second  time.Duration // the second slowest TTFT; 0 with fewer than two
	Latest  time.Time     // time of the newest result in the window
}

// Compute summarises the results at or after from. Results where the failure
// was on our side of the call are counted in Ours and otherwise ignored: a
// rejected key says nothing about whether the provider is up.
func Compute(results []probe.Result, from time.Time) Window {
	var (
		w     Window
		ttfts []time.Duration
	)

	for i := range results {
		r := &results[i]
		if r.At.Before(from) {
			continue
		}

		if r.At.After(w.Latest) {
			w.Latest = r.At
		}

		if r.Class.Ours() {
			w.Ours++
			continue
		}

		w.N++

		switch r.Class {
		case probe.OK:
			w.OK++

			if r.TTFT > 0 {
				ttfts = append(ttfts, r.TTFT)
			}
		case probe.BadResponse:
			w.BadResp++
		}
	}

	if w.N > 0 {
		w.Success = float64(w.OK) / float64(w.N)
	}

	if len(ttfts) > 0 {
		w.HasTTFT = true
		w.P50 = Percentile(ttfts, 0.50)
		w.P95 = Percentile(ttfts, 0.95)

		// Percentile sorted them.
		if n := len(ttfts); n > 1 {
			w.Second = ttfts[n-2]
		}
	}

	return w
}

// Percentile returns the nearest-rank percentile. It sorts its argument.
func Percentile(d []time.Duration, p float64) time.Duration {
	if len(d) == 0 {
		return 0
	}

	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })

	rank := int(p*float64(len(d)) + 0.999999)
	if rank < 1 {
		rank = 1
	}

	if rank > len(d) {
		rank = len(d)
	}

	return d[rank-1]
}

// slow reports whether a first token took longer than the latency rule allows.
// Without a baseline nothing is slow.
func slow(ttft, baseline time.Duration) bool {
	return baseline > 0 && float64(ttft) > LatencyFactor*float64(baseline)
}

// lone reports whether a window rests on one bad call, or on one slow one:
// too little to judge by, so that the calls before it have to be asked.
func lone(w Window, baseline time.Duration) bool {
	return w.N > 0 && w.N < MinFailures && (w.OK < w.N || slow(w.P95, baseline))
}

// RuleInput is everything a status decision depends on.
type RuleInput struct {
	Window Window
	// Baseline is the monitor's 7-day p95 TTFT; zero means "not known yet",
	// in which case latency is not judged.
	Baseline time.Duration
	// Streak is the number of consecutive windows, including this one, with
	// success under PartialSuccess.
	Streak int
	// LivenessOnly is set when the monitor carries no inference data. Such a
	// monitor can say Operational or Major outage and nothing in between:
	// judging latency or partial failure needs real inference calls.
	LivenessOnly bool
}

// Rule applies the status table.
//
//	Operational     success >= 98% and p95 TTFT <= 2x baseline
//	Degraded        90-98% success, or p95 > 2x baseline, or bad responses > 2%
//	Partial outage  50-90% success
//	Major outage    under 50% success for 3 consecutive windows
func Rule(in RuleInput) status.Status {
	w := in.Window
	if w.N == 0 {
		return status.NoData
	}

	// One failed call is noise, not a status. It still starts an adaptive
	// burst, so a real problem produces its second failure within a minute.
	failing := w.N-w.OK >= MinFailures

	if failing && w.Success < PartialSuccess {
		if in.Streak >= MajorStreak {
			return status.Major
		}

		if in.LivenessOnly {
			return status.Operational
		}

		return status.Partial
	}

	if in.LivenessOnly {
		return status.Operational
	}

	if failing && w.Success < DegradedSuccess {
		return status.Partial
	}

	if failing && w.Success < OperationalSuccess {
		return status.Degraded
	}

	if w.HasTTFT && slow(w.P95, in.Baseline) && slow(w.Second, in.Baseline) {
		return status.Degraded
	}

	if w.BadResp >= MinFailures && float64(w.BadResp)/float64(w.N) > BadResponseLimit {
		return status.Degraded
	}

	return status.Operational
}

// Combine gives the measured status of a service from its monitors.
//
// primary holds the statuses of the monitors that carry the judgement:
// inference monitors when any has data, otherwise liveness and http checks.
// liveness is the worst liveness status. "Only some models failing" is a
// partial outage; every model failing is a major outage.
func Combine(primary []status.Status, liveness status.Status) status.Status {
	var n, major, partial, degraded int

	for _, s := range primary {
		if s == status.NoData {
			continue
		}

		n++

		switch s {
		case status.Major:
			major++
		case status.Partial:
			partial++
		case status.Degraded:
			degraded++
		}
	}

	// With no inference data the liveness checks are all there is.
	if n == 0 {
		return liveness
	}

	out := status.NoData

	switch {
	case major == n:
		out = status.Major
	case major > 0 || partial > 0:
		out = status.Partial
	case degraded > 0:
		out = status.Degraded
	default:
		out = status.Operational
	}

	// The API being unreachable outright is at least a partial outage even if
	// the last inference calls happened to pass.
	if liveness == status.Major && out < status.Partial {
		out = status.Partial
	}

	return out
}

// OfficialStatus maps a vendor page state to our statuses. Scheduled
// maintenance is planned work the provider announced, not a problem: it is
// operational, opens no incident and is not counted among the services with
// a problem. The view says that maintenance is running (Service.Maintenance).
func OfficialStatus(state string) status.Status {
	switch state {
	case probe.OfficialOperational, probe.OfficialMaintenance:
		return status.Operational
	case probe.OfficialDegraded:
		return status.Degraded
	case probe.OfficialPartial:
		return status.Partial
	case probe.OfficialMajor:
		return status.Major
	}

	return status.NoData
}

// Fuse picks the headline status of a service from its signals.
//
//   - With one reading, measured or official, that reading is the headline.
//   - With both, the worse of the two is: a provider that reports a problem
//     has one, even when our calls are answered, and a problem we measure is
//     one, even when the provider's page reports none. The page says what
//     each of them says (web.verdictOf); the headline never hides a problem
//     that either of them reports.
//   - When both say the same, the headline is credited to our measurement.
//   - A crowd spike never declares an outage; it only raises a flag.
//
// A check of a public website is neither: a website that answers is not the
// product working, so its result never gets here (Engine.evalService).
func Fuse(measured, official status.Status) (headline status.Status, source string) {
	switch {
	case measured == status.NoData && official == status.NoData:
		return status.NoData, SourceNone
	case measured == status.NoData || official > measured:
		return official, SourceOfficial
	}

	return measured, SourceMeasured
}

// Headline sources.
const (
	SourceMeasured = "measured"
	SourceOfficial = "official"
	SourceNone     = "none"
)

// Gateway gives the measured status of a gateway from its models grouped by
// the provider behind them. A gateway is not down because one upstream is:
// when a single provider's models fail and the others pass, the fault is
// upstream and the gateway stays operational. It is the gateway's problem
// when at least two providers, and at least half of them, are failing.
func Gateway(byProvider map[string][]status.Status, liveness status.Status) status.Status {
	var (
		all         []status.Status
		groups, bad int
		healthy     []status.Status
	)

	for _, ss := range byProvider {
		g := Combine(ss, status.NoData)
		if g == status.NoData {
			continue
		}

		groups++
		all = append(all, ss...)

		if g.Bad() {
			bad++
		} else {
			healthy = append(healthy, ss...)
		}
	}

	if bad >= 2 && 2*bad >= groups {
		return Combine(all, liveness)
	}

	return Combine(healthy, liveness)
}
