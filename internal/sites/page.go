package sites

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Page is what the page of a site shows.
type Page struct {
	Host string
	// Name is set by its owner or a reviewer. Until then the page shows
	// nothing that the site or the submitter wrote: the host is its name.
	Name string
	// Owned: somebody has shown that the site is theirs. Uses are the slugs of
	// the services they say it uses.
	Owned bool
	Uses  []string
	// Reviewed allows a link to the site.
	Reviewed bool
	// Indexable allows search engines to list the page.
	Indexable bool

	Official   bool // the state is read from its status page
	StatusHost string
	// PageLost: its status page could not be read for a week, so this is
	// our own check.
	PageLost bool

	State State
	Since time.Time
	Last  time.Time // the last check; zero before the first since a restart
	// LastFailed: the newest check failed, and it is not known to be trouble
	// yet: State is still the one before.
	LastFailed bool
	Every      time.Duration

	Checks, Answered int // of the last 24 hours: those that gave a reading, and the answers among them
	Median           string
	MedianDay        time.Time
	Days             []Day
	Refused          int // checks turned away over the days shown
	Outages          []Outage
	Created          time.Time
	// Since when the times of trouble are known; zero when they could not be read.
	Watched time.Time

	Stopped time.Time
	Failing bool      // it was stopped because it had failed for so long
	Gone    time.Time // when the page of a stopped site goes
}

// Day is one bar of the day strip.
type Day struct {
	Date time.Time
	Slug string // the colour: operational, degraded, major-outage, no-data
	Tip  string
}

// Outage is one time a site did not answer, or its page reported a problem.
type Outage struct {
	Start, End time.Time
	Reason     string
}

// Pages read from the database are kept for a moment, apart from the site's
// shared page cache.
const (
	pageFor  = 5 * time.Minute
	maxPages = 200
)

type cachedPage struct {
	at      time.Time
	days    []store.SiteDay
	outages []store.SiteOutage
	from    time.Time // the outages reach back to here; zero when they could not be read
}

// The rules for a page that search engines may list.
const (
	indexAfter = 14 * 24 * time.Hour
	maxIndexed = 50
)

