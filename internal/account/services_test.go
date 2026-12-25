package account

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	_ "github.com/opensi-health/opensi-health/internal/probe/kinds/openai" // registers llm.openai
	"github.com/opensi-health/opensi-health/internal/store"
)

// ---- API keys ----

func TestAPIKeyLifecycle(t *testing.T) {
	repo, clk := newFakeRepo(), newClock()
	keys := NewAPIKeys(repo, clk.now)
	ctx := context.Background()

	repo.teams[1] = teamRow(1, "pro")
	repo.teams[2] = teamRow(2, "team")

	raw, err := keys.Create(ctx, 1, Pro, "ci")
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(raw, KeyPrefix) || len(raw) != len(KeyPrefix)+48 {
		t.Fatalf("key %q: want the prefix and 24 random bytes in hex", raw)
	}

	var stored *fakeKey
	for _, k := range repo.keys {
		stored = k
	}

	if stored.hash != HashToken(raw) || strings.Contains(stored.hash, raw) {
		t.Fatal("the table does not hold SHA-256 of the key")
	}

	if stored.Prefix != raw[:12] || len(stored.Prefix) > 16 {
		t.Fatalf("prefix = %q", stored.Prefix)
	}

	team, plan, err := keys.Authenticate(ctx, raw)
	if err != nil || team != 1 || plan != Pro {
		t.Fatalf("Authenticate = %d, %s, %v", team, plan, err)
	}

	for _, bad := range []string{"", "opensi_", raw + "x", strings.TrimPrefix(raw, KeyPrefix), HashToken(raw)} {
		if _, _, err := keys.Authenticate(ctx, bad); !errors.Is(err, ErrAPIKey) {
			t.Errorf("key %q: got %v, want ErrAPIKey", bad, err)
		}
	}

	// Team 2 can neither see nor revoke team 1's key.
	if list, _ := keys.List(ctx, 2); len(list) != 0 {
		t.Fatalf("team 2 sees %d of team 1's keys", len(list))
	}

	if err := keys.Revoke(ctx, 2, stored.ID); statusOf(err) != http.StatusNotFound {
		t.Fatalf("team 2 revoking team 1's key: %v", err)
	}

	if _, _, err := keys.Authenticate(ctx, raw); err != nil {
		t.Fatal("the key stopped working after another team's revoke attempt")
	}

	if err := keys.Revoke(ctx, 1, stored.ID); err != nil {
		t.Fatal(err)
	}

	if _, _, err := keys.Authenticate(ctx, raw); !errors.Is(err, ErrAPIKey) {
		t.Fatalf("a revoked key still authenticates: %v", err)
	}
}

func TestAPIKeyNeedsAPlanWithAPIAccess(t *testing.T) {
	keys := NewAPIKeys(newFakeRepo(), time.Now)

	var r Refusal
	if _, err := keys.Create(context.Background(), 1, Free, "x"); !errors.As(err, &r) {
		t.Fatalf("Free created a key: %v", err)
	}
}

func TestAPIQuotaIsEnforcedInMemory(t *testing.T) {
	repo, clk := newFakeRepo(), newClock()
	keys := NewAPIKeys(repo, clk.now)
	ctx := context.Background()

	if keys.Allow(1, Free) {
		t.Fatal("Free was allowed a keyed call")
	}

	for i := 0; i < 10_000; i++ {
		if !keys.Allow(1, Pro) {
			t.Fatalf("call %d refused within the quota", i+1)
		}
	}

	if keys.Allow(1, Pro) {
		t.Fatal("call 10,001 was allowed on Pro")
	}

	if keys.Usage(1) != 10_000 {
		t.Fatalf("Usage = %d; a refused call was counted", keys.Usage(1))
	}

	// Another team has its own count, and Enterprise has no ceiling.
	if !keys.Allow(2, Pro) || !keys.Allow(3, Enterprise) {
		t.Fatal("one team's usage blocked another")
	}

	if len(repo.usage) != 0 {
		t.Fatal("Allow wrote to the database")
	}

	if err := keys.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	month := monthOf(clk.now())
	if got := repo.usage[usageKey{month, 1}]; got != 10_000 {
		t.Fatalf("api_usage for team 1 = %d, want 10000", got)
	}

	// A second flush adds nothing.
	_ = keys.Flush(ctx)

	if got := repo.usage[usageKey{month, 1}]; got != 10_000 {
		t.Fatalf("a second flush double-counted: %d", got)
	}

	if keys.Allow(1, Pro) {
		t.Fatal("the quota reset after a flush")
	}

	// A restart loads the count back.
	fresh := NewAPIKeys(repo, clk.now)
	if err := fresh.Load(ctx); err != nil {
		t.Fatal(err)
	}

	if fresh.Allow(1, Pro) || fresh.Usage(1) != 10_000 {
		t.Fatalf("after Load: usage %d, and a call was allowed", fresh.Usage(1))
	}

	// A new month starts from zero, and the old month's row is untouched.
	clk.add(31 * 24 * time.Hour)

	if !fresh.Allow(1, Pro) {
		t.Fatal("the quota did not reset in a new month")
	}

	_ = fresh.Flush(ctx)

	if repo.usage[usageKey{month, 1}] != 10_000 || repo.usage[usageKey{monthOf(clk.now()), 1}] != 1 {
		t.Fatalf("usage rows after rollover: %v", repo.usage)
	}
}

func TestFlushStampsLastUsed(t *testing.T) {
	repo, clk := newFakeRepo(), newClock()
	keys := NewAPIKeys(repo, clk.now)
	ctx := context.Background()

	repo.teams[1] = teamRow(1, "pro")
	raw, _ := keys.Create(ctx, 1, Pro, "ci")
	_, _, _ = keys.Authenticate(ctx, raw)

	list, _ := keys.List(ctx, 1)
	if !list[0].LastUsedAt.IsZero() {
		t.Fatal("Authenticate wrote last_used_at on the request path")
	}

	_ = keys.Flush(ctx)

	list, _ = keys.List(ctx, 1)
	if !list[0].LastUsedAt.Equal(clk.now()) {
		t.Fatalf("last_used_at = %v", list[0].LastUsedAt)
	}
}

// ---- private probes ----

type fakeProber struct {
	getenv func(string) string

	mu   sync.Mutex
	keys []string
	mons []catalog.Monitor
	res  probe.Result
}

func (*fakeProber) Kind() string { return "llm.openai" }

func (p *fakeProber) Probe(_ context.Context, m *catalog.Monitor) probe.Result {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.keys = append(p.keys, p.getenv(m.KeyEnv))
	p.mons = append(p.mons, *m)

	return p.res
}

type probeRig struct {
	repo   *fakeRepo
	clk    *clock
	probes *Probes
	prober *fakeProber
}

func newProbeRig(t *testing.T) *probeRig {
	t.Helper()

	r := &probeRig{repo: newFakeRepo(), clk: newClock()}
	r.clk.add(keyChecksSince.Add(time.Hour).Sub(r.clk.now()))
	r.probes = NewProbes(r.repo, testCipher(t), r.clk.now, nil)
	r.probes.resolver = fakeResolver{"api.example.com": {"93.184.216.34"}, "inside.example": {"10.0.0.5"}}
	r.prober = &fakeProber{getenv: r.probes.getenv, res: probe.Result{Class: probe.OK, TTFT: 420 * time.Millisecond}}
	r.probes.SetProbers(map[string]probe.Prober{"llm.openai": r.prober, catalog.KindHTTP: r.prober, catalog.KindOfficial: r.prober})

	r.repo.teams[1] = teamRow(1, "pro")
	r.repo.teams[2] = teamRow(2, "pro")

	return r
}

