package account

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Private probes check a customer's own endpoint with the customer's own
// key. Their results are shown to the owning team only; they never feed the
// public status, the snapshot, or any public page.

// Bounds on a private probe's interval.
const (
	MinPrivateEvery     = 60 * time.Second
	DefaultPrivateEvery = 5 * time.Minute
	MaxPrivateEvery     = 24 * time.Hour
)

// privateWorkers is how many private probes run at once.
const privateWorkers = 4

// ProbeRepo is the storage private probes need. *store.Store implements it.
type ProbeRepo interface {
	CreatePrivateTarget(ctx context.Context, t store.PrivateTarget, now time.Time) (uint64, error)
	PrivateTargets(ctx context.Context, teamID uint64) ([]store.PrivateTarget, error)
	CountPrivateTargets(ctx context.Context, teamID uint64) (int, error)
	DeletePrivateTarget(ctx context.Context, teamID, id uint64) (bool, error)
	DuePrivateTargets(ctx context.Context, now time.Time) ([]store.DueTarget, error)
	SavePrivateResult(ctx context.Context, teamID, id uint64, r store.PrivateResult) error
	ReportedTarget(ctx context.Context, reportHash string) (store.DueTarget, bool, error)
}

// ProbeInput is the "add a private probe" form.
type ProbeInput struct {
	Name    string
	Kind    string
	BaseURL string
	Model   string
	Key     string
	Every   time.Duration
	// ServiceID is the catalog service whose official status is shown
	// beside the check. A reported check needs one.
	ServiceID uint32
}

// Probes manages and runs private probe targets.
type Probes struct {
	repo     ProbeRepo
	cipher   *Cipher
	now      func() time.Time
	log      Logger
	resolver Resolver
	// transport carries the checks we run. Nil is the guarded transport.
	transport http.RoundTripper

	once    sync.Once
	probers map[string]probe.Prober

	// env holds the decrypted key of each target that is running right now,
	// under a synthetic name. It is the only thing the probers' Getenv can
	// see: a private probe can never read the server's real environment.
	mu  sync.RWMutex
	env map[string]string

	// services: websites and endpoints are checked under My services, by a
	// runner of their own, and share one allowance with the checks here.
	services bool

	// alert is told when a target starts failing and when it passes again.
	alert func(context.Context, PrivateAlert)
}

// FailAlertAfter is how many checks in a row must fail before the customer
// is alerted. One failed call is noise; three, a minute apart, is not.
const FailAlertAfter = 3

// maxStreak keeps the stored count inside its column; the count matters
// only up to FailAlertAfter.
const maxStreak = 10000

// PrivateAlert says that a customer's own check started failing, or passes
// again after it failed long enough to alert.
type PrivateAlert struct {
	TeamID   uint64
	Plan     Plan
	TargetID uint64
	Name     string
	Kind     string
	Model    string
	// Failing is true for "it is failing" and false for "it recovered".
	Failing bool
	// Class is the outcome of the check that raised the alert.
	Class probe.ErrClass
	// Since is when the first failed check of the streak ran.
	Since time.Time
	At    time.Time
}

// SetAlert sets what is told about failing and recovered targets.
func (p *Probes) SetAlert(f func(context.Context, PrivateAlert)) { p.alert = f }

// streak works out the failure streak a result leaves a target in, and the
// alert it raises, if any. An inconclusive result says nothing about the
// customer's calls, so it neither adds to the streak nor ends it.
func streak(t store.PrivateTarget, class probe.ErrClass, now time.Time) (n int, since time.Time, failing, recovered bool) {
	switch class {
	case probe.OK:
		return 0, time.Time{}, false, t.FailStreak >= FailAlertAfter
	case probe.Inconclusive:
		return t.FailStreak, t.FailingSince, false, false
	}

	n, since = t.FailStreak+1, t.FailingSince
	if t.FailStreak == 0 || since.IsZero() {
		since = now
	}

	return min(n, maxStreak), since, n == FailAlertAfter, false
}

// keyChecksSince is the release from which a check we run with the
// customer's key really calls the model. Before it no call was made and every
// such check was stored as an auth error, so a failure streak from then is
// ours and not the customer's.
//
// It has to be the time of that release, or the last midnight before it. A
// streak that starts at or after it is told as any other. If the release is
// live a little earlier, a check whose key is really refused starts again at
// each result until this time, and is told three checks after it.
var keyChecksSince = time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)

// neverCalled reports whether a target's failure streak is from before we
// made the calls of such checks (keyChecksSince).
func neverCalled(t store.PrivateTarget) bool {
	return strings.HasPrefix(t.Kind, "llm.") && !t.Reported && t.LastClass == int(probe.AuthError) &&
		!t.FailingSince.IsZero() && t.FailingSince.Before(keyChecksSince)
}

// NewProbes builds the service.
func NewProbes(repo ProbeRepo, cipher *Cipher, now func() time.Time, log Logger) *Probes {
	return &Probes{repo: repo, cipher: cipher, now: now, log: orNop(log), env: map[string]string{}}
}

