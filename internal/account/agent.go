package account

import (
	"context"
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/net/publicsuffix"
	"golang.org/x/text/unicode/norm"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// An account an agent opens by itself, with no person there to sign in
// (AGENT_SIGNUP). It gets a key for the tools of /mcp at once, and alerts
// about the services we track on the Free plan's limits. What could be turned
// on somebody else is left out until a person takes it over with the claim
// link: it sends no email, watches no address of anybody's, and has few
// places, each proven to be the agent's. One that nobody uses ends.

// AgentRepo is the storage of those accounts. *store.Store implements it.
type AgentRepo interface {
	CreateAgentAccount(ctx context.Context, n store.NewAgentAccount, now time.Time) (teamID, userID uint64, err error)
	UnclaimedAgentAccount(ctx context.Context, teamID uint64) (store.AgentAccount, bool, error)
	AgentAccountByClaim(ctx context.Context, hash string) (store.AgentAccount, bool, error)
	UnclaimedAgentAccounts(ctx context.Context) ([]store.AgentAccount, error)
	CountAgentAccounts(ctx context.Context, since time.Time) (unclaimed, recent int, err error)
	MarkAgentWarned(ctx context.Context, teamID uint64, at time.Time) error
	ExtendAppKey(ctx context.Context, hash string, until time.Time) error
	ClaimAgentAccount(ctx context.Context, hash string, userID uint64, team, scope string, most, places int, now time.Time) (uint64, bool, error)
	ReplaceEmptyTeam(ctx context.Context, userID, emptyID, teamID uint64, salt string, since time.Time) (bool, error)
	StillUnclaimed(ctx context.Context, teamID uint64) (bool, error)
	NoteCheckout(ctx context.Context, teamID uint64, now time.Time) (bool, error)
	DeleteUnclaimed(ctx context.Context, teamID uint64, may func(store.AgentAccount) bool) (bool, error)
	RemoveTaken(ctx context.Context, userID, teamID, toID uint64, fresh, salt string, now, since time.Time) (uint64, bool, error)
}

// Limits on opening accounts.
const (
	SignupsPerHour    = 5
	SignupsPerDay     = 20
	SignupsPerRange   = 40 // a day, from one IPv4 /24 or IPv6 /48
	SignupsSharedHour = 20
	SignupsSharedDay  = 60
	SignupsInAll      = 200 // a day, from everywhere
	MaxUnclaimed      = 2000

	signupWindow = 24 * time.Hour
	// checkoutOpen is how long after a payment page was opened a payment may
	// still come in: with the longest of the providers, until the first charge
	// after the trial.
	checkoutOpen = 15 * 24 * time.Hour
)

// Limits of an account nobody has taken over. Everything else is as on Free.
const (
	UnclaimedPlaces = 3
	// UnclaimedChanges is how many calls that change something it may make in
	// an hour, and UnclaimedChangesDay in a day.
	UnclaimedChanges    = 120
	UnclaimedChangesDay = 300
	// UnclaimedIdle is how long one lasts that has no place to send alerts to,
	// and UnclaimedKept how long one that has a place lasts, after the last
	// sign that it is in use: a call with its key, or an alert that arrived.
	UnclaimedIdle = 3 * 24 * time.Hour
	UnclaimedKept = 90 * 24 * time.Hour
	// UnclaimedNotice is how long before the end its places are told.
	UnclaimedNotice = 7 * 24 * time.Hour

	// Limits of new places and codes for these accounts.
	unclaimedTries      = 200
	unclaimedRangeTries = 40
	unclaimedCodes      = 100
	unclaimedCodesATime = 20
	unclaimedCodesHere  = 5
)

// AgentKeyLife is how long a key works after it was last used.
const AgentKeyLife = 365 * 24 * time.Hour

// PlacesPerHour is how many new places one account may try in an hour.
const PlacesPerHour = placesPerHour

// MaxOwnedTeams is how many accounts one person may own: their own, and one
// taken over beside it.
const MaxOwnedTeams = 2

const (
	agentNameMax = 40
	// agentDigitsMax is how many digits stand in a row: a version, not a number
	// to call.
	agentDigitsMax = 4
	// agentKeyStart lets a person, and a scan for secrets, see what a key is.
	agentKeyStart = "opensi_agent_"
	agentHost     = "its own key"
)

type agentLimits struct {
	hour, day, area, sharedHour, sharedDay *httpx.Limiter
	changes, changesDay                    *httpx.Limiter
	tries, rangeTries                      *httpx.Limiter
	codes, domains, addresses              *httpx.Limiter
	// full lets one line an hour say that no account can be opened.
	full *httpx.Limiter
	// opening and adding guard the counts of sign-ups and of places.
	opening sync.Mutex
	adding  teamLocks
}

func newAgentLimits(now func() time.Time) *agentLimits {
	l := &agentLimits{
		hour: httpx.NewLimiter(SignupsPerHour, time.Hour), day: httpx.NewLimiter(SignupsPerDay, signupWindow),
		area:       httpx.NewLimiter(SignupsPerRange, signupWindow),
		sharedHour: httpx.NewLimiter(SignupsSharedHour, time.Hour), sharedDay: httpx.NewLimiter(SignupsSharedDay, signupWindow),
		changes: httpx.NewLimiter(UnclaimedChanges, time.Hour), changesDay: httpx.NewLimiter(UnclaimedChangesDay, 24*time.Hour),
		tries: httpx.NewLimiter(unclaimedTries, time.Hour), rangeTries: httpx.NewLimiter(unclaimedRangeTries, time.Hour),
		codes: httpx.NewLimiter(unclaimedCodes, time.Hour), domains: httpx.NewLimiter(unclaimedCodesATime, time.Hour),
		addresses: httpx.NewLimiter(unclaimedCodesHere, time.Hour), full: httpx.NewLimiter(1, time.Hour),
	}

	for _, x := range l.all() {
		x.SetClock(now)
	}

	return l
}

func (l *agentLimits) all() []*httpx.Limiter {
	return []*httpx.Limiter{l.hour, l.day, l.area, l.sharedHour, l.sharedDay, l.changes, l.changesDay,
		l.tries, l.rangeTries, l.codes, l.domains, l.addresses, l.full}
}

// caller is the range a call comes from, as sign-ups count one.
func caller(ctx context.Context) string {
	ip := httpx.From(ctx).IP
	if r, ok := httpx.Shared(ip); ok {
		return r
	}

	return signupRange(ip)
}

// signupRange is the range an address is counted in over a day.
func signupRange(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}

	bits := 48
	if a = a.Unmap(); a.Is4() {
		bits = 24
	}

	p, err := a.WithZone("").Prefix(bits)
	if err != nil {
		return ip
	}

	return p.String()
}

