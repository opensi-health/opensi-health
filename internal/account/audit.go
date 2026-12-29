package account

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The audit log: what was done in a team, by whom, and what was refused. It
// is not analytics. Deps.Track counts what succeeded; this is durable, per
// team, and records refusals too. docs/DECISIONS-accounts.md, section 11, is
// the record of every choice made here.

// Actions. The strings are stored; never change one that has shipped.
const (
	ActSignin        = "signin"
	ActSigninRefused = "signin.refused"
	ActSignout       = "signout"
	ActPasswordSet   = "password.set"
	ActPasskeyAdd    = "passkey.add"
	ActPasskeyRemove = "passkey.remove"
	ActGitHubAdd     = "github.add"
	ActGitHubRemove  = "github.remove"
	ActNoticeUnsent  = "notice.unsent"
	ActNoticeUnsure  = "notice.unsure"
	ActTeamSwitch    = "team.switch"
	ActKeyCreate     = "apikey.create"
	ActKeyRevoke     = "apikey.revoke"
	ActProbeAdd      = "probe.add"
	ActServiceAdd    = "service.add"
	ActServiceEdit   = "service.edit"
	ActServicePause  = "service.pause"
	ActServiceResume = "service.resume"
	ActServiceDelete = "service.delete"
	ActAppConnect    = "app.connect"
	ActAgentOpen     = "agent.open"
	ActAgentClaim    = "agent.claim"
	ActAgentEnd      = "agent.end"    // a person removed an account they took over
	ActAgentRemove   = "admin.agents" // an operator removed accounts nobody took over
	ActAppDisconnect = "app.disconnect"
	ActProbeDelete   = "probe.delete"
	ActAlertAdd      = "alert.add"
	ActAlertDelete   = "alert.delete"
	ActAlertSeverity = "alert.severity"
	ActAlertChannels = "alert.channels"
	ActAlertRestore  = "alert.restore"
	ActAlertPause    = "alert.pause"
	ActAlertResume   = "alert.resume"
	ActChannelPause  = "channel.pause"
	ActChannelResume = "channel.resume"
	ActAlertRetry    = "alert.retry"
	ActChannelAdd    = "channel.add"
	ActChannelRename = "channel.rename"
	// ActChannelRestore, like ActAlertRestore, is a removal taken back.
	ActChannelRestore = "channel.restore"
	ActChannelDelete  = "channel.delete"
	ActInvite         = "team.invite"
	ActRemoveMember   = store.AuditRemoved
	ActLeaveTeam      = store.AuditLeft
	ActPlanChanged    = "billing.plan_changed"
	ActSeatLost       = "seat.lost"
	ActConfigReload   = "admin.config_reload"
	ActCauseHidden    = "admin.cause_hide"
	ActCSRFRefused    = "csrf.refused"
	// ActAlertEmail is a person's alert email moved to another address of
	// theirs. ActAccountDeleted names nobody: no team, actor or target.
	ActAlertEmail     = "alert_email.change"
	ActAccountDeleted = "account.delete"
	ActOwnerProved    = "owner.prove"
	ActOwnerAsked     = "owner.correct"
	ActOwnerDropped   = "owner.drop"
	ActOwnerAnswered  = "admin.owner_answer"
	ActIssuesClosed   = "admin.issues_close"
	ActIssuesOpened   = "admin.issues_open"
	ActIssuesRemoved  = "admin.issues_remove"
	ActSitesKept      = "admin.sites_keep"
	ActSitesRemoved   = "admin.sites_remove"
	ActFreeProGiven   = "admin.free_pro_give"
	ActFreeProMoved   = "admin.free_pro_change"
	ActFreeProEnded   = "admin.free_pro_end"
	ActFreeProMailed  = "admin.free_pro_mail"
	ActFreeProPlaces  = "admin.free_pro_places"
	ActIssuesAnswer   = "admin.issues_answer"
	ActWrote          = "admin.write"
	ActWroteAgain     = "admin.write_again"
	ActWroteHalt      = "admin.write_stop"
	ActOfferSaved     = "admin.offer_save"
	ActOfferOn        = "admin.offer_on"
	ActOfferStopped   = "admin.offer_stop"
	ActOfferDeleted   = "admin.offer_delete"
	ActOfferFloor     = "admin.offer_floor"

	// The sponsor's sign on the home page.
	ActSponsorApproved = "admin.sponsor_approve"
	ActSponsorRefused  = "admin.sponsor_refuse"
	ActSponsorStopped  = "admin.sponsor_stop"
	ActSponsorPrices   = "admin.sponsor_prices"
	ActSponsorSwitched = "admin.sponsor_switch"
	ActSponsorRefunded = "admin.sponsor_refund"
	ActSponsorPaidBack = "admin.sponsor_paid_back"
)

// Outcomes.
const (
	OutcomeOK      = "ok"
	OutcomeRefused = "refused"
	OutcomeError   = "error"
)

// Reason classes of a refusal. A row says why something was refused, never
// what was submitted.
const (
	ReasonPlanLimit   = "plan_limit"
	ReasonForbidden   = "forbidden"
	ReasonNotFound    = "not_found"
	ReasonRateLimit   = "rate_limit"
	ReasonCSRF        = "csrf"
	ReasonNotMember   = "not_member"
	ReasonSeat        = "seat"
	ReasonLinkInvalid = "link_invalid"
	ReasonCrossSite   = "cross_site"
	ReasonGoogle      = "google"
	ReasonPassword    = "password"
	ReasonPasskey     = "passkey"
	ReasonGitHub      = "github"
)

// Target types.
const (
	targetUser    = "user"
	targetTeam    = "team"
	targetKey     = "apikey"
	targetProbe   = "probe"
	targetAlert   = "alert"
	targetChannel = "channel"
	targetInvite  = "invite"
	targetConfig  = "config"
	targetRoute   = "route"
	targetSent    = "delivery"
	targetApp     = "app"

	targetOwned      = "listed_service"
	targetCorrection = "correction"
	targetFreePro    = "free_pro"
	targetWritten    = "written"
	targetOffer      = "offer"
	targetSponsor    = "sponsor"
)

// Limits.
const (
	// AuditPage and AuditAdminPage are the rows on one page of the two views.
	AuditPage      = 20
	AuditAdminPage = 50
	// DefaultAuditRetentionDays is AUDIT_RETENTION_DAYS when it is not set.
	DefaultAuditRetentionDays = 365

	auditWriteTimeout = 300 * time.Millisecond
	// auditBatchTimeout is for the one insert of an action on many targets.
	auditBatchTimeout = 2 * time.Second
	auditDetailMax    = 512 // the width of audit_log.detail
	auditNameMax      = 120
	// A visitor may leave this many rows that are not "ok" per action and
	// window; the rest are counted and dropped.
	auditFloodMax    = 10
	auditFloodWindow = 10 * time.Minute
	auditPruneBatch  = 5000
	auditPruneRounds = 200
)