// SetProbers replaces the probers. Only tests use it: the ones built from the
// registry on first use are the only ones that see a customer's key and that
// cannot reach our own network. The probers of our public checks do neither.
func (p *Probes) SetProbers(m map[string]probe.Prober) {
	p.once.Do(func() {})
	p.probers = m
}

func (p *Probes) getenv(name string) string {
	p.mu.RLock()
	defer p.mu.RUnlock()

	return p.env[name]
}

func (p *Probes) build() map[string]probe.Prober {
	p.once.Do(func() {
		// Its own client on the guarded transport: the endpoint is whatever
		// the customer typed, so it must not be able to reach our network.
		rt := p.transport
		if rt == nil {
			rt = GuardedTransport()
		}

		p.probers = probe.Build(probe.Deps{Client: probe.NewClient(rt), Getenv: p.getenv, Now: p.now})
	})

	return p.probers
}

// Enabled reports whether private probes can be stored at all.
func (p *Probes) Enabled() bool { return p.cipher.Enabled() }

// privateKind reports whether a customer can pick a probe kind. Vendor
// status pages are left out because they need no key and are already public;
// Bedrock because it signs with three credentials and a target stores one.
func privateKind(kind string) bool {
	return kind != catalog.KindOfficial && kind != "llm.bedrock"
}

// offered is privateKind on this instance: with My services on, a website is
// added there.
func (p *Probes) offered(kind string) bool {
	return privateKind(kind) && !(p.services && kind == catalog.KindHTTP)
}

// Kinds lists the probe kinds a customer can pick.
func (p *Probes) Kinds() []string {
	var out []string

	for _, k := range probe.KindNames() {
		if p.offered(k) {
			out = append(out, k)
		}
	}

	return out
}

func (p *Probes) knownKind(kind string) bool {
	if p.probers != nil {
		_, ok := p.probers[kind]

		return ok && p.offered(kind)
	}

	return probe.Kinds()[kind] && p.offered(kind)
}

// active reports whether a team's position-th private target still runs.
func (p *Probes) active(plan Plan, position int) bool {
	if p.services {
		return ModelCallActive(plan, position)
	}

	return PrivateProbeActive(plan, position)
}

func (p *Probes) canAdd(plan Plan, current int) error {
	if p.services {
		return CanAddModelCall(plan, current)
	}

	return CanAddPrivateProbe(plan, current)
}

// elsewhere reports whether a target is not run or shown here: a website is
// My services' while that is on, and one added there rests while it is off.
func (p *Probes) elsewhere(t store.PrivateTarget) bool {
	return t.Kind == catalog.KindHTTP && (p.services || t.Service)
}

// Create stores a target. The key is encrypted before it is written and is
// never read back out to the UI.
func (p *Probes) Create(ctx context.Context, teamID uint64, plan Plan, in ProbeInput) error {
	if !p.cipher.Enabled() {
		return httpx.BadRequest(NoKeyMessage)
	}

	n, err := p.repo.CountPrivateTargets(ctx, teamID)
	if err != nil {
		return err
	}

	if err := p.canAdd(plan, n); err != nil {
		return err
	}

	in.Name, in.Model, in.BaseURL = strings.TrimSpace(in.Name), strings.TrimSpace(in.Model), strings.TrimSpace(in.BaseURL)

	switch {
	case in.Name == "" || len(in.Name) > 128:
		return httpx.BadRequest("Give the check a name of up to 128 characters.")
	case !p.knownKind(in.Kind):
		return httpx.BadRequest("Pick what to check from the list.")
	case len(in.Model) > 255:
		return httpx.BadRequest("The model name is too long. Use up to 255 characters.")
	case len(in.BaseURL) > 512:
		return httpx.BadRequest("The address is too long. Use up to 512 characters.")
	case len(in.Key) > 2048:
		return httpx.BadRequest("The key is too long. Use up to 2,048 characters.")
	case in.Kind != catalog.KindHTTP && in.Model == "":
		return httpx.BadRequest("Say which model to call.")
	case in.Kind == catalog.KindHTTP && in.BaseURL == "":
		return httpx.BadRequest("Type the address to check.")
	}

	if in.BaseURL != "" {
		if _, err := CheckPublicURL(ctx, in.BaseURL, p.resolver); err != nil {
			return httpx.BadRequest(netguard.Say(err))
		}
	}

	if in.Every == 0 {
		in.Every = DefaultPrivateEvery
	}

	if in.Every < MinPrivateEvery || in.Every > MaxPrivateEvery {
		return httpx.BadRequest("A check can run every minute at the most, and once a day at the least.")
	}

	sealed, err := p.cipher.Seal([]byte(in.Key))
	if err != nil {
		return err
	}

	_, err = p.repo.CreatePrivateTarget(ctx, store.PrivateTarget{
		TeamID: teamID, Name: in.Name, Kind: in.Kind, BaseURL: in.BaseURL, Model: in.Model,
		CredentialsEnc: sealed, EveryS: uint32(in.Every / time.Second),
	}, p.now())

	return err
}