// counted are the limits for a sign-up.
func (l *agentLimits) counted(ip string) (limits []*httpx.Limiter, keys []string) {
	if r, ok := httpx.Shared(ip); ok {
		return []*httpx.Limiter{l.sharedHour, l.sharedDay}, []string{r, r}
	}

	if a, err := netip.ParseAddr(ip); err == nil {
		ip = a.Unmap().String()
	}

	n := httpx.Network(ip)

	return []*httpx.Limiter{l.hour, l.day, l.area}, []string{n, n, signupRange(ip)}
}

// AgentSignupOn reports whether an agent can open an account here: it is
// switched on, there are alerts for it to set, and an address can be stored.
func (h *Handlers) AgentSignupOn() bool {
	return h.d.AgentSignup && h.AppsOn() && h.d.Alerts != nil && h.guestsOn()
}

// AgentOpened is an account just opened. Key is told once.
type AgentOpened struct {
	Key, Claim string
	Ends       time.Time
}

var (
	errSignupOff  = httpx.Forbidden("Agents can't open an account here right now. Ask your user to connect OpenSI Health in this app: they sign in once.")
	errSignupName = httpx.BadRequest("Say in name what you are, in the letters A to Z, such as Claude Code, and not that you are us. The person who takes the account over sees it.")
	errSignupHere = httpx.TooMany("Several accounts were opened from this network lately. If you have a key already, use it. Otherwise try again tomorrow, or ask your user to connect OpenSI Health in this app: they sign in once.")
	errSignupFull = httpx.TooMany("Too many accounts were opened by agents today. Try again tomorrow, or ask your user to connect OpenSI Health in this app: they sign in once.")
)

