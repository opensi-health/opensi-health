package web

import (
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/vendor"
)

// What an incident's page shows of the vendor's own record of it: the
// vendor's updates in its own words with their times, where it is on the
// vendor's page, when people were affected if the vendor says so, and which
// other services the same incident touched. The record is one for all of them.

// vendorView is a vendor's record as an incident's page shows it.
type vendorView struct {
	Owner string // whose status page it is
	Host  string
	URL   string

	// Times is one sentence on when it was, and what the times are. Quote is
	// the vendor's sentence that states them, where no update below holds it.
	Times string
	Quote string

	Updates []vendorUpdate // newest first
	Read    string         // whose word it is, and when we read it: readLine

	// Ours says what our own timeline is, where it is folded under the
	// vendor's: every line of it is a reading of the vendor's page.
	Ours string
}

type vendorUpdate struct {
	When  string
	State string
	Paras []string
}

// serviceLink names a service and its page here.
type serviceLink struct{ Name, URL string }

// recordOf is the vendor's record of an incident, or nil.
func (w *Web) recordOf(inc *incident.Incident) *vendor.Incident {
	if inc.Detail.Vendor == nil {
		return nil
	}

	return w.Vendor.Get(inc.Detail.Vendor.Key)
}

// vendorOf is the record of an incident for its page, or nil when we hold
// none or it says nothing.
func (w *Web) vendorOf(s *engine.Snapshot, inc *incident.Incident) *vendorView {
	r := w.recordOf(inc)
	if r == nil || len(r.Updates) == 0 {
		return nil
	}

	owner := inc.ServiceName
	if v := s.Service(inc.Service); v != nil {
		owner = v.Def.OfficialOwner()
	}

	out := &vendorView{
		Owner: owner, URL: r.URL, Host: strings.TrimPrefix(hostOf(r.URL), "www."),
		Times: vendorTimes(inc, r, owner), Read: readLine(r),
	}

	// The vendor's sentence, where the times said are the ones it states, and
	// the updates no longer show it: a vendor can edit them.
	if from, to, ok := inc.Window(); r.ImpactFrom == vendor.FromText && (ok && from.Equal(r.ImpactStart) && to.Equal(r.ImpactEnd) ||
		!ok && inc.StartStated() && at(inc).Equal(r.ImpactStart)) &&
		!slices.ContainsFunc(r.Updates, func(u vendor.Update) bool { return strings.Contains(u.Text, r.ImpactText) }) {
		out.Quote = r.ImpactText
	}

	if inc.FromOfficial() {
		out.Ours = "Our own readings of the official status page, with the times we read it."
		if inc.TimesListed() {
			out.Ours += " The times at the top come from the list of incidents that " + owner + " keeps, which we read apart."
		}

		if total := ourTotal(inc); total != "" && inc.HasDuration() && total != inc.DurationWords(inc.ResolvedAt) {
			out.Ours += " The total below, " + total + ", comes from our own readings."
		}
	}

	for _, u := range slices.Backward(r.Updates) {
		line := vendorUpdate{State: stateWord(u.State)}
		if !u.At.IsZero() {
			line.When = u.At.UTC().Format(stampLayout)
		}

		for _, p := range strings.Split(u.Text, "\n") {
			if p = strings.TrimSpace(p); p != "" {
				line.Paras = append(line.Paras, p)
			}
		}

		out.Updates = append(out.Updates, line)
	}

	return out
}

// readLine says when we read a record. After a restart the time held is an
// older one until the page is read again. It is then not called the last. It
// is left out while the incident is open, as it would look like old news.
func readLine(r *vendor.Incident) string {
	const from = "Read from the official status page"

	at := r.ReadAt.UTC().Format(stampLayout)

	switch {
	case r.ReadSinceStart():
		return from + ", last on " + at
	case r.Open():
		return from
	}

	return from + " on " + at
}

// ourTotal is the duration that our own timeline gives for a closed incident,
// written as it closed, or "".
func ourTotal(inc *incident.Incident) string {
	if inc.Open() {
		return ""
	}

	for _, e := range slices.Backward(inc.Detail.Timeline) {
		if _, total, found := strings.Cut(e.Text, " Total "); found {
			total, _, _ = strings.Cut(total, " (") // its label

			return strings.TrimSuffix(total, ".")
		}
	}

	return ""
}

// at is when an incident began, as its page says it.
func at(inc *incident.Incident) time.Time {
	t, _ := inc.Began()

	return t
}

