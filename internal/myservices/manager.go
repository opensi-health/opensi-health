package myservices

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The bounds and defaults of a service's settings.
const (
	MaxName      = 80
	MaxText      = 100
	MinFailAfter = 2
	MaxFailAfter = 5
	FailAfter    = 3
	// MaxOutages is how many failures the page of a service lists.
	MaxOutages = 50
)

// Intervals are the ones offered, shortest first.
var Intervals = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

// The refusals. None holds the address or the name.
var (
	ErrNoSuch       = httpx.NotFound("This service is not here.")
	ErrFull         = httpx.Error{Code: 503, Message: "We can't add more services right now."}
	ErrOwnerRefused = httpx.BadRequest("The owner of this website asked us not to check it.")
	ErrBusySite     = httpx.Error{Code: 503, Message: "Many people already watch this website through us, and we don't check one website more often than we do now. If it is yours, show us that the domain is, and this limit is gone."}
	ErrNotProved    = httpx.BadRequest("We didn't find that value in the TXT record. A new record can take an hour to show. Please try again then.")
)

// Input is the form of a service.
type Input struct {
	Name    string
	Address string
	// Status is "" for any 2xx or 3xx, or one status code.
	Status    string
	Text      string
	Every     time.Duration
	FailAfter int
	// Channels are the alert channels picked; none means every one.
	Channels []uint64
	// Ping makes it a service that reports to us: it has no address, and
	// Every, any time from MinPing to MaxPing, is how often a ping is due.
	Ping bool
}

// View is a service as its team sees it.
type View struct {
	store.Service
	Live Live
}

// Manager is what the pages and the API ask.
type Manager struct {
	o Options
	r *Runner

	mu    sync.Mutex
	tries map[uint64][]time.Time
}

// TriesAnHour is how often a team may have us look a name up: adding a
// service, or proving a domain.
const TriesAnHour = 60

// NewManager builds the manager of a runner's services.
func NewManager(r *Runner) *Manager { return &Manager{o: r.o, r: r, tries: map[uint64][]time.Time{}} }

// Load is how many checks a minute the running services ask for, of the
// MaxPerMinute there is room for.
func (m *Manager) Load() float64 { return m.r.Load() }

// try counts one lookup of the team's, and refuses it past TriesAnHour.
func (m *Manager) try(teamID uint64) error {
	now := m.o.Now()

	m.mu.Lock()
	defer m.mu.Unlock()

	for id, list := range m.tries {
		if list = slices.DeleteFunc(list, func(t time.Time) bool { return now.Sub(t) >= time.Hour }); len(list) == 0 {
			delete(m.tries, id)
		} else {
			m.tries[id] = list
		}
	}

	if len(m.tries[teamID]) >= TriesAnHour {
		return httpx.TooMany("That's a lot of tries in an hour. Please wait a little.")
	}

	m.tries[teamID] = append(m.tries[teamID], now)

	return nil
}

func (m *Manager) view(s store.Service, plan string) View {
	v := View{Service: s}

	l, ok := m.r.live(s.ID)
	if !ok {
		l = Live{ServiceLive: s.Live, Every: max(time.Duration(s.EveryS)*time.Second, m.o.Limits(plan).Fastest)}
	}

	v.Live, v.Service.Live = l, l.ServiceLive

	return v
}

// List is the team's services by name.
func (m *Manager) List(ctx context.Context, teamID uint64, plan string) ([]View, error) {
	rows, err := m.o.Repo.Services(ctx, teamID)
	if err != nil {
		return nil, err
	}

	out := make([]View, 0, len(rows))
	for _, s := range rows {
		out = append(out, m.view(s, plan))
	}

	return out, nil
}

// Get is one of the team's services. Another team's is not found, like one
// that never was.
func (m *Manager) Get(ctx context.Context, teamID uint64, plan string, id uint64) (View, error) {
	list, err := m.List(ctx, teamID, plan)
	if err != nil {
		return View{}, err
	}

	for _, v := range list {
		if v.ID == id {
			return v, nil
		}
	}

	return View{}, ErrNoSuch
}