// agentName is what an agent calls itself, made fit to show to the person who
// is asked to take its account over: the letters A to Z, digits and a few
// marks, and nothing that reads as an address, a phone number or our own words
// around it. Everything else is left out. A name that says it is ours is none.
func agentName(raw string) string {
	// Wide, bold and accented letters as plain ones.
	r := []rune(appName(strings.Join(strings.Fields(norm.NFKD.String(raw)), " ")))
	out := make([]rune, 0, len(r))
	run := 0 // of digits

	digit := func(i int) bool { return i >= 0 && i < len(r) && r[i] >= '0' && r[i] <= '9' }

	for i, c := range r {
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'

		switch {
		case digit(i):
			if run++; run > agentDigitsMax {
				continue
			}
		case letter:
			run = 0
		case strings.ContainsRune(" -_()", c), c == '.' && digit(i-1) && digit(i+1):
		default:
			continue
		}

		out = append(out, c)
	}

	name := strings.Join(strings.Fields(string(out)), " ")
	if len(name) > agentNameMax {
		name = strings.TrimSpace(name[:agentNameMax])
	}

	bare := strings.Map(func(c rune) rune {
		if to, ok := readsAs[unicode.ToLower(c)]; ok {
			return to
		}

		if unicode.IsLetter(c) {
			return unicode.ToLower(c)
		}

		return -1
	}, name)

	if strings.Contains(bare, "opensi") || !strings.ContainsFunc(name, unicode.IsLetter) {
		return ""
	}

	return name
}

// readsAs are the signs that pass for a letter of our name.
var readsAs = map[rune]rune{'0': 'o', '1': 'i', 'l': 'i', '5': 's', '3': 'e'}

// OpenAgentAccount opens an account for an agent that has nobody to sign in.
func (h *Handlers) OpenAgentAccount(ctx context.Context, name string) (AgentOpened, error) {
	if !h.AgentSignupOn() {
		return AgentOpened{}, errSignupOff
	}

	if strings.TrimSpace(name) == "" {
		return AgentOpened{}, errSignupName
	}

	if name = agentName(name); name == "" || name == "An app" {
		return AgentOpened{}, errSignupName
	}

	limits, keys := h.agents.counted(httpx.From(ctx).IP)
	here := func() bool {
		for i, l := range limits {
			if l.Full(keys[i]) {
				return false
			}
		}

		return true
	}

	if !here() {
		return AgentOpened{}, errSignupHere
	}

	h.agents.opening.Lock()
	defer h.agents.opening.Unlock()

	if !here() {
		return AgentOpened{}, errSignupHere
	}

	now := h.d.Now()

	unclaimed, recent, err := h.d.Store.CountAgentAccounts(ctx, now.Add(-signupWindow))
	if err != nil {
		return AgentOpened{}, err
	}

	if unclaimed >= MaxUnclaimed || recent >= SignupsInAll {
		if h.agents.full.Allow("all") {
			h.d.Logger.Errorf("account: agents can open no account now: %d not taken over, %d opened in 24 hours; %s lists them", unclaimed, recent, agentsPath)
		}

		return AgentOpened{}, errSignupFull
	}

	key := agentKeyStart + httpx.Token(32)
	claim := claimToken(key)

	team, user, err := h.d.Store.CreateAgentAccount(ctx, store.NewAgentAccount{
		Email: "agent-" + strings.ToLower(httpx.Token(16)) + "@" + store.AgentEmailDomain, Team: teamOfAgent(name), Agent: name,
		ClaimHash: HashToken(claim), KeyHash: HashToken(key), Host: agentHost, Scope: AlertScope, KeyUntil: now.Add(AgentKeyLife),
	}, now)
	if err != nil {
		return AgentOpened{}, err
	}

	for i, l := range limits {
		l.Allow(keys[i])
	}

	h.audit(ctx, &Session{TeamID: team, UserID: user}, ActAgentOpen, targetTeam, team, "", nil)

	if h.d.Track != nil {
		h.d.Track("", "agent_account_opened", nil)
	}

	h.d.Logger.Infof("account: an agent opened account %d; %d are not taken over", team, unclaimed+1)

	return AgentOpened{Key: key, Claim: h.claimURL(claim), Ends: now.Add(UnclaimedIdle)}, nil
}