var goodProbe = ProbeInput{Name: "prod", Kind: "llm.openai", BaseURL: "https://api.example.com/v1", Model: "gpt-x", Key: "sk-customer-secret"}

func TestPrivateProbeCreateEncryptsAndGates(t *testing.T) {
	r := newProbeRig(t)
	ctx := context.Background()

	var refusal Refusal
	if err := r.probes.Create(ctx, 1, Free, goodProbe); !errors.As(err, &refusal) {
		t.Fatalf("Free added a private probe: %v", err)
	}

	most := LimitsFor(Pro).PrivateProbes
	for i := 0; i < most; i++ {
		if err := r.probes.Create(ctx, 1, Pro, goodProbe); err != nil {
			t.Fatalf("probe %d: %v", i+1, err)
		}
	}

	if err := r.probes.Create(ctx, 1, Pro, goodProbe); !errors.As(err, &refusal) {
		t.Fatalf("probe %d on Pro: %v", most+1, err)
	}

	list, _ := r.probes.List(ctx, 1)
	if len(list) != most {
		t.Fatalf("%d targets stored", len(list))
	}

	if bytes.Contains(list[0].CredentialsEnc, []byte("sk-customer-secret")) || len(list[0].CredentialsEnc) == 0 {
		t.Fatal("the key is stored in the clear")
	}

	if list[0].EveryS != 300 {
		t.Fatalf("default interval = %ds, want 300", list[0].EveryS)
	}

	bad := map[string]ProbeInput{
		"private address": {Name: "x", Kind: "llm.openai", BaseURL: "https://inside.example/v1", Model: "m"},
		"loopback":        {Name: "x", Kind: "llm.openai", BaseURL: "https://127.0.0.1/v1", Model: "m"},
		"plain http":      {Name: "x", Kind: "llm.openai", BaseURL: "http://api.example.com/v1", Model: "m"},
		"unknown kind":    {Name: "x", Kind: "llm.nope", Model: "m"},
		"status page":     {Name: "x", Kind: catalog.KindOfficial, Model: "m"},
		"no model":        {Name: "x", Kind: "llm.openai"},
		"no name":         {Kind: "llm.openai", Model: "m"},
		"too frequent":    {Name: "x", Kind: "llm.openai", Model: "m", Every: 10 * time.Second},
		"http, no url":    {Name: "x", Kind: catalog.KindHTTP},
	}

	for name, in := range bad {
		if err := r.probes.Create(ctx, 2, Team, in); statusOf(err) != http.StatusBadRequest {
			t.Errorf("%s: got %v, want a 400", name, err)
		}
	}
}

func TestPrivateProbesDisabledWithoutKey(t *testing.T) {
	repo := newFakeRepo()
	p := NewProbes(repo, nil, time.Now, nil)

	if p.Enabled() {
		t.Fatal("private probes enabled with no ENCRYPTION_KEY")
	}

	err := p.Create(context.Background(), 1, Pro, goodProbe)
	if statusOf(err) != http.StatusBadRequest || !strings.Contains(err.Error(), "ENCRYPTION_KEY") {
		t.Fatalf("got %v, want a clear message", err)
	}

	if n, err := p.RunDue(context.Background(), time.Now()); n != 0 || err != nil {
		t.Fatalf("RunDue without a key = %d, %v", n, err)
	}
}

func TestPrivateProbeTeamScoping(t *testing.T) {
	r := newProbeRig(t)
	ctx := context.Background()

	_ = r.probes.Create(ctx, 1, Pro, goodProbe)
	mine, _ := r.probes.List(ctx, 1)

	if theirs, _ := r.probes.List(ctx, 2); len(theirs) != 0 {
		t.Fatalf("team 2 sees %d of team 1's probes", len(theirs))
	}

	if err := r.probes.Delete(ctx, 2, mine[0].ID); statusOf(err) != http.StatusNotFound {
		t.Fatalf("team 2 deleting team 1's probe: %v", err)
	}

	if left, _ := r.probes.List(ctx, 1); len(left) != 1 {
		t.Fatal("team 2 deleted team 1's probe")
	}

	if err := r.probes.Delete(ctx, 1, mine[0].ID); err != nil {
		t.Fatal(err)
	}
}

func TestRunDue(t *testing.T) {
	r := newProbeRig(t)
	ctx := context.Background()

	_ = r.probes.Create(ctx, 1, Pro, goodProbe)

	n, err := r.probes.RunDue(ctx, r.clk.now())
	if err != nil || n != 1 {
		t.Fatalf("RunDue = %d, %v", n, err)
	}

	// The prober saw the decrypted key through the synthetic env name, and
	// the name is gone once the run is over.
	if len(r.prober.keys) != 1 || r.prober.keys[0] != "sk-customer-secret" {
		t.Fatalf("prober saw keys %q", r.prober.keys)
	}

	m := r.prober.mons[0]
	if m.Kind != "llm.openai" || m.Mode != catalog.ModeInference || m.Target != "gpt-x" ||
		m.BaseURL != "https://api.example.com/v1" || !strings.HasPrefix(m.KeyEnv, "OPENSI_PRIVATE_KEY_") {
		t.Fatalf("monitor = %+v", m)
	}

	if r.probes.getenv(m.KeyEnv) != "" || len(r.probes.env) != 0 {
		t.Fatal("the decrypted key outlived the probe")
	}

	if r.probes.getenv("PATH") != "" {
		t.Fatal("a private probe can read the server's environment")
	}

	list, _ := r.probes.List(ctx, 1)
	if list[0].LastClass != int(probe.OK) || list[0].LastTTFTMS != 420 || !list[0].LastCheckedAt.Equal(r.clk.now()) {
		t.Fatalf("stored result = %+v", list[0])
	}

	// Not due again until every_s has passed.
	r.clk.add(299 * time.Second)

	if n, _ := r.probes.RunDue(ctx, r.clk.now()); n != 0 {
		t.Fatalf("ran %d probes before the interval elapsed", n)
	}

	r.clk.add(time.Second)

	if n, _ := r.probes.RunDue(ctx, r.clk.now()); n != 1 {
		t.Fatalf("ran %d probes once the interval elapsed, want 1", n)
	}
}

// After a downgrade the targets stay, but only the ones the plan still
// allows keep running.
func TestRunDueFollowsThePlan(t *testing.T) {
	r := newProbeRig(t)
	ctx := context.Background()

	_ = r.probes.Create(ctx, 1, Pro, goodProbe)
	_ = r.probes.Create(ctx, 1, Pro, goodProbe)

	r.repo.teams[1] = teamRow(1, "free")

	if n, _ := r.probes.RunDue(ctx, r.clk.now()); n != 0 {
		t.Fatalf("%d private probes ran for a Free team", n)
	}

	r.repo.teams[1] = teamRow(1, "pro")

	if n, _ := r.probes.RunDue(ctx, r.clk.now()); n != 2 {
		t.Fatalf("%d probes ran on Pro, want 2", n)
	}
}

// ---- newsletter ----

func newsToken(t *testing.T, m *fakeMailer, path string) string {
	t.Helper()

	_, token, ok := strings.Cut(m.last().Text, path+"?token=")
	if !ok {
		t.Fatalf("no %s link in %q", path, m.last().Text)
	}

	token, _, _ = strings.Cut(token, "\n")

	return token
}