// History is the days and the failures of one of the team's services, as far
// back as the plan shows. The day in progress is the runner's.
func (m *Manager) History(ctx context.Context, plan string, v View) ([]store.ServiceDay, []store.ServiceOutage, error) {
	now := m.o.Now()
	since := dayOf(now).AddDate(0, 0, 1-min(max(m.o.Limits(plan).HistoryDays, 1), int(Keep/(24*time.Hour))))

	days, err := m.o.Repo.ServiceDays(ctx, v.TeamID, v.ID, since)
	if err != nil {
		return nil, nil, err
	}

	if t := v.Live.Today; t != nil {
		days = slices.DeleteFunc(days, func(d store.ServiceDay) bool { return dayOf(d.Day).Equal(dayOf(t.Day)) })
		days = append(days, *t)
	}

	outages, err := m.o.Repo.ServiceOutages(ctx, v.TeamID, v.ID, since, MaxOutages)

	return days, outages, err
}

// read checks the form. stored is the service as it is, or nil for a new one.
func (m *Manager) read(ctx context.Context, teamID uint64, plan string, in Input, stored *store.Service) (store.Service, error) {
	v := store.Service{TeamID: teamID, Name: strings.TrimSpace(in.Name), ExpectText: strings.TrimSpace(in.Text), Channels: in.Channels}
	lim := m.o.Limits(plan)

	switch {
	case v.Name == "":
		return v, httpx.BadRequest("Give the service a name.")
	case utf8.RuneCountInString(v.Name) > MaxName:
		return v, httpx.BadRequest("The name is too long. Use up to " + strconv.Itoa(MaxName) + " characters.")
	case !printable(v.Name):
		return v, httpx.BadRequest("The name has characters that can't be shown.")
	case utf8.RuneCountInString(v.ExpectText) > MaxText:
		return v, httpx.BadRequest("The text to look for is too long. Use up to " + strconv.Itoa(MaxText) + " characters.")
	case !printable(v.ExpectText):
		return v, httpx.BadRequest("The text to look for has characters that can't be shown.")
	}

	if in.Ping || (stored != nil && stored.Address == "") {
		switch {
		case strings.TrimSpace(in.Address) != "" || strings.TrimSpace(in.Status) != "" || v.ExpectText != "" || (stored != nil && stored.Address != ""):
			return v, httpx.BadRequest("A service that reports to us has no address, and nothing to look for.")
		case in.Every < MinPing || in.Every > MaxPing:
			return v, httpx.BadRequest("A ping can be due every minute at the most, and every 31 days at the least.")
		}

		v.EveryS, v.FailAfter = uint32(in.Every/time.Second), 1

		return v, nil
	}

	if s := strings.TrimSpace(in.Status); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 200 || n > 599 {
			return v, httpx.BadRequest("The expected status code must be a number from 200 to 599.")
		}

		v.ExpectStatus = n
	}

	if v.ExpectText != "" && v.ExpectStatus != 0 && (v.ExpectStatus < 200 || v.ExpectStatus > 299) {
		return v, httpx.BadRequest("Text can be looked for only in an answer with a status from 200 to 299.")
	}

	if in.FailAfter == 0 {
		in.FailAfter = FailAfter
	}

	if in.FailAfter < MinFailAfter || in.FailAfter > MaxFailAfter {
		return v, httpx.BadRequest("Alerts can start after 2 to 5 failures in a row.")
	}

	v.FailAfter = in.FailAfter

	if in.Every == 0 {
		in.Every = max(5*time.Minute, lim.Fastest)
	}

	// An interval kept from before is kept, however it was set.
	kept := stored != nil && time.Duration(stored.EveryS)*time.Second == in.Every

	switch {
	case !kept && !slices.Contains(Intervals, in.Every):
		return v, httpx.BadRequest("Pick how often to check from the list.")
	case !kept && in.Every < lim.Fastest:
		return v, httpx.Forbidden("Your plan checks every " + minutes(lim.Fastest) + " at the fastest.")
	}

	v.EveryS = uint32(in.Every / time.Second)

	// An address stored before the rules is left alone until it is changed.
	if stored != nil && strings.TrimSpace(in.Address) == stored.Address {
		v.Address = stored.Address

		return v, nil
	}

	address, err := netguard.Address(in.Address, m.o.Own...)
	if err != nil {
		return v, badAddress(err)
	}

	v.Address = address

	outs, err := m.o.Repo.SiteOptOuts(ctx)
	if err != nil {
		return v, err
	}

	if netguard.NewOptOuts(outs).CoversAddress(address) {
		return v, ErrOwnerRefused
	}

	if err := m.try(teamID); err != nil {
		return v, err
	}

	if r := m.o.Checker.Resolve(ctx, address); r != netguard.Answered {
		return v, httpx.BadRequest(r.Text())
	}

	return v, nil
}

