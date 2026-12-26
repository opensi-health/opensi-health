package account

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/store"
)

// A reported check is one the customer runs. Their own scheduler (a GitHub
// Action, cron) calls their provider with their own key and sends us only
// the outcome: the status code, how long the call took, and whether it timed
// out. The key never leaves them. We work out the class with the same rules
// as our own checks and alert on it exactly as on a check we run.

// ReportPrefix starts every report token, so a leaked one is recognisable
// and is never mistaken for an API key.
const ReportPrefix = "opensi_report_"

// ReportPath is where a reported check sends its results.
const ReportPath = "/api/v1/checks/results"

// MinReportGap is how soon after a stored report the next one for the same
// check counts. A schedule faster than this only adds noise.
const MinReportGap = 30 * time.Second

// MaxReportLatency bounds latency_ms: ten minutes.
const MaxReportLatency = 600000

// reportedEvery is what a reported check's interval column holds. It is not
// a schedule: the customer's own runs decide when reports come.
const reportedEvery = 60

// The answers of the report endpoint.
var (
	ErrReportToken = httpx.Unauthorized("The report token is not valid. Add the check again on your dashboard to get a new one.")
	ErrReportPlan  = httpx.Forbidden("This check is beyond your plan's allowance, so its reports are not stored. Remove another check first, or change your plan.")
	ErrReportSoon  = httpx.TooMany("A report for this check arrived less than 30 seconds ago. The next one counts.")
)

// Report is one call's outcome, as the customer's check sends it.
type Report struct {
	// Status is the provider's HTTP status code, or 0 when it gave none.
	Status int `json:"status"`
	// LatencyMS is how long the call took.
	LatencyMS int `json:"latency_ms"`
	// Error is "timeout" or "network" when Status is 0, and empty otherwise.
	Error string `json:"error"`
}

// Class works out the outcome of a report, with the rules our own checks
// use for a status code.
func (r Report) Class() (probe.ErrClass, error) {
	switch {
	case r.LatencyMS < 0 || r.LatencyMS > MaxReportLatency:
		return 0, httpx.BadRequest("latency_ms must be between 0 and 600000.")
	case r.Status == 0 && r.Error == "timeout":
		return probe.Timeout, nil
	case r.Status == 0 && r.Error == "network":
		return probe.Network, nil
	case r.Status == 0:
		return 0, httpx.BadRequest(`With status 0, error must be "timeout" or "network".`)
	case r.Status < 100 || r.Status > 599:
		return 0, httpx.BadRequest("status must be an HTTP status code, or 0 when there was none.")
	case r.Error != "":
		return 0, httpx.BadRequest("error must be empty when there is a status code.")
	}

	return probe.ClassifyStatus(r.Status), nil
}

// CreateReported adds a check the customer runs and returns its report
// token. The token is shown once; only its hash is stored. Unlike a check we
// run, it needs no ENCRYPTION_KEY: there is no key to keep.
func (p *Probes) CreateReported(ctx context.Context, teamID uint64, plan Plan, in ProbeInput) (string, error) {
	n, err := p.repo.CountPrivateTargets(ctx, teamID)
	if err != nil {
		return "", err
	}

	if err := p.canAdd(plan, n); err != nil {
		return "", err
	}

	in.Name, in.Model, in.BaseURL = strings.TrimSpace(in.Name), strings.TrimSpace(in.Model), strings.TrimSpace(in.BaseURL)

	switch {
	case in.Name == "" || len(in.Name) > 128:
		return "", httpx.BadRequest("Give the check a name of up to 128 characters.")
	case !p.knownKind(in.Kind):
		return "", httpx.BadRequest("Pick the provider from the list.")
	case len(in.Model) > 255:
		return "", httpx.BadRequest("The model name is too long. Use up to 255 characters.")
	case in.ServiceID == 0:
		return "", httpx.BadRequest("Pick the provider your check calls.")
	case in.Model == "":
		return "", httpx.BadRequest("Name the model your check calls.")
	case !reportModel.MatchString(in.Model):
		return "", httpx.BadRequest("Write the model ID exactly as your provider names it: letters, digits and . _ - : / @ + only.")
	case len(in.BaseURL) > 512:
		return "", httpx.BadRequest("The address is too long. Use up to 512 characters.")
	}

	if _, ok := callFor(in.Kind, in.BaseURL, in.Model); !ok {
		return "", httpx.BadRequest("Checks you run can call OpenAI-style, Anthropic and Gemini APIs for now.")
	}

	token := ReportPrefix + httpx.Token(32)

	_, err = p.repo.CreatePrivateTarget(ctx, store.PrivateTarget{
		TeamID: teamID, Name: in.Name, Kind: in.Kind, BaseURL: in.BaseURL, Model: in.Model, ServiceID: in.ServiceID,
		CredentialsEnc: []byte{}, ReportHash: HashToken(token), EveryS: reportedEvery,
	}, p.now())
	if err != nil {
		return "", err
	}

	return token, nil
}

// Report stores one result of a check the customer runs, and alerts on it
// exactly as on a check we run.
func (p *Probes) Report(ctx context.Context, token string, r Report) (probe.ErrClass, error) {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, ReportPrefix) || len(token) > 128 {
		return 0, ErrReportToken
	}

	d, ok, err := p.repo.ReportedTarget(ctx, HashToken(token))
	if err != nil {
		return 0, err
	}

	if !ok || !d.Reported {
		return 0, ErrReportToken
	}

	if !p.active(ParsePlan(d.Plan), d.Position) {
		return 0, ErrReportPlan
	}

	class, err := r.Class()
	if err != nil {
		return 0, err
	}

	now := p.now()
	if !d.LastCheckedAt.IsZero() && now.Sub(d.LastCheckedAt) < MinReportGap {
		return 0, ErrReportSoon
	}

	latency := -1
	if r.Status != 0 {
		latency = r.LatencyMS
	}

	if !p.record(ctx, d, class, latency, now) {
		return 0, httpx.Error{Code: http.StatusInternalServerError, Message: "The report was not stored. Send the next one as usual."}
	}

	return class, nil
}
