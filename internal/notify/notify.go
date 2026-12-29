// Package notify turns incident and drift events into alerts: it finds the
// rules that match, and sends each team's channels an email, a Slack message
// or a signed webhook, exactly once.
package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// SendTimeout bounds one outbound call.
const SendTimeout = 10 * time.Second

// attempts is how many times one delivery is tried before it is recorded as
// failed. The dedupe key is spent either way, so a retry has to happen here.
const attempts = 2

// workers is how many deliveries of one event are in flight at once.
const workers = 8

// GuestTimeout bounds every send to a guest's channel: the code, the first
// message, a test and each alert. An address that works at set-up works for
// alerts, and one that does not answer keeps its place only this long.
const GuestTimeout = 5 * time.Second

// guestsAtOnce is how many sends to guests are in flight at once.
const guestsAtOnce = 32

// agentsAtOnce is how many sends to accounts that agents opened are in flight
// at once. They have places of their own.
const agentsAtOnce = 8

// failingFor is how long a guest's channel whose last send failed goes after
// the others.
const failingFor = 24 * time.Hour

// A guest's channel is stopped after failed sends in a row, as the store
// counts them. Nobody looks after such a channel.
const (
	guestFails = store.GuestFails
	guestGone  = store.GuestGone
)

// Repo is the storage the dispatcher needs. *store.Store implements it.
type Repo interface {
	MatchingRules(ctx context.Context, serviceID uint32, kind string, severity uint8) ([]store.RuleMatch, error)
	TeamMatchingRules(ctx context.Context, teamID uint64, serviceID uint32, kind string, severity uint8) ([]store.RuleMatch, error)
	EnabledChannels(ctx context.Context, teamID uint64) ([]store.AlertChannel, error)
	ChannelsOfTeams(ctx context.Context, teamIDs []uint64) (map[uint64][]store.AlertChannel, error)
	ToldOfIncident(ctx context.Context, teamID, incidentID uint64, abandoned time.Time) ([]uint64, error)
	InsertDelivery(ctx context.Context, d store.Delivery, now time.Time) (id uint64, fresh bool, err error)
	FinishDelivery(ctx context.Context, id uint64, status, errText string, at time.Time) error
	HoldForDigest(ctx context.Context, id uint64, line string) error
	DigestDue(ctx context.Context, until time.Time) ([]store.DigestItem, error)
	FinishDigest(ctx context.Context, ids []uint64, at time.Time) error
	SaveMessage(ctx context.Context, teamID, deliveryID uint64, body string, now time.Time) error
	TakeFailed(ctx context.Context, teamID, id uint64) (store.Failed, bool, error)
	DropMessage(ctx context.Context, deliveryID uint64) error
	SweepAlerts(ctx context.Context, undo, retry time.Time) error
	AlertEmailsSince(ctx context.Context, since time.Time) (int, error)
	HumanEmailsSince(ctx context.Context, since time.Time) (int, error)
	ProIsFree(ctx context.Context, teamID uint64, paying []string) (bool, error)
	WeeklyEmailsSince(ctx context.Context, since time.Time) (int, error)
	ListEmailsSince(ctx context.Context, since time.Time) (int, error)
	ServicePicks(ctx context.Context, id uint64) ([]uint64, error)
	OwnEmailsSince(ctx context.Context, teamID uint64, since time.Time, events ...string) (team, free, all int, err error)
	ReclaimDelivery(ctx context.Context, key string, stale, now time.Time) (id uint64, ok bool, err error)
	DeliveryStatus(ctx context.Context, key string) (string, error)
	PausedDelivery(ctx context.Context, id uint64) (bool, error)
	LastSaid(ctx context.Context, teamID, channelID, incidentID, before uint64, abandoned time.Time) (string, error)
	NotDue(ctx context.Context, incidentID uint64, since time.Time) (rules, channels []uint64, err error)
	LastSaidAll(ctx context.Context, incidentID uint64, to []store.TeamChannel, abandoned time.Time) (map[uint64]string, error)
	Unsent(ctx context.Context, from, before time.Time) ([]store.Unsent, error)
	FreeSuperseded(ctx context.Context, key string, stale time.Time) (bool, error)
	RetakeDelivery(ctx context.Context, key string, stale, now time.Time) (uint64, bool, error)
	Retake(ctx context.Context, id uint64, key, newKey, event, subject string, stale, now time.Time) (bool, error)
}

// What the site's emails of a UTC day are for. The mail provider's free tier
// sends ProviderDay. Sign-ins always keep ProviderDay less DailyEmailCap,
// alerts always keep AlertsKept, and whichever asks first gets the rest.
const (
	ProviderDay = 100
	AlertsKept  = 40
	// PaidReserve is the last of the day's alert emails, for teams that pay
	// for their plan, DayTests how many tests all teams share, and DayNotices how many of
	// that part may say that a way to sign in was changed.
	PaidReserve = 15
	DayTests    = 10
	DayNotices  = 10
)

// DailyEmailCap is how many alert emails the site sends in a UTC day, the
// daily digests included, so that no number of alerts can lock anybody out.
// Past it, email alerts are recorded as capped and the team's Slack, Discord
// and webhook channels still get them. The weekly email is counted in it and
// may use at most half. See leaves for what stops before it is reached.
const DailyEmailCap = 70