func TestNewsletterDoubleOptIn(t *testing.T) {
	repo, mail, clk := newFakeRepo(), &fakeMailer{}, newClock()
	n := NewNewsletter(repo, mail, "https://health.example", "session-secret", clk.now)
	ctx := context.Background()

	if err := n.Subscribe(ctx, "Ada@Example.com", "203.0.113.1"); err != nil {
		t.Fatal(err)
	}

	// Signed up is not subscribed: nothing is sent until the link is opened.
	if got, _ := n.Recipients(ctx); len(got) != 0 {
		t.Fatalf("unconfirmed address is a recipient: %v", got)
	}

	token := newsToken(t, mail, "/newsletter/confirm")
	if repo.news["ada@example.com"].hash != HashToken(token) || repo.news["ada@example.com"].hash == token {
		t.Fatal("the table does not hold the hash of the token")
	}

	if ok, _ := n.Confirm(ctx, "wrong"); ok {
		t.Fatal("a wrong token confirmed")
	}

	if ok, err := n.Confirm(ctx, token); !ok || err != nil {
		t.Fatalf("Confirm = %v, %v", ok, err)
	}

	if got, _ := n.Recipients(ctx); len(got) != 1 || got[0] != "ada@example.com" {
		t.Fatalf("recipients = %v", got)
	}

	// Signing up again when already subscribed sends nothing.
	sent := mail.count()
	if err := n.Subscribe(ctx, "ada@example.com", "203.0.113.1"); err != nil || mail.count() != sent {
		t.Fatalf("re-subscribe: err %v, %d extra emails", err, mail.count()-sent)
	}

	// The digest sender can rebuild the unsubscribe link.
	link, ok := n.UnsubscribeURL("ada@example.com")
	if !ok || !strings.HasPrefix(link, "https://health.example/newsletter/unsubscribe?token=") {
		t.Fatalf("UnsubscribeURL = %q, %v", link, ok)
	}

	_, unsub, _ := strings.Cut(link, "token=")

	if ok, _ := n.Unsubscribe(ctx, "wrong"); ok {
		t.Fatal("a wrong token unsubscribed")
	}

	if ok, err := n.Unsubscribe(ctx, unsub); !ok || err != nil {
		t.Fatalf("Unsubscribe = %v, %v", ok, err)
	}

	if got, _ := n.Recipients(ctx); len(got) != 0 {
		t.Fatalf("still a recipient after unsubscribing: %v", got)
	}

	// Coming back needs a fresh confirmation.
	if err := n.Subscribe(ctx, "ada@example.com", "203.0.113.1"); err != nil || mail.count() != sent+1 {
		t.Fatalf("subscribe after unsubscribe: err %v, emails %d", err, mail.count())
	}

	if got, _ := n.Recipients(ctx); len(got) != 0 {
		t.Fatal("re-subscribed without confirming")
	}
}

func TestNewsletterLimitsAndValidation(t *testing.T) {
	repo, mail, clk := newFakeRepo(), &fakeMailer{}, newClock()
	n := NewNewsletter(repo, mail, "https://health.example", "", clk.now)
	ctx := context.Background()

	if err := n.Subscribe(ctx, "not-an-email", "203.0.113.1"); !errors.Is(err, ErrBadEmail) {
		t.Fatalf("got %v", err)
	}

	for i := 0; i < 5; i++ {
		if err := n.Subscribe(ctx, string(rune('a'+i))+"@example.com", "203.0.113.2"); err != nil {
			t.Fatalf("signup %d: %v", i+1, err)
		}
	}

	if err := n.Subscribe(ctx, "z@example.com", "203.0.113.2"); !errors.Is(err, ErrTooMany) {
		t.Fatalf("6th signup from one IP: %v", err)
	}

	if err := n.Subscribe(ctx, "z@example.com", "203.0.113.3"); err != nil {
		t.Fatalf("another IP was limited: %v", err)
	}

	// With no secret the token is random, and the link cannot be rebuilt.
	if _, ok := n.UnsubscribeURL("a@example.com"); ok {
		t.Fatal("UnsubscribeURL claims to work without a secret")
	}

	if ok, _ := n.Confirm(ctx, newsToken(t, mail, "/newsletter/confirm")); !ok {
		t.Fatal("a random token did not confirm")
	}

	if ok, _ := n.Confirm(ctx, ""); ok {
		t.Fatal("an empty token confirmed")
	}
}

// The count shown on the dashboard is this month's: the first read after the
// month turns must not show last month's total.
func TestUsageStartsAgainWithTheMonth(t *testing.T) {
	repo, clk := newFakeRepo(), newClock()
	keys := NewAPIKeys(repo, clk.now)

	repo.usage[usageKey{monthOf(clk.now()), 1}] = 9_999

	if err := keys.Load(context.Background()); err != nil {
		t.Fatal(err)
	}

	if !keys.Allow(1, Pro) || keys.Allow(1, Pro) {
		t.Fatal("the quota of 10,000 was not enforced on the loaded count")
	}

	if got := keys.Usage(1); got != 10_000 {
		t.Fatalf("usage = %d, want 10000", got)
	}

	clk.add(31 * 24 * time.Hour)

	if got := keys.Usage(1); got != 0 {
		t.Fatalf("usage in the new month = %d, want 0", got)
	}

	if !keys.Allow(1, Pro) {
		t.Fatal("the new month's first call was refused")
	}

	if got := keys.Usage(1); got != 1 {
		t.Fatalf("usage after one call in the new month = %d, want 1", got)
	}
}