func minutes(d time.Duration) string {
	if d <= time.Minute {
		return "minute"
	}

	return strconv.Itoa(int(d/time.Minute)) + " minutes"
}

// badAddress words what is wrong with an address for the person who typed it.
func badAddress(err error) error {
	if errors.Is(err, netguard.ErrOwnHost) {
		return ErrOurs
	}

	return httpx.BadRequest(sentence(err.Error()))
}

// ErrOurs refuses our own website, with the reason and what to do instead.
var ErrOurs = httpx.BadRequest("We can’t watch our own website for you: while it is down, our alerts may not go out. Give the address of another website or API.")

// sentence makes an error's text one: a capital at the start, a stop at the
// end.
func sentence(s string) string {
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])

	return string(r) + "."
}

func printable(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
}

// Add stores a service and has it checked at once.
func (m *Manager) Add(ctx context.Context, teamID uint64, plan string, in Input) (uint64, error) {
	lim := m.o.Limits(plan)

	v, err := m.read(ctx, teamID, plan, in, nil)
	if err != nil {
		return 0, err
	}

	if v.Address != "" {
		if err := m.r.fits(teamID, 0, v.Address, time.Duration(v.EveryS)*time.Second, 0); err != nil {
			return 0, err
		}
	}

	id, err := m.o.Repo.CreateService(ctx, v, lim.Services, lim.Models, m.o.Now())
	if err != nil {
		return 0, err
	}

	if id == 0 {
		return 0, httpx.Forbidden("Your plan includes " + strconv.Itoa(lim.Services) + " services. Remove one to add another.")
	}

	m.r.changed(ctx, teamID)

	return id, nil
}

// First gives a service that was just added with the result of its first
// check, or as it stands when ctx ends before that is in.
func (m *Manager) First(ctx context.Context, teamID uint64, plan string, id uint64) (View, error) {
	v, err := m.Get(ctx, teamID, plan, id)
	if err != nil {
		return v, err
	}

	select {
	case <-m.r.first(id):
	case <-ctx.Done():
	}

	return m.view(v.Service, plan), nil
}

// first is closed when a service has been checked once.
func (r *Runner) first(id uint64) <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()

	c := make(chan struct{})

	if e := r.entries[id]; e != nil && e.site != nil && !e.idle() && (e.running || e.s.Live.LastAt.IsZero()) {
		e.waiting = append(e.waiting, c)
	} else {
		close(c)
	}

	return c
}

// Watched is how many services are watched: they run, their plan includes
// them, and since then one was read as answering or failing. One that turns
// our checks away, or whose ping has never come, is not.
func (m *Manager) Watched(since time.Time) int {
	m.r.mu.Lock()
	defer m.r.mu.Unlock()

	n := 0

	for _, e := range m.r.entries {
		if l := &e.s.Live; !e.idle() && !l.LastAt.Before(since) && !l.LastAt.IsZero() && l.Unread == 0 && (State(l.State) != Waiting || l.Fails > 0) {
			n++
		}
	}

	return n
}

// Behind is how late the checks run for want of room; 0 while they are on
// time. A page can say so.
func (m *Manager) Behind() time.Duration { return m.r.Behind() }

// Ping records that a service reported to us. See Runner.Ping.
func (m *Manager) Ping(id uint64, failed bool) bool { return m.r.Ping(id, failed, m.o.Now()) }