// List returns a team's targets. The handler shows everything but the
// credentials.
func (p *Probes) List(ctx context.Context, teamID uint64) ([]store.PrivateTarget, error) {
	list, err := p.repo.PrivateTargets(ctx, teamID)

	return slices.DeleteFunc(list, p.elsewhere), err
}

// Delete removes one of the team's targets.
func (p *Probes) Delete(ctx context.Context, teamID, id uint64) error {
	ok, err := p.repo.DeletePrivateTarget(ctx, teamID, id)
	if err != nil {
		return err
	}

	if !ok {
		return httpx.NotFound("That check is not here any more.")
	}

	return nil
}

// monitor describes a stored target to a prober. The key travels through
// KeyEnv, a name that exists only in this service's own map.
func monitor(t store.PrivateTarget) *catalog.Monitor {
	m := &catalog.Monitor{
		ID:      catalog.Hash("private", fmt.Sprint(t.ID)),
		Service: "private", Kind: t.Kind, Name: t.Name,
		Mode: catalog.ModeInference, Target: t.Model, Tier: catalog.TierCheap,
		BaseURL: t.BaseURL, Every: time.Duration(t.EveryS) * time.Second,
	}

	if t.Kind == catalog.KindHTTP {
		m.Mode, m.Target, m.Tier = catalog.ModeHTTP, t.BaseURL, ""
	}

	return m
}

// RunDue probes every enabled target whose interval has elapsed and stores
// the outcome. It returns how many ran. Call it from a one-minute cron.
func (p *Probes) RunDue(ctx context.Context, now time.Time) (int, error) {
	if !p.cipher.Enabled() {
		return 0, nil
	}

	due, err := p.repo.DuePrivateTargets(ctx, now)
	if err != nil {
		return 0, err
	}

	probers := p.build()

	var (
		wg  sync.WaitGroup
		sem = make(chan struct{}, privateWorkers)
		mu  sync.Mutex
		ran int
	)

	for _, d := range due {
		prober, ok := probers[d.Kind]
		// A team that downgraded keeps its targets; the ones beyond the
		// plan's allowance stop running.
		// A check the customer reports is never ours to run.
		if !ok || d.Reported || !p.active(ParsePlan(d.Plan), d.Position) || p.elsewhere(d.PrivateTarget) {
			continue
		}

		wg.Add(1)

		go func(d store.DueTarget) {
			defer wg.Done()

			sem <- struct{}{}
			defer func() { <-sem }()

			if p.run(ctx, prober, d, now) {
				mu.Lock()
				ran++
				mu.Unlock()
			}
		}(d)
	}

	wg.Wait()

	return ran, nil
}

func (p *Probes) run(ctx context.Context, prober probe.Prober, d store.DueTarget, now time.Time) bool {
	t := d.PrivateTarget

	key, err := p.cipher.Open(t.CredentialsEnc)
	if err != nil {
		// Encrypted under a different ENCRYPTION_KEY. Nothing to probe with.
		p.log.Errorf("private probe %d: credentials cannot be decrypted", t.ID)

		return false
	}

	m := monitor(t)

	if len(key) > 0 {
		m.KeyEnv = fmt.Sprintf("OPENSI_PRIVATE_KEY_%d", t.ID)

		p.mu.Lock()
		p.env[m.KeyEnv] = string(key)
		p.mu.Unlock()

		defer func() {
			p.mu.Lock()
			delete(p.env, m.KeyEnv)
			p.mu.Unlock()
		}()
	}

	cctx, cancel := context.WithTimeout(ctx, probe.ProbeTimeout)
	defer cancel()

	res := prober.Probe(cctx, m)

	ttft := -1
	if res.TTFT > 0 {
		ttft = int(res.TTFT / time.Millisecond)
	}

	return p.record(ctx, d, res.Class, ttft, now)
}

// record stores a check's outcome, whoever ran it, and raises the alert the
// streak calls for. ms is the first-token time of a check we run, or the
// latency a customer reported; below zero is "not measured".
func (p *Probes) record(ctx context.Context, d store.DueTarget, class probe.ErrClass, ms int, now time.Time) bool {
	t := d.PrivateTarget

	// The first result of a real call starts the record: a good one ends no
	// failure, and a bad one is the first of its streak.
	if neverCalled(t) {
		t.FailStreak, t.FailingSince = 0, time.Time{}
	}

	n, since, failing, recovered := streak(t, class, now)

	if err := p.repo.SavePrivateResult(ctx, t.TeamID, t.ID, store.PrivateResult{
		Class: uint8(class), TTFTMS: ms, At: now, Streak: n, FailingSince: since,
	}); err != nil {
		p.log.Errorf("private probe %d: result not saved: %v", t.ID, err)

		return false
	}

	if (failing || recovered) && p.alert != nil {
		a := PrivateAlert{
			TeamID: t.TeamID, Plan: ParsePlan(d.Plan), TargetID: t.ID, Name: t.Name, Kind: t.Kind, Model: t.Model,
			Failing: failing, Class: class, Since: since, At: now,
		}
		if recovered {
			a.Since = t.FailingSince
		}

		p.alert(ctx, a)
	}

	return true
}
