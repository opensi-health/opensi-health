package smoke

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The smoke server stages one service whose key is refused: run.sh sets
// SIMULATE_DEAD_KEY_OF, and the simulator then answers every model call of
// that service with HTTP 402 for the six hours before the start, in the seed
// and in the server alike. Its model list still answers. This is what a live
// deployment saw with a gateway key that had no credit, where the home page
// then showed "Operational · Uptime 24h 0.00%".
//
// A figure with nothing behind it must be left out, never drawn as a zero.

// zeroFigure finds a figure of exactly 0.00%, not the tail of "100.00%".
var zeroFigure = regexp.MustCompile(`(^|[^0-9.])0\.00%`)

// zeroUptime finds an uptime figure of 0.00% in the text of a page. "Errors ·
// 24 hours 0.00%" is a true figure and is not matched.
var zeroUptime = regexp.MustCompile(`Uptime[^\n%]*\s+0\.00%`)

func TestADeadKeyShowsNoZeroFigure(t *testing.T) {
	need(t)

	slug := os.Getenv("SMOKE_DEAD_KEY")
	if slug == "" {
		t.Skip("SMOKE_DEAD_KEY is not set; run.sh sets it to the service it stages with SIMULATE_DEAD_KEY_OF")
	}

	// The data API: operational on the endpoint checks, with no figure that
	// needs a model call, and no model listed.
	var st struct {
		Data struct {
			Services []map[string]any `json:"services"`
		} `json:"data"`
	}

	api := get(t, "/api/v1/status")
	if err := json.Unmarshal([]byte(api.Body), &st); err != nil {
		t.Fatalf("/api/v1/status is not JSON: %v", err)
	}

	var svc map[string]any

	for _, s := range st.Data.Services {
		if s["slug"] == slug {
			svc = s
		}

		// No service anywhere may carry a zero where it has nothing.
		if up, has := s["uptime_24h"]; has && up == float64(0) {
			t.Errorf("/api/v1/status: %v has uptime_24h 0", s["slug"])
		}
	}

	if svc == nil {
		t.Fatalf("/api/v1/status does not list %s", slug)
	}

	if svc["status"] != "operational" {
		t.Errorf("/api/v1/status: %s is %v, want operational on its endpoint checks", slug, svc["status"])
	}

	for _, field := range []string{"p95_ttft_ms", "models"} {
		if v, has := svc[field]; has {
			t.Errorf("/api/v1/status: %s sends %s = %v although every model call is refused", slug, field, v)
		}
	}

	if up, has := svc["uptime_24h"]; has && up.(float64) < 0.5 {
		t.Errorf("/api/v1/status: %s has uptime_24h %v: the refused calls were counted as failures", slug, up)
	}

	// The checks run once a minute, the first some time after the server's
	// start: until then the page rightly names the official page alone.
	for end := time.Now().Add(100 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Second) {
		if strings.Contains(get(t, "/status/"+slug).Body, "our checks that its API server answers") {
			break
		}
	}

	p := open(t)

	// The ranking: a card under "Measured by us" needs model calls of
	// ours, and a key that is refused gives none, so the service has no card
	// there. Its status stands on the endpoint checks, which its own page
	// says (below). Nothing on it is a zero.
	const ranking = "/fastest-llm-api"

	p.see(ranking, p.goTo(ranking), 200, "")

	if !p.has("#measured") {
		fatalf(t, ranking+": no grid of measured providers to look in")
	}

	if p.has(`#measured a[href="/status/` + slug + `"]`) {
		text := p.strSafe(`document.querySelector('#measured a[href="/status/` + slug + `"]').innerText`)
		failf(t, ranking+": %s has a card under \"Measured by us\" although every model call is refused: %q", slug, text)
	}

	if body := p.body(); zeroUptime.MatchString(body) {
		failf(t, ranking+" shows an uptime of 0.00%%: %q", zeroUptime.FindString(body))
	}

	p.shot("the ranking with a service whose key is refused")

	p.see("/", p.goTo("/"), 200, "")

	if body := p.body(); zeroUptime.MatchString(body) {
		failf(t, "/ shows an uptime of 0.00%%: %q", zeroUptime.FindString(body))
	}

	// Its own page, and the list of every service.
	// The directory shows a few of each category; the category's own page
	// lists every one of it.
	for _, path := range []string{"/status/" + slug, "/tools/llm-api", "/is-" + slug + "-down"} {
		p.see(path, p.goTo(path), 200, "")

		body := p.body()
		if zeroUptime.MatchString(body) {
			failf(t, "%s shows an uptime of 0.00%%: %q", path, zeroUptime.FindString(body))
		}

		// Why the calls are refused is for operators, on /admin.
		for _, private := range []string{"HTTP 402", "API_KEY", "refused", "no credit"} {
			if strings.Contains(body, private) {
				failf(t, "%s tells a visitor %q", path, private)
			}
		}

		// The directory lists every service: its entry has the status, and
		// no figure that it cannot have.
		if path == "/tools/llm-api" {
			entry := `document.querySelector('main a[href="/status/` + slug + `"]')`
			if !p.is(entry) {
				fatalf(t, "/tools/llm-api: no entry for %s", slug)
			}

			text := p.strSafe(entry + `.innerText`)
			if !strings.Contains(text, "Operational") || strings.Contains(text, "p95 first token") || zeroFigure.MatchString(text) {
				failf(t, "/tools/llm-api: the %s entry does not say Operational, or shows a figure it cannot have: %q", slug, text)
			}
		}

		if path == "/status/"+slug {
			// The status stands on checks that its API server answers, and
			// the page says that these run no model.
			for _, want := range []string{"our checks that its API server answers", "API endpoint answered", "This only tests that the server answers. It does not run a model."} {
				if !strings.Contains(body, want) {
					failf(t, "%s does not say the status comes from endpoint checks: no %q", path, want)
				}
			}

			if p.has(`a[href^="/status/` + slug + `/models/"]`) {
				failf(t, "%s lists a model although every model call is refused", path)
			}

			p.shot("the page of a service whose key is refused")
		}
	}

	p.clean("the dead-key pages")
}