var _ Repo = (*store.Store)(nil)

// DriftEvent says a model's eval score moved away from its baseline.
type DriftEvent struct {
	// ID identifies the finding (the eval run). It is what makes a drift
	// alert go out once; when zero, the day of At is used instead.
	ID          uint64
	ServiceID   uint32
	Service     string // slug
	ServiceName string
	Model       string
	At          time.Time
	Score       float64 // 0..100
	Baseline    float64
	Summary     string
}

// Options configure a Dispatcher. Every field may be left zero.
type Options struct {
	BaseURL string
	Now     func() time.Time
	Logger  account.Logger
	// HTTP sends Slack messages and webhooks. The default refuses to
	// connect to a non-public address and follows no redirect.
	HTTP *http.Client
	// IncidentURL is the public page of an incident. The default is
	// BaseURL/incidents/<id>.
	IncidentURL func(inc *incident.Incident) string
	// ServiceURL is the public page of a service, linked from drift
	// alerts. The default is BaseURL/<slug>.
	ServiceURL func(slug string) string
	// Social, when set, is told about every incident too.
	Social *Social
	// Backoff is the pause before the second attempt.
	Backoff time.Duration
	// Upgrade gives one line added to the daily digest of a team on the free
	// plan, saying what the paid plan adds. Empty adds nothing; the caller
	// sets it only where the paid plan is offered.
	Upgrade func() string
	// EmailCap is the most alert emails sent in a UTC day. Zero means
	// DailyEmailCap; a negative value means no cap.
	EmailCap int
	// Silence, when set, is told of each failed send to a guest, and stops
	// the channel when its failures say so.
	Silence func(ctx context.Context, teamID, channelID uint64) error
	// Uses is what the AI services that a team's own service uses report
	// now. Nil: an alert says nothing of them.
	Uses func(ctx context.Context, serviceID uint64) []string
	// JoinWithin is how long the email about an end waits. Zero means the
	// constant of that name; a negative value sends it at once.
	JoinWithin time.Duration
	// Keep, when set, stores an incident once the alerts about a change of it
	// are claimed, so that a server stopped right after knows what it told.
	Keep func(ctx context.Context, incidentID uint64) error
	// Told, when set, hears that the email about the end of a failure of a
	// team's own service has gone, or that there is none to send.
	Told func(ctx context.Context, serviceID uint64, since time.Time)
	// Watched, when set, says whether a team still has a service. No end is
	// mailed for one that was removed while it waited.
	Watched func(teamID, serviceID uint64) bool
}

// emailBudget counts the day's emails, and how many of them were weekly
// emails. It is read from the database once a day, so a restart does not reset
// it, and counted in memory after.
type emailBudget struct {
	mu sync.Mutex
	emailDay
}

type emailDay struct {
	day                          string
	used, weekly, tests, signIns int
	// written are those of the weekly ones that an operator wrote to a waitlist.
	written int
	// notices are those of the alerts' part that told of a changed sign-in.
	notices int
	// appointments are those about open appointments (/human).
	appointments                              int
	logged, signInsLogged, appointmentsLogged bool
}

// Dispatcher sends alerts.
type Dispatcher struct {
	repo   Repo
	cipher *account.Cipher
	mail   account.Mailer
	o      Options
	budget emailBudget
	own    ownMail
	ends   endings
	tries  tries
	// tests counts a team's tests by email on testDay.
	testMu  sync.Mutex
	testDay string
	tests   map[uint64]int
	// events puts the calls about one service's incidents in the order they
	// came, while they claim their deliveries and take their places; channels holds the
	// places on guests' channels, so that each is sent one thing at a time, in
	// order, and lines those on other channels, for one service.
	events, channels turns
	lines            lines
	// unclaimed is what claimLate has still to claim, lateFirst its first
	// wait, and mine the rows this process is at work on.
	unclaimed unclaimed
	lateFirst time.Duration
	mine      sync.Map
	// lookedBack: Missed has done its work, or is at it. A send that waited
	// longer than recheck asks again whether a pause took it.
	lookedBack atomic.Bool
	recheck    time.Duration
	// started is when this dispatcher was built: a delivery left pending
	// from before then was not sent.
	started time.Time
	// busy counts the calls about incidents under way; cutoff, when not 0, is
	// when they stop starting sends.
	busy, cutoff atomic.Int64
	failing      failures
	guestTimeout time.Duration
	guestSlots   chan struct{}
	agentSlots   chan struct{}
}

type nopLogger struct{}

func (nopLogger) Infof(string, ...any)  {}
func (nopLogger) Errorf(string, ...any) {}