// Edit changes one of the team's services. Another address, or another idea
// of what an answer is, starts its state over.
func (m *Manager) Edit(ctx context.Context, teamID uint64, plan string, id uint64, in Input) error {
	old, err := m.Get(ctx, teamID, plan, id)
	if err != nil {
		return err
	}

	v, err := m.read(ctx, teamID, plan, in, &old.Service)
	if err != nil {
		return err
	}

	if v.Address != "" && old.PausedAt.IsZero() && (v.EveryS < old.EveryS || v.Address != old.Address) {
		if err := m.r.fits(teamID, id, v.Address, time.Duration(v.EveryS)*time.Second, 0); err != nil {
			return err
		}
	}

	v.ID = id

	ok, err := m.o.Repo.UpdateService(ctx, v)
	if err != nil {
		return err
	}

	if !ok {
		return ErrNoSuch
	}

	// It is stored; that the reader leaves now must not keep it from the
	// runner.
	m.r.changed(context.WithoutCancel(ctx), teamID)

	return nil
}

// mine are the ids that are the team's services now.
func (m *Manager) mine(ctx context.Context, teamID uint64, ids []uint64) ([]store.Service, error) {
	rows, err := m.o.Repo.Services(ctx, teamID)
	if err != nil {
		return nil, err
	}

	rows = slices.DeleteFunc(rows, func(s store.Service) bool { return !slices.Contains(ids, s.ID) })
	if len(rows) == 0 {
		return nil, ErrNoSuch
	}

	return rows, nil
}

func idsOf(rows []store.Service) []uint64 {
	out := make([]uint64, len(rows))
	for i, s := range rows {
		out[i] = s.ID
	}

	return out
}

// Pause stops the checks of the team's services among ids, and says how many
// it stopped.
func (m *Manager) Pause(ctx context.Context, teamID uint64, ids []uint64) (int, error) {
	rows, err := m.mine(ctx, teamID, ids)
	if err != nil {
		return 0, err
	}

	if err := m.try(teamID); err != nil {
		return 0, err
	}

	rows = slices.DeleteFunc(rows, func(s store.Service) bool { return !s.PausedAt.IsZero() })
	if err := m.o.Repo.PauseServices(ctx, teamID, idsOf(rows), PausedByTeam, m.o.Now()); err != nil {
		return 0, err
	}

	m.r.changed(ctx, teamID)

	return len(rows), nil
}

// Resume starts them again, from no state.
func (m *Manager) Resume(ctx context.Context, teamID uint64, ids []uint64) (int, error) {
	rows, err := m.mine(ctx, teamID, ids)
	if err != nil {
		return 0, err
	}

	if err := m.try(teamID); err != nil {
		return 0, err
	}

	rows = slices.DeleteFunc(rows, func(s store.Service) bool { return s.PausedAt.IsZero() })

	// Together they must fit: each beside those before it.
	need, domains, seen := 0.0, map[string]float64{}, map[string]bool{}

	for _, s := range rows {
		if s.Address == "" || seen[s.Address] {
			continue
		}

		every, d := time.Duration(s.EveryS)*time.Second, domainOf(s.Address)

		if err := m.r.fits(teamID, s.ID, s.Address, every, domains[d]); err != nil {
			return 0, err
		}

		seen[s.Address] = true
		domains[d] += perMinute(every)
		need += perMinute(every)
	}

	if need > 0 && m.r.Load()+need > MaxPerMinute {
		return 0, ErrFull
	}

	if err := m.o.Repo.ResumeServices(ctx, teamID, idsOf(rows)); err != nil {
		return 0, err
	}

	m.r.changed(ctx, teamID)

	return len(rows), nil
}

// SetChannels picks where the alerts of the team's services among ids go; no
// pick means every channel.
func (m *Manager) SetChannels(ctx context.Context, teamID uint64, ids, picks []uint64) (int, error) {
	rows, err := m.mine(ctx, teamID, ids)
	if err != nil {
		return 0, err
	}

	return len(rows), m.o.Repo.SetServiceChannels(ctx, teamID, idsOf(rows), picks)
}

// Remove deletes the team's services among ids with all they hold.
func (m *Manager) Remove(ctx context.Context, teamID uint64, ids []uint64) (int, error) {
	n, err := m.o.Repo.DeleteServices(ctx, teamID, ids)
	if err != nil {
		return 0, err
	}

	if n == 0 {
		return 0, ErrNoSuch
	}

	m.r.changed(ctx, teamID)

	return n, nil
}

// ---- whose domain it is ----

// proofPrefix starts the value a team puts in its DNS.
const proofPrefix = "opensi-verify="