// The whole life of a subscriber, with SESSION_SECRET set: the confirm link
// and the unsubscribe link then carry the same token for ever.
func TestNewsletterLinksAfterUnsubscribe(t *testing.T) {
	repo, mail, clk := newFakeRepo(), &fakeMailer{}, newClock()
	n := NewNewsletter(repo, mail, "https://health.example", "session-secret", clk.now)
	ctx := context.Background()

	if err := n.Subscribe(ctx, "ada@example.com", "203.0.113.1"); err != nil {
		t.Fatal(err)
	}

	token := newsToken(t, mail, "/newsletter/confirm")

	// An unsubscribe before the confirmation holds too.
	if ok, err := n.Unsubscribe(ctx, token); !ok || err != nil {
		t.Fatalf("Unsubscribe = %v, %v", ok, err)
	}

	if ok, err := n.Confirm(ctx, token); ok || err != nil {
		t.Fatalf("the confirm link worked after an unsubscribe: %v, %v", ok, err)
	}

	if got, _ := n.Recipients(ctx); len(got) != 0 {
		t.Fatalf("recipients after unsubscribe and an old confirm link: %v", got)
	}

	// Unsubscribing twice is still a success.
	if ok, err := n.Unsubscribe(ctx, token); !ok || err != nil {
		t.Fatalf("second Unsubscribe = %v, %v", ok, err)
	}

	// Signing up again sends a link that works, and confirming twice is fine.
	sent := mail.count()

	if err := n.Subscribe(ctx, "ada@example.com", "203.0.113.1"); err != nil || mail.count() != sent+1 {
		t.Fatalf("subscribe again: %v, %d emails", err, mail.count()-sent)
	}

	for range 2 {
		if ok, err := n.Confirm(ctx, newsToken(t, mail, "/newsletter/confirm")); !ok || err != nil {
			t.Fatalf("Confirm after signing up again = %v, %v", ok, err)
		}
	}

	if got, _ := n.Recipients(ctx); len(got) != 1 || got[0] != "ada@example.com" {
		t.Fatalf("recipients = %v", got)
	}

	// A second address is not touched by the first one's links.
	if err := n.Subscribe(ctx, "bob@example.com", "203.0.113.1"); err != nil {
		t.Fatal(err)
	}

	if newsToken(t, mail, "/newsletter/confirm") == token {
		t.Fatal("two addresses share a token")
	}

	if got, _ := n.Recipients(ctx); len(got) != 1 {
		t.Fatalf("an unconfirmed second address is a recipient: %v", got)
	}

	// Without SESSION_SECRET the token is random, so every signup makes the
	// previous link useless and the digest cannot build an unsubscribe link.
	random := NewNewsletter(repo, mail, "https://health.example", "", clk.now)

	if err := random.Subscribe(ctx, "cy@example.com", "203.0.113.2"); err != nil {
		t.Fatal(err)
	}

	first := newsToken(t, mail, "/newsletter/confirm")

	if err := random.Subscribe(ctx, "cy@example.com", "203.0.113.2"); err != nil {
		t.Fatal(err)
	}

	if ok, _ := random.Confirm(ctx, first); ok {
		t.Fatal("a superseded confirm link still worked")
	}

	if ok, err := random.Confirm(ctx, newsToken(t, mail, "/newsletter/confirm")); !ok || err != nil {
		t.Fatalf("Confirm with the latest link = %v, %v", ok, err)
	}

	if link, ok := random.UnsubscribeURL("cy@example.com"); ok || link != "" {
		t.Fatalf("UnsubscribeURL without a secret = %q, %v", link, ok)
	}

	for name, call := range map[string]func(context.Context, string) (bool, error){"Confirm": n.Confirm, "Unsubscribe": n.Unsubscribe} {
		if ok, err := call(ctx, ""); ok || err != nil {
			t.Errorf("%s with an empty token = %v, %v", name, ok, err)
		}
	}
}

var errDown = errors.New("database is down")

// brokenKeys fails the calls whose error is set.
type brokenKeys struct {
	KeyRepo
	list, create, revoke, byHash, add error
}

func (b brokenKeys) APIKeys(ctx context.Context, teamID uint64) ([]store.APIKey, error) {
	if b.list != nil {
		return nil, b.list
	}

	return b.KeyRepo.APIKeys(ctx, teamID)
}

func (b brokenKeys) CreateAPIKey(ctx context.Context, teamID uint64, name, hash, prefix string, now time.Time) (uint64, error) {
	if b.create != nil {
		return 0, b.create
	}

	return b.KeyRepo.CreateAPIKey(ctx, teamID, name, hash, prefix, now)
}

func (b brokenKeys) RevokeAPIKey(ctx context.Context, teamID, id uint64, now time.Time) (bool, error) {
	if b.revoke != nil {
		return false, b.revoke
	}

	return b.KeyRepo.RevokeAPIKey(ctx, teamID, id, now)
}

func (b brokenKeys) APIKeyByHash(ctx context.Context, hash string) (store.APIKeyOwner, bool, error) {
	if b.byHash != nil {
		return store.APIKeyOwner{}, false, b.byHash
	}

	return b.KeyRepo.APIKeyByHash(ctx, hash)
}

func (b brokenKeys) AddAPIUsage(ctx context.Context, teamID uint64, month string, calls int64) error {
	if b.add != nil {
		return b.add
	}

	return b.KeyRepo.AddAPIUsage(ctx, teamID, month, calls)
}

func TestAPIKeyCreateLimits(t *testing.T) {
	repo, clk := newFakeRepo(), newClock()
	keys := NewAPIKeys(repo, clk.now)
	ctx := context.Background()

	repo.teams[1] = teamRow(1, "pro")

	names := func() []string {
		var out []string

		list, _ := keys.List(ctx, 1)
		for _, k := range list {
			out = append(out, k.Name)
		}

		sort.Strings(out)

		return out
	}

	for _, c := range []struct {
		name   string
		status int // 0 means created
		stored string
	}{
		{"", 0, "API key"},
		{"   ", 0, "API key"},
		{"  ci  ", 0, "ci"},
		{strings.Repeat("n", 128), 0, strings.Repeat("n", 128)},
		{strings.Repeat("n", 129), http.StatusBadRequest, ""},
	} {
		before := names()

		_, err := keys.Create(ctx, 1, Pro, c.name)
		if c.status != 0 {
			if statusOf(err) != c.status || len(names()) != len(before) {
				t.Errorf("name of %d characters: %v, %d keys", len(c.name), err, len(names()))
			}

			continue
		}

		if err != nil || !slices.Contains(names(), c.stored) || len(names()) != len(before)+1 {
			t.Errorf("name %q: %v, stored names %v", c.name, err, names())
		}
	}

	// Four exist. The limit counts active keys only.
	for i := 4; i < MaxKeysPerTeam; i++ {
		if _, err := keys.Create(ctx, 1, Pro, "k"); err != nil {
			t.Fatalf("key %d: %v", i+1, err)
		}
	}

	if _, err := keys.Create(ctx, 1, Pro, "one too many"); statusOf(err) != http.StatusBadRequest {
		t.Fatalf("key %d was created: %v", MaxKeysPerTeam+1, err)
	}

	// Another team's keys do not count against this one.
	if _, err := keys.Create(ctx, 2, Team, "theirs"); err != nil {
		t.Fatalf("team 2 hit team 1's limit: %v", err)
	}

	list, _ := keys.List(ctx, 1)
	if err := keys.Revoke(ctx, 1, list[0].ID); err != nil {
		t.Fatal(err)
	}

	// Revoking the same key twice is not found the second time.
	if err := keys.Revoke(ctx, 1, list[0].ID); statusOf(err) != http.StatusNotFound {
		t.Fatalf("second revoke: %v", err)
	}

	raw, err := keys.Create(ctx, 1, Pro, "after a revoke")
	if err != nil {
		t.Fatalf("a revoked key still counts against the limit: %v", err)
	}

	// A key pasted with whitespace around it still works.
	if team, plan, err := keys.Authenticate(ctx, "  "+raw+"\n"); err != nil || team != 1 || plan != Pro {
		t.Fatalf("Authenticate with whitespace = %d, %s, %v", team, plan, err)
	}
}

func TestAPIKeysPassStorageErrorsOn(t *testing.T) {
	repo, clk := newFakeRepo(), newClock()
	ctx := context.Background()

	repo.teams[1] = teamRow(1, "pro")

	raw, err := NewAPIKeys(repo, clk.now).Create(ctx, 1, Pro, "ci")
	if err != nil {
		t.Fatal(err)
	}

	cases := map[string]struct {
		repo brokenKeys
		call func(k *APIKeys) error
	}{
		"create, listing fails": {brokenKeys{KeyRepo: repo, list: errDown}, func(k *APIKeys) error { _, err := k.Create(ctx, 1, Pro, "x"); return err }},
		"create, insert fails":  {brokenKeys{KeyRepo: repo, create: errDown}, func(k *APIKeys) error { _, err := k.Create(ctx, 1, Pro, "x"); return err }},
		"revoke":                {brokenKeys{KeyRepo: repo, revoke: errDown}, func(k *APIKeys) error { return k.Revoke(ctx, 1, 1) }},
		"list":                  {brokenKeys{KeyRepo: repo, list: errDown}, func(k *APIKeys) error { _, err := k.List(ctx, 1); return err }},
		// Not ErrAPIKey: a database failure must not read as "your key is wrong".
		"authenticate": {brokenKeys{KeyRepo: repo, byHash: errDown}, func(k *APIKeys) error { _, _, err := k.Authenticate(ctx, raw); return err }},
	}

	for name, c := range cases {
		if err := c.call(NewAPIKeys(c.repo, clk.now)); !errors.Is(err, errDown) || errors.Is(err, ErrAPIKey) {
			t.Errorf("%s: got %v, want the storage error", name, err)
		}
	}

	if list, _ := repo.APIKeys(ctx, 1); len(list) != 1 {
		t.Fatalf("%d keys after failed calls, want 1", len(list))
	}
}