// NewDispatcher builds the dispatcher. A nil cipher means Slack and webhook
// channels cannot be read, and only email is sent.
func NewDispatcher(repo Repo, cipher *account.Cipher, mailer account.Mailer, o Options) *Dispatcher {
	o.BaseURL = strings.TrimRight(o.BaseURL, "/")

	if o.Now == nil {
		o.Now = time.Now
	}

	if o.Logger == nil {
		o.Logger = nopLogger{}
	}

	if o.HTTP == nil {
		o.HTTP = account.GuardedClient(SendTimeout)
	}

	if o.IncidentURL == nil {
		base := o.BaseURL
		o.IncidentURL = func(inc *incident.Incident) string {
			return base + "/incidents/" + strconv.FormatUint(inc.ID, 10)
		}
	}

	if o.ServiceURL == nil {
		base := o.BaseURL
		// The page of a service is /status/<slug>. "/<slug>" is not a route
		// of this site, so the default put a dead link in every drift alert
		// of a caller that did not set this.
		o.ServiceURL = func(slug string) string { return base + "/status/" + slug }
	}

	if o.Backoff == 0 {
		o.Backoff = 500 * time.Millisecond
	}

	return &Dispatcher{started: o.Now(), lateFirst: lateFirst, recheck: queuedLong, repo: repo, cipher: cipher, mail: mailer, o: o, guestTimeout: GuestTimeout, guestSlots: make(chan struct{}, guestsAtOnce), agentSlots: make(chan struct{}, agentsAtOnce)}
}

// DedupeKey is SHA-256(rule|channel|incident|event[|extra]). The table has a
// unique index on it, so one alert reaches one channel once, whichever
// instance sends it and however often the event is replayed.
func DedupeKey(ruleID, channelID, subjectID uint64, event string, extra ...string) string {
	parts := append([]string{
		strconv.FormatUint(ruleID, 10), strconv.FormatUint(channelID, 10), strconv.FormatUint(subjectID, 10), event,
	}, extra...)
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))

	return hex.EncodeToString(sum[:])
}

// HandleIncident alerts every team with a matching rule, and posts about the
// incident beside that. It returns when all deliveries have been tried. A
// caller that must not wait uses QueueIncident.
func (d *Dispatcher) HandleIncident(ctx context.Context, ev incident.Event) {
	d.QueueIncident(ev)(ctx)
}

// QueueIncident takes the event's place in line and returns the sending of
// it, which must be called, on any goroutine. A channel hears of a service's
// incidents in the order of these calls, so that one is not told open before
// the one before it is told over, and each call's deliveries are claimed before
// the next one's. One whose claim is taken late (claimLate) can be overtaken
// by the next.
func (d *Dispatcher) QueueIncident(ev incident.Event) func(context.Context) {
	turn := d.events.take(uint64(ev.Incident.ServiceID))
	d.busy.Add(1)

	return func(ctx context.Context) {
		defer d.busy.Add(-1)

		d.handleIncident(ctx, ev, turn)
	}
}

func (d *Dispatcher) handleIncident(ctx context.Context, ev incident.Event, turn *turn) {
	inc := &ev.Incident
	defer turn.done()

	var social sync.WaitGroup
	defer social.Wait()

	if d.o.Social != nil {
		social.Go(func() { d.o.Social.HandleIncident(ctx, ev) })
	}

	// The provider's mark changed and the level did not: no rule goes by the
	// mark, so it has nothing for anyone who is alerted.
	if ev.Marked {
		return
	}

	msg, extra, pick, err := d.incidentNews(ev)
	if err != nil {
		d.o.Logger.Errorf("notify: incident %d: %v", inc.ID, err)
	} else {
		var kept func()
		if d.o.Keep != nil {
			kept = func() {
				rec, cancel := recording(ctx)
				defer cancel()

				if err := d.o.Keep(rec, inc.ID); err != nil {
					d.o.Logger.Errorf("notify: saving incident %d: %v", inc.ID, err)
				}
			}
		}

		d.fanOut(ctx, inc.ServiceID, store.RuleStatus, uint8(inc.Severity), msg, inc.ID, string(ev.Kind), extra,
			func(account.Plan) bool { return true }, turn, pick, kept)
	}
}

// incidentNews is the message about an event of an incident, what goes into
// its keys beside the kind, and, for an update, who it has something for.
func (d *Dispatcher) incidentNews(ev incident.Event) (msg Message, extra []string,
	pick func(context.Context, []job) []job, err error) {
	inc := &ev.Incident

	msg, err = incidentMessage(ev, d.o.IncidentURL(inc), d.o.BaseURL, d.o.Now())
	if err != nil {
		return msg, nil, nil, err
	}

	if ev.Kind == incident.Updated {
		// A level worse than the last one told is always news, a milder
		// one unless that easing was told lately. The first alert of a
		// step (worst level and level now) keeps the key without a
		// number, as it was always stored.
		// One held back still goes to a channel that last heard a milder
		// level: a team that added its alert while an easing was held.
		n, news := inc.LevelNews()

		extra = []string{strconv.Itoa(int(inc.Severity)), strconv.Itoa(int(inc.Current))}
		if n > 1 {
			extra = append(extra, "again "+strconv.Itoa(n))
		}

		if last := len(inc.Detail.Timeline) - 1; !news && last >= 0 {
			extra = append(extra, "late "+strconv.FormatInt(inc.Detail.Timeline[last].At.Unix(), 10))
		}

		pick = func(ctx context.Context, jobs []job) []job {
			return d.toHear(ctx, jobs, inc.ID, inc.Current, news)
		}
	}

	// One its provider opened again is told of again, once a period.
	if n := len(inc.Detail.Periods); n > 0 {
		extra = append(extra, "period "+strconv.Itoa(n+1))
	}

	return msg, extra, pick, nil
}