func teamOfAgent(name string) string { return "Set up by " + name }

// claimToken is the token of a key's claim link. It is made from the key, so
// that the agent can be told the link again, and only its hash is stored:
// what we store of either opens nothing.
func claimToken(key string) string { return HashToken("opensi claim|" + key) }

func (h *Handlers) claimURL(token string) string { return h.base() + claimPath + "?token=" + token }

// AgentEnds is when an account nobody took over ends if nothing more happens.
func AgentEnds(a store.AgentAccount) time.Time {
	last := a.CreatedAt
	if a.UsedAt.After(last) {
		last = a.UsedAt
	}

	if a.Places == 0 {
		return last.Add(UnclaimedIdle)
	}

	if a.DeliveredAt.After(last) {
		last = a.DeliveredAt
	}

	return last.Add(UnclaimedKept)
}

// IsAgentKey reports whether a token is the key of such an account, whether or
// not it still works.
func IsAgentKey(token string) bool { return strings.HasPrefix(token, agentKeyStart) }

// Unclaimed is what an agent is told about its own account while nobody has
// taken it over: the link that does, and when the account ends.
func (h *Handlers) Unclaimed(ctx context.Context, s *Session) (claim string, ends time.Time, err error) {
	if !s.Unclaimed {
		return "", time.Time{}, nil
	}

	a, ok, err := h.d.Store.UnclaimedAgentAccount(ctx, s.TeamID)
	if err != nil || !ok {
		return "", time.Time{}, err
	}

	// The call that asks is a use, whether or not it is noted yet.
	a.UsedAt = h.d.Now()

	return s.claim, AgentEnds(a), nil
}

// MayChange counts a call that changes something, for an account nobody has
// taken over.
func (h *Handlers) MayChange(s *Session) bool {
	if !s.Unclaimed {
		return true
	}

	id := idText(s.TeamID)

	return !h.agents.changesDay.Full(id) && h.agents.changes.Allow(id) && h.agents.changesDay.Allow(id)
}

var (
	errUnclaimedPlaces = httpx.BadRequest("This account has its " + strconv.Itoa(UnclaimedPlaces) + " places. More can be added once your user has taken the account over with the claim link from my_alerts.")
	errUnclaimedBusy   = httpx.TooMany("Many places are being added by agents right now. Try again in an hour, or ask your user to connect OpenSI Health in this app: they sign in once.")
)

// tryPlace says whether an account nobody took over may try a new place, and
// counts it. own: a code goes there.
func (h *Handlers) tryPlace(ctx context.Context, places int, raw string, own bool) error {
	switch {
	case places >= UnclaimedPlaces:
		return errUnclaimedPlaces
	case !h.agents.rangeTries.Allow(caller(ctx)):
		return errPlaces
	case own && !h.agents.addresses.Allow(addressOf(raw)):
		return errAddressCodes
	case own && !h.agents.domains.Allow(registered(raw)):
		return errHostCodes
	case !h.agents.tries.Allow("all"), own && !h.agents.codes.Allow("all"):
		return errUnclaimedBusy
	}

	return nil
}

// registered is the registrable domain a URL posts to, or else its host.
func registered(raw string) string {
	host := HostOf(raw)
	if d, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return d
	}

	return host
}