// AuditRepo is the storage the audit log needs. *store.Store implements it.
type AuditRepo interface {
	InsertAudit(ctx context.Context, r store.AuditRow) error
	InsertAuditRows(ctx context.Context, rows []store.AuditRow) error
	AuditPrev(ctx context.Context, f store.AuditFilter, before uint64, limit int) (uint64, error)
	AuditByTeam(ctx context.Context, teamID, actor, before uint64, limit int) ([]store.AuditRow, bool, error)
	AuditSearch(ctx context.Context, f store.AuditFilter, before uint64, limit int) ([]store.AuditRow, bool, error)
	PruneAudit(ctx context.Context, before time.Time, batch int) (int64, error)
}

var _ AuditRepo = (*store.Store)(nil)

// Detail is everything the detail column may hold. It is a fixed struct on
// purpose: nothing that is not one of these fields can reach a row, so a
// secret, an error text or a submitted value has no way in.
type Detail struct {
	// Name is how the target was shown on the dashboard: a key's name, a
	// channel's kind and masked target, an invited address masked.
	Name     string `json:"name,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Method   string `json:"method,omitempty"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	Plan     string `json:"plan,omitempty"`
	Provider string `json:"provider,omitempty"`
	// App is the connected app that did it for the person.
	App string `json:"app,omitempty"`
}

// Entry is one thing that happened. TeamID 0 is no team; Actor 0 is the
// system. An empty Outcome is "ok".
type Entry struct {
	TeamID     uint64
	Actor      uint64
	Action     string
	TargetType string
	TargetID   string
	Outcome    string
	Detail     Detail
}

// Audit writes and reads the audit log. A nil *Audit records nothing and
// lists nothing: the feature is off when Deps.Audit is not set.
type Audit struct {
	repo      AuditRepo
	now       func() time.Time
	log       Logger
	retention time.Duration // 0 keeps rows forever
	flood     *httpx.Limiter

	dropped atomic.Int64
	failed  atomic.Int64
}

// AuditRetention reads AUDIT_RETENTION_DAYS. Unset is the default; 0 keeps
// rows forever. Anything else that is not a whole number of days is logged
// and treated as the default, so a typo can neither delete everything nor
// keep everything.
func AuditRetention(raw string, log Logger) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultAuditRetentionDays
	}

	days, err := strconv.Atoi(raw)
	if err != nil || days < 0 {
		orNop(log).Errorf("account: AUDIT_RETENTION_DAYS must be a whole number of days, 0 to keep rows forever; using %d",
			DefaultAuditRetentionDays)

		return DefaultAuditRetentionDays
	}

	return days
}

// NewAudit builds the audit log. retentionDays 0 keeps rows forever.
func NewAudit(repo AuditRepo, retentionDays int, now func() time.Time, log Logger) *Audit {
	if now == nil {
		now = time.Now
	}

	if retentionDays < 0 {
		retentionDays = DefaultAuditRetentionDays
	}

	a := &Audit{
		repo: repo, now: now, log: orNop(log), retention: time.Duration(retentionDays) * 24 * time.Hour,
		flood: httpx.NewLimiter(auditFloodMax, auditFloodWindow),
	}
	a.flood.SetClock(now)

	return a
}

// Enabled reports whether anything is recorded.
func (a *Audit) Enabled() bool { return a != nil && a.repo != nil }

// Dropped is how many rows the flood limit kept out since the process
// started, and Failed how many writes MySQL did not take.
func (a *Audit) Dropped() int64 {
	if a == nil {
		return 0
	}

	return a.dropped.Load()
}

// Failed: see Dropped.
func (a *Audit) Failed() int64 {
	if a == nil {
		return 0
	}

	return a.failed.Load()
}

// RetentionDays is how long a row is kept; 0 is forever.
func (a *Audit) RetentionDays() int {
	if a == nil {
		return 0
	}

	return int(a.retention / (24 * time.Hour))
}

func cut(s string, max int) string {
	if len(s) <= max {
		return s
	}

	s = s[:max]
	for !utf8.ValidString(s) && s != "" {
		s = s[:len(s)-1]
	}

	return s
}

// encode turns a Detail into the text of the column. The name is shortened
// until the whole fits, so the JSON is never cut in half.
func (d Detail) encode() string {
	d.Name = cut(d.Name, auditNameMax)

	for {
		var buf bytes.Buffer

		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)

		if err := enc.Encode(d); err != nil {
			return "{}"
		}

		out := strings.TrimSpace(buf.String())
		if len(out) <= auditDetailMax {
			return out
		}

		if d.Name == "" {
			return "{}"
		}

		d.Name = cut(d.Name, len(d.Name)/2)
	}
}

func parseDetail(s string) Detail {
	var d Detail

	_ = json.Unmarshal([]byte(s), &d)

	return d
}

// Record writes one row. It returns nothing, on purpose: an audit write must
// never fail or hold up the action it describes. The write has a short
// deadline of its own and does not stop when the request is cancelled; a
// failure is logged without the row's detail and counted.
//
// A row that is not "ok" costs its author nothing, so those are limited per
// visitor and action. The visitor's IP is the key of that limit and is not
// written anywhere.
func (a *Audit) Record(ctx context.Context, e Entry) {
	row, ok := a.row(ctx, e)
	if !ok {
		return
	}

	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditWriteTimeout)
	defer cancel()

	if err := a.repo.InsertAudit(wctx, row); err != nil {
		a.failed.Add(1)
		a.log.Errorf("account: audit row for %s (%s) was not written: %v", row.Action, row.Outcome, err)
	}
}

// RecordAll writes the rows of one action on many targets, as Record does,
// in one insert.
func (a *Audit) RecordAll(ctx context.Context, entries []Entry) {
	var rows []store.AuditRow

	for _, e := range entries {
		if row, ok := a.row(ctx, e); ok {
			rows = append(rows, row)
		}
	}

	if len(rows) == 0 {
		return
	}

	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditBatchTimeout)
	defer cancel()

	if err := a.repo.InsertAuditRows(wctx, rows); err != nil {
		a.failed.Add(int64(len(rows)))
		a.log.Errorf("account: %d audit rows for %s were not written: %v", len(rows), rows[0].Action, err)
	}
}