// vendorTimes says whose the times of an incident's page are and what they
// say. For an incident of the vendor's page it is made of the times the page
// shows, so that it cannot give others. A posting time is called one: it says
// when the vendor wrote, not when people were affected.
func vendorTimes(inc *incident.Incident, r *vendor.Incident, owner string) string {
	if !inc.FromOfficial() {
		said := postedTimes(r, owner)
		if said != "" {
			said += " "
		}

		return said + "The times at the top of this page are from our own checks."
	}

	switch from, to, ok := inc.Window(); {
	case inc.Detail.AlreadyOpen || inc.Detail.LongRunning:
		return "" // its start and end are said at the top, with what we saw of them
	case len(inc.Detail.Periods) > 0:
		return owner + " closed this incident and opened it again. The time it was closed is not counted."
	case r.Reopened():
		return owner + " closed this incident and opened it again. Its posts below say when."
	case ok && r.ImpactFrom == vendor.FromPage:
		return owner + " says the incident lasted from " + fromUntil(from, to) + "."
	case ok:
		return owner + " says people were affected from " + fromUntil(from, to) + "."
	}

	var out string

	switch {
	case inc.StartStated():
		out = owner + " says it began at " + clockDay(at(inc))
	case inc.StartPosted():
		out = "This was first posted at " + clockDay(at(inc))
	case !inc.StartRead():
		out = owner + " gives " + clockDay(at(inc)) + " as the start"
	default:
		return ""
	}

	switch {
	case inc.Open():
		return out + "."
	case inc.EndIsOurs():
		return out + ". The end is our own reading."
	case inc.StartPosted():
		return out + " and marked resolved at " + clockDay(inc.Ended()) + ". These are the times " + owner +
			" posted, not when people were affected."
	}

	return out + " and marked it resolved at " + clockDay(inc.Ended()) +
		". The second is the time it posted, not when people stopped being affected."
}

// postedTimes says when the vendor posted about an incident that we measured
// ourselves.
func postedTimes(r *vendor.Incident, owner string) string {
	first := r.FirstPost()

	switch {
	case first.IsZero():
		return ""
	case r.Open() || r.Reopened():
		return owner + " first posted about this at " + clockDay(first) + "."
	}

	return owner + " first posted about this at " + clockDay(first) + " and marked it resolved at " + clockDay(r.ResolvedAt) + "."
}

func hostOf(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}

	return u.Host
}

func clockDay(at time.Time) string { return at.UTC().Format("15:04 UTC on 2 Jan 2006") }

// fromUntil is a period with its day said once when it lies in one.
func fromUntil(a, b time.Time) string {
	a, b = a.UTC(), b.UTC()

	if a.Format(fullDay) == b.Format(fullDay) {
		return a.Format("15:04") + " to " + b.Format("15:04 UTC on 2 Jan 2006")
	}

	return clockDay(a) + " to " + clockDay(b)
}

// stateWord is a vendor's word for the state of an update, as a label.
func stateWord(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "_", " "))
	if s == "" {
		return ""
	}

	return strings.ToUpper(s[:1]) + s[1:]
}

// endedLine is what an incident's page says of its end.
func endedLine(inc *incident.Incident) string {
	if inc.Open() {
		return ""
	}

	word := "resolved "
	if _, _, ok := inc.Window(); ok {
		word = "ended "
	}

	return word + inc.Ended().UTC().Format(stampLayout)
}

// pageHosts is the host that the records of each service's page are kept
// under, by the service's id, for one catalog.
type pageHosts struct {
	of   *catalog.Catalog
	byID map[uint32]string
}

// pageHosts is worked out once for a catalog: it is asked for every row of
// the incident list.
func (w *Web) pageHosts(s *engine.Snapshot) map[uint32]string {
	c := s.Catalog()
	if h := w.hosts.Load(); h != nil && h.of == c && c != nil {
		return h.byID
	}

	h := &pageHosts{of: c, byID: make(map[uint32]string, len(s.Services))}
	add := func(def *catalog.Service) {
		if src, ok := vendor.SourceOf(def); ok {
			h.byID[def.ID] = src.Page
		}
	}

	if c != nil {
		for _, def := range c.Services {
			add(def)
		}

		w.hosts.Store(h)

		return h.byID
	}

	for _, v := range s.Services {
		add(v.Def)
	}

	return h.byID
}

// affectsAlso is the other services a vendor's incident touched: those whose
// part of the page the vendor names on it. A service on the same page whose
// part is not named is left out, also when an incident of ours for it is the
// same one: the vendor did not say that it was touched.
func (w *Web) affectsAlso(s *engine.Snapshot, inc *incident.Incident) []serviceLink {
	r := w.recordOf(inc)
	if r == nil {
		return nil
	}

	var out []serviceLink

	hosts := w.pageHosts(s)

	for _, v := range s.Services {
		// Never the service it is listed under, also when the incident is of
		// another product of its vendor: it does not count against it.
		if v.Def.ID == inc.ServiceID || !present(v) {
			continue
		}

		if hosts[v.Def.ID] != r.Page || vendor.Touches(r, v.Def) != vendor.Named {
			continue
		}

		out = append(out, serviceLink{Name: v.Def.FullName(), URL: "/status/" + v.Def.Slug})
	}

	return out
}
