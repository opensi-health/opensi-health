// Package incident opens, updates and resolves incidents from the status the
// engine computes, and works out how far ahead of the vendor's own status
// page we were.
package incident

import (
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/status"
)

// Point is one sample of the success-rate chart on the incident page.
type Point struct {
	At      time.Time `json:"at"`
	Success float64   `json:"success"` // 0..1
}

// Entry is one line of the incident timeline.
type Entry struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
	// Tone picks the dot colour: bad, ok, official or info.
	Tone string `json:"tone"`
}

// Timeline tones.
const (
	ToneBad      = "bad"
	ToneOK       = "ok"
	ToneOfficial = "official"
	ToneInfo     = "info"
)

// Detail is everything about an incident beyond its header. It is stored in
// the `affected` JSON column.
type Detail struct {
	Models      []string `json:"models,omitempty"`  // affected model names
	Healthy     []string `json:"healthy,omitempty"` // models that stayed up
	Regions     []string `json:"regions,omitempty"`
	Timeline    []Entry  `json:"timeline,omitempty"`
	Series      []Point  `json:"series,omitempty"`
	MinSuccess  float64  `json:"min_success"`  // lowest success rate seen, 0..1
	PeakReports int      `json:"peak_reports"` // highest user reports per hour
	Sample      bool     `json:"sample,omitempty"`
	// Source is "official" for an incident opened from the provider's status
	// page alone: nothing in it was measured by us.
	Source string `json:"source,omitempty"`
	// OfficialTitle is what the provider's page called the incident, for
	// one we learned of from that page: "Service Degradation for <model>".
	// It is the provider's text, cut to officialTitleMax characters.
	OfficialTitle string `json:"official_title,omitempty"`
	// Model is the one model an incident we learned of from the provider's
	// page is about, for a provider that files an incident per model. Its
	// severity was capped at degraded: one model is not the service.
	Model string `json:"model,omitempty"`
	// OfficialResolvedAt is when the provider's page says the incident
	// ended. It is used as the end of an incident we learned of from that
	// page, and never for one we measured.
	OfficialResolvedAt time.Time `json:"official_resolved_at,omitzero"`
	// DurationSource says where the duration shown for an incident we
	// learned of from the provider's page comes from, once it is resolved:
	// DurationImpact for the window of impact the provider stated in its own
	// update (ImpactStart to ImpactEnd), DurationPosted for the time from
	// when it posted the incident to when it marked it resolved. It is empty
	// for an incident we measured.
	DurationSource string    `json:"duration_source,omitempty"`
	ImpactStart    time.Time `json:"impact_start,omitzero"`
	ImpactEnd      time.Time `json:"impact_end,omitzero"`
	// Other is set on an incident of another product on the provider's
	// status page: the page named the components it is on, and none of them
	// is this service. It holds the page's owner ("Anthropic"). Such an
	// incident is listed, and never counts against the service: not in its
	// status, uptime, incident counts or report totals.
	Other string `json:"other,omitempty"`
	// ByPage is set on an incident read from a status page shared by
	// several products before the page was split by product: it counts
	// against the service, though the page did not say which product it
	// was on.
	ByPage bool `json:"by_page,omitempty"`
	// RecoveringSince is the first reading with no problem of an open
	// incident. The incident stays open for ResolveAfter from then; a problem
	// that comes back clears it. Zero while the problem is there.
	RecoveringSince time.Time `json:"recovering_since,omitzero"`
}

// SourceOfficial is the Source of an incident we learned of from the
// provider's status page.
const SourceOfficial = "official"

// Where the duration of an incident we learned of from the provider's page
// comes from (Detail.DurationSource).
const (
	DurationImpact = "impact"
	DurationPosted = "posted"
)

// asPostedLabel follows the duration of an incident that runs from when the
// provider posted it to when it marked it resolved.
const asPostedLabel = "(as posted)"

// officialFirstLine starts the first timeline line of such an incident. It
// identifies the ones stored before Source was recorded.
const officialFirstLine = "The official status page reports "