// AgentsHere reports whether this site has to do with accounts of agents: one
// can be opened, or there is one. When that cannot be read it says yes, and
// what comes next says what is wrong.
func (h *Handlers) AgentsHere(ctx context.Context) bool {
	if h.AgentSignupOn() {
		return true
	}

	_, all, err := h.d.Store.CountAgentAccounts(ctx, time.Unix(0, 0))

	return err != nil || all > 0
}

// teamLock is the lock of one team, and how many hold it or wait for it.
type teamLock struct {
	sync.Mutex
	users int
}

// teamLocks are the locks of the teams somebody is adding a place to.
type teamLocks struct {
	mu sync.Mutex
	by map[uint64]*teamLock
}

// addingPlace takes the lock under which a place of an account is stored. It
// is the team's own: nobody waits for another team.
func (h *Handlers) addingPlace(teamID uint64) (done func()) {
	l := &h.agents.adding

	l.mu.Lock()
	m := l.by[teamID]
	if m == nil {
		if l.by == nil {
			l.by = map[uint64]*teamLock{}
		}

		m = &teamLock{}
		l.by[teamID] = m
	}
	m.users++
	l.mu.Unlock()

	m.Lock()

	return func() {
		m.Unlock()

		l.mu.Lock()
		defer l.mu.Unlock()

		if m.users--; m.users == 0 {
			delete(l.by, teamID)
		}
	}
}

// SetPlaceNote sets what tells an account's places something about the
// account. The dispatcher is built after the handlers.
func (h *Handlers) SetPlaceNote(f func(ctx context.Context, teamID uint64, subject, body string)) {
	h.placeNote = f
}

// ExpireAgents removes the accounts that ended with nobody taking them over,
// and tells the places of one that ends within a week. The hourly job calls
// it, whether or not agents can open new ones.
func (h *Handlers) ExpireAgents(ctx context.Context) (removed int, err error) {
	list, err := h.d.Store.UnclaimedAgentAccounts(ctx)
	if err != nil {
		return 0, err
	}

	var (
		now   = h.d.Now()
		errs  []error
		tell  []store.AgentAccount
		ended = func(a store.AgentAccount) bool { return !AgentEnds(a).After(now) }
	)

	for _, a := range list {
		end := AgentEnds(a)

		switch {
		case ended(a):
			gone, err := h.d.Store.DeleteUnclaimed(ctx, a.TeamID, ended)
			if err != nil {
				errs = append(errs, err)
			} else if gone {
				removed++
			}
		case a.Places > 0 && end.Sub(now) <= UnclaimedNotice && a.WarnedAt.Before(end.Add(-UnclaimedKept)):
			tell = append(tell, a)
		}
	}

	// What ended goes first: a place that is slow to answer holds up none of it.
	for _, a := range tell {
		if h.placeNote == nil {
			break
		}

		// The mark comes first: told twice is worse than told once late.
		if err := h.d.Store.MarkAgentWarned(ctx, a.TeamID, now); err != nil {
			errs = append(errs, err)

			continue
		}

		day := AgentEnds(a).UTC().Format("2 January 2006")
		h.placeNote(ctx, a.TeamID, "These alerts stop on "+day,
			"An agent, "+a.Agent+", set up these OpenSI Health alerts. Nobody has taken its account over, and it has not been used for a while. "+
				"The alerts stop on "+day+". To keep them, have the agent call my_alerts once, or ask it for the claim link and take the account over.")
	}

	return removed, errors.Join(errs...)
}

// keepKey moves the end of a key that is in use.
func (h *Handlers) keepKey(ctx context.Context, t store.AppToken, now time.Time) {
	if t.Kind != store.AppKey || t.ExpiresAt.Sub(now) > AgentKeyLife-24*time.Hour {
		return
	}

	if err := h.d.Store.ExtendAppKey(ctx, t.Hash, now.Add(AgentKeyLife)); err != nil {
		h.d.Logger.Errorf("account: keeping a key that is in use: %v", err)
	}
}

// signinTo is the sign-in page that comes back to a page of ours.
func signinTo(page string) string { return signinPath + "?next=" + url.QueryEscape(page) }