// Calls counted in memory survive a flush that could not write them, and are
// written once when the database is back.
func TestFlushKeepsWhatItCouldNotWrite(t *testing.T) {
	repo, clk := newFakeRepo(), newClock()
	broken := &brokenKeys{KeyRepo: repo, add: errDown}
	keys := NewAPIKeys(broken, clk.now)
	ctx := context.Background()

	for range 3 {
		if !keys.Allow(1, Pro) {
			t.Fatal("refused within the quota")
		}
	}

	if err := keys.Flush(ctx); !errors.Is(err, errDown) {
		t.Fatalf("Flush = %v, want the storage error", err)
	}

	if got := keys.Usage(1); got != 3 {
		t.Fatalf("usage after a failed flush = %d, want 3", got)
	}

	keys.Allow(1, Pro)

	broken.add = nil

	if err := keys.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	month := monthOf(clk.now())
	if got := repo.usage[usageKey{month, 1}]; got != 4 || keys.Usage(1) != 4 {
		t.Fatalf("stored %d, in memory %d; want 4 and 4", got, keys.Usage(1))
	}

	// Nothing new: a flush writes nothing more.
	if err := keys.Flush(ctx); err != nil || repo.usage[usageKey{month, 1}] != 4 {
		t.Fatalf("idle flush: %v, stored %d", err, repo.usage[usageKey{month, 1}])
	}

	// A second instance starts from what was stored.
	fresh := NewAPIKeys(repo, clk.now)
	if err := fresh.Load(ctx); err != nil || fresh.Usage(1) != 4 {
		t.Fatalf("Load: %v, usage %d", err, fresh.Usage(1))
	}

	// Free has no keyed calls at all, Enterprise no ceiling.
	if keys.Allow(2, Free) || keys.Usage(2) != 0 {
		t.Fatal("a Free team was allowed a keyed call")
	}

	if !keys.Allow(3, Enterprise) {
		t.Fatal("Enterprise was refused")
	}
}