// row is the row an entry becomes. ok is false when nothing is to be written:
// the log is off, or the flood limit kept a row that is not "ok" out.
func (a *Audit) row(ctx context.Context, e Entry) (store.AuditRow, bool) {
	if !a.Enabled() || e.Action == "" {
		return store.AuditRow{}, false
	}

	if e.Outcome == "" {
		e.Outcome = OutcomeOK
	}

	if e.Outcome != OutcomeOK && !a.flood.Allow(httpx.From(ctx).IP+"|"+e.Action) {
		a.dropped.Add(1)

		return store.AuditRow{}, false
	}

	return store.AuditRow{
		At: a.now(), TeamID: e.TeamID, ActorUserID: e.Actor, Action: cut(e.Action, 48),
		TargetType: cut(e.TargetType, 24), TargetID: cut(e.TargetID, 64), Outcome: cut(e.Outcome, 8),
		Detail: e.Detail.encode(),
	}, true
}

// TeamPrev is the cursor of the page before the one TeamPage gives for
// before: 0 when that page is the first.
func (a *Audit) TeamPrev(ctx context.Context, s *Session, before uint64) (uint64, error) {
	if !a.Enabled() || s == nil {
		return 0, nil
	}

	f := store.AuditFilter{HasTeam: true, TeamID: s.TeamID}
	if !s.Owner() {
		f.HasActor, f.Actor = true, s.UserID
	}

	return a.repo.AuditPrev(ctx, f, before, AuditPage)
}

// SearchPrev is TeamPrev for the operators' list.
func (a *Audit) SearchPrev(ctx context.Context, f store.AuditFilter, before uint64) (uint64, error) {
	if !a.Enabled() {
		return 0, nil
	}

	return a.repo.AuditPrev(ctx, f, before, AuditAdminPage)
}

// TeamPage lists the rows the session may see in the team it is acting in:
// the owner sees the team's, a member their own. The team comes from the
// session and from nowhere else, so no request value can reach another
// team's rows.
func (a *Audit) TeamPage(ctx context.Context, s *Session, before uint64) ([]store.AuditRow, bool, error) {
	if !a.Enabled() || s == nil {
		return nil, false, nil
	}

	actor := s.UserID
	if s.Owner() {
		actor = 0
	}

	return a.repo.AuditByTeam(ctx, s.TeamID, actor, before, AuditPage)
}

// Search is the operators' list. The caller has checked IsAdmin.
func (a *Audit) Search(ctx context.Context, f store.AuditFilter, before uint64) ([]store.AuditRow, bool, error) {
	if !a.Enabled() {
		return nil, false, nil
	}

	return a.repo.AuditSearch(ctx, f, before, AuditAdminPage)
}

// Prune removes the rows older than the retention, a batch at a time. Call
// it from the daily retention cron. It stops after a fixed number of batches;
// what is left goes the next night.
func (a *Audit) Prune(ctx context.Context) (int64, error) {
	if !a.Enabled() || a.retention == 0 {
		return 0, nil
	}

	cutoff := a.now().Add(-a.retention)

	var total int64

	for range auditPruneRounds {
		n, err := a.repo.PruneAudit(ctx, cutoff, auditPruneBatch)
		total += n

		if err != nil {
			return total, err
		}

		if n < auditPruneBatch {
			break
		}
	}

	return total, nil
}

// ---- from an error to an outcome ----

// classify says how the result of an action is recorded. A plan limit, a
// 403, a 404 (which is also what another team's ID gets) and a 429 are
// refusals worth keeping. Any other 4xx is a typo: nothing is written. What
// is left is our own failure; its text is not kept.
func classify(err error) (outcome, reason string, record bool) {
	if err == nil {
		return OutcomeOK, "", true
	}

	var re Refusal
	if errors.As(err, &re) {
		return OutcomeRefused, ReasonPlanLimit, true
	}

	switch code := statusOf(err); {
	case code == http.StatusForbidden:
		return OutcomeRefused, ReasonForbidden, true
	case code == http.StatusNotFound:
		return OutcomeRefused, ReasonNotFound, true
	case code == http.StatusTooManyRequests:
		return OutcomeRefused, ReasonRateLimit, true
	case code >= 400 && code < 500:
		return "", "", false
	}

	return OutcomeError, "", true
}

func idText(id uint64) string {
	if id == 0 {
		return ""
	}

	return strconv.FormatUint(id, 10)
}

// auditRules records one row for each alert an action changed.
func (h *Handlers) auditRules(ctx context.Context, s *Session, action string, rules []store.AlertRule, d Detail) {
	if !h.d.Audit.Enabled() || len(rules) == 0 {
		return
	}

	names, _ := h.serviceNames()
	entries := make([]Entry, len(rules))
	d.App = s.App

	for i, r := range rules {
		d.Name = ruleName(names, r)
		entries[i] = Entry{
			TeamID: s.TeamID, Actor: s.UserID, Action: action, TargetType: targetAlert, TargetID: idText(r.ID), Detail: d,
		}
	}

	h.d.Audit.RecordAll(ctx, entries)
}

// audit records what a signed-in visitor did to one target. id and name may
// be empty: a refused action often has neither.
func (h *Handlers) audit(ctx context.Context, s *Session, action, targetType string, id uint64, name string, err error) {
	if !h.d.Audit.Enabled() || s == nil {
		return
	}

	outcome, reason, ok := classify(err)
	if !ok {
		return
	}

	e := Entry{
		TeamID: s.TeamID, Actor: s.UserID, Action: action, Outcome: outcome,
		Detail: Detail{Name: name, Reason: reason, App: s.App},
	}

	// A target is named when something was done to it, and when the request
	// named one by ID. A refused "create" has none.
	if id != 0 || outcome == OutcomeOK {
		e.TargetType, e.TargetID = targetType, idText(id)
	}

	h.d.Audit.Record(ctx, e)
}

// auditRefusal records a refusal that has no session: a sign-in that did not
// happen.
func (h *Handlers) auditRefusal(ctx context.Context, action, reason string) {
	h.d.Audit.Record(ctx, Entry{Action: action, Outcome: OutcomeRefused, Detail: Detail{Reason: reason}})
}

// auditSigninFailed records a sign-in that ended in err: the refusal the
// visitor caused, when err is that one, and otherwise our own failure.
func (h *Handlers) auditSigninFailed(ctx context.Context, err, refusal error, reason string) {
	if errors.Is(err, refusal) {
		h.auditRefusal(ctx, ActSigninRefused, reason)

		return
	}

	if _, _, ok := classify(err); ok {
		h.d.Audit.Record(ctx, Entry{Action: ActSignin, Outcome: OutcomeError})
	}
}