// Page returns the page of a host. moved is the slug of the catalog's service
// the host belongs to; ok is false when there is no page.
func (s *Service) Page(ctx context.Context, raw string) (p Page, moved string, ok bool) {
	host, err := netguard.Host(raw, s.o.Own...)
	if err != nil {
		return Page{}, "", false
	}

	host = netguard.Key(host)

	if svc := s.o.Catalog().ServiceAt(host); svc != nil {
		return Page{}, svc.Slug, true
	}

	now := s.now()

	s.mu.Lock()

	st := s.sites[host]
	if st == nil || s.said(host) != "" {
		s.mu.Unlock()

		return Page{}, "", false
	}

	id := st.ID
	kept, have := s.pages[host]
	s.mu.Unlock()

	if !have || now.Sub(kept.at) > pageFor {
		kept = cachedPage{at: now}
		whole := true
		from := now.Add(-(KeepDays - 1) * 24 * time.Hour)

		if kept.days, err = s.o.Repo.SiteDaysOf(ctx, id, from); err != nil {
			s.o.Errorf("sites: the days of a page could not be read: %v", err)

			whole = false
		}

		if kept.outages, err = s.o.Repo.SiteOutagesOf(ctx, id, from); err != nil {
			s.o.Errorf("sites: the outages of a page could not be read: %v", err)

			whole = false
		} else {
			kept.from = from
		}

		s.mu.Lock()
		if len(s.pages) >= maxPages {
			s.pages = map[string]cachedPage{}
		}

		if whole {
			s.pages[host] = kept
		}
		s.mu.Unlock()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// It may have been removed while the database was read.
	if s.sites[host] != st {
		return Page{}, "", false
	}

	p = Page{
		Host: host, Name: st.Name, Reviewed: !st.ReviewedAt.IsZero(), Indexable: s.indexable(now)[host],
		Official: st.Source == store.SiteOfficial, State: st.shown(), Since: st.h.Since, Last: st.last, Every: s.pace(st, now),
		Created: st.CreatedAt, Stopped: st.StoppedAt, Owned: st.owned(), Uses: slices.Clone(st.Uses),
		LastFailed: st.h.fails > 0 && !st.h.State.Bad(),
	}

	if !kept.from.IsZero() {
		p.Watched = kept.from
		if st.CreatedAt.After(kept.from) {
			p.Watched = st.CreatedAt
		}
	}

	if st.StatusURL != "" {
		p.StatusHost, p.PageLost = hostOf(st.StatusURL), !p.Official
	}

	if !st.StoppedAt.IsZero() {
		p.Failing, p.Gone = st.h.State == NotAnswering && st.StoppedAt.Sub(st.h.Since) >= giveUp, st.StoppedAt.Add(goneAfter)
	}

	for _, o := range kept.outages {
		p.Outages = append(p.Outages, Outage{Start: o.StartedAt, End: o.EndedAt, Reason: o.Reason})
	}

	// A status page is quoted; it gives no figure of a website.
	if p.Official {
		return p, "", true
	}

	p.Checks, p.Answered = st.last24(now)
	p.figures(st, kept.days, now)

	return p, "", true
}

// pace is how often a site is asked as things stand: less often once it has
// failed for an hour. The quick looks after a single failure are not a pace.
// The lock is held.
func (s *Service) pace(st *site, now time.Time) time.Duration {
	h := st.h
	h.fails, h.oks = 0, 0

	return h.wait(s.every(st), now)
}

// figures fills the day strip and the answer time from the stored days, with
// the two in memory over them.
func (p *Page) figures(st *site, stored []store.SiteDay, now time.Time) {
	byDay := map[time.Time]store.SiteDay{}

	for _, d := range stored {
		byDay[d.Day] = d
	}

	for _, d := range st.days {
		if d != nil {
			byDay[d.on] = d.row(st.ID)
		}
	}

	list := make([]store.SiteDay, 0, len(byDay))
	for _, d := range byDay {
		list = append(list, d)
	}

	sort.Slice(list, func(i, j int) bool { return list[i].Day.Before(list[j].Day) })

	if len(list) == 0 {
		return
	}

	today := now.Truncate(24 * time.Hour)

	// The strip starts at the first day with a check; a day without one in
	// between is a day we did not look.
	for on := list[0].Day; !on.After(today); on = on.Add(24 * time.Hour) {
		d := byDay[on]
		bar := Day{Date: on, Slug: "no-data", Tip: on.Format("2 Jan") + ": no check"}

		if read := d.Checks - d.NoReading; read > 0 {
			bar.Tip = fmt.Sprintf("%s: %d of %d checks answered", on.Format("2 Jan"), d.Answered, read)

			// Bad days are the days with a time it did not answer; a check
			// that failed alone colours nothing red.
			switch {
			case d.Answered == read:
				bar.Slug = "operational"
			case p.hadOutage(on):
				bar.Slug = "major-outage"
			default:
				bar.Slug = "degraded"
			}
		} else if d.NoReading > 0 {
			bar.Tip = on.Format("2 Jan") + ": it turned our checker away"
		}

		p.Refused += d.NoReading
		p.Days = append(p.Days, bar)
	}

	for i := len(list) - 1; i >= 0; i-- {
		if list[i].MedianMS >= 0 && list[i].Answered > 0 {
			p.Median, p.MedianDay = Seconds(time.Duration(list[i].MedianMS)*time.Millisecond), list[i].Day

			return
		}
	}
}

// hadOutage reports whether the site did not answer for a time on a day.
func (p *Page) hadOutage(on time.Time) bool {
	next := on.Add(24 * time.Hour)

	for _, o := range p.Outages {
		if o.Start.Before(next) && (o.End.IsZero() || !o.End.Before(on)) {
			return true
		}
	}

	return false
}

// Seconds writes an answer time: "0.4 s". What rounds to nothing is "under
// 0.1 s".
func Seconds(d time.Duration) string {
	if d < 50*time.Millisecond {
		return "under 0.1 s"
	}

	return strconv.FormatFloat(d.Seconds(), 'f', 1, 64) + " s"
}

// indexable are the sites whose pages search engines may list: reviewed by a
// person who gave them a name, checked for two weeks, with something to say
// beyond "it answers", and few of them. The lock is held.
func (s *Service) indexable(now time.Time) map[string]bool {
	var list []*site

	for _, st := range s.sites {
		if !st.ReviewedAt.IsZero() && st.Name != "" && st.StoppedAt.IsZero() && now.Sub(st.CreatedAt) >= indexAfter &&
			(st.Source == store.SiteOfficial || s.broken[st.ID]) {
			list = append(list, st)
		}
	}

	sort.Slice(list, func(i, j int) bool {
		if !list[i].ReviewedAt.Equal(list[j].ReviewedAt) {
			return list[i].ReviewedAt.Before(list[j].ReviewedAt)
		}

		return list[i].ID < list[j].ID
	})

	out := map[string]bool{}
	for _, st := range list[:min(len(list), maxIndexed)] {
		out[st.Host] = true
	}

	return out
}

// Reading24 is what the data API says of a site.
type Reading24 struct {
	Host, Source, State string
	Since               time.Time
	Checks, Answered    int
}

// API is a site as the data API gives it.
func (s *Service) API(raw string) (Reading24, bool) {
	host, ok := s.Find(raw)
	if !ok || s.o.Catalog().ServiceAt(host) != nil {
		return Reading24{}, false
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	st := s.sites[host]
	if st == nil || s.said(host) != "" {
		return Reading24{}, false
	}

	r := Reading24{Host: host, Source: st.Source, State: st.h.State.Slug(), Since: st.h.Since}
	r.Checks, r.Answered = st.last24(s.now())

	return r, true
}
