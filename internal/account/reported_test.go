package account

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/probe"
)

var ownCheck = ProbeInput{Name: "prod", Kind: "llm.openai", Model: "gpt-x", ServiceID: 7}

func codeOf(err error) int {
	var he httpx.Error
	if errors.As(err, &he) {
		return he.Code
	}

	return 0
}

// A reported check needs no ENCRYPTION_KEY, stores no credentials, gets a
// token shown once whose hash alone is kept, counts against the same
// allowance, and is never run by our cron.
func TestReportedCheckKeepsNoKeyAndIsNeverRunByUs(t *testing.T) {
	r := newProbeRig(t)
	resolver := r.probes.resolver
	r.probes = NewProbes(r.repo, nil, r.clk.now, nil)
	r.probes.resolver = resolver
	r.probes.SetProbers(map[string]probe.Prober{"llm.openai": r.prober})
	ctx := context.Background()

	token, err := r.probes.CreateReported(ctx, 1, Pro, ownCheck)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(token, ReportPrefix) || len(token) != len(ReportPrefix)+64 {
		t.Fatalf("token %q", token)
	}

	list, _ := r.probes.List(ctx, 1)
	if len(list) != 1 || !list[0].Reported || list[0].ServiceID != 7 || len(list[0].CredentialsEnc) != 0 || list[0].ReportHash != HashToken(token) ||
		strings.Contains(list[0].ReportHash, token) {
		t.Fatalf("stored %+v", list)
	}

	// The cron with a vault still leaves it alone.
	r.probes = NewProbes(r.repo, testCipher(t), r.clk.now, nil)
	r.probes.resolver = resolver
	r.probes.SetProbers(map[string]probe.Prober{"llm.openai": r.prober})

	if n, err := r.probes.RunDue(ctx, r.clk.now()); n != 0 || err != nil || len(r.prober.mons) != 0 {
		t.Fatalf("RunDue = %d, %v; prober called %d times", n, err, len(r.prober.mons))
	}

	var refusal Refusal
	if _, err := r.probes.CreateReported(ctx, 2, Free, ownCheck); !errors.As(err, &refusal) {
		t.Fatalf("Free added a reported check: %v", err)
	}

	for i := 1; i < LimitsFor(Pro).PrivateProbes; i++ {
		if err := r.probes.Create(ctx, 1, Pro, goodProbe); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := r.probes.CreateReported(ctx, 1, Pro, ownCheck); !errors.As(err, &refusal) {
		t.Fatalf("a reported check beyond Pro's allowance: %v", err)
	}
}

func TestReportedCheckValidation(t *testing.T) {
	r := newProbeRig(t)
	ctx := context.Background()

	for name, in := range map[string]ProbeInput{
		"no name":      {Kind: "llm.openai", Model: "gpt-x", ServiceID: 7},
		"long name":    {Name: strings.Repeat("n", 129), Kind: "llm.openai", Model: "gpt-x", ServiceID: 7},
		"unknown kind": {Name: "x", Kind: "llm.nope", Model: "gpt-x", ServiceID: 7},
		"long URL":     {Name: "x", Kind: "llm.openai", Model: "gpt-x", ServiceID: 7, BaseURL: "https://a.example/" + strings.Repeat("p", 512)},
		"status page":  {Name: "x", Kind: "official", Model: "gpt-x", ServiceID: 7},
		"no provider":  {Name: "x", Kind: "llm.openai", Model: "gpt-x"},
		"no model":     {Name: "x", Kind: "llm.openai", ServiceID: 7},
		"long model":   {Name: "x", Kind: "llm.openai", Model: strings.Repeat("m", 256), ServiceID: 7},
	} {
		if _, err := r.probes.CreateReported(ctx, 1, Pro, in); codeOf(err) != http.StatusBadRequest {
			t.Errorf("%s: %v", name, err)
		}
	}

	for name, in := range map[string]ProbeInput{
		"an HTTP check":      {Name: "site", Kind: "http", Model: "x", ServiceID: 7},
		"a quote in a model": {Name: "x", Kind: "llm.openai", Model: `gpt"x`, ServiceID: 7},
		"a space in a model": {Name: "x", Kind: "llm.openai", Model: "gpt x", ServiceID: 7},
		"a shell in a model": {Name: "x", Kind: "llm.openai", Model: "gpt$(id)", ServiceID: 7},
	} {
		if _, err := r.probes.CreateReported(ctx, 1, Pro, in); codeOf(err) != http.StatusBadRequest {
			t.Errorf("%s: %v", name, err)
		}
	}

	for _, model := range []string{"gpt-6-luna", "claude-haiku-5-5", "models/gemini-3.0-flash", "meta-llama/Llama-4-70B@v1", "a:b+c_d"} {
		if _, err := r.probes.CreateReported(ctx, 2, Pro, ProbeInput{Name: "x", Kind: "llm.openai", Model: model, ServiceID: 7}); err != nil {
			t.Errorf("model %q: %v", model, err)
		}
	}
}

// The class comes from the same rules as our own checks, and nothing but
// the three fields can be sent.
func TestReportClass(t *testing.T) {
	for _, c := range []struct {
		r    Report
		want probe.ErrClass
	}{
		{Report{Status: 200, LatencyMS: 812}, probe.OK},
		{Report{Status: 204}, probe.OK},
		{Report{Status: 429}, probe.RateLimited},
		{Report{Status: 401}, probe.AuthError},
		{Report{Status: 402}, probe.AuthError},
		{Report{Status: 403}, probe.AuthError},
		{Report{Status: 408}, probe.Timeout},
		{Report{Status: 504}, probe.Timeout},
		{Report{Status: 500}, probe.ServerError},
		{Report{Status: 529}, probe.ServerError},
		{Report{Status: 400}, probe.BadResponse},
		{Report{Status: 0, Error: "timeout", LatencyMS: 30000}, probe.Timeout},
		{Report{Status: 0, Error: "network"}, probe.Network},
	} {
		if got, err := c.r.Class(); err != nil || got != c.want {
			t.Errorf("%+v: %v, %v; want %v", c.r, got, err, c.want)
		}
	}

	for _, bad := range []Report{
		{Status: 0}, {Status: 0, Error: "dns"}, {Status: 99}, {Status: 600}, {Status: -1},
		{Status: 200, Error: "timeout"}, {Status: 200, LatencyMS: -1}, {Status: 200, LatencyMS: MaxReportLatency + 1},
	} {
		if _, err := bad.Class(); codeOf(err) != http.StatusBadRequest {
			t.Errorf("%+v was accepted: %v", bad, err)
		}
	}
}

// Reports alert exactly like a check we run: three failures in a row, then
// once more on the first pass.
func TestReportsAlertLikeACheckWeRun(t *testing.T) {
	r := newProbeRig(t)
	ctx := context.Background()

	var got []PrivateAlert

	r.probes.SetAlert(func(_ context.Context, a PrivateAlert) { got = append(got, a) })

	token, err := r.probes.CreateReported(ctx, 1, Pro, ownCheck)
	if err != nil {
		t.Fatal(err)
	}

	start := r.clk.now()

	for i, rep := range []Report{
		{Status: 500}, {Status: 0, Error: "timeout"}, {Status: 529}, // the third failure
		{Status: 503}, {Status: 200, LatencyMS: 640},
	} {
		if _, err := r.probes.Report(ctx, token, rep); err != nil {
			t.Fatalf("report %d: %v", i, err)
		}

		r.clk.add(time.Minute)
	}

	if len(got) != 2 || !got[0].Failing || got[0].Class != probe.ServerError || !got[0].Since.Equal(start) ||
		got[0].Name != "prod" || got[0].Model != "gpt-x" || got[0].Plan != Pro ||
		got[1].Failing || !got[1].Since.Equal(start) || !got[1].At.Equal(start.Add(4*time.Minute)) {
		t.Fatalf("alerts = %+v", got)
	}

	list, _ := r.probes.List(ctx, 1)
	if l := list[0]; l.LastClass != int(probe.OK) || l.LastTTFTMS != 640 || !l.LastCheckedAt.Equal(start.Add(4*time.Minute)) || l.FailStreak != 0 {
		t.Fatalf("after the reports: %+v", l)
	}

	// No status code, no latency to show.
	r.clk.add(time.Minute)

	if _, err := r.probes.Report(ctx, token, Report{Status: 0, Error: "network", LatencyMS: 5}); err != nil {
		t.Fatal(err)
	}

	if list, _ = r.probes.List(ctx, 1); list[0].LastTTFTMS != -1 || list[0].LastClass != int(probe.Network) {
		t.Fatalf("a network failure: %+v", list[0])
	}
}

func TestReportRefusals(t *testing.T) {
	r := newProbeRig(t)
	ctx := context.Background()

	token, err := r.probes.CreateReported(ctx, 1, Pro, ownCheck)
	if err != nil {
		t.Fatal(err)
	}

	ok := Report{Status: 200, LatencyMS: 300}

	// Not a report token, an API key's shape, an unknown one: all 401.
	for _, bad := range []string{"", "sk-live-123", KeyPrefix + strings.Repeat("a", 48), ReportPrefix + strings.Repeat("0", 64),
		token + strings.Repeat("x", 128)} {
		if _, err := r.probes.Report(ctx, bad, ok); codeOf(err) != http.StatusUnauthorized {
			t.Errorf("token %q: %v", bad, err)
		}
	}

	// A check we run cannot be reported into, even with its own row's hash.
	if err := r.probes.Create(ctx, 1, Pro, goodProbe); err != nil {
		t.Fatal(err)
	}

	if _, err := r.probes.Report(ctx, " "+token+"\n", ok); err != nil {
		t.Fatalf("a token with spaces around it: %v", err)
	}

	// Too soon after the last stored report; the next one after the gap counts.
	r.clk.add(MinReportGap - time.Millisecond)

	if _, err := r.probes.Report(ctx, token, ok); codeOf(err) != http.StatusTooManyRequests {
		t.Fatalf("a report inside the gap: %v", err)
	}

	r.clk.add(time.Millisecond)

	if _, err := r.probes.Report(ctx, token, ok); err != nil {
		t.Fatalf("a report after the gap: %v", err)
	}

	// A bad body is refused before anything is stored.
	r.clk.add(time.Minute)

	if _, err := r.probes.Report(ctx, token, Report{Status: 0}); codeOf(err) != http.StatusBadRequest {
		t.Fatalf("a bad report: %v", err)
	}

	if list, _ := r.probes.List(ctx, 1); list[0].LastCheckedAt.Equal(r.clk.now()) {
		t.Fatal("a refused report was stored")
	}

	// After a downgrade, the reports stop counting.
	r.repo.teams[1] = teamRow(1, "free")

	if _, err := r.probes.Report(ctx, token, ok); codeOf(err) != http.StatusForbidden {
		t.Fatalf("a report beyond the plan: %v", err)
	}

	// A store that fails is a 500, and nobody is alerted.
	r.repo.teams[1] = teamRow(1, "pro")
	r.probes.repo = brokenProbes{ProbeRepo: r.repo, save: errors.New("database down")}

	if _, err := r.probes.Report(ctx, token, ok); codeOf(err) != http.StatusInternalServerError {
		t.Fatalf("a report that could not be stored: %v", err)
	}

	r.probes.repo = brokenProbes{ProbeRepo: r.repo, reported: errors.New("database down")}

	if _, err := r.probes.Report(ctx, token, ok); err == nil || codeOf(err) != 0 {
		t.Fatalf("a lookup that failed: %v", err)
	}
}

// From the dashboard: the token is shown once with the setup, the provider's
// official status sits beside the check, and a report through the endpoint
// shows up as the check's result.
func TestCheckAddShowsTheTokenOnceAndReportsShowBesideOfficial(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	cookie, s := r.signIn("ada@example.com")
	r.repo.teams[s.TeamID] = teamRow(s.TeamID, "pro")

	add := func(form url.Values) (any, error) {
		form.Set("csrf", s.CSRF)

		ex := exchange(cookie, form)
		ex.Path = "/app/checks"

		return r.req(r.h.CheckAdd, ex, "")
	}

	// A provider we cannot call, or none, is refused.
	for _, service := range []string{"", "status-only", "nope"} {
		if _, err := add(url.Values{"name": {"x"}, "service": {service}, "model": {"gpt-x"}}); statusOf(err) != http.StatusBadRequest {
			t.Errorf("service %q: %v", service, err)
		}
	}

	out, err := add(url.Values{"name": {"prod"}, "service": {"openai"}, "model": {"gpt-6-luna"}})
	if err != nil {
		t.Fatal(err)
	}

	page := html(t, out)

	i := strings.Index(page, ReportPrefix)
	if i < 0 {
		t.Fatalf("no token on the answering page:\n%s", page)
	}

	token := page[i : i+len(ReportPrefix)+64]

	for _, want := range []string{
		"We show it only now", "${{ secrets.OPENSI_REPORT_TOKEN }}", "https://health.example" + ReportPath,
		"https://api.openai.com/v1/chat/completions", "gpt-6-luna", "You run it", "Degraded", `href="/status/openai"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the answering page lacks %q", want)
		}
	}

	if list, _ := r.h.Probes.List(context.Background(), s.TeamID); len(list) != 1 || list[0].ServiceID != 7 || list[0].BaseURL != "https://api.openai.com/v1" {
		t.Fatalf("stored %+v", list)
	}

	report := func(auth, body string) (any, error) {
		ex := exchange("", nil)
		if auth != "" {
			ex.Header.Set("Authorization", auth)
		}

		ex.Body = []byte(body)

		return r.req(r.h.CheckReport, ex, "")
	}

	for name, c := range map[string]struct {
		auth, body string
		code       int
	}{
		"no token":     {"", `{"status":200}`, http.StatusUnauthorized},
		"basic auth":   {"Basic " + token, `{"status":200}`, http.StatusUnauthorized},
		"wrong token":  {"Bearer " + ReportPrefix + strings.Repeat("0", 64), `{"status":200}`, http.StatusUnauthorized},
		"extra field":  {"Bearer " + token, `{"status":200,"latency_ms":1,"error":"","prompt":"hi"}`, http.StatusBadRequest},
		"two objects":  {"Bearer " + token, `{"status":200}{"status":500}`, http.StatusBadRequest},
		"not JSON":     {"Bearer " + token, `status=200`, http.StatusBadRequest},
		"a string":     {"Bearer " + token, `{"status":"200"}`, http.StatusBadRequest},
		"too large":    {"Bearer " + token, `{"status":200,"error":"` + strings.Repeat(" ", 1100) + `"}`, http.StatusBadRequest},
		"empty":        {"Bearer " + token, ``, http.StatusBadRequest},
		"no status":    {"Bearer " + token, `{}`, http.StatusBadRequest},
		"status range": {"Bearer " + token, `{"status":700}`, http.StatusBadRequest},
	} {
		if _, err := report(c.auth, c.body); statusOf(err) != c.code {
			t.Errorf("%s: %v, want %d", name, err, c.code)
		}
	}

	out, err = report("Bearer "+token, `{"status":503,"latency_ms":1834,"error":""}`)
	if err != nil {
		t.Fatal(err)
	}

	if got, ok := out.(map[string]string); !ok || got["class"] != "server_error" {
		t.Fatalf("answer %v", out)
	}

	out, err = r.page("/app/checks", cookie)
	if err != nil {
		t.Fatal(err)
	}

	page = html(t, out)

	for _, want := range []string{"Provider error", "1834 ms", "Degraded"} {
		if !strings.Contains(page, want) {
			t.Errorf("the dashboard lacks %q", want)
		}
	}

	if strings.Contains(page, token) || strings.Contains(page, HashToken(token)) {
		t.Fatal("the dashboard shows the token again")
	}
}