func TestPrivateProbeValidation(t *testing.T) {
	r := newProbeRig(t)
	ctx := context.Background()

	r.probes.resolver = fakeResolver{
		"api.example.com": {"93.184.216.34"}, "inside.example": {"10.0.0.5"}, "localhost": {"127.0.0.1"},
		"rebind.example": {"93.184.216.34", "169.254.169.254"}, "v6.example": {"fd00::1"},
	}

	llm := func(change func(*ProbeInput)) ProbeInput {
		in := goodProbe
		change(&in)

		return in
	}

	refused := map[string]ProbeInput{
		"blank name":       llm(func(in *ProbeInput) { in.Name = "   " }),
		"name too long":    llm(func(in *ProbeInput) { in.Name = strings.Repeat("n", 129) }),
		"model too long":   llm(func(in *ProbeInput) { in.Model = strings.Repeat("m", 256) }),
		"url too long":     llm(func(in *ProbeInput) { in.BaseURL = "https://api.example.com/" + strings.Repeat("p", 512) }),
		"key too long":     llm(func(in *ProbeInput) { in.Key = strings.Repeat("k", 2049) }),
		"blank model":      llm(func(in *ProbeInput) { in.Model = "  " }),
		"no kind":          llm(func(in *ProbeInput) { in.Kind = "" }),
		"bedrock":          llm(func(in *ProbeInput) { in.Kind = "llm.bedrock" }),
		"59 seconds":       llm(func(in *ProbeInput) { in.Every = 59 * time.Second }),
		"over a day":       llm(func(in *ProbeInput) { in.Every = 24*time.Hour + time.Second }),
		"negative":         llm(func(in *ProbeInput) { in.Every = -time.Minute }),
		"userinfo":         llm(func(in *ProbeInput) { in.BaseURL = "https://user:pw@api.example.com/v1" }),
		"localhost":        llm(func(in *ProbeInput) { in.BaseURL = "https://localhost/v1" }),
		"metadata":         llm(func(in *ProbeInput) { in.BaseURL = "https://169.254.169.254/latest" }),
		"one bad answer":   llm(func(in *ProbeInput) { in.BaseURL = "https://rebind.example/v1" }),
		"unique local v6":  llm(func(in *ProbeInput) { in.BaseURL = "https://v6.example/v1" }),
		"mapped loopback":  llm(func(in *ProbeInput) { in.BaseURL = "https://[::ffff:127.0.0.1]/v1" }),
		"does not resolve": llm(func(in *ProbeInput) { in.BaseURL = "https://nowhere.example/v1" }),
		"no scheme":        llm(func(in *ProbeInput) { in.BaseURL = "api.example.com/v1" }),
		"http, plain http": {Name: "x", Kind: catalog.KindHTTP, BaseURL: "http://api.example.com/health"},
		"http, inside":     {Name: "x", Kind: catalog.KindHTTP, BaseURL: "https://inside.example/health"},
	}

	for name, in := range refused {
		if err := r.probes.Create(ctx, 1, Team, in); statusOf(err) != http.StatusBadRequest {
			t.Errorf("%s: got %v, want a 400", name, err)
		}
	}

	if list, _ := r.probes.List(ctx, 1); len(list) != 0 {
		t.Fatalf("%d refused targets were stored", len(list))
	}

	accepted := map[string]ProbeInput{
		"one minute":       llm(func(in *ProbeInput) { in.Every = time.Minute }),
		"one day":          llm(func(in *ProbeInput) { in.Every = 24 * time.Hour }),
		"provider default": llm(func(in *ProbeInput) { in.BaseURL = "" }),
		"no key":           llm(func(in *ProbeInput) { in.Key = "" }),
		"padded":           llm(func(in *ProbeInput) { in.Name, in.Model, in.BaseURL = " n ", " m ", " https://api.example.com/v1 " }),
		"name at limit":    llm(func(in *ProbeInput) { in.Name = strings.Repeat("n", 128) }),
		"http":             {Name: "health", Kind: catalog.KindHTTP, BaseURL: "https://api.example.com/health"},
	}

	for name, in := range accepted {
		if err := r.probes.Create(ctx, 1, Team, in); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	list, _ := r.probes.List(ctx, 1)
	if len(list) != len(accepted) {
		t.Fatalf("%d targets stored, want %d", len(list), len(accepted))
	}

	for _, target := range list {
		if target.Name != strings.TrimSpace(target.Name) || target.BaseURL != strings.TrimSpace(target.BaseURL) ||
			target.Model != strings.TrimSpace(target.Model) || target.TeamID != 1 || target.EveryS < 60 || target.EveryS > 86400 {
			t.Errorf("stored target = %+v", target)
		}
	}

	// Team's fifteen: eight more fit, the sixteenth does not.
	for i := len(accepted); i < 15; i++ {
		if err := r.probes.Create(ctx, 1, Team, goodProbe); err != nil {
			t.Fatalf("probe %d on Team: %v", i+1, err)
		}
	}

	var refusal Refusal
	if err := r.probes.Create(ctx, 1, Team, goodProbe); !errors.As(err, &refusal) || statusOf(err) != http.StatusForbidden {
		t.Fatalf("a sixteenth probe on Team: %v", err)
	}

	if err := r.probes.Create(ctx, 1, Enterprise, goodProbe); err != nil {
		t.Fatalf("Enterprise is unlimited: %v", err)
	}

	if err := r.probes.Delete(ctx, 1, 999_999); statusOf(err) != http.StatusNotFound {
		t.Fatalf("deleting a probe that does not exist: %v", err)
	}
}

// brokenProbes fails the calls whose error is set.
type brokenProbes struct {
	ProbeRepo
	count, create, del, due, save, reported error
}

func (b brokenProbes) ReportedTarget(ctx context.Context, hash string) (store.DueTarget, bool, error) {
	if b.reported != nil {
		return store.DueTarget{}, false, b.reported
	}

	return b.ProbeRepo.ReportedTarget(ctx, hash)
}

func (b brokenProbes) CountPrivateTargets(ctx context.Context, teamID uint64) (int, error) {
	if b.count != nil {
		return 0, b.count
	}

	return b.ProbeRepo.CountPrivateTargets(ctx, teamID)
}

func (b brokenProbes) CreatePrivateTarget(ctx context.Context, t store.PrivateTarget, now time.Time) (uint64, error) {
	if b.create != nil {
		return 0, b.create
	}

	return b.ProbeRepo.CreatePrivateTarget(ctx, t, now)
}

func (b brokenProbes) DeletePrivateTarget(ctx context.Context, teamID, id uint64) (bool, error) {
	if b.del != nil {
		return false, b.del
	}

	return b.ProbeRepo.DeletePrivateTarget(ctx, teamID, id)
}

func (b brokenProbes) DuePrivateTargets(ctx context.Context, now time.Time) ([]store.DueTarget, error) {
	if b.due != nil {
		return nil, b.due
	}

	return b.ProbeRepo.DuePrivateTargets(ctx, now)
}

func (b brokenProbes) SavePrivateResult(ctx context.Context, teamID, id uint64, r store.PrivateResult) error {
	if b.save != nil {
		return b.save
	}

	return b.ProbeRepo.SavePrivateResult(ctx, teamID, id, r)
}

func TestPrivateProbesPassStorageErrorsOn(t *testing.T) {
	r := newProbeRig(t)
	ctx := context.Background()

	if err := r.probes.Create(ctx, 1, Pro, goodProbe); err != nil {
		t.Fatal(err)
	}

	with := func(b brokenProbes) *Probes {
		b.ProbeRepo = r.repo

		p := NewProbes(b, testCipher(t), r.clk.now, nil)
		p.resolver = r.probes.resolver
		p.SetProbers(map[string]probe.Prober{"llm.openai": r.prober})

		return p
	}

	for name, call := range map[string]func() error{
		"create, count fails":  func() error { return with(brokenProbes{count: errDown}).Create(ctx, 1, Pro, goodProbe) },
		"create, insert fails": func() error { return with(brokenProbes{create: errDown}).Create(ctx, 1, Pro, goodProbe) },
		"delete":               func() error { return with(brokenProbes{del: errDown}).Delete(ctx, 1, 1) },
		"due":                  func() error { _, err := with(brokenProbes{due: errDown}).RunDue(ctx, r.clk.now()); return err },
	} {
		if err := call(); !errors.Is(err, errDown) {
			t.Errorf("%s: got %v, want the storage error", name, err)
		}
	}

	if list, _ := r.probes.List(ctx, 1); len(list) != 1 {
		t.Fatalf("%d targets after failed calls, want 1", len(list))
	}

	// A result that cannot be saved is not a run, and the target stays due.
	if n, err := with(brokenProbes{save: errDown}).RunDue(ctx, r.clk.now()); n != 0 || err != nil {
		t.Fatalf("RunDue with a failing save = %d, %v", n, err)
	}

	if list, _ := r.probes.List(ctx, 1); !list[0].LastCheckedAt.IsZero() {
		t.Fatal("a result that was not saved moved last_checked_at")
	}

	// The customer's key is gone from the probers' view once the run is over.
	if got := r.probes.getenv(fmt.Sprintf("OPENSI_PRIVATE_KEY_%d", 1)); got != "" {
		t.Fatalf("the key is still readable after the run: %q", got)
	}

	// Rows sealed under another ENCRYPTION_KEY are skipped, not probed.
	other, err := NewCipher(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}

	rekeyed := NewProbes(r.repo, other, r.clk.now, nil)
	rekeyed.SetProbers(map[string]probe.Prober{"llm.openai": r.prober})

	calls := len(r.prober.mons)

	if n, err := rekeyed.RunDue(ctx, r.clk.now()); n != 0 || err != nil || len(r.prober.mons) != calls {
		t.Fatalf("RunDue under another key = %d, %v, %d probes made", n, err, len(r.prober.mons)-calls)
	}

	// A kind this build has no prober for is skipped.
	none := NewProbes(r.repo, testCipher(t), r.clk.now, nil)
	none.SetProbers(map[string]probe.Prober{})

	if n, err := none.RunDue(ctx, r.clk.now()); n != 0 || err != nil {
		t.Fatalf("RunDue with no prober = %d, %v", n, err)
	}
}

func TestMonitorFromTarget(t *testing.T) {
	llm := monitor(store.PrivateTarget{ID: 7, Kind: "llm.openai", Name: "prod", Model: "gpt-x", BaseURL: "https://api.example.com/v1", EveryS: 120})
	if llm.Mode != catalog.ModeInference || llm.Target != "gpt-x" || llm.BaseURL != "https://api.example.com/v1" ||
		llm.Every != 2*time.Minute || llm.KeyEnv != "" || llm.Service != "private" {
		t.Fatalf("llm monitor = %+v", llm)
	}

	web := monitor(store.PrivateTarget{ID: 8, Kind: catalog.KindHTTP, BaseURL: "https://api.example.com/health", Model: "ignored"})
	if web.Mode != catalog.ModeHTTP || web.Target != "https://api.example.com/health" || web.Tier != "" {
		t.Fatalf("http monitor = %+v", web)
	}

	if llm.ID == web.ID {
		t.Fatal("two targets share a monitor ID")
	}
}

type captureLog struct {
	mu    sync.Mutex
	lines []string
}

func (c *captureLog) Infof(format string, args ...any)  { c.add(format, args...) }
func (c *captureLog) Errorf(format string, args ...any) { c.add(format, args...) }

func (c *captureLog) add(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.lines = append(c.lines, fmt.Sprintf(format, args...))
}

func (c *captureLog) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return strings.Join(c.lines, "\n")
}