// HandleDrift alerts every team with a drift rule for the service, on plans
// that include drift alerts.
func (d *Dispatcher) HandleDrift(ctx context.Context, ev DriftEvent) {
	msg, err := driftMessage(ev, d.o.ServiceURL(ev.Service), d.o.BaseURL, d.o.Now())
	if err != nil {
		d.o.Logger.Errorf("notify: drift on %s: %v", ev.Service, err)

		return
	}

	extra := []string{ev.Model}
	if ev.ID == 0 {
		extra = append(extra, ev.At.UTC().Format("2006-01-02"))
	}

	// Drift rules carry no severity of their own; Major matches them all.
	d.fanOut(ctx, ev.ServiceID, store.RuleDrift, uint8(status.Major), msg, ev.ID, "drift", extra,
		func(p account.Plan) bool { return account.CanUseDriftAlerts(p) == nil }, nil, nil, nil)
}

type job struct {
	match   store.RuleMatch
	channel store.AlertChannel
	service uint32 // what the alert is about; 0 for a team's own check
	// msg is the alert itself, for the team's history and for sending it
	// again if it does not arrive; nil keeps neither.
	msg *Message
	// use is what an email of this delivery counts as: forPaid, or for an
	// update forWorse or forMilder.
	use mailUse
	// said is the alert's subject where msg is not kept, as for a guest.
	said string
	// id is the delivery's row once this call has claimed it, else 0; key is
	// then its dedupe key and event what it tells of. resumed: it was claimed
	// before, and may have gone then.
	id         uint64
	key, event string
	resumed    bool
	// heard is the level the channel last heard of the incident, for an update.
	heard status.Status
	// missed: the delivery log could not be asked for the claim.
	missed bool
}

// fanOut sends msg to everyone whose rule matches, or to those of them that
// pick, when set, leaves in. kept, when set, is called once every delivery
// has been claimed.
func (d *Dispatcher) fanOut(ctx context.Context, serviceID uint32, kind string, severity uint8, msg Message,
	subjectID uint64, event string, extra []string, planOK func(account.Plan) bool, turn *turn, pick func(context.Context, []job) []job, kept func()) {
	matches, err := d.repo.MatchingRules(ctx, serviceID, kind, severity)
	if err != nil {
		d.o.Logger.Errorf("notify: matching rules for service %d: %v", serviceID, err)

		return
	}

	jobs, err := d.jobs(ctx, serviceID, matches, planOK, 0)

	// A team whose channels could not be read is asked for again, twice.
	for times := 1; err != nil && times <= 2 && !d.pause(time.Duration(times)*d.lateFirst/4); times++ {
		jobs, err = d.jobs(ctx, serviceID, matches, planOK, 0)
	}

	if err != nil {
		d.o.Logger.Errorf("notify: alerts for service %d are left out, channels could not be read", serviceID)
	}

	d.run(ctx, jobs, msg, subjectID, event, func(j job) string {
		return DedupeKey(j.match.RuleID, j.channel.ID, subjectID, event, extra...)
	}, turn, pick, kept)
}

// callLimit is how long one question to, or claim in, the delivery log takes
// at most.
const callLimit = 5 * time.Second

// toHear leaves in the channels that an update of an incident now at a level
// has something for, going by what each last heard of it: none that heard this
// level, and of an update that is not news only those that heard a milder one.
func (d *Dispatcher) toHear(ctx context.Context, jobs []job, incidentID uint64, now status.Status, news bool) []job {
	// Where it can't be read, as if none had heard; lastHeardAll logs it.
	heard, _ := d.lastHeardAll(ctx, jobs, incidentID, d.started)
	out := jobs[:0]

	for _, j := range jobs {
		was := heard[j.channel.ID]
		// One that older news is still to be claimed for hears the level of now
		// in place of it.
		if (was == now || !news && (was == status.NoData || was > now)) && !d.unclaimed.any(aboutIncident{j.channel.ID, incidentID}) {
			continue
		}

		j.heard, j.use = was, useFor(was, now)
		out = append(out, j)
	}

	return out
}

// lastHeardAll is lastHeard of every job's channel, by the channel, asked at
// once. A channel that is not in it heard nothing.
func (d *Dispatcher) lastHeardAll(ctx context.Context, jobs []job, incidentID uint64, abandoned time.Time) (map[uint64]status.Status, error) {
	to := make([]store.TeamChannel, len(jobs))
	for i, j := range jobs {
		to[i] = store.TeamChannel{Team: j.match.TeamID, Channel: j.channel.ID}
	}

	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()

	said, err := d.repo.LastSaidAll(ctx, incidentID, to, abandoned)
	if err != nil {
		d.o.Logger.Errorf("notify: what was last heard of incident %d: %v", incidentID, err)
	}

	heard := map[uint64]status.Status{}
	for id, subject := range said {
		heard[id] = levelHeard(subject)
	}

	return heard, err
}