// FromOfficial reports whether the incident was opened from the provider's
// status page alone. Its series is then a drawn step, not a success rate, and
// no page may call it measured.
func (i *Incident) FromOfficial() bool {
	if i.Detail.Source == SourceOfficial {
		return true
	}

	return len(i.Detail.Timeline) > 0 && strings.HasPrefix(i.Detail.Timeline[0].Text, officialFirstLine)
}

// OtherLabel is how a list names an incident of another product: "Other
// Anthropic product". It is "" for an incident of the service itself.
func (i *Incident) OtherLabel() string {
	if i.Detail.Other == "" {
		return ""
	}

	return "Other " + i.Detail.Other + " product"
}

// Incident is one period during which a service was not operational.
type Incident struct {
	ID          uint64
	ServiceID   uint32
	Service     string // slug
	ServiceName string
	// Severity is the worst status reached; Current is the status now.
	Severity          status.Status
	Current           status.Status
	StartedAt         time.Time
	ResolvedAt        time.Time // zero while open
	OfficialStartedAt time.Time // zero if the vendor never acknowledged it
	Summary           string
	Detail            Detail
}

// Open reports whether the incident is still going.
func (i *Incident) Open() bool { return i.ResolvedAt.IsZero() }

// Recovering reports whether an open incident had no problem at its last
// reading. The service's status is then operational, and the incident closes
// when that has held for ResolveAfter. Every page that names an open incident
// says "recovering" for it and not "ongoing".
func (i *Incident) Recovering() bool { return i.Open() && !i.Detail.RecoveringSince.IsZero() }

// Duration is how long the incident lasted, or has lasted so far.
func (i *Incident) Duration(now time.Time) time.Duration {
	if i.Open() {
		return now.Sub(i.StartedAt)
	}

	return i.ResolvedAt.Sub(i.StartedAt)
}

// hasImpact reports whether the incident carries a window of impact the
// provider stated, one that can be shown as a duration.
func (i *Incident) hasImpact() bool {
	return i.Detail.DurationSource == DurationImpact && i.Detail.ImpactEnd.After(i.Detail.ImpactStart) && !i.Detail.ImpactStart.IsZero()
}

// ShownDuration is the duration the pages show: the window of impact the
// provider stated, when there is one, and otherwise Duration. Report totals
// and uptime keep Duration, the incident's own span.
func (i *Incident) ShownDuration(now time.Time) time.Duration {
	if !i.Open() && i.hasImpact() {
		return i.Detail.ImpactEnd.Sub(i.Detail.ImpactStart)
	}

	return i.Duration(now)
}

// AsPosted reports whether the duration shown for a resolved incident is
// the provider's posted-to-resolved time: one we learned of from its page
// that states no window of impact, including those stored before the
// source was recorded. An open incident's duration is "so far" and an
// incident we measured has our own, so neither is.
func (i *Incident) AsPosted() bool {
	return !i.Open() && i.FromOfficial() && !i.hasImpact()
}

// DurationText is the duration the pages show, in words, followed by "(as
// posted)" when AsPosted: "27 min (as posted)". A page that sets the label
// apart builds it from ShownDuration and AsPosted instead.
func (i *Incident) DurationText(now time.Time) string {
	text := Human(i.ShownDuration(now))
	if i.AsPosted() {
		text += " " + asPostedLabel
	}

	return text
}

// Lead is how long before the vendor's page we detected the incident. ok is
// false when the vendor never acknowledged it, or acknowledged it first.
func (i *Incident) Lead() (d time.Duration, ok bool) {
	if i.OfficialStartedAt.IsZero() || !i.OfficialStartedAt.After(i.StartedAt) {
		return 0, false
	}

	return i.OfficialStartedAt.Sub(i.StartedAt), true
}

// EventKind says what happened to an incident.
type EventKind string

const (
	Opened   EventKind = "opened"
	Updated  EventKind = "updated" // severity changed
	Resolved EventKind = "resolved"
)

// Event is emitted by the manager. Incident is a copy: receivers may keep it.
type Event struct {
	Kind     EventKind
	At       time.Time
	Incident Incident
}