// routeWords are the fixed parts of the signed-in POST routes. Every other
// path segment is an ID the visitor chose and is not kept.
var routeWords = map[string]bool{
	"app": true, "alerts": true, "channels": true, "keys": true, "probes": true, "team": true,
	"invite": true, "switch": true, "delete": true, "revoke": true, "signout": true, "bulk": true, "undo": true, "history": true, "retry": true,
	"settings": true, "time-zone": true, "alert-email": true, "again": true, "cancel": true, "reset": true, "password": true, "mail": true,
}

// routeOf is a request path with everything but the route's own words
// replaced: /app/keys/41/revoke becomes /app/keys/{id}/revoke.
func routeOf(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) > 6 {
		parts = parts[:6]
	}

	for i, p := range parts {
		if !routeWords[p] {
			parts[i] = "{id}"
		}
	}

	if len(parts) == 1 && parts[0] == "{id}" {
		return ""
	}

	return "/" + strings.Join(parts, "/")
}

// ---- display hints: how a target was shown on the dashboard ----

func (h *Handlers) keyName(ctx context.Context, s *Session, id uint64) string {
	if !h.d.Audit.Enabled() || id == 0 {
		return ""
	}

	keys, _ := h.Keys.List(ctx, s.TeamID)
	for _, k := range keys {
		if k.ID == id {
			return k.Name
		}
	}

	return ""
}

// newestKey is the key Create has just stored: the one with its prefix.
func (h *Handlers) newestKey(ctx context.Context, s *Session, raw string) (uint64, string) {
	if !h.d.Audit.Enabled() || len(raw) < len(KeyPrefix)+5 {
		return 0, ""
	}

	keys, _ := h.Keys.List(ctx, s.TeamID)
	for _, k := range keys {
		if k.Prefix == raw[:len(KeyPrefix)+5] && k.RevokedAt.IsZero() {
			return k.ID, k.Name
		}
	}

	return 0, ""
}

func (h *Handlers) probeName(ctx context.Context, s *Session, id uint64) string {
	if !h.d.Audit.Enabled() || id == 0 {
		return ""
	}

	targets, _ := h.Probes.List(ctx, s.TeamID)
	for _, t := range targets {
		if t.ID == id {
			return t.Name
		}
	}

	return ""
}

// newestProbe is the probe Create has just stored under that name.
func (h *Handlers) newestProbe(ctx context.Context, s *Session, name string) uint64 {
	if !h.d.Audit.Enabled() {
		return 0
	}

	var id uint64

	targets, _ := h.Probes.List(ctx, s.TeamID)
	for _, t := range targets {
		if t.Name == strings.TrimSpace(name) && t.ID > id {
			id = t.ID
		}
	}

	return id
}

func (h *Handlers) ruleName(r store.AlertRule) string {
	names, _ := h.serviceNames()

	return ruleName(names, r)
}

func ruleName(names map[uint32]string, r store.AlertRule) string {
	name := names[r.ServiceID]
	if name == "" {
		name = "Service " + strconv.FormatUint(uint64(r.ServiceID), 10)
	}

	if r.Kind == "" {
		return name
	}

	return name + ", " + r.Kind
}

func (h *Handlers) alertName(ctx context.Context, s *Session, id uint64) string {
	if !h.d.Audit.Enabled() || id == 0 || h.d.Alerts == nil {
		return ""
	}

	rules, _ := h.d.Alerts.Rules(ctx, s.TeamID)
	for _, r := range rules {
		if r.ID == id {
			return h.ruleName(r)
		}
	}

	return ""
}

// newestAlert is the rule AddRule has just stored for the service.
func (h *Handlers) newestAlert(ctx context.Context, s *Session, service uint32) (uint64, string) {
	if !h.d.Audit.Enabled() || h.d.Alerts == nil {
		return 0, ""
	}

	var best store.AlertRule

	rules, _ := h.d.Alerts.Rules(ctx, s.TeamID)
	for _, r := range rules {
		if r.ServiceID == service && r.ID > best.ID {
			best = r
		}
	}

	if best.ID == 0 {
		return 0, ""
	}

	return best.ID, h.ruleName(best)
}

// channelHint is a channel as a row may name it: its kind and the target the
// dashboard shows. For Slack and webhooks that target is already a masked
// hint; an email address is masked here.
func channelHint(c store.AlertChannel) string {
	target := c.Target
	if c.Kind == ChannelEmail {
		target = MaskEmail(target)
	}

	return strings.TrimSpace(c.Kind + " " + target)
}

func (h *Handlers) channelName(ctx context.Context, s *Session, id uint64) string {
	if !h.d.Audit.Enabled() || id == 0 || h.d.Alerts == nil {
		return ""
	}

	chans, _ := h.d.Alerts.Channels(ctx, s.TeamID)
	for _, c := range chans {
		if c.ID == id {
			return channelHint(c)
		}
	}

	return ""
}

// channelIDs is the set of the team's channels, to tell afterwards which one
// is new.
func (h *Handlers) channelIDs(ctx context.Context, s *Session) map[uint64]bool {
	if !h.d.Audit.Enabled() || h.d.Alerts == nil {
		return nil
	}

	seen := map[uint64]bool{}

	chans, _ := h.d.Alerts.Channels(ctx, s.TeamID)
	for _, c := range chans {
		seen[c.ID] = true
	}

	return seen
}

// newChannel is the channel that was not there before.
func (h *Handlers) newChannel(ctx context.Context, s *Session, before map[uint64]bool) (uint64, string) {
	if !h.d.Audit.Enabled() || h.d.Alerts == nil {
		return 0, ""
	}

	chans, _ := h.d.Alerts.Channels(ctx, s.TeamID)
	for _, c := range chans {
		if !before[c.ID] {
			return c.ID, channelHint(c)
		}
	}

	return 0, ""
}

// ---- the customer's view ----

// activityView is one line of the Activity section.
type activityView struct {
	When    string
	Who     string
	What    string
	Outcome string
	Pill    string // pill-* class
}

const (
	auditLayout = "2 Jan 2006, 15:04:05 UTC"
	systemActor = "OpenSI Health"
)

func who(r store.AuditRow) string {
	switch {
	case r.ActorUserID == 0:
		return systemActor
	case r.ActorName != "":
		return r.ActorName
	case r.ActorEmail != "":
		return MaskEmail(r.ActorEmail)
	}

	return "A former member"
}

// whoFor is who(r) as the signed-in viewer reads it: their own actions are
// "You", never their own address masked.
func whoFor(r store.AuditRow, viewer uint64) string {
	if viewer != 0 && r.ActorUserID == viewer {
		return "You"
	}

	return who(r)
}