// lastHeard is the level a channel last heard of an incident, before a
// delivery or, with 0, at all. NoData: nothing, or an end.
func (d *Dispatcher) lastHeard(ctx context.Context, teamID, channelID, incidentID, before uint64) status.Status {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()

	subject, err := d.repo.LastSaid(ctx, teamID, channelID, incidentID, before, d.started)
	if err != nil {
		d.o.Logger.Errorf("notify: what channel %d last heard of incident %d: %v", channelID, incidentID, err)
	}

	return levelHeard(subject)
}

// useFor is what an email counts as that says an incident is at a level to a
// channel that last heard another. To one that heard none it is the first
// word of the incident, and counts as an opening does.
func useFor(heard, now status.Status) mailUse {
	switch {
	case heard == status.NoData || now == status.NoData:
		return forPaid
	case heard > now:
		return forMilder
	}

	return forWorse
}

// jobs pairs each match whose plan allows it with the team's channels the
// plan includes and the alert goes to. With an error, the channels of some
// team could not be read: its jobs are missing, which is not to say it has no
// channel. limit is how long each read may take, 0 for as long as it takes:
// with 0 a database that stalls delays the alerts and drops none.
func (d *Dispatcher) jobs(ctx context.Context, serviceID uint32, matches []store.RuleMatch, planOK func(account.Plan) bool,
	limit time.Duration) ([]job, error) {
	within := func() (context.Context, context.CancelFunc) {
		if limit == 0 {
			return ctx, func() {}
		}

		return context.WithTimeout(ctx, limit)
	}

	var (
		unread []error
		jobs   []job
		teams  []uint64
		seen   = map[uint64]bool{}
		keep   = matches[:0:0]
	)

	for _, m := range matches {
		plan := account.ParsePlan(m.Plan)
		if !planOK(plan) || !account.AlertActive(plan, m.Position) {
			continue
		}

		keep = append(keep, m)

		if !seen[m.TeamID] {
			seen[m.TeamID] = true
			teams = append(teams, m.TeamID)
		}
	}

	// The channels of every team are read at once, however many teams
	// watch the service. If that read fails, each team's is read alone, so
	// one team's trouble does not keep the others' alerts back.
	rctx, cancel := within()
	channels, err := d.repo.ChannelsOfTeams(rctx, teams)

	cancel()

	if err != nil {
		d.o.Logger.Errorf("notify: channels of %d teams: %v", len(teams), err)

		channels = map[uint64][]store.AlertChannel{}

		for _, id := range teams {
			rctx, cancel := within()
			list, err := d.repo.EnabledChannels(rctx, id)

			cancel()

			if err != nil {
				d.o.Logger.Errorf("notify: channels of team %d: %v", id, err)
				unread = append(unread, err)
			}

			channels[id] = list
		}
	}

	for _, m := range keep {
		plan := account.ParsePlan(m.Plan)

		for _, c := range channels[m.TeamID] {
			// A channel kind the plan no longer includes stays stored and
			// goes quiet.
			if account.CanUseChannel(plan, c.Kind) == nil && (m.Channels == nil || slices.Contains(m.Channels, c.ID)) {
				jobs = append(jobs, job{match: m, channel: c, service: serviceID})
			}
		}
	}

	return jobs, errors.Join(unread...)
}

// run claims a delivery for every job and then sends msg for those it
// claimed, a few at a time, and returns when all have been tried.
//
// Calls about one service's incidents claim in the order of their turns, and
// none waits for another's sends: an address that never answers holds up what
// comes after it on that channel alone, about that service. Alerts set up without an account have workers of
// their own, as anyone can point them at such an address. A nil turn does not
// wait and keeps no order.
//
// A process that stops between the claim and the send leaves the row pending,
// and it is not sent later; "Sent alerts" says that it is not known.
func (d *Dispatcher) run(ctx context.Context, jobs []job, msg Message, subjectID uint64, event string, key func(job) string,
	turn *turn, pick func(context.Context, []job) []job, kept func()) {
	turn.wait()

	if pick != nil {
		jobs = pick(ctx, jobs)
	}

	abreast(len(jobs), func(i int) {
		j := &jobs[i]
		j.key, j.event, j.said, j.msg = key(*j), event, msg.Subject, &msg

		claim := *j
		if guestSend(claim) {
			// Its text is not kept, only its subject.
			claim.msg = nil
		}

		if turn != nil {
			d.unclaimed.overtaken(aboutIncident{j.channel.ID, subjectID})
		}

		id, fresh, err := d.claimed(ctx, claim, subjectID, event, j.key)
		j.missed = err != nil

		if err == nil && !fresh && turn != nil {
			id, fresh = d.claimAgain(ctx, claim, subjectID, event, j.key)
			j.resumed = fresh
		}

		if fresh {
			j.id = id
		}
	})

	var wg sync.WaitGroup
	defer wg.Wait()

	if kept != nil {
		wg.Go(kept)
	}

	// Before the turn is given up, so that the next call overtakes it.
	if missed := slices.DeleteFunc(slices.Clone(jobs), func(j job) bool { return !j.missed }); turn != nil && len(missed) > 0 {
		d.claimLate(ctx, missed, subjectID, event)
	}

	d.sendAll(ctx, jobs, subjectID, turn)
}

