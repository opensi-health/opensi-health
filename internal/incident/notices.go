package incident

// Incidents read from a page that lists them are followed one by one, by the
// provider's own id: each has its own title, severity, parts, start, end,
// words and cause.

import (
	"slices"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Notice is one open incident of the provider's page, and what its words say
// of other providers.
type Notice struct {
	probe.Notice
	Remarks []Remark
}

// EndedNotice is one the page says is over.
type EndedNotice struct {
	probe.Ended
	Remarks []Remark
}

// ReopenWithin is how long after its end an incident the page opens again
// under the same id is taken to be the same one.
const ReopenWithin = 7 * 24 * time.Hour

// endSlack is how far a provider's end time may be ahead of our clock.
const endSlack = 10 * time.Minute

type setKey struct {
	service uint32
	other   bool
	long    bool // long-running regional events
}

type noticeSet struct {
	tracks  []*state // the open ones
	pending map[string]*pending
	closed  []*Incident
	// already are the ids the page listed when an incident stored without
	// one was taken over: they were open before we followed them one by one,
	// so they open without an alert.
	already map[string]bool
	// told is the severity of that stored incident, which was alerted: what
	// is worse than it alerts too.
	told   status.Status
	opened []time.Time // when the latest ones opened
}

// A page opens at most openPerReading incidents in one reading, and
// openPerHour in an hour; no more than openAtOnce of one page are held open.
// The most severe go first. The service's status counts them all.
const (
	openPerReading = 5
	openPerHour    = 20
	openAtOnce     = 20
	// keptForMajor of each of the last two are for major outages only.
	keptForMajor = 5
)

// pending is a notice seen bad that has not opened yet.
type pending struct {
	bad           int
	firstBad, ack time.Time
}

func (m *Manager) set(k setKey) *noticeSet {
	s := m.sets[k]
	if s == nil {
		s = &noticeSet{pending: map[string]*pending{}}
		m.sets[k] = s
	}

	return s
}

// listed reports whether an observation is followed incident by incident.
// While one that we measured is open it is not, and neither is a page that
// lists nothing. An official incident stored without the provider's id is
// taken over here, to be matched with its notice.
func (m *Manager) listed(o Observation) bool {
	k := setKey{service: o.ServiceID, other: o.Other != "", long: o.LongRunning}
	set := m.sets[k]
	has := set != nil && len(set.tracks) > 0

	// A long-running event stored without the provider's id may stand
	// beside ones followed by it.
	if has && !o.LongRunning {
		return true
	}

	if !o.Listed {
		return has
	}

	if base := m.lane(o.Other, o.LongRunning)[o.ServiceID]; base != nil && base.open != nil {
		if !base.open.FromOfficial() || base.open.Detail.VendorID != "" || len(o.Notices) == 0 && !o.Quiet {
			return has
		}

		set = m.set(k)
		t := *base
		t.parked, t.restored = nil, t.restored || o.LongRunning
		set.tracks = append(set.tracks, &t)

		for _, p := range base.parked {
			set.tracks = append(set.tracks, &state{open: p, bad: OpenAfter, firstBad: p.StartedAt, restored: true})
		}

		if t.restored && t.open.Detail.OfficialTitle != "" {
			set.already, set.told = map[string]bool{}, max(t.open.Severity, t.open.Current)
			for _, n := range o.Notices {
				set.already[n.ID] = true
			}
		}

		*base = state{seenOK: base.seenOK}

		return true
	}

	if has {
		return true
	}

	if o.Source != SourceOfficial {
		return false
	}

	return o.Status.Bad() || set != nil && len(set.pending) > 0
}

func statusOf(s string) status.Status {
	switch s {
	case probe.OfficialDegraded:
		return status.Degraded
	case probe.OfficialPartial:
		return status.Partial
	case probe.OfficialMajor:
		return status.Major
	}

	return status.Operational
}

// sameStarts reports whether two starts the provider gave are one.
func sameStarts(a, b time.Time) bool {
	return !a.IsZero() && !b.IsZero() && a.Sub(b).Abs() < time.Second
}

// match pairs the open incidents with the page's notices: by the provider's
// id; then, for one stored without it, by title or start; and, where the
// page gives no id of its own, by start, so that a rename is not a new one.
func match(tracks []*state, notices []Notice) map[int]*state {
	out := map[int]*state{}
	used := map[*state]bool{}

	pass := func(same func(*Incident, Notice) bool) {
		for i, n := range notices {
			if out[i] != nil {
				continue
			}

			for _, t := range tracks {
				if !used[t] && same(t.open, n) {
					out[i], used[t] = t, true

					break
				}
			}
		}
	}

	pass(func(inc *Incident, n Notice) bool { return inc.Detail.VendorID == n.ID })
	pass(func(inc *Incident, n Notice) bool { return probe.SameID(inc.Detail.VendorID, n.ID) })
	pass(func(inc *Incident, n Notice) bool {
		return inc.Detail.VendorID == "" && inc.Detail.OfficialTitle != "" && titled(inc.Detail.OfficialTitle) == titled(n.Title)
	})
	pass(func(inc *Incident, n Notice) bool {
		return inc.Detail.VendorID == "" && sameStarts(inc.Detail.VendorStarted, n.Started)
	})
	pass(func(inc *Incident, n Notice) bool {
		return inc.Detail.VendorID == "" && inc.Detail.OfficialTitle == "" && inc.Detail.VendorStarted.IsZero()
	})
	pass(func(inc *Incident, n Notice) bool {
		return probe.MadeKey(inc.Detail.VendorID) && probe.MadeKey(n.ID) && sameStarts(inc.Detail.VendorStarted, n.Started) &&
			!slices.ContainsFunc(notices, func(x Notice) bool { return x.ID == inc.Detail.VendorID })
	})

	return out
}

// twinsOf are the other open incidents of a matched notice's id. A page that
// files one incident once for each part it touched was kept as one for each
// before it was read by its own id: they all last as long as the notice does.
func twinsOf(tracks []*state, notices []Notice, matched map[int]*state) map[int][]*state {
	out := map[int][]*state{}
	used := map[*state]bool{}

	for _, t := range matched {
		used[t] = true
	}

	for i, n := range notices {
		if n.ID == "" || matched[i] == nil {
			continue
		}

		for _, t := range tracks {
			if !used[t] && probe.SameID(t.open.Detail.VendorID, n.ID) {
				used[t] = true
				out[i] = append(out[i], t)
			}
		}
	}

	return out
}

// endedFor is the page's word that an incident is over, if it has given one
// that can be true: not ahead of our clock, and not before the incident began.
func endedFor(inc *Incident, list []EndedNotice, now time.Time) (EndedNotice, bool) {
	for _, e := range list {
		same := inc.Detail.VendorID != "" && probe.SameID(e.ID, inc.Detail.VendorID) ||
			(inc.Detail.VendorID == "" || probe.MadeKey(e.ID)) && sameStarts(inc.Detail.VendorStarted, e.Started)
		if from := inc.periodStart(); same && (e.End.After(from) || !e.Since.IsZero() && e.Since.Before(from)) && !e.End.After(now.Add(endSlack)) {
			return e, true
		}
	}

	return EndedNotice{}, false
}

func (m *Manager) observeNotices(o Observation, now time.Time) []Event {
	lane := m.lane(o.Other, o.LongRunning)

	base := lane[o.ServiceID]
	if base == nil {
		base = &state{}
		lane[o.ServiceID] = base
	}

	set := m.set(setKey{service: o.ServiceID, other: o.Other != "", long: o.LongRunning})
	pt := point(o, now)

	if len(set.tracks) == 0 && pt != nil {
		base.pre, base.worst = append(base.pre, *pt), append(base.worst, o.worst())
		if len(base.pre) > seriesLead {
			base.pre, base.worst = base.pre[len(base.pre)-seriesLead:], base.worst[len(base.worst)-seriesLead:]
		}
	}

	if o.Status == status.Operational {
		base.seenOK = true
		base.forget()
	}

	if !o.Listed {
		// Nothing was read of the list: no incident opens or is listed anew.
		return m.unlisted(set, o, pt, now)
	}

	notices := oneEach(o.Notices)

	// A problem the page reports with no incident listed: one of no name,
	// which adopts the first notice the page does list.
	unnamed := slices.ContainsFunc(set.tracks, func(t *state) bool { return t.open.Detail.VendorID == "" })
	if len(notices) == 0 && o.OfficialBad && (len(set.tracks) == 0 || unnamed) {
		notices = []Notice{{Notice: probe.Notice{
			Title: o.OfficialTitle, Started: o.OfficialStarted, Impact: o.OfficialImpact, Parts: lines(o.OfficialParts),
		}}}
	}

	matched := match(set.tracks, notices)
	twins := twinsOf(set.tracks, notices, matched)
	several := len(notices) > 1
	if several {
		worsened(notices, matched, o)
	}

	open := slices.Clone(set.tracks)

	var events []Event

	// The open ones the page still lists.
	seen := map[*state]bool{}
	ids := map[string]bool{}

	for i, n := range notices {
		ids[n.ID] = true

		if t := matched[i]; t != nil {
			seen[t] = true

			events = append(events, m.follow(t, o, n, several, pt, now)...)
		}

		for _, t := range twins[i] {
			seen[t] = true

			events = append(events, m.follow(t, o, n, several, pt, now)...)
		}
	}

	// Those it no longer lists.
	for _, t := range open {
		if seen[t] {
			continue
		}

		gap, inc := t.seen(o, now), t.open
		gone := m.gone(set, t, o, len(notices) > 0, pt, now)
		if gap && len(gone) == 0 {
			gone = []Event{{Kind: Noted, At: now, Incident: clone(inc)}}
		}

		events = append(events, gone...)
	}

	// Those it lists that are not open.
	for id := range set.pending {
		if !ids[id] || o.Status == status.Operational {
			delete(set.pending, id)
		}
	}

	var ready []Notice

	for i, n := range notices {
		if matched[i] != nil || !o.Status.Bad() || n.State != "" && !statusOf(n.State).Bad() {
			continue
		}

		p := set.pending[n.ID]
		if p == nil {
			p = &pending{bad: 1, firstBad: now, ack: now}
			set.pending[n.ID] = p
		} else if o.Fresh {
			p.bad++
		}

		if p.bad >= OpenAfter {
			ready = append(ready, n)
		}
	}

	slices.SortStableFunc(ready, func(a, b Notice) int { return int(statusOf(b.State)) - int(statusOf(a.State)) })

	for i, n := range ready {
		if i == openPerReading || !set.room(statusOf(n.State) == status.Major, now) {
			break
		}

		p := set.pending[n.ID]
		delete(set.pending, n.ID)

		set.opened = append(set.opened, now)
		events = append(events, m.openNotice(set, base, p, o, n, several, now))
	}

	return events
}

// room reports whether one more incident of the page may open now.
func (s *noticeSet) room(major bool, now time.Time) bool {
	s.opened = slices.DeleteFunc(s.opened, func(at time.Time) bool { return now.Sub(at) >= time.Hour })

	kept := keptForMajor
	if major {
		kept = 0
	}

	return len(s.opened) < openPerHour-kept && len(s.tracks) < openAtOnce-kept
}

// oneEach is the list with each id once: of notices that share one, the most
// severe, in the place of the first.
func oneEach(list []Notice) []Notice {
	at := map[string]int{}
	out := make([]Notice, 0, len(list))

	for _, n := range list {
		i, ok := at[n.ID]

		switch {
		case n.ID == "":
			out = append(out, n)
		case !ok:
			at[n.ID] = len(out)
			out = append(out, n)
		case statusOf(n.State) > statusOf(out[i].State):
			out[i] = n
		}
	}

	return out
}

// point is the chart's point of a reading, nil when there is none.
func point(o Observation, now time.Time) *Point {
	p := Point{At: now, Success: 1}

	switch {
	case o.HasSuccess:
		p.Success = o.Success
	case o.Status == status.NoData:
		return nil
	case o.Status.Bad():
		p.Success = map[status.Status]float64{status.Degraded: 0.95, status.Partial: 0.7, status.Major: 0.2}[o.Status]
	}

	return &p
}

func series(inc *Incident, o Observation, pt *Point) {
	if pt == nil {
		return
	}

	if len(inc.Detail.Series) < seriesMax {
		inc.Detail.Series = append(inc.Detail.Series, *pt)
	}

	inc.Detail.MinSuccess = min(inc.Detail.MinSuccess, o.worst())
}

// severityOf is the status an incident is shown with: the service's, or,
// where the page lists several, the one this notice's own impact says.
func severityOf(o Observation, n Notice, several bool) status.Status {
	if own := statusOf(n.State); (several || o.Other != "") && own.Bad() {
		return own
	}

	return o.Status
}

// worsened raises one of several notices to what our checks show where that is
// worse than the page rates any of them: each is shown at its own rating
// (severityOf), and the worse level would be in none. It is one that is open
// where the worst rating has one, so that the level does not wait for another
// to open, and else the first by id, whatever order the page lists them in.
func worsened(notices []Notice, matched map[int]*state, o Observation) {
	if o.Other != "" || o.Source == SourceOfficial {
		return
	}

	var worst status.Status

	for i, n := range notices {
		// One the page does not rate is shown at what we see. So is one we
		// follow that the page now rates as no problem while it lists it.
		if n.State == "" || matched[i] != nil && !statusOf(n.State).Bad() {
			return
		}

		worst = max(worst, statusOf(n.State))
	}

	states := map[status.Status]string{status.Degraded: probe.OfficialDegraded, status.Partial: probe.OfficialPartial, status.Major: probe.OfficialMajor}
	if !worst.Bad() || o.Status <= worst || states[o.Status] == "" {
		return
	}

	best := -1

	for i, n := range notices {
		if statusOf(n.State) != worst {
			continue
		}

		if best < 0 || matched[i] != nil && matched[best] == nil ||
			(matched[i] == nil) == (matched[best] == nil) && n.ID < notices[best].ID {
			best = i
		}
	}

	notices[best].State = states[o.Status]
}

// openNotice opens the incident of a notice, or opens again the one we closed
// under the same id.
func (m *Manager) openNotice(set *noticeSet, base *state, p *pending, o Observation, n Notice, several bool, now time.Time) Event {
	sev := severityOf(o, n, several)

	if n.ID != "" {
		for i, inc := range set.closed {
			if !probe.SameID(inc.Detail.VendorID, n.ID) || now.Sub(inc.ResolvedAt) > ReopenWithin {
				continue
			}

			set.closed = slices.Delete(set.closed, i, i+1)
			set.tracks = append(set.tracks, &state{open: inc, bad: OpenAfter, firstBad: p.firstBad})

			ev := reopen(inc, sev, p.firstBad, now)
			if stretches(inc, n.Earlier, n.Since) {
				inc.Summary = Summarise(inc, now)
				ev.Incident = clone(inc)
			}

			return ev
		}
	}

	// The page lists a problem again before our calls opened theirs: it starts
	// when only they began to fail.
	after := base.pageFirst && !base.lapsed(now)
	if after {
		p.firstBad = base.firstBad
	}

	base.pageFirst = false
	o.Status, o.Source = sev, SourceOfficial
	o.OfficialBad, o.OfficialTitle, o.OfficialStarted = true, n.Title, n.Started
	o.OfficialImpact, o.OfficialModel = n.Impact, n.Model
	o.OfficialParts, o.Remarks = "", n.Remarks

	if o.LongRunning {
		o.LongRegions = n.Region
	}

	// The page's headline speaks of all it lists.
	if several {
		o.Headline = ""
	}

	t := &state{
		bad: p.bad, firstBad: p.firstBad, ack: p.ack, seenOK: base.seenOK,
		pre: slices.Clone(base.pre), worst: slices.Clone(base.worst), pageFirst: after,
	}

	ev := m.open(t, o, now)
	t.open.Detail.VendorID, t.open.Detail.VendorName = n.ID, titled(n.Name)
	addParts(&t.open.Detail, n.Parts)
	t.open.Detail.Untold = n.ID != "" && set.already[n.ID] && sev <= set.told
	delete(set.already, n.ID)

	if stretches(t.open, n.Earlier, n.Since) {
		t.open.Summary = Summarise(t.open, now)
	}

	ev.Incident = clone(t.open)
	set.tracks = append(set.tracks, t)

	return ev
}

// reopen takes up again an incident we closed: the time it was closed is not
// part of it.
func reopen(inc *Incident, sev status.Status, from, now time.Time) Event {
	inc.Detail.Periods = append(inc.Detail.Periods, Period{From: inc.periodStart(), To: inc.ResolvedAt})
	inc.Detail.ReopenedAt = from
	inc.ResolvedAt, inc.Current = time.Time{}, sev
	inc.Severity = max(inc.Severity, sev)
	inc.Detail.DurationSource, inc.Detail.StillBad, inc.Detail.StillBy, inc.Detail.Untold = "", false, "", false
	inc.Detail.CallsFrom = time.Time{}
	inc.Detail.StillModel = ""
	inc.Detail.OfficialResolvedAt, inc.Detail.ImpactStart, inc.Detail.ImpactEnd = time.Time{}, time.Time{}, time.Time{}
	inc.Detail.ReopenedLevel = sev.Slug()
	inc.Detail.Timeline = append(inc.Detail.Timeline, Entry{At: now, Text: reopenedLine, Tone: ToneBad})
	inc.Summary = Summarise(inc, now)

	// Whoever was told that it was over is told that it is not.
	return Event{Kind: Updated, Reopened: true, At: now, Incident: clone(inc)}
}

// stretches takes over what the page's own updates say of when an incident was
// closed and opened again, which is truer than our readings of it.
func stretches(inc *Incident, earlier []probe.Span, since time.Time) bool {
	if len(earlier) == 0 || since.IsZero() {
		return false
	}

	list := make([]Period, 0, len(earlier))
	for _, s := range earlier {
		list = append(list, Period{From: s.From.UTC(), To: s.To.UTC()})
	}

	if inc.Detail.ReopenedAt.Equal(since) && slices.EqualFunc(inc.Detail.Periods, list, func(a, b Period) bool {
		return a.From.Equal(b.From) && a.To.Equal(b.To)
	}) {
		return false
	}

	inc.Detail.Periods, inc.Detail.ReopenedAt = list, since.UTC()

	return true
}

// follow brings an open incident up to what its notice says now.
func (m *Manager) follow(t *state, o Observation, n Notice, several bool, pt *Point, now time.Time) []Event {
	inc := t.open
	series(inc, o, pt)
	m.note(t, o, now)

	gap := t.seen(o, now)
	changed := remark(inc, n.Remarks, now) || gap
	line := func(text string) {
		inc.Detail.Timeline = append(inc.Detail.Timeline, Entry{At: now, Text: text, Tone: ToneOfficial})
		changed = true
	}

	// One stored before the provider's id was kept: what differs at its first
	// reading may be our own earlier choice among several, so the provider is
	// not said to have changed it.
	adopted := t.restored && inc.Detail.VendorID == "" && n.ID != ""
	t.restored = false

	if inc.Detail.VendorID != n.ID && n.ID != "" {
		inc.Detail.VendorID = n.ID
		changed = true
	}

	if title := titled(n.Title); title != "" && title != inc.Detail.OfficialTitle {
		// A title we put together from the provider's name and the parts it
		// names changes without the provider renaming anything.
		old, name := vendorName(inc.Detail.VendorName, inc.Detail.OfficialTitle), vendorName(titled(n.Name), title)
		if old != "" && titled(old) != name && !adopted {
			line("The provider renamed it: “" + name + "”.")
		}

		inc.Detail.OfficialTitle, inc.Detail.Model, changed = title, n.Model, true
		inc.Detail.VendorName = titled(n.Name)
	}

	// An entry that is dated anew at each update does not move the start.
	redated := n.Redated && !inc.Detail.VendorStarted.IsZero() && n.Started.After(inc.Detail.VendorStarted)

	if at := n.Started.UTC(); !n.Started.IsZero() && !redated && !sameStarts(inc.Detail.VendorStarted, at) {
		if !inc.Detail.VendorStarted.IsZero() && !adopted {
			line("The provider now gives " + at.Format(stampFormat) + " as the start.")
		}

		inc.Detail.VendorStarted, changed = at, true
	}

	if o.LongRunning && n.Region != "" && n.Region != inc.Detail.LongRegions {
		inc.Detail.LongRegions, changed = n.Region, true
	}

	changed = addParts(&inc.Detail, n.Parts) || changed

	changed = stretches(inc, n.Earlier, n.Since) || changed

	// The page's headline as it is now; it speaks of all the page lists.
	head := OneLine(o.Headline)
	if several {
		head = ""
	}

	if head != inc.Detail.Headline || o.Owner != inc.Detail.PageOwner {
		inc.Detail.Headline, inc.Detail.PageOwner, changed = head, o.Owner, true
	}

	// That it is listed again has to outlast a restart too.
	noted := changed || !inc.Detail.RecoveringSince.IsZero() || !inc.Detail.CallsFrom.IsZero()
	o.OfficialBad, o.OfficialImpact = true, n.Impact
	noted = pageMarked(inc, o) || noted
	marked := mark(inc, o, severityOf(o, n, several), now)

	t.okSince = time.Time{}
	inc.Detail.RecoveringSince, inc.Detail.CallsFrom = time.Time{}, time.Time{}
	m.pageHeld(o)

	updated, levelNews := marked, false

	switch {
	case o.Status.Bad():
		t.green, t.healthy = false, 0

		sev := severityOf(o, n, several)
		if eased := t.eased(sev); sev != inc.Current {
			if sev > inc.Severity {
				inc.Detail.Untold = false
			}

			// Not news where only our choice of the status differs, or where
			// the level before the restart may have been this one.
			news := !adopted && !eased || sev > inc.Level()
			if !news || inc.Detail.Untold {
				inc.Detail.Unsent = append(inc.Detail.Unsent, now)
			}

			noted, updated, levelNews = true, updated || news, news
			inc.Current = sev
			inc.Severity = max(inc.Severity, sev)
			inc.Detail.Timeline = append(inc.Detail.Timeline, Entry{
				At: now, Text: "We now show it as " + sev.Shown() + ".", Tone: ToneBad,
			})
		}
	case o.Status == status.Operational && !t.green:
		// The part the page rates shows no problem, and the notice is open:
		// the incident is not over.
		t.green = true

		line("The official status page shows no problem now, and still lists this incident as open.")

		noted = true
	}

	if !updated && !noted {
		return nil
	}

	inc.Summary = Summarise(inc, now)

	kind := Noted
	if updated {
		kind = Updated
	}

	return []Event{{Kind: kind, Marked: marked && !levelNews, At: now, Incident: clone(inc)}}
}

// gone follows an incident the page no longer lists. It closes at the page's
// own end time where the page gives one; else after ResolveAfter, at the
// first reading without it, which is our own.
func (m *Manager) gone(set *noticeSet, t *state, o Observation, others bool, pt *Point, now time.Time) []Event {
	inc := t.open
	series(inc, o, pt)
	m.note(t, o, now)

	end, known := endedFor(inc, o.Ended, now)

	// Nothing else is listed, and it is not our calls alone that see a
	// problem: what was taken over from them is over.
	if !others && !callsOnly(o) && o.Status != status.NoData {
		m.pageHeld(o)
	}

	// With nothing else listed, a page that still reports a problem has not
	// said that this one is over. What only our calls see is not the page's
	// word: it does not hold the page's incident open.
	pageBad := o.OfficialBad || o.Source == SourceOfficial && o.Status != status.Operational || o.Status == status.NoData
	if !known && !others && pageBad && !o.Quiet {
		kept := !inc.Detail.RecoveringSince.IsZero() || !inc.Detail.CallsFrom.IsZero()
		t.okSince, inc.Detail.RecoveringSince, inc.Detail.CallsFrom = time.Time{}, time.Time{}, time.Time{}
		raised := raise(set, o.Status, now)

		if !kept {
			return raised
		}

		inc.Summary = Summarise(inc, now)

		return append(raised, Event{Kind: Noted, At: now, Incident: clone(inc)})
	}

	t.good(now)
	t.readPage(o)

	var events []Event

	moved := inc.onlyCalls(o, now)

	if !known {
		inc.Detail.StillBy = ""
		if !others && callsOnly(o) {
			inc.Detail.StillBy = StillCalls
		}

		if inc.Detail.RecoveringSince.IsZero() {
			inc.Detail.RecoveringSince, inc.Detail.RecoverySaved = t.okSince, true

			line := noLongerBad
			if inc.Listed() || others {
				line = noLongerListed
			}

			inc.Detail.Timeline = append(inc.Detail.Timeline, Entry{
				At: now, Text: line, Tone: ToneInfo,
			})
			inc.Summary = Summarise(inc, now)
			moved = true
		}

		// Where our calls still fail, see over.
		done := now.Sub(t.counted) >= ResolveAfter
		if inc.Detail.StillBy == StillCalls {
			done = t.over(o, now)
		}

		if moved {
			inc.Summary = Summarise(inc, now)
			events = append(events, Event{Kind: Noted, At: now, Incident: clone(inc)})
		}

		if !done {
			return events
		}

		events = nil
		inc.ResolvedAt = t.okSince
		inc.Detail.DurationSource = DurationRead
	} else {
		remark(inc, end.Remarks, now)
		stretches(inc, end.Earlier, end.Since)

		// Its last updates may say that it began earlier than its first did.
		if at := end.Started; !at.IsZero() && (inc.Detail.VendorStarted.IsZero() || at.Before(inc.Detail.VendorStarted)) {
			inc.Detail.VendorStarted = at.UTC()
		}

		inc.ResolvedAt = end.End.UTC()
		inc.Detail.OfficialResolvedAt = inc.ResolvedAt
		inc.Detail.DurationSource = DurationPosted

		if from, to := end.ImpactStart, end.ImpactEnd; !from.IsZero() && to.After(from) && len(inc.Detail.Periods) == 0 {
			inc.Detail.ImpactStart, inc.Detail.ImpactEnd = from.UTC(), to.UTC()
			inc.Detail.DurationSource = DurationImpact
			inc.sayWindow(now)
		}
	}

	set.tracks = slices.DeleteFunc(set.tracks, func(x *state) bool { return x == t })

	inc.Current, inc.Detail.RecoveringSince = status.Operational, time.Time{}
	// A long-running event is no part of the service's status.
	inc.Detail.StillBy = ""
	if !o.LongRunning {
		inc.Detail.StillBy = stillBy(o, len(o.Notices) > 0)
		inc.Detail.StillModel = ""
		if inc.Detail.StillBy == StillCalls {
			inc.Detail.StillModel = o.Lone
		}
	}
	inc.Detail.StillBad = inc.Detail.StillBy != ""

	// Closed on the page's own end: what only our calls see starts here.
	if inc.Detail.StillBy == StillCalls && inc.Detail.CallsFrom.IsZero() {
		inc.Detail.CallsFrom = now
	}

	text := goneLine + endTaken(inc, now, "when it was first gone")
	switch {
	case known:
		text = "Resolved: the official status page gives " + inc.ResolvedAt.Format("15:04") + " UTC as the end."
	case !inc.Listed() && !others:
		text = closedText(inc, now)
	case inc.Detail.StillBy == StillCalls:
		text = goneCalls + endTaken(inc, now, "when it was first gone")
	}

	if inc.HasDuration() {
		text += " Total " + inc.DurationText(now) + "."
	}

	inc.Detail.Timeline = append(inc.Detail.Timeline, Entry{At: now, Text: text, Tone: ToneOK})
	inc.Summary = Summarise(inc, now)

	if inc.Detail.VendorID != "" {
		set.closed = slices.DeleteFunc(set.closed, func(x *Incident) bool { return now.Sub(x.ResolvedAt) > ReopenWithin })
		set.closed = append(set.closed, inc)
	}

	events = append(events, Event{Kind: Resolved, At: now, Incident: clone(inc)})

	// Ours is followed in the service's own lane once none of the list is open.
	if base := m.lane(o.Other, o.LongRunning)[o.ServiceID]; base != nil && base.open == nil {
		if len(set.tracks) == 0 {
			events = append(events, m.follows(base, inc, o, now)...)
		} else {
			base.takeOver(inc)
		}
	}

	return events
}

// stillBy says who still shows a problem of the service when one of its
// incidents closes: "" when nobody does.
func stillBy(o Observation, others bool) string {
	switch {
	case o.Other != "":
		return ""
	case others:
		return StillListed
	case o.OfficialBad || o.Source == SourceOfficial && o.Status.Bad():
		return StillPage
	case o.Status.Bad():
		return StillCalls
	}

	return ""
}

// taken reports whether an incident of the service already has the ID.
func (m *Manager) taken(service uint32, id uint64) bool {
	for _, lane := range []map[uint32]*state{m.st, m.other, m.long} {
		s := lane[service]
		if s == nil {
			continue
		}

		if s.open != nil && s.open.ID == id || slices.ContainsFunc(s.parked, func(i *Incident) bool { return i.ID == id }) {
			return true
		}
	}

	for k, set := range m.sets {
		if k.service != service {
			continue
		}

		if slices.ContainsFunc(set.tracks, func(s *state) bool { return s.open.ID == id }) ||
			slices.ContainsFunc(set.closed, func(i *Incident) bool { return i.ID == id }) {
			return true
		}
	}

	return false
}

func vendorName(name, title string) string {
	if name != "" {
		return name
	}

	return title
}

// Before orders the open incidents of a service as they are shown: the most
// severe first, then the newest.
func Before(a, b *Incident) bool {
	if a.Current != b.Current {
		return a.Current > b.Current
	}

	return a.CountStart().After(b.CountStart())
}

// shown is the open incident of a service that is shown for it. m.mu held.
func (m *Manager) shown(service uint32, other bool) (Incident, bool) {
	var best *Incident

	lane := m.st
	if other {
		lane = m.other
	}

	if s := lane[service]; s != nil {
		best = s.open
	}

	if set := m.sets[setKey{service: service, other: other}]; set != nil {
		for _, t := range set.tracks {
			if best == nil || Before(t.open, best) {
				best = t.open
			}
		}
	}

	if best == nil {
		return Incident{}, false
	}

	return clone(best), true
}

// Live returns a copy of the open incident with this ID that the manager
// holds, if any.
func (m *Manager) Live(id uint64) (Incident, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, lane := range []map[uint32]*state{m.st, m.other, m.long} {
		for _, s := range lane {
			if s.open != nil && s.open.ID == id {
				return clone(s.open), true
			}

			for _, p := range s.parked {
				if p.ID == id {
					return clone(p), true
				}
			}
		}
	}

	for _, set := range m.sets {
		for _, t := range set.tracks {
			if t.open.ID == id {
				return clone(t.open), true
			}
		}
	}

	return Incident{}, false
}