// through names the app that did it for somebody, after who that is.
func through(r store.AuditRow) string {
	if app := parseDetail(r.Detail).App; app != "" {
		return ", through " + app
	}

	return ""
}

func outcomeLabel(outcome string) (label, pill string) {
	switch outcome {
	case OutcomeOK:
		return "Done", "pill-ok"
	case OutcomeRefused:
		return "Refused", "pill-degraded"
	}

	return "Failed", "pill-major"
}

// wording is an action in the words of the dashboard: done to a named
// target, done with no name to show, and attempted.
type wording struct {
	named, bare, tried string
}

var wordings = map[string]wording{
	ActSignin:        {"", "Signed in", "Tried to sign in"},
	ActSigninRefused: {"", "", "A sign-in was refused"},
	ActSignout:       {"", "Signed out", "Tried to sign out"},
	ActPasswordSet:   {"", "Set a password. Every other browser was signed out", "Tried to set a password"},
	ActPasskeyAdd:    {"Added a passkey, %s", "Added a passkey", "Tried to add a passkey"},
	ActGitHubAdd:     {"", "Added GitHub as a way to sign in", "Tried to add GitHub as a way to sign in"},
	ActGitHubRemove:  {"", "Removed GitHub as a way to sign in", "Tried to remove GitHub as a way to sign in"},
	ActNoticeUnsent:  {"", "No email was sent about a change to a way of signing in", "Tried to send an email about a way of signing in"},
	ActNoticeUnsure:  {"", "We could not confirm that the email about a change to a way of signing in was sent", "Tried to send an email about a way of signing in"},
	ActPasskeyRemove: {"Removed a passkey, %s", "Removed a passkey", "Tried to remove a passkey"},
	ActTeamSwitch:    {"", "Switched to this team", "Tried to switch to another team"},
	ActKeyCreate:     {"Created the API key %s", "Created an API key", "Tried to create an API key"},
	ActKeyRevoke:     {"Revoked the API key %s", "Revoked an API key", "Tried to revoke an API key"},
	ActProbeAdd:      {"Added the check %s", "Added a check", "Tried to add a check"},
	ActProbeDelete:   {"Removed the check %s", "Removed a check", "Tried to remove a check"},
	// A service of the team's own is never named here: the operators read
	// this log too.
	ActServiceAdd:     {"", "Added a service of your own", "Tried to add a service of your own"},
	ActServiceEdit:    {"", "Changed a service of your own", "Tried to change a service of your own"},
	ActServicePause:   {"", "Paused a service of your own", "Tried to pause a service of your own"},
	ActServiceResume:  {"", "Resumed a service of your own", "Tried to resume a service of your own"},
	ActServiceDelete:  {"", "Removed a service of your own", "Tried to remove a service of your own"},
	ActAgentOpen:      {"", "Opened this account", "Tried to open an account"},
	ActAgentEnd:       {"Removed the account “%s”", "Removed an account", "Tried to remove an account an agent had opened"},
	ActAgentRemove:    {"Removed accounts that agents opened: %s", "Removed accounts that agents opened", "Tried to remove accounts that agents opened"},
	ActAgentClaim:     {"Took over the account that %s opened", "Took over this account", "Tried to take over an account"},
	ActAppConnect:     {"Connected %s", "Connected an app", "Tried to connect an app"},
	ActAppDisconnect:  {"", "Disconnected an app", "Tried to disconnect an app"},
	ActAlertAdd:       {"Added an alert for %s", "Added an alert", "Tried to add an alert"},
	ActAlertDelete:    {"Removed the alert for %s", "Removed an alert", "Tried to remove an alert"},
	ActAlertSeverity:  {"", "Changed when an alert is sent", "Tried to change when an alert is sent"},
	ActAlertChannels:  {"", "Changed where an alert goes", "Tried to change where an alert goes"},
	ActAlertPause:     {"Paused the alert for %s", "Paused an alert", "Tried to pause an alert"},
	ActAlertResume:    {"Resumed the alert for %s", "Resumed an alert", "Tried to resume an alert"},
	ActChannelPause:   {"Paused the channel %s", "Paused a channel", "Tried to pause a channel"},
	ActChannelResume:  {"Resumed the channel %s", "Resumed a channel", "Tried to resume a channel"},
	ActAlertRestore:   {"Put back the alert for %s", "Put back an alert", "Tried to put back an alert"},
	ActAlertRetry:     {"", "Sent an alert again", "Tried to send an alert again"},
	ActChannelRename:  {"Renamed the channel %s", "Renamed a channel", "Tried to rename a channel"},
	ActChannelRestore: {"Put back the channel %s", "Put back a channel", "Tried to put back a channel"},
	ActChannelAdd:     {"Added the channel %s", "Added a channel", "Tried to add a channel"},
	ActChannelDelete:  {"Removed the channel %s", "Removed a channel", "Tried to remove a channel"},
	ActInvite:         {"Invited %s to the team", "Invited someone to the team", "Tried to invite someone to the team"},
	ActRemoveMember:   {"Removed %s from the team", "Removed someone from the team", "Tried to remove someone from the team"},
	ActLeaveTeam:      {"%s left the team", "Someone left the team", "Tried to leave the team"},
	ActPlanChanged:    {"", "The plan changed", "A plan change from the payment provider was not applied"},
	ActSeatLost:       {"", "The plan no longer includes a member's seat", ""},
	ActConfigReload:   {"", "The configuration was reloaded", "A configuration reload was tried"},
	ActCauseHidden:    {"", "A named cause was hidden from every page", "Hiding a named cause was tried"},
	ActCSRFRefused:    {"", "", "Sent a form that was not accepted"},

	ActAlertEmail:     {"", "Changed the address their alert email goes to", "Tried to change the address of their alert email"},
	ActAccountDeleted: {"", "An account was deleted", "Tried to delete an account"},
	ActOwnerProved:    {"Confirmed the page about %s", "Confirmed the page about a service", "Tried to confirm the page about a service"},
	ActOwnerAsked:     {"Sent a correction for %s", "Sent a correction", "Tried to send a correction"},
	ActOwnerDropped:   {"Gave up the claim to %s", "Gave up a claim to a service", "Tried to give up a claim to a service"},
	ActOwnerAnswered:  {"", "A correction was answered", "Answering a correction was tried"},
	ActFreeProGiven:   {"Gave Pro for free to %s", "Gave Pro for free", "Tried to give Pro for free"},
	ActFreeProMoved:   {"Changed the free Pro of %s", "Changed a free Pro", "Tried to change a free Pro"},
	ActFreeProEnded:   {"Ended the free Pro of %s", "Ended a free Pro", "Tried to end a free Pro"},
	ActOfferSaved:     {"Saved the offer %s", "Saved an offer", "Tried to save an offer"},
	ActOfferOn:        {"Turned on the offer %s", "Turned on an offer", "Tried to turn on an offer"},
	ActOfferStopped:   {"Stopped the offer %s", "Stopped an offer", "Tried to stop an offer"},
	ActOfferDeleted:   {"Deleted the draft of the offer %s", "Deleted the draft of an offer", "Tried to delete the draft of an offer"},
	ActFreeProPlaces:  {"Changed how many can have Pro for free, %s", "Changed how many can have Pro for free", "Tried to change how many can have Pro for free"},
	ActOfferFloor:     {"Changed the lowest price of Pro for a month and a year, %s", "Changed the lowest price of Pro", "Tried to change the lowest price of Pro"},
	ActFreeProMailed:  {"Emailed %s about their free Pro", "Emailed somebody about their free Pro", "Tried to email somebody about their free Pro"},
	ActIssuesClosed:   {"", "Closed reports from visitors", "Tried to close reports from visitors"},
	ActIssuesOpened:   {"", "Opened reports from visitors again", "Tried to open reports from visitors again"},
	ActIssuesAnswer:   {"", "Marked reports from visitors as answered", "Tried to mark reports from visitors as answered"},
	ActWrote:          {"", "Wrote an email to people", "Tried to write an email to people"},
	ActWroteAgain:     {"", "Sent written emails again", "Tried to send written emails again"},
	ActWroteHalt:      {"", "Stopped written emails", "Tried to stop written emails"},
	ActIssuesRemoved:  {"", "Removed reports from visitors for good", "Tried to remove reports from visitors"},
	ActSitesKept:      {"", "Kept submitted websites", "Tried to keep submitted websites"},
	ActSitesRemoved:   {"", "Removed submitted websites", "Tried to remove submitted websites"},

	ActSponsorApproved: {"Approved the sponsor %s", "Approved a sponsor", "Tried to approve a sponsor"},
	ActSponsorRefused:  {"Turned down the sponsor %s", "Turned down a sponsor", "Tried to turn down a sponsor"},
	ActSponsorStopped:  {"Took down the sign of the sponsor %s", "Took down a sponsor's sign", "Tried to take down a sponsor's sign"},
	ActSponsorPrices:   {"Changed the prices of the sponsor's sign, %s", "Changed the prices of the sponsor's sign", "Tried to change the prices of the sponsor's sign"},
	ActSponsorSwitched: {"Switched the sponsor's sign %s", "Switched the sponsor's sign on or off", "Tried to switch the sponsor's sign on or off"},
	ActSponsorRefunded: {"Pressed the refund for the sponsor %s", "Pressed a refund for a sponsor", "Tried to send a refund to a sponsor"},
	ActSponsorPaidBack: {"Noted that the sponsor %s was paid back another way", "Noted that a sponsor was paid back another way", "Tried to note that a sponsor was paid back another way"},
}