// claimAgain is for news about an incident whose key is taken. One never sent,
// that nobody is at work on, is taken over. An update of a level the channel has
// heard other news since is of an earlier time, as when a process ended before
// it stored the incident: that one gives the key up.
func (d *Dispatcher) claimAgain(ctx context.Context, j job, subjectID uint64, event, key string) (uint64, bool) {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()

	stale := d.o.Now().Add(-staleClaim)
	if d.started.Before(stale) {
		stale = d.started
	}

	var (
		freed bool
		err   error
	)

	// Only where it is sure that the channel heard something else.
	if j.heard != status.NoData {
		freed, err = d.repo.FreeSuperseded(ctx, key, stale)
	}

	if err == nil && freed {
		return d.claim(ctx, j, subjectID, event, key)
	}

	var (
		id    uint64
		taken bool
	)

	if err == nil {
		id, taken, err = d.repo.RetakeDelivery(ctx, key, stale, d.o.Now())
	}

	if err != nil {
		d.o.Logger.Errorf("notify: claiming an alert again: %v", err)
	}

	return id, taken
}

// sendAll sends the claimed jobs, those of one channel about one service in
// the order of the calls, then gives up the turn, and returns when all have
// been tried. A nil turn is of an alert that is not about an incident: it
// waits for nothing and is not held back by Stop.
func (d *Dispatcher) sendAll(ctx context.Context, jobs []job, subjectID uint64, turn *turn) {
	// Resume leaves these alone, however long they wait for their turn.
	for _, j := range jobs {
		if j.id != 0 {
			d.mine.Store(j.id, true)
			defer d.mine.Delete(j.id)
		}
	}

	var wg sync.WaitGroup
	defer wg.Wait()

	var (
		teams  = make(chan struct{}, workers)
		guests []job
	)

	for _, j := range jobs {
		switch {
		case j.id == 0:
			continue
		case guestSend(j):
			guests = append(guests, j)

			continue
		}

		line := onLine{j.channel.ID, uint64(j.service)}
		queued := time.Now()
		send := func() {
			if turn != nil && d.pausedMeanwhile(ctx, j.id, queued) {
				return
			}

			msg := *j.msg
			if turn != nil {
				// What is not sent stays claimed, for Resume.
				if d.stopped() {
					return
				}

				// Named, so that the mail service sends it once. By the row too: the
				// same key can come round again, for another email.
				msg.Key = j.key + "/" + strconv.FormatUint(j.id, 10)
			}

			d.dispatch(ctx, j, msg, j.event)
		}

		var s *sending
		if turn != nil {
			s = d.lines.add(line, send)
		} else {
			s = newSending(send)
		}

		wg.Go(func() {
			s.run(teams)
			d.lines.sent(line, s)
		})
	}

	if len(guests) > 0 {
		d.runGuests(ctx, guests, turn.done)

		return
	}

	turn.done()
}

// guestSend says whether a job is for an alert set up without an account on a
// channel that is not email.
func guestSend(j job) bool { return j.match.Guest && j.channel.Kind != account.ChannelEmail }

// deliver claims the delivery, sends it, and records the outcome. The claim
// comes first: if the row already exists the alert was sent, or is being
// sent, and nothing happens.
func (d *Dispatcher) deliver(ctx context.Context, j job, msg Message, subjectID uint64, event, key string) {
	j.msg = &msg

	id, fresh := d.claim(ctx, j, subjectID, event, key)
	if !fresh {
		return
	}

	j.id = id
	d.dispatch(ctx, j, msg, event)
}

// dispatch sends a claimed delivery and records the outcome.
func (d *Dispatcher) dispatch(ctx context.Context, j job, msg Message, event string) {
	id := j.id

	rec, cancel := recording(ctx)
	defer cancel()

	if j.channel.Left {
		d.skipLeft(rec, id)

		return
	}

	if j.channel.Kind == account.ChannelEmail {
		// A plan without instant email keeps the alert for the daily digest.
		if !account.InstantEmail(account.ParsePlan(j.match.Plan)) {
			if err := d.repo.HoldForDigest(rec, id, digestLine(msg, d.o.Now())); err != nil {
				d.o.Logger.Errorf("notify: keeping delivery %d for the digest: %v", id, err)
			}

			return
		}

		if !d.takeEmail(ctx, j.match.TeamID, j.use) {
			if err := d.repo.FinishDelivery(rec, id, store.DeliveryCapped, d.capWhy(ctx, j.use), d.o.Now()); err != nil {
				d.o.Logger.Errorf("notify: recording delivery %d: %v", id, err)
			}

			d.keepText(rec, j.match.TeamID, id, msg)

			return
		}
	}

	err := d.attempt(ctx, j.channel, msg)

	// The mail service has an email of this name already: it went before.
	var refused mailError
	if j.resumed && errors.As(err, &refused) && refused.conflict {
		err = nil
	}

	d.finish(rec, j, id, event, err)
}

// claim records that a delivery is being made, and reports whether it is this
// call's to make.
func (d *Dispatcher) claim(ctx context.Context, j job, subjectID uint64, event, key string) (uint64, bool) {
	id, fresh, _ := d.claimed(ctx, j, subjectID, event, key) // logged there

	return id, fresh
}