// Proof is what shows that a domain is a team's: a TXT record with a value
// made from the team, so it helps no other.
type Proof struct {
	Domain, Record, Value string
}

// ProofFor is the proof asked for the domain of an address. ok is false where
// none can be made.
func (m *Manager) ProofFor(teamID uint64, address string) (Proof, bool) {
	return proofFor(m.o.Secret, teamID, domainOf(address))
}

func proofFor(secret string, teamID uint64, domain string) (Proof, bool) {
	if secret == "" || domain == "" {
		return Proof{}, false
	}

	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte("team-domain|" + strconv.FormatUint(teamID, 10) + "|" + domain))

	return Proof{Domain: domain, Record: "_opensi." + domain, Value: proofPrefix + hex.EncodeToString(h.Sum(nil)[:20])}, true
}

// Prove looks for the record of one of the team's services now.
func (m *Manager) Prove(ctx context.Context, teamID uint64, plan string, id uint64) error {
	v, err := m.Get(ctx, teamID, plan, id)
	if err != nil {
		return err
	}

	p, ok := m.ProofFor(teamID, v.Address)
	if !ok {
		return httpx.NotFound("This can't be checked here.")
	}

	if err := m.try(teamID); err != nil {
		return err
	}

	switch found, err := m.r.record(ctx, p); {
	case err != nil:
		return httpx.BadRequest("We couldn't read the TXT record. Please try again in a few minutes.")
	case !found:
		return ErrNotProved
	}

	if err := m.o.Repo.SaveTeamDomain(ctx, store.TeamDomain{TeamID: teamID, Domain: p.Domain, ProvedAt: m.o.Now()}); err != nil {
		return err
	}

	m.r.changed(ctx, teamID)

	return nil
}

// record looks for a proof in the DNS. An error says that it could not be
// read, not that it is not there.
func (r *Runner) record(ctx context.Context, p Proof) (bool, error) {
	look := r.o.TXT
	if look == nil {
		look = net.DefaultResolver.LookupTXT
	}

	ctx, cancel := context.WithTimeout(ctx, netguard.CheckTimeout)
	defer cancel()

	values, err := look(ctx, p.Record)

	var dns *net.DNSError
	if errors.As(err, &dns) && dns.IsNotFound {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	return slices.ContainsFunc(values, func(s string) bool {
		return hmac.Equal([]byte(strings.TrimSpace(s)), []byte(p.Value))
	}), nil
}

// reprove reads the week-old proofs again and forgets those that are gone.
func (r *Runner) reprove(ctx context.Context, now time.Time) {
	type old struct {
		team   uint64
		domain string
	}

	var list []old

	r.mu.Lock()

	for team, domains := range r.owned {
		for d, at := range domains {
			if now.Sub(at) >= proofEvery {
				list = append(list, old{team, d})
			}
		}
	}

	r.mu.Unlock()

	for _, x := range list {
		p, ok := proofFor(r.o.Secret, x.team, x.domain)
		if !ok {
			return
		}

		found, err := r.record(ctx, p)

		switch {
		case err != nil:
			// Not read is not gone: it is read again in an hour.
			continue
		case found:
			err = r.o.Repo.SaveTeamDomain(ctx, store.TeamDomain{TeamID: x.team, Domain: x.domain, ProvedAt: now})
		default:
			err = r.o.Repo.DropTeamDomain(ctx, x.team, x.domain)
		}

		if err != nil {
			r.o.Log.Errorf("my services: a proof of a domain: %v", err)
		}
	}
}

// ---- what a team is shown ----

// Shown is a service's state in one word for the pages: paused, plan, owner,
// waiting, answering, down or unread.
func (v View) Shown() string {
	switch {
	case !v.PausedAt.IsZero():
		return "paused"
	case v.Live.OverPlan:
		return "plan"
	case v.Live.OwnerRefused:
		return "owner"
	}

	switch State(v.Live.State) {
	case Answering:
		return "answering"
	case NotAnswering:
		return "down"
	case NoReading:
		return "unread"
	}

	return "waiting"
}

// Host is the host of the service's address.
func (v View) Host() string {
	u, err := url.Parse(v.Address)
	if err != nil {
		return ""
	}

	return u.Hostname()
}