var reasonWords = map[string]string{
	ReasonPlanLimit:   "it is more than the plan includes",
	ReasonForbidden:   "this member is not allowed to do that",
	ReasonNotFound:    "it was not there any more",
	ReasonRateLimit:   "too many attempts",
	ReasonCSRF:        "the form had expired",
	ReasonNotMember:   "not a member of that team",
	ReasonSeat:        "that team's plan does not include the seat",
	ReasonLinkInvalid: "the link had expired or was already used",
	ReasonCrossSite:   "the form came from another site",
	ReasonGoogle:      "Google sign-in did not complete",
	ReasonPassword:    "the email and the password did not match",
	ReasonPasskey:     "the passkey did not sign in",
	ReasonGitHub:      "signing in with GitHub did not complete",
}

// alertOf is a rule's name in a sentence: the service, and its kind only when
// it is not the status.
func alertOf(name string) string {
	service, kind, _ := strings.Cut(name, ", ")
	if kind == "" || kind == "status" {
		return service
	}

	return service + " (" + kind + ")"
}

// channelOf is a channel's hint in a sentence: its kind as people say it, then
// where it goes.
func channelOf(hint string) string {
	kind, target, _ := strings.Cut(hint, " ")
	if target == "" {
		return ChannelLabel(kind, target)
	}

	return ChannelLabel(kind, target) + " (" + target + ")"
}

// describe is a row as a sentence. The action string alone is never the
// answer: an action this version does not know is still said in words.
func describe(r store.AuditRow) string {
	d := parseDetail(r.Detail)

	w, known := wordings[r.Action]
	if !known {
		return "Something this version cannot describe (" + r.Action + ")."
	}

	if r.Outcome != OutcomeOK {
		text := w.tried
		if text == "" {
			text = w.bare
		}

		if r.Outcome == OutcomeError {
			return text + ". It failed on our side."
		}

		if why := reasonWords[d.Reason]; why != "" {
			return text + ". Refused: " + why + "."
		}

		return text + ". It was refused."
	}

	switch r.Action {
	case ActSignin:
		switch d.Method {
		case "google":
			return "Signed in with Google."
		case "magic_link":
			return "Signed in with a sign-in link."
		case "password":
			return "Signed in with a password."
		}
	case ActPlanChanged:
		if d.From != "" && d.To != "" {
			why := ""

			switch d.Method {
			case freeProStarted:
				why = ": Pro was given to this account for free"
			case freeProOver:
				why = ": the free Pro is over"
			}

			return "The plan changed from " + Name(ParsePlan(d.From)) + " to " + Name(ParsePlan(d.To)) + why + "."
		}
	case ActSeatLost:
		if d.Name != "" && d.Plan != "" {
			return "The " + Name(ParsePlan(d.Plan)) + " plan no longer includes the seat of " + d.Name + ". Nothing was removed."
		}
	case ActInvite:
		if d.Name != "" {
			return "Invited " + d.Name + " to the team."
		}
	case ActRemoveMember:
		if d.Name != "" {
			return "Removed " + d.Name + " from the team."
		}
	case ActIssuesClosed:
		if d.Name != "" {
			return "Closed " + d.Name + " from visitors."
		}
	case ActIssuesOpened:
		if d.Name != "" {
			return "Opened " + d.Name + " from visitors again."
		}
	case ActIssuesAnswer:
		if d.Name != "" {
			return "Marked " + d.Name + " from visitors as answered."
		}
	case ActIssuesRemoved:
		if d.Name != "" {
			return "Removed " + d.Name + " from visitors for good."
		}
	case ActWrote:
		if d.Name != "" {
			return "Wrote an email to " + d.Name + "."
		}
	case ActWroteAgain:
		if d.Name != "" {
			return "Sent " + d.Name + " again."
		}
	case ActWroteHalt:
		if d.Name != "" {
			return "Stopped " + d.Name + " before sending."
		}
	case ActSitesKept:
		if d.Name != "" {
			return "Kept " + d.Name + " on the list."
		}
	case ActSitesRemoved:
		if d.Name != "" {
			return "Removed " + d.Name + " from the list."
		}
	case ActLeaveTeam:
		if d.Name != "" {
			return d.Name + " left the team."
		}
	case ActAlertEmail:
		// The link in an alert email, which whoever reads that mailbox can use.
		if d.Method == methodStopLink && d.From != "" && d.To != "" {
			return "Alerts to " + d.From + " were stopped from a link in an alert email. They go to " + d.To + " now."
		}

		if d.Name != "" {
			return "Changed the address their alert email goes to, to " + d.Name + "."
		}
	}

	if r.Action == ActAlertSeverity && d.Name != "" && d.To != "" {
		return "The alert for " + alertOf(d.Name) + " is now sent from “" + d.To + "” up."
	}

	if r.Action == ActAlertChannels && d.Name != "" && d.To != "" {
		return "The alert for " + alertOf(d.Name) + " now goes to " + d.To + "."
	}

	if w.named != "" && d.Name != "" {
		name := "“" + d.Name + "”"

		switch r.Action {
		case ActAlertAdd, ActAlertDelete, ActAlertRestore, ActAlertPause, ActAlertResume:
			name = alertOf(d.Name)
		case ActChannelAdd, ActChannelDelete, ActChannelRestore, ActChannelRename, ActChannelPause, ActChannelResume:
			name = channelOf(d.Name)
		}

		return strings.Replace(w.named, "%s", name, 1) + "."
	}

	if w.bare == "" {
		return w.tried + "."
	}

	return w.bare + "."
}