// claimed is claim for a caller who can come again after an error.
func (d *Dispatcher) claimed(ctx context.Context, j job, subjectID uint64, event, key string) (uint64, bool, error) {
	// One that hangs does not keep the others waiting for long.
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()

	row := store.Delivery{
		TeamID: j.match.TeamID, RuleID: j.match.RuleID, ChannelID: j.channel.ID, IncidentID: subjectID, Event: event,
		DedupeKey: key, ServiceID: j.service, Channel: account.ChannelName(j.channel), Subject: j.said,
	}

	if j.msg != nil {
		row.Subject = j.msg.Subject
	}

	id, fresh, err := d.repo.InsertDelivery(ctx, row, d.o.Now())
	if err != nil {
		d.o.Logger.Errorf("notify: claiming delivery: %v", err)

		return 0, false, err
	}

	return id, fresh, nil
}

// finish records how a claimed delivery ended. It returns the error of the
// recording.
func (d *Dispatcher) finish(rec context.Context, j job, id uint64, event string, err error) error {
	outcome, text := store.DeliverySent, ""
	if err != nil {
		outcome, text = store.DeliveryFailed, safeError(err)
		// A failure is also logged: it is the only sign an operator gets.
		d.o.Logger.Errorf("notify: %s alert to %s channel %d of team %d failed: %s",
			event, j.channel.Kind, j.channel.ID, j.match.TeamID, text)

		if j.msg != nil {
			d.keepText(rec, j.match.TeamID, id, *j.msg)
		}
	}

	recorded := d.repo.FinishDelivery(rec, id, outcome, text, d.o.Now())
	if recorded != nil {
		d.o.Logger.Errorf("notify: recording delivery %d: %v", id, recorded)
	}

	if err != nil && j.match.Guest && d.o.Silence != nil {
		if err := d.o.Silence(rec, j.match.TeamID, j.channel.ID); err != nil {
			d.o.Logger.Errorf("notify: stopping channel %d: %v", j.channel.ID, err)
		}
	}

	return recorded
}

// skipLeft records an alert that is not sent because its address belongs to
// someone who has left the team. The team sees that and can remove the
// channel; nothing is removed for them.
func (d *Dispatcher) skipLeft(ctx context.Context, id uint64) {
	if err := d.repo.FinishDelivery(ctx, id, store.DeliveryLeft, "", d.o.Now()); err != nil {
		d.o.Logger.Errorf("notify: recording delivery %d: %v", id, err)
	}
}

// attempt sends msg, and tries once more after a pause when the failure is
// one a second try can fix.
func (d *Dispatcher) attempt(ctx context.Context, c store.AlertChannel, msg Message) error {
	return d.twice(ctx, func() error { return d.send(ctx, c, msg) })
}

func (d *Dispatcher) twice(ctx context.Context, send func() error) error {
	return d.retry(ctx, retryable, send)
}

// retry sends, and once more after a pause when again says so of the failure.
func (d *Dispatcher) retry(ctx context.Context, again func(error) bool, send func() error) error {
	var err error

	for i := 0; i < attempts; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(d.o.Backoff):
			}
		}

		if err = send(); err == nil || !again(err) {
			break
		}
	}

	return err
}

// recording is the context an outcome is written under. The claim has spent
// the dedupe key, so the row must not stay "pending" because the caller's
// context ended while the alert was being sent.
func recording(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), SendTimeout)
}

// permanent marks a failure that a second attempt cannot fix.
type permanent struct{ error }

func (p permanent) Unwrap() error { return p.error }

// notTakenError marks a failure after which the receiver surely does not
// have the message: it was never connected to, or it answered that it did
// not take it. After any other it may have it.
type notTakenError struct{ error }

func (n notTakenError) Unwrap() error { return n.error }

func notTaken(err error) bool {
	var n notTakenError

	return errors.As(err, &n)
}

// unsent reports whether a request failed before any of it was written.
func unsent(err error) bool {
	var (
		dns  *net.DNSError
		op   *net.OpError
		cert *tls.CertificateVerificationError
		rec  tls.RecordHeaderError
	)

	return errors.As(err, &dns) || errors.As(err, &op) && op.Op == "dial" || errors.As(err, &cert) || errors.As(err, &rec)
}

func retryable(err error) bool {
	var p permanent

	return !errors.As(err, &p)
}

// safeError is the text stored in alert_deliveries.error. A transport error
// from net/http quotes the URL, and a Slack or webhook URL is a secret, so
// only the cause is kept.
func safeError(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}

	return strings.ToValidUTF8(err.Error(), "")
}

// endpoint is the decrypted content of alert_channels.secret_enc.
type endpoint struct {
	URL    string `json:"url"`
	Secret string `json:"secret,omitempty"`
	// Manage is the link that changes or stops alerts set up without an
	// account (guest.go). It is on every message, because it is the only way
	// in. Ours says that we made the webhook, through Discord's approval
	// page, so that disconnecting removes it there too. Key names the channel
	// picked on Slack's or Discord's page: each approval gives another address
	// for the same one.
	Manage string `json:"manage,omitempty"`
	Ours   bool   `json:"ours,omitempty"`
	Key    string `json:"key,omitempty"`
}