func TestMailers(t *testing.T) {
	ctx := context.Background()
	msg := Message{To: "ada@example.com", Subject: "Hello", Text: "body"}

	if _, ok := NewMailer("", "from@example.com", false, nil).(LogMailer); !ok {
		t.Fatal("no Resend key did not pick the log mailer")
	}

	if m, ok := NewMailer("re_key", "from@example.com", false, nil).(*Resend); !ok || m.Key != "re_key" || m.From != "from@example.com" {
		t.Fatalf("a Resend key picked %T", NewMailer("re_key", "from@example.com", false, nil))
	}

	// A mail body carries a sign-in link, which is a credential, and the
	// address is personal data: neither goes to the log. The log says only
	// that a mail was not sent, to whom in masked form, and its subject.
	log := &captureLog{}
	if err := (LogMailer{Log: log}).Send(ctx, msg); err != nil {
		t.Fatal(err)
	}

	if got := log.text(); strings.Contains(got, "body") || strings.Contains(got, "ada@example.com") ||
		!strings.Contains(got, "a***@example.com") || !strings.Contains(got, "Hello") {
		t.Fatalf("LogMailer logged %q", got)
	}

	if err := (LogMailer{}).Send(ctx, msg); err != nil {
		t.Fatal(err)
	}

	var (
		status = http.StatusOK
		auth   string
		got    map[string]any
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		auth = req.Header.Get("Authorization")
		_ = json.NewDecoder(req.Body).Decode(&got)

		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"message":"domain is not verified"}`)
	}))
	defer srv.Close()

	r := &Resend{Key: "re_key", From: "OpenSI <alerts@example.com>", HTTP: srv.Client(), URL: srv.URL}

	if err := r.Send(ctx, msg); err != nil {
		t.Fatal(err)
	}

	if auth != "Bearer re_key" || got["from"] != r.From || got["subject"] != "Hello" || got["text"] != "body" ||
		!reflect.DeepEqual(got["to"], []any{"ada@example.com"}) {
		t.Fatalf("request: auth %q body %v", auth, got)
	}

	status = http.StatusUnprocessableEntity

	err := r.Send(ctx, msg)
	if err == nil || !strings.Contains(err.Error(), "422") || strings.Contains(err.Error(), "re_key") {
		t.Fatalf("a refused send = %v", err)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()

	if err := r.Send(cancelled, msg); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled send = %v", err)
	}

	srv.Close()

	if err := r.Send(ctx, msg); err == nil {
		t.Fatal("a send to a closed server succeeded")
	}
}

func TestNormalizeEmail(t *testing.T) {
	for in, want := range map[string]string{
		"ada@example.com": "ada@example.com", "  Ada@Example.COM\n": "ada@example.com", "a.b+tag@sub.example.co": "a.b+tag@sub.example.co",
		"KIM@EXAMPLE.COM": "kim@example.com", "o'neil_1%x@example.com": "o'neil_1%x@example.com",
	} {
		if got, ok := NormalizeEmail(in); !ok || got != want {
			t.Errorf("NormalizeEmail(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}

	for _, in := range []string{
		"", " ", "@example.com", "ada@", "ada@localhost", "ada@@example.com", "ada@example.com;bob@example.com",
		"<ada@example.com>", "ada@exa mple.com", "ada\t@example.com", strings.Repeat("a", 250) + "@example.com",
		// Plain ASCII only.
		"jos\u00e9@example.com", "ada@ex\u00e4mple.com", "\u212aim@example.com", "kim@example.\u212aom", "\u0130da@example.com",
		"\u0430da@example.com", "ada\u200b@example.com", "ada@example.com\u200b", "\ufeffada@example.com", "ada\u00ad@example.com", "ada\xff@example.com",
		// The database reads "é" as "e", and the Kelvin sign folds to "k".
		"ada@\u00e9xample.com", "\u00e1da@example.com", "\u212aate@example.com",
	} {
		if got, ok := NormalizeEmail(in); ok {
			t.Errorf("NormalizeEmail(%q) accepted it as %q", in, got)
		}
	}
}

// MODE=dev is the one setting that puts a mail, and so a sign-in link, in the
// log. It is how local sign-in works with no keys.
func TestDevModeLogsTheMailAndNothingElseDoes(t *testing.T) {
	link := "https://opensi.example/auth/magic?token=0123456789abcdef"
	msg := Message{To: "ada@example.com", Subject: "Sign in", Text: "Open " + link}

	dev := &captureLog{}
	if err := NewMailer("", "from@example.com", true, dev).Send(context.Background(), msg); err != nil {
		t.Fatal(err)
	}

	if got := dev.text(); !strings.Contains(got, link) || !strings.Contains(got, "to=ada@example.com ") || !strings.Contains(got, "MODE=dev") {
		t.Fatalf("in dev mode the log has %q", got)
	}

	prod := &captureLog{}
	if err := NewMailer("", "from@example.com", false, prod).Send(context.Background(), msg); err != nil {
		t.Fatal(err)
	}

	if got := prod.text(); strings.Contains(got, "token=") || strings.Contains(got, "ada@example.com") || !strings.Contains(got, "a***@example.com") {
		t.Fatalf("outside dev mode the log has %q", got)
	}
}

func TestMaskEmail(t *testing.T) {
	for in, want := range map[string]string{
		"ada@example.com": "a***@example.com", "a@b.co": "a***@b.co", "": "***", "no-at-sign": "***", "@example.com": "***@example.com",
	} {
		if got := MaskEmail(in); got != want {
			t.Errorf("MaskEmail(%q) = %q, want %q", in, got, want)
		}
	}
}

// A customer hears once that their own check is failing, after three failed
// checks in a row, and once that it passes again. A result the probe could
// not judge neither counts nor ends the streak.
func TestOwnCheckAlertsAfterThreeFailuresAndOnRecovery(t *testing.T) {
	r := newProbeRig(t)
	ctx := context.Background()

	var got []PrivateAlert

	r.probes.SetAlert(func(_ context.Context, a PrivateAlert) { got = append(got, a) })

	in := goodProbe
	in.Every = time.Minute

	if err := r.probes.Create(ctx, 1, Pro, in); err != nil {
		t.Fatal(err)
	}

	start := r.clk.now()
	steps := []probe.ErrClass{
		probe.AuthError, probe.Timeout, probe.Inconclusive, probe.ServerError, // the third failure
		probe.AuthError, probe.AuthError, // still failing: no second alert
		probe.OK, probe.OK, // one recovery
		probe.RateLimited, probe.OK, // one failure is not an alert, nor its end
	}

	for i, c := range steps {
		r.prober.res = probe.Result{Class: c}

		if n, err := r.probes.RunDue(ctx, r.clk.now()); err != nil || n != 1 {
			t.Fatalf("step %d: RunDue = %d, %v", i, n, err)
		}

		r.clk.add(time.Minute)
	}

	if len(got) != 2 {
		t.Fatalf("alerts = %+v, want one failing and one recovered", got)
	}

	failing, recovered := got[0], got[1]
	if !failing.Failing || failing.Class != probe.ServerError || !failing.Since.Equal(start) ||
		!failing.At.Equal(start.Add(3*time.Minute)) || failing.TeamID != 1 || failing.Plan != Pro ||
		failing.Name != "prod" || failing.Model != "gpt-x" || failing.Kind != "llm.openai" {
		t.Fatalf("failing alert = %+v", failing)
	}

	if recovered.Failing || recovered.Class != probe.OK || !recovered.Since.Equal(start) ||
		!recovered.At.Equal(start.Add(6*time.Minute)) {
		t.Fatalf("recovered alert = %+v", recovered)
	}

	list, _ := r.probes.List(ctx, 1)
	if list[0].FailStreak != 0 || !list[0].FailingSince.IsZero() {
		t.Fatalf("after a pass the streak is %d since %v", list[0].FailStreak, list[0].FailingSince)
	}
}

// When the result cannot be stored, nobody is alerted: the next check would
// count the same streak again.
func TestOwnCheckAlertsOnlyWhatWasStored(t *testing.T) {
	r := newProbeRig(t)
	ctx := context.Background()

	alerts := 0

	r.probes.SetAlert(func(context.Context, PrivateAlert) { alerts++ })

	if err := r.probes.Create(ctx, 1, Pro, goodProbe); err != nil {
		t.Fatal(err)
	}

	r.probes.repo = brokenProbes{ProbeRepo: r.repo, save: errors.New("database down")}
	r.prober.res = probe.Result{Class: probe.AuthError}

	for i := 0; i < 4; i++ {
		_, _ = r.probes.RunDue(ctx, r.clk.now())
		r.clk.add(10 * time.Minute)
	}

	if alerts != 0 {
		t.Fatalf("%d alerts from results that were never stored", alerts)
	}
}

func TestStreakStaysInItsColumn(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

	n, since, failing, _ := streak(store.PrivateTarget{FailStreak: maxStreak, FailingSince: now.Add(-time.Hour)}, probe.Timeout, now)
	if n != maxStreak || !since.Equal(now.Add(-time.Hour)) || failing {
		t.Fatalf("a long streak = %d since %v, failing alert %v", n, since, failing)
	}
}

// The customer's key reaches the prober and nothing else: not a log line on
// any path a check can take, and not an alert.
func TestOwnKeyIsNeverLoggedOrAlerted(t *testing.T) {
	r := newProbeRig(t)
	ctx := context.Background()
	log := &logLines{}

	r.probes.log = log

	var alerts []PrivateAlert

	r.probes.SetAlert(func(_ context.Context, a PrivateAlert) { alerts = append(alerts, a) })

	if err := r.probes.Create(ctx, 1, Pro, goodProbe); err != nil {
		t.Fatal(err)
	}

	// Failing checks that are stored, then one that cannot be.
	r.prober.res = probe.Result{Class: probe.AuthError}

	for i := 0; i < FailAlertAfter; i++ {
		_, _ = r.probes.RunDue(ctx, r.clk.now())
		r.clk.add(10 * time.Minute)
	}

	r.probes.repo = brokenProbes{ProbeRepo: r.repo, save: errors.New("database down")}
	_, _ = r.probes.RunDue(ctx, r.clk.now())

	if len(r.prober.keys) == 0 || len(alerts) != 1 || log.text() == "" {
		t.Fatalf("the test did not run: %d probes, %d alerts, log %q", len(r.prober.keys), len(alerts), log.text())
	}

	if strings.Contains(log.text(), "customer-secret") {
		t.Fatalf("the key is in the log: %s", log.text())
	}

	if strings.Contains(fmt.Sprintf("%+v", alerts), "customer-secret") {
		t.Fatalf("the key is in an alert: %+v", alerts)
	}
}

// The probers of customers' checks are this service's own: they see the
// customer's key, and they refuse an address inside our network at the moment
// of the call, whatever was checked when the URL was saved.
func TestI69ACustomersCheckUsesItsKeyAndTheGuard(t *testing.T) {
	ctx := context.Background()

	var asked []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusTeapot)
	}))
	defer srv.Close()

	run := func(rt http.RoundTripper) {
		t.Helper()

		r := newProbeRig(t)
		p := NewProbes(r.repo, testCipher(t), r.clk.now, nil)
		p.resolver, p.transport = r.probes.resolver, rt

		if err := p.Create(ctx, 1, Pro, goodProbe); err != nil {
			t.Fatal(err)
		}

		// What the name resolves to later is not up to us.
		for _, target := range r.repo.targets {
			target.BaseURL = srv.URL
		}

		if n, err := p.RunDue(ctx, r.clk.now()); n != 1 || err != nil {
			t.Fatalf("RunDue = %d, %v", n, err)
		}
	}

	run(nil)

	if len(asked) != 0 {
		t.Fatalf("a check reached %s, inside our network", srv.URL)
	}

	run(http.DefaultTransport)

	if len(asked) != 1 || asked[0] != "Bearer "+goodProbe.Key {
		t.Fatalf("the provider was asked with %q, want the customer's key", asked)
	}
}

// Before keyChecksSince a check with the customer's key made no call and was
// stored as an auth error. The first real result starts its record: a good
// one is no recovery, and a bad one counts as the first. A failure from after
// that time is told like any other, and so is one of a check of another kind.
func TestAStreakFromBeforeTheCallsWereMadeIsForgotten(t *testing.T) {
	before, after := keyChecksSince.Add(-9*24*time.Hour), keyChecksSince.Add(10*time.Minute)

	for name, c := range map[string]struct {
		kind    string
		since   time.Time
		last    probe.ErrClass
		results []probe.ErrClass
		alerts  []bool // failing, or passing again
		start   time.Time
	}{
		"it passes":                 {"llm.openai", before, probe.AuthError, []probe.ErrClass{probe.OK, probe.OK}, nil, time.Time{}},
		"nothing to judge, then ok": {"llm.openai", before, probe.AuthError, []probe.ErrClass{probe.Inconclusive, probe.OK}, nil, time.Time{}},
		"the key is refused":        {"llm.openai", before, probe.AuthError, []probe.ErrClass{probe.AuthError, probe.AuthError}, nil, keyChecksSince.Add(time.Hour)},
		"and refused a third time": {"llm.openai", before, probe.AuthError,
			[]probe.ErrClass{probe.AuthError, probe.AuthError, probe.AuthError, probe.OK}, []bool{true, false}, time.Time{}},
		"a failure from after it": {"llm.openai", after, probe.AuthError, []probe.ErrClass{probe.OK}, []bool{false}, time.Time{}},
		"another kind of failure": {"llm.openai", before, probe.Timeout, []probe.ErrClass{probe.OK}, []bool{false}, time.Time{}},
		"a check of an address":   {catalog.KindHTTP, before, probe.AuthError, []probe.ErrClass{probe.OK}, []bool{false}, time.Time{}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newProbeRig(t)
			ctx := context.Background()

			var got []bool

			r.probes.SetAlert(func(_ context.Context, a PrivateAlert) { got = append(got, a.Failing) })

			in := goodProbe
			in.Kind = c.kind

			if err := r.probes.Create(ctx, 1, Pro, in); err != nil {
				t.Fatal(err)
			}

			list, _ := r.probes.List(ctx, 1)
			if err := r.repo.SavePrivateResult(ctx, 1, list[0].ID, store.PrivateResult{
				Class: uint8(c.last), TTFTMS: -1, At: r.clk.now().Add(-time.Hour), Streak: 2000, FailingSince: c.since,
			}); err != nil {
				t.Fatal(err)
			}

			for _, class := range c.results {
				r.prober.res = probe.Result{Class: class}

				if n, err := r.probes.RunDue(ctx, r.clk.now()); n != 1 || err != nil {
					t.Fatalf("RunDue = %d, %v", n, err)
				}

				r.clk.add(10 * time.Minute)
			}

			if !slices.Equal(got, c.alerts) {
				t.Errorf("told %v, want %v", got, c.alerts)
			}

			if list, _ = r.probes.List(ctx, 1); !list[0].FailingSince.Equal(c.start) {
				t.Errorf("failing since %v, want %v", list[0].FailingSince, c.start)
			}
		})
	}

	// A check the customer runs was always really called.
	if neverCalled(store.PrivateTarget{Kind: "llm.openai", Reported: true, LastClass: int(probe.AuthError), FailStreak: 5, FailingSince: before}) {
		t.Error("a reported check's streak is forgotten")
	}
}