// activity adds the Activity section to the dashboard's data. The section is
// left out while there is nothing to show, like every other empty box.
func (h *Handlers) activity(ctx *gofr.Context, s *Session, data map[string]any, note func(error)) {
	if !h.d.Audit.Enabled() {
		return
	}

	// A cursor that is not a number is no cursor: the first page.
	before, _ := strconv.ParseUint(httpx.From(ctx).Query.Get("before"), 10, 64)

	rows, more, err := h.d.Audit.TeamPage(ctx, s, before)
	if err != nil {
		note(err)

		return
	}

	if len(rows) == 0 && before == 0 {
		return
	}

	views := make([]activityView, 0, len(rows))

	for _, r := range rows {
		v := activityView{When: s.When(r.At), Who: whoFor(r, s.UserID) + through(r), What: describe(r)}
		v.Outcome, v.Pill = outcomeLabel(r.Outcome)
		views = append(views, v)
	}

	data["ShowActivity"] = true
	data["Activity"] = views
	data["ActivityNewest"] = before != 0

	if before != 0 {
		prev, err := h.d.Audit.TeamPrev(ctx, s, before)
		note(err)

		if err == nil {
			data["ActivityNewer"] = "/app/settings?tab=activity"
			if prev != 0 {
				data["ActivityNewer"] = "/app/settings?tab=activity&before=" + strconv.FormatUint(prev, 10)
			}
		}
	}

	data["ActivityScope"] = "What you did here."
	if s.Owner() {
		data["ActivityScope"] = "What was done in your account, newest first."
	}

	data["ActivityKept"] = ""
	if days := h.d.Audit.RetentionDays(); days > 0 {
		data["ActivityKept"] = "Kept for " + quantity(days, "day", "days") + "."
	}

	if more && len(rows) > 0 {
		data["ActivityOlder"] = "/app/settings?tab=activity&before=" + strconv.FormatUint(rows[len(rows)-1].ID, 10)
	}
}

// ---- the operators' view ----

const pageAudit = "app_audit"

// auditView is one line of /admin/audit.
type auditView struct {
	ID      uint64
	When    string
	Team    string
	Actor   string
	Action  string
	What    string
	Target  string
	Outcome string
	Label   string
	Pill    string
	Reason  string
	// ActorURL and TeamURL are the log of one person and of one team.
	ActorURL, TeamURL string
	// Same: the row above it says who did it, for whom and when.
	Same bool
}

// auditChoice is one line of a filter's list.
type auditChoice struct {
	Value, Label string
	On           bool
}

// auditGroups are the kinds of action the log can be cut to, by how their
// names begin.
var auditGroups = [][2]string{
	{"", "Everything"}, {"signin", "Signing in"}, {"password.", "Passwords"}, {"passkey.", "Passkeys"}, {"github.", "Sign-in with GitHub"},
	{"alert.", "Alerts"}, {"channel.", "Channels"}, {"service.", "My services"}, {"probe.", "Checks of their own calls"}, {"apikey.", "API keys"},
	{"app.", "Connected apps"}, {"agent.", "Accounts opened by agents"}, {"team.", "Teams"}, {"billing.", "Plans"}, {"owner.", "Owners of a service"}, {"account.", "Deleted accounts"},
	{"notice.", "Notices that did not go out"}, {"csrf.", "Forms that were refused"}, {"admin.", "What admins did"},
}

// auditChoices is the list of kinds with the one in use picked. A beginning
// that is typed into the address keeps its own line.
func auditChoices(now string) []auditChoice {
	out, known := make([]auditChoice, 0, len(auditGroups)+1), false

	for _, g := range auditGroups {
		known = known || g[0] == now
		out = append(out, auditChoice{g[0], g[1], g[0] == now})
	}

	if !known {
		out = append(out, auditChoice{now, now, true})
	}

	return out
}

// auditOutcomes is the list of how an action ended.
func auditOutcomes(now string) []auditChoice {
	out := []auditChoice{{"", "Any way", now == ""}}

	for _, o := range []string{OutcomeOK, OutcomeRefused, OutcomeError} {
		label, _ := outcomeLabel(o)
		out = append(out, auditChoice{o, label, o == now})
	}

	return out
}

var actionPrefix = regexp.MustCompile(`^[a-z0-9_.]{1,48}$`)

const dateOnly = "2006-01-02"