func (d *Dispatcher) send(ctx context.Context, c store.AlertChannel, msg Message) error {
	if c.Kind == account.ChannelEmail {
		// The log keeps the mail service's own words; the page says it in ours.
		if err := d.mail.Send(ctx, account.Message{To: c.Target, Subject: msg.Subject, Text: msg.Text, HTML: msg.HTML, Key: msg.Key}); err != nil {
			d.o.Logger.Errorf("notify: mail to channel %d: %v", c.ID, err)

			return newMailError(err)
		}

		return nil
	}

	raw, err := d.cipher.Open(c.SecretEnc)
	if err != nil {
		return permanent{errors.New("channel secret cannot be decrypted")}
	}

	var ep endpoint
	if err := json.Unmarshal(raw, &ep); err != nil || ep.URL == "" {
		return permanent{errors.New("channel secret is malformed")}
	}

	return d.sendTo(ctx, c.Kind, ep, msg)
}

// sendTo sends msg to an endpoint of a kind, in the form the kind reads.
func (d *Dispatcher) sendTo(ctx context.Context, kind string, ep endpoint, msg Message) error {
	msg = msg.managedAt(ep.Manage)

	switch kind {
	case account.ChannelSlack:
		body, err := json.Marshal(map[string]string{"text": msg.Slack})
		if err != nil {
			return permanent{err}
		}

		return d.post(ctx, ep.URL, body, nil)
	case account.ChannelDiscord:
		// No @everyone or role is pinged, whatever a summary says.
		body, err := json.Marshal(map[string]any{"content": msg.Discord, "allowed_mentions": map[string][]string{"parse": {}}})
		if err != nil {
			return permanent{err}
		}

		return d.post(ctx, ep.URL, body, nil)
	case account.ChannelWebhook:
		// A Google Chat incoming webhook takes {"text": ...} and answers our
		// event JSON with 400. It is posted what it reads, unsigned: Chat
		// has no use for our signature, and the URL is its own secret.
		if account.IsGoogleChat(ep.URL) {
			body, err := json.Marshal(map[string]string{"text": msg.Chat})
			if err != nil {
				return permanent{err}
			}

			return d.post(ctx, ep.URL, body, nil)
		}

		ts := strconv.FormatInt(d.o.Now().Unix(), 10)

		return d.post(ctx, ep.URL, msg.Payload, map[string]string{
			"X-OpenSI-Timestamp": ts,
			"X-OpenSI-Signature": Sign(ep.Secret, ts, msg.Payload),
		})
	}

	return permanent{fmt.Errorf("unknown channel kind %q", kind)}
}

// Sign is the value of X-OpenSI-Signature: "sha256=" and the hex
// HMAC-SHA256, under the channel's signing secret, of the timestamp header,
// a dot, and the exact body bytes. Signing the timestamp lets a receiver
// refuse a replayed request.
func Sign(secret, timestamp string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	_, _ = m.Write([]byte(timestamp))
	_, _ = m.Write([]byte("."))
	_, _ = m.Write(body)

	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func (d *Dispatcher) post(ctx context.Context, target string, body []byte, headers map[string]string) error {
	ctx, cancel := context.WithTimeout(ctx, SendTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return permanent{errors.New("channel URL is not valid")}
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "OpenSI-Health-Alerts/1")

	for k, v := range headers {
		req.Header.Set(k, v)
	}

	host := req.URL.Hostname()

	resp, err := d.o.HTTP.Do(req)
	if err != nil {
		if errors.Is(err, account.ErrBlockedAddress) {
			return permanent{account.ErrBlockedAddress}
		}

		if unsent(err) {
			return notTakenError{transportError(err, host)}
		}

		return transportError(err, host)
	}
	defer resp.Body.Close()

	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests:
		return notTakenError{fmt.Errorf(store.AnsweredError+"%d (%s)", resp.StatusCode, host)}
	}

	// 3xx lands here too: redirects are not followed.
	return permanent{fmt.Errorf(store.AnsweredError+"%d (%s)", resp.StatusCode, host)}
}

// transportError says in a few words why a request got no answer, naming
// only the endpoint's host: the rest of a Slack, Discord or webhook URL can
// be its secret, and Go's own error text can carry an address or a path. It
// is what Last alert shows beside a failed delivery.
func transportError(err error, host string) error {
	var (
		dns  *net.DNSError
		op   *net.OpError
		cert *tls.CertificateVerificationError
		rec  tls.RecordHeaderError
	)

	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded):
		return fmt.Errorf("%s did not answer in time", host)
	case errors.As(err, &dns):
		return fmt.Errorf("%s does not resolve", host)
	case errors.As(err, &cert) || errors.As(err, &rec) || strings.Contains(err.Error(), "tls:") || strings.Contains(err.Error(), "x509:"):
		return fmt.Errorf("secure connection to %s failed", host)
	case errors.Is(err, syscall.ECONNREFUSED):
		return fmt.Errorf("%s refused the connection", host)
	case errors.Is(err, syscall.ECONNRESET) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		return fmt.Errorf("%s closed the connection", host)
	case errors.As(err, &op):
		return fmt.Errorf("could not reach %s", host)
	}

	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return fmt.Errorf("%s did not answer in time", host)
	}

	return fmt.Errorf("could not reach %s", host)
}