// auditQuery reads the filters of /admin/audit. Every error says what the
// value must look like.
func auditQuery(q url.Values) (store.AuditFilter, uint64, error) {
	var (
		f      store.AuditFilter
		before uint64
		err    error
	)

	get := func(k string) string { return strings.TrimSpace(q.Get(k)) }

	if v := get("team"); v != "" {
		if f.TeamID, err = strconv.ParseUint(v, 10, 64); err != nil {
			return f, 0, httpx.BadRequest("A team’s number is a whole number, such as 42. Leave it empty for every team.")
		}

		f.HasTeam = true
	}

	if v := get("actor"); v != "" {
		if f.Actor, err = strconv.ParseUint(v, 10, 64); err != nil {
			return f, 0, httpx.BadRequest("A person’s number is a whole number, such as 7, or 0 for what the site did itself. Leave it empty for everyone.")
		}

		f.HasActor = true
	}

	if v := get("action"); v != "" {
		if !actionPrefix.MatchString(v) {
			return f, 0, httpx.BadRequest("Pick what to show from the list.")
		}

		f.ActionPrefix = v
	}

	switch v := get("outcome"); v {
	case "", OutcomeOK, OutcomeRefused, OutcomeError:
		f.Outcome = v
	default:
		return f, 0, httpx.BadRequest("Pick how it ended from the list.")
	}

	if v := get("from"); v != "" {
		if f.From, err = time.ParseInLocation(dateOnly, v, time.UTC); err != nil {
			return f, 0, httpx.BadRequest("Pick the first day, or type it like 2026-10-06.")
		}
	}

	if v := get("to"); v != "" {
		day, err := time.ParseInLocation(dateOnly, v, time.UTC)
		if err != nil {
			return f, 0, httpx.BadRequest("Pick the last day, or type it like 2026-10-06.")
		}

		if !f.From.IsZero() && day.Before(f.From) {
			return f, 0, httpx.BadRequest("The first day is after the last one.")
		}

		// The day named is included.
		f.To = day.Add(24 * time.Hour)
	}

	if v := get("before"); v != "" {
		if before, err = strconv.ParseUint(v, 10, 64); err != nil || before == 0 {
			return f, 0, httpx.BadRequest("This address is not complete. Open the audit log again from the menu.")
		}
	}

	return f, before, nil
}

// notHere answers a page that is not here for this visitor, such as an
// operator's for one who is not, with the site's own 404 page and the words
// /admin uses: the page is not confirmed to exist.
func (h *Handlers) notHere(ctx *gofr.Context) (any, error) {
	nf := httpx.NotFound("There is nothing here.")

	httpx.From(ctx).SetHeader("Cache-Control", "no-store")

	out, err := h.d.Renderer.Page(ctx, "error", map[string]any{"Title": "404", "Code": nf.Code, "Message": nf.Message, "Path": httpx.From(ctx).Path})
	if err != nil {
		return nil, nf
	}

	return out, nf
}

// AdminAudit is GET /admin/audit: every team's rows, for operators only.
// Signed out goes to the sign-in page; signed in and not on ADMIN_EMAILS gets
// the 404 page.
func (h *Handlers) AdminAudit(ctx *gofr.Context) (any, error) {
	s, out, err := h.signedIn(ctx)
	if s == nil {
		return out, err
	}

	if !h.IsAdmin(s) || !h.d.Audit.Enabled() {
		return h.notHere(ctx)
	}

	q := httpx.From(ctx).Query

	data := map[string]any{
		"Title": "Audit log",
		"Filter": map[string]string{
			"Team": q.Get("team"), "Actor": q.Get("actor"), "Action": q.Get("action"),
			"Outcome": q.Get("outcome"), "From": q.Get("from"), "To": q.Get("to"),
		},
		"Outcomes": auditOutcomes(strings.TrimSpace(q.Get("outcome"))), "Actions": auditChoices(strings.TrimSpace(q.Get("action"))),
		"Dropped": h.d.Audit.Dropped(), "Failed": h.d.Audit.Failed(), "Unkept": h.d.Audit.Dropped() > 0 || h.d.Audit.Failed() > 0,
		"Kept": "It is kept for good.",
	}

	if days := h.d.Audit.RetentionDays(); days > 0 {
		data["Kept"] = "It is kept for " + quantity(days, "day", "days") + "."
	}

	f, before, err := auditQuery(q)
	if err != nil {
		return h.page(ctx, pageAudit, s, data, err)
	}

	rows, more, err := h.d.Audit.Search(ctx, f, before)
	if err != nil {
		return h.page(ctx, pageAudit, s, data, err)
	}

	views := make([]auditView, 0, len(rows))

	for _, r := range rows {
		v := auditView{
			ID: r.ID, When: s.When(r.At), Action: r.Action, What: describe(r),
			Actor: systemActor, Reason: parseDetail(r.Detail).Reason,
		}
		v.Outcome = r.Outcome
		v.Label, v.Pill = outcomeLabel(r.Outcome)

		if r.TeamID != 0 {
			v.Team = strconv.FormatUint(r.TeamID, 10)
			v.TeamURL = "/admin/audit?team=" + v.Team
		}

		if r.ActorUserID != 0 {
			id := strconv.FormatUint(r.ActorUserID, 10)
			v.ActorURL = "/admin/audit?actor=" + id

			if v.Actor = MaskEmail(r.ActorEmail); r.ActorEmail == "" {
				v.Actor = "Person " + id
			}
		}

		if r.TargetType != "" {
			v.Target = strings.TrimSpace(r.TargetType + " " + r.TargetID)
		}

		if n := len(views); n > 0 {
			last := views[n-1]
			v.Same = last.When == v.When && last.ActorURL == v.ActorURL && last.Actor == v.Actor && last.Team == v.Team
		}

		views = append(views, v)
	}

	data["Rows"] = views
	data["Filtered"] = f != (store.AuditFilter{}) || before != 0

	// link is this list from another cursor, with its filters.
	link := func(cursor uint64) string {
		next := url.Values{}

		for _, k := range []string{"team", "actor", "action", "outcome", "from", "to"} {
			if v := strings.TrimSpace(q.Get(k)); v != "" {
				next.Set(k, v)
			}
		}

		if cursor != 0 {
			next.Set("before", strconv.FormatUint(cursor, 10))
		}

		if len(next) == 0 {
			return "/admin/audit"
		}

		return "/admin/audit?" + next.Encode()
	}

	if more && len(rows) > 0 {
		data["Older"] = link(rows[len(rows)-1].ID)
	}

	if before != 0 {
		prev, err := h.d.Audit.SearchPrev(ctx, f, before)
		if err != nil {
			return h.page(ctx, pageAudit, s, data, err)
		}

		data["Newest"], data["Newer"] = link(0), link(prev)
	}

	return h.page(ctx, pageAudit, s, data, nil)
}
