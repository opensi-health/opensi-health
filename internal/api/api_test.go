package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/http/response"
	"gofr.dev/pkg/gofr/logging"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

var now = time.Date(2026, 10, 4, 15, 0, 0, 0, time.UTC)

// Three services: one with data, one whose terms forbid published
// comparisons, and one that is only configured and has never had a result.
const testCatalog = `
- slug: acme
  name: Acme AI
  category: llm-api
  aliases: [acme-ai]
  official: { format: statuspage, url: "https://status.acme.example/api/v2/summary.json" }
  monitors:
    - kind: llm.openai
      base_url: https://api.acme.example/v1
      key_env: ACME_KEY
      models:
        - { id: acme-mini }
        - { id: acme-large, tier: flagship, name: Acme Large }
    - kind: llm.openai
      liveness: false
      base_url: https://beta.acme.example/v1
      key_env: KEY_WE_DO_NOT_HAVE
      models:
        - { id: acme-beta }
- slug: hush
  name: Hush
  category: llm-api
  hide_comparisons: true
  monitors:
    - kind: llm.openai
      base_url: https://api.hush.example/v1
      key_env: HUSH_KEY
      models:
        - { id: hush-1 }
- slug: ghost
  name: Ghost
  category: app
  http:
    - { url: "https://ghost.example/" }
`

// request is the smallest gofr.Request the handlers need.
type request struct {
	path  map[string]string
	query map[string]string
}

func (r request) Context() context.Context  { return context.Background() }
func (r request) Param(k string) string     { return r.query[k] }
func (r request) PathParam(k string) string { return r.path[k] }
func (r request) Bind(any) error            { return nil }
func (r request) HostName() string          { return "localhost" }
func (r request) Params(string) []string    { return nil }

type fixture struct {
	*API
	eng    *engine.Engine
	bundle *config.Bundle
	cat    *catalog.Catalog
	mock   sqlmock.Sqlmock
	// calls counts what reached Authorize, by key.
	calls map[string]int
	acc   Access
}

func monitor(t *testing.T, c *catalog.Catalog, slug, target string) *catalog.Monitor {
	t.Helper()

	for _, m := range c.Service(slug).Monitors {
		if m.Target == target {
			return m
		}
	}

	t.Fatalf("no monitor %s %s", slug, target)

	return nil
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	cost, err := fs.ReadFile(opensi.ConfigFS, "configs/cost.yaml")
	if err != nil {
		t.Fatal(err)
	}

	holder, err := config.NewHolder(&config.Loader{
		Embedded: fstest.MapFS{"configs/cost.yaml": {Data: cost}, "catalog/test.yaml": {Data: []byte(testCatalog)}},
		Kinds:    map[string]bool{"llm.openai": true, catalog.KindOfficial: true, catalog.KindHTTP: true},
	})
	if err != nil {
		t.Fatal(err)
	}

	// The models of the test catalog have no price, so the shipped budget could
	// not hold a call to one.
	holder.Get().Cost.Cost.DailyBudgetUSD, holder.Get().Cost.Cost.MaxCallUSD = 100, 0

	c := holder.Get().Catalog
	env := map[string]string{"ACME_KEY": "k", "HUSH_KEY": "k"}

	eng := engine.New(engine.Options{
		Config: holder, Region: "bom", Getenv: func(k string) string { return env[k] },
		Simulated: func(*catalog.Monitor) bool { return false }, Heartbeat: func() time.Time { return now },
	})

	var fed []probe.Result

	for ts := now.Add(-20 * time.Minute); ts.Before(now); ts = ts.Add(time.Minute) {
		for _, m := range c.Monitors {
			if !m.Keyed(func(k string) string { return env[k] }) || m.Service == "ghost" {
				continue
			}

			r := probe.Result{MonitorID: m.ID, At: ts.Add(5 * time.Second), Region: "bom", Class: probe.OK, Total: 900 * time.Millisecond, HTTP: 200}

			switch m.Mode {
			case catalog.ModeInference:
				r.TTFT = 300 * time.Millisecond
			case catalog.ModeOfficial:
				r.Official = &probe.OfficialState{State: probe.OfficialOperational, Description: "All Systems Operational"}
			}

			eng.Ingest(r)
			fed = append(fed, r)
		}

		eng.Step(ts.Add(59 * time.Second))
	}

	// The fixture runs for minutes, not a day: each rollup stands for ten
	// times its calls, so that a figure has enough of them (MinFigureCalls)
	// and every share is as it was.
	for _, r := range store.MinuteRollups(fed) {
		r.Bucket.N, r.Bucket.OK = 10*r.Bucket.N, 10*r.Bucket.OK
		eng.History().AddMinute(r.Monitor, r.Bucket)
	}

	eng.SetDrift(map[uint32]engine.DriftScore{
		monitor(t, c, "acme", "acme-large").ID: {Score: 88.4, Avg14: 92.5, Delta: -4.1, Trend: []float64{92, 93, 88.4}, At: now.Add(-time.Hour)},
		monitor(t, c, "hush", "hush-1").ID:     {Score: 70, Avg14: 71, Delta: -1, Trend: []float64{71, 70}, At: now.Add(-time.Hour)},
	})
	eng.Build(now)

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = db.Close() })

	f := &fixture{eng: eng, bundle: holder.Get(), cat: c, mock: mock, calls: map[string]int{}}

	f.API = New(Deps{
		Engine: eng, Store: store.New(db), Now: func() time.Time { return now }, BaseURL: "https://opensi.health",
		Site: submitted,
		Authorize: func(_ *gofr.Context, key string) (Access, error) {
			f.calls[key]++

			switch key {
			case "good":
				return f.acc, nil
			case "revoked":
				return Access{}, httpx.Unauthorized("that API key is not valid")
			case "spent":
				return Access{}, httpx.TooMany("monthly API quota used up")
			}

			return Access{}, httpx.Unauthorized("that API key is not valid")
		},
	})

	return f
}

// get calls a handler the way GoFr would, with the given key. It returns the
// response as JSON (what a client would parse under "data"), the status the
// error maps to, and the exchange.
func (f *fixture) get(t *testing.T, h gofr.Handler, key string, path, query map[string]string) (map[string]any, int, *httpx.Exchange) {
	t.Helper()

	ex := &httpx.Exchange{Method: "GET", IP: "203.0.113.9"}
	ctx := httpx.With(context.Background(), ex)

	if key != "" {
		ex.Header.Set("X-API-Key", key)
	}

	out, err := h(&gofr.Context{
		Context: ctx, Request: request{path, query},
		Container: &container.Container{Logger: logging.NewMockLogger(logging.FATAL)},
	})
	if err != nil {
		if out != nil {
			t.Fatalf("a handler returned both data and an error; GoFr answers that with 206")
		}

		var sc interface{ StatusCode() int }
		if errors.As(err, &sc) {
			return map[string]any{"error": err.Error()}, sc.StatusCode(), ex
		}

		return map[string]any{"error": err.Error()}, 500, ex
	}

	switch v := out.(type) {
	case response.Response:
		out = v.Data
	case response.Raw:
		out = v.Data
	}

	b, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("the response does not marshal: %v", err)
	}

	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("the response is not a JSON object: %s", b)
	}

	return m, 200, ex
}

func keys(m map[string]any) string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}

	sort.Strings(out)

	return strings.Join(out, " ")
}

func TestKeyedEndpointsNeedAValidKey(t *testing.T) {
	f := newFixture(t)
	large := strconv.FormatUint(uint64(monitor(t, f.cat, "acme", "acme-large").ID), 10)

	endpoints := []struct {
		name string
		h    gofr.Handler
		path map[string]string
	}{
		{"service", f.service, map[string]string{"slug": "acme"}},
		{"metrics", f.metrics, map[string]string{"id": large}},
		{"incidents", f.incidents, nil},
		{"drift", f.drift, map[string]string{"monitor_id": large}},
	}

	for _, e := range endpoints {
		t.Run(e.name, func(t *testing.T) {
			// No database call may be made for a caller who is refused: sqlmock
			// has no expectation set, so any query would be an error.
			for key, want := range map[string]int{"": 401, "wrong": 401, "revoked": 401, "spent": 429} {
				body, code, ex := f.get(t, e.h, key, e.path, nil)
				if code != want {
					t.Errorf("key %q: status %d, want %d", key, code, want)
				}

				if len(body) != 1 || body["error"] == "" {
					t.Errorf("key %q: a refusal carried data: %v", key, body)
				}

				if ex.ResponseHeader("Access-Control-Allow-Origin") != "" || ex.ResponseHeader("Cache-Control") != "" {
					t.Errorf("key %q: a keyed endpoint set CORS or cache headers", key)
				}
			}
		})
	}

	// A request without a key is refused before the quota is touched.
	if f.calls[""] != 0 {
		t.Errorf("Authorize was called %d times for a request without a key", f.calls[""])
	}

	if f.calls["spent"] != len(endpoints) || f.calls["revoked"] != len(endpoints) {
		t.Errorf("Authorize calls = %v, want one per request", f.calls)
	}

	if err := f.mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestWithoutAnAuthorizerNoKeyIsAccepted(t *testing.T) {
	f := newFixture(t)
	f.Authorize = nil

	_, code, _ := f.get(t, f.service, "good", map[string]string{"slug": "acme"}, nil)
	if code != 401 {
		t.Fatalf("status %d, want 401: an instance without accounts has no data API", code)
	}
}

func TestStatusIsPublicAndListsEveryService(t *testing.T) {
	f := newFixture(t)

	body, code, ex := f.get(t, f.status, "", nil, nil)
	if code != 200 {
		t.Fatalf("status %d", code)
	}

	if got := keys(body); got != "generated_at monitoring_degraded sample_data services" {
		t.Fatalf("fields = %s", got)
	}

	if body["generated_at"] != now.Format(time.RFC3339) || body["monitoring_degraded"] != false || body["sample_data"] != false {
		t.Errorf("header = %v %v %v", body["generated_at"], body["monitoring_degraded"], body["sample_data"])
	}

	// docs/DECISIONS.md, Site: a service with no data is hidden from every page but
	// "the data API still lists them as no-data".
	list := body["services"].([]any)
	if len(list) != len(f.cat.Services) || len(list) != 3 {
		t.Fatalf("%d services listed, the catalog has %d", len(list), len(f.cat.Services))
	}

	// ghost has no source of a status: no status page we read, no API we
	// call, and its website check has no result. The pages show it as coming
	// soon, with no status, and the data API lists it as no-data.
	shown := f.eng.Snapshot().Public()
	if g := shown.Service("ghost"); len(shown.Services) != 3 || g == nil || !g.Sourceless() || g.Status != status.NoData {
		t.Fatalf("the pages show %d services; ghost should be among them with no source and no status: %+v", len(shown.Services), g)
	}

	by := map[string]map[string]any{}
	for _, s := range list {
		m := s.(map[string]any)
		by[m["slug"].(string)] = m
	}

	// A service with nothing to say: the optional fields are absent, not null
	// and not zero.
	ghost := by["ghost"]

	// Its one check is of its website. That is not a measurement of ours,
	// so there is no "measured" object, not even an empty one.
	if got := keys(ghost); got != "category name slug source status url user_reports" {
		t.Errorf("ghost fields = %s", got)
	}

	if ghost["status"] != "no-data" || ghost["source"] != "none" || ghost["category"] != "app" || ghost["url"] != "https://opensi.health/status/ghost" {
		t.Errorf("ghost = %v", ghost)
	}

	if r := ghost["user_reports"].(map[string]any); r["last_hour"] != float64(0) || r["spike"] != false || len(r) != 2 {
		t.Errorf("ghost user_reports = %v", r)
	}

	acme := by["acme"]
	if got := keys(acme); got != "category measured name official p95_ttft_ms slug source status uptime_24h uptime_basis url user_reports" {
		t.Errorf("acme fields = %s", got)
	}

	if acme["status"] != "operational" || acme["source"] != "measured" || acme["name"] != "Acme AI" {
		t.Errorf("acme = %v", acme)
	}

	// Every fed probe succeeded with a 300 ms first token. Uptime is a
	// fraction.
	if acme["uptime_24h"] != float64(1) || acme["p95_ttft_ms"] != float64(300) {
		t.Errorf("acme uptime %v, p95 %v; want 1 and 300", acme["uptime_24h"], acme["p95_ttft_ms"])
	}

	measured := acme["measured"].(map[string]any)
	if measured["status"] != "operational" || measured["checked_at"] != now.Add(-55*time.Second).Format(time.RFC3339) {
		t.Errorf("measured = %v", measured)
	}

	if _, has := measured["detail"]; has {
		t.Errorf("measured.detail is set for a service probed directly: %v", measured)
	}

	official := acme["official"].(map[string]any)
	if official["status"] != "operational" || official["detail"] != "All Systems Operational" || official["checked_at"] == nil {
		t.Errorf("official = %v", official)
	}

	// The list is the short form.
	for slug, s := range by {
		if s["models"] != nil || s["recent_incidents"] != nil {
			t.Errorf("%s: the list carries models or incidents", slug)
		}
	}

	if ex.ResponseHeader("Cache-Control") != "public, max-age=15" || ex.ResponseHeader("Access-Control-Allow-Origin") != "*" {
		t.Errorf("Cache-Control %q, CORS %q", ex.ResponseHeader("Cache-Control"), ex.ResponseHeader("Access-Control-Allow-Origin"))
	}

	if len(f.calls) != 0 {
		t.Errorf("the public endpoint consulted the key check: %v", f.calls)
	}
}

func TestStatusIsRateLimitedPerIP(t *testing.T) {
	f := newFixture(t)
	clock := now
	f.PublicLimit.SetClock(func() time.Time { return clock })

	from := func(ip string) (int, *httpx.Exchange) {
		ex := &httpx.Exchange{Method: "GET", IP: ip}

		_, err := f.status(&gofr.Context{Context: httpx.With(context.Background(), ex), Request: request{}})

		var he httpx.Error
		if errors.As(err, &he) {
			return he.Code, ex
		}

		return 200, ex
	}

	for i := range 60 {
		if code, _ := from("198.51.100.7"); code != 200 {
			t.Fatalf("request %d of 60 in a minute: %d", i+1, code)
		}
	}

	code, ex := from("198.51.100.7")
	if code != 429 {
		t.Fatalf("61st request in a minute: %d, want 429", code)
	}

	// A refusal must not be cached by a CDN or opened to other origins.
	if ex.ResponseHeader("Cache-Control") != "" || ex.ResponseHeader("Access-Control-Allow-Origin") != "" {
		t.Errorf("a 429 carries Cache-Control %q", ex.ResponseHeader("Cache-Control"))
	}

	if code, _ := from("198.51.100.8"); code != 200 {
		t.Fatalf("another visitor was limited too: %d", code)
	}

	clock = clock.Add(time.Minute)

	if code, _ := from("198.51.100.7"); code != 200 {
		t.Fatalf("still limited a minute later: %d", code)
	}
}

func TestService(t *testing.T) {
	f := newFixture(t)

	for _, slug := range []string{"nope", "", "ACME"} {
		if _, code, _ := f.get(t, f.service, "good", map[string]string{"slug": slug}, nil); code != 404 {
			t.Errorf("service %q: status %d, want 404", slug, code)
		}
	}

	body, code, _ := f.get(t, f.service, "good", map[string]string{"slug": "acme"}, nil)
	if code != 200 {
		t.Fatalf("status %d", code)
	}

	alias, _, _ := f.get(t, f.service, "good", map[string]string{"slug": "acme-ai"}, nil)
	if alias["slug"] != "acme" {
		t.Errorf("the alias answered with slug %v", alias["slug"])
	}

	models := body["models"].([]any)
	if len(models) != 3 {
		t.Fatalf("%d models, want the three inference monitors", len(models))
	}

	by := map[string]map[string]any{}
	for _, m := range models {
		mm := m.(map[string]any)
		by[mm["model"].(string)] = mm
	}

	large := by["acme-large"]
	if got := keys(large); got != "drift_score every_seconds model monitor_id name p95_ttft_ms status tier uptime_24h" {
		t.Errorf("acme-large fields = %s", got)
	}

	want := monitor(t, f.cat, "acme", "acme-large")
	if large["monitor_id"] != float64(want.ID) || large["name"] != "Acme Large" || large["tier"] != "Flagship" ||
		large["status"] != "operational" || large["drift_score"] != 88.4 || large["p95_ttft_ms"] != float64(300) {
		t.Errorf("acme-large = %v", large)
	}

	// The interval is the cost profile's, in whole seconds.
	if every := f.bundle.Interval(want); every <= 0 || large["every_seconds"] != float64(every/time.Second) {
		t.Errorf("every_seconds = %v, the profile says %s", large["every_seconds"], every)
	}

	// No drift run: the score is absent, not zero.
	if _, has := by["acme-mini"]["drift_score"]; has || by["acme-mini"]["tier"] != "Cheap" {
		t.Errorf("acme-mini = %v", by["acme-mini"])
	}

	// A model whose key this instance does not have.
	beta := by["acme-beta"]
	if got := keys(beta); got != "every_seconds model monitor_id name status tier" || beta["status"] != "not-monitored" {
		t.Errorf("acme-beta = %v", beta)
	}

	// A service that only exists in the catalog is still answered.
	ghost, code, _ := f.get(t, f.service, "good", map[string]string{"slug": "ghost"}, nil)
	if code != 200 || ghost["status"] != "no-data" || ghost["models"] != nil || ghost["recent_incidents"] != nil {
		t.Errorf("ghost: %d %v", code, ghost)
	}
}

func rollupRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{"bucket", "n", "ok", "p50", "p95", "t50", "t95", "t99"})
}

func TestMetricsRefusals(t *testing.T) {
	f := newFixture(t)
	large := strconv.FormatUint(uint64(monitor(t, f.cat, "acme", "acme-large").ID), 10)

	tests := []struct {
		name  string
		id    string
		query map[string]string
		want  int
		msg   string
	}{
		{"id is not a number", "abc", nil, 400, "monitor id must be a number"},
		{"negative id", "-1", nil, 400, "monitor id must be a number"},
		{"id over 32 bits", "4294967296", nil, 400, "monitor id must be a number"},
		{"empty id", "", nil, 400, "monitor id must be a number"},
		{"unknown monitor", "7", nil, 404, "unknown monitor"},
		{"unknown grain", large, map[string]string{"grain": "5m"}, 400, "grain must be 1m, 1h or 1d"},
		{"grain in the wrong case", large, map[string]string{"grain": "1H"}, 400, "grain must be"},
		{"from is not a time", large, map[string]string{"from": "yesterday"}, 400, "from must be RFC 3339 or YYYY-MM-DD"},
		{"to is not a time", large, map[string]string{"to": "2026-13-01"}, 400, "to must be RFC 3339 or YYYY-MM-DD"},
		{"from after to", large, map[string]string{"from": "2026-10-04", "to": "2026-10-03"}, 400, "from must be before to"},
		{"from equal to to", large, map[string]string{"from": "2026-10-03T00:00:00Z", "to": "2026-10-03"}, 400, "from must be before to"},
		{"from in the future with the default to", large, map[string]string{"from": "2026-10-05"}, 400, "from must be before to"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body, code, _ := f.get(t, f.metrics, "good", map[string]string{"id": tc.id}, tc.query)
			if code != tc.want || !strings.Contains(body["error"].(string), tc.msg) {
				t.Fatalf("status %d %v, want %d %q", code, body["error"], tc.want, tc.msg)
			}
		})
	}

	if err := f.mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestMetricsWindowsAndShape(t *testing.T) {
	f := newFixture(t)
	m := monitor(t, f.cat, "acme", "acme-large")
	id := map[string]string{"id": strconv.FormatUint(uint64(m.ID), 10)}

	const day = 24 * time.Hour

	tests := []struct {
		name      string
		history   time.Duration
		query     map[string]string
		wantGrain string
		wantFrom  time.Time
		wantTo    time.Time
	}{
		{"defaults: hourly, seven days", 0, nil, "1h", now.Add(-7 * day), now},
		{"1m defaults to six hours", 0, map[string]string{"grain": "1m"}, "1m", now.Add(-6 * time.Hour), now},
		{"1d defaults to ninety days", 0, map[string]string{"grain": "1d"}, "1d", now.Add(-90 * day), now},
		{"dates", 0, map[string]string{"from": "2026-09-01", "to": "2026-09-15"}, "1h",
			time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 9, 15, 0, 0, 0, 0, time.UTC)},
		{"RFC 3339 with an offset is read as the same instant in UTC", 0, map[string]string{"from": "2026-10-04T05:30:00+05:30", "to": "2026-10-04T12:00:00Z"}, "1h",
			time.Date(2026, 10, 4, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)},
		{"a to in the future is taken as given", 0, map[string]string{"to": "2026-11-01"}, "1h", now.Add(-7 * day), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)},
		{"unlimited history reaches back years", 0, map[string]string{"from": "2020-01-01", "grain": "1d"}, "1d", time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), now},

		{"the default window is cut to the plan's history", day, nil, "1h", now.Add(-day), now},
		{"an explicit from older than the plan allows is cut too", 7 * day, map[string]string{"from": "2026-01-01"}, "1h", now.Add(-7 * day), now},
		{"a from exactly at the edge of the plan is kept", 7 * day, map[string]string{"from": "2026-09-27T15:00:00Z"}, "1h", now.Add(-7 * day), now},
		{"one second inside the plan", 7 * day, map[string]string{"from": "2026-09-27T15:00:01Z"}, "1h", now.Add(-7*day + time.Second), now},
		{"a range that straddles the edge keeps its newer part", 7 * day, map[string]string{"from": "2026-09-01", "to": "2026-09-27T15:00:01Z"}, "1h",
			now.Add(-7 * day), now.Add(-7*day + time.Second)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f.acc = Access{TeamID: 1, History: tc.history}

			// The row cap is part of the statement, not applied afterwards.
			f.mock.ExpectQuery("FROM rollups WHERE monitor_id = . AND grain = . AND bucket >= . AND bucket < .*LIMIT").
				WithArgs(m.ID, tc.wantGrain, store.T(tc.wantFrom), store.T(tc.wantTo), 5000).
				WillReturnRows(rollupRows().
					AddRow("2026-10-04 10:00:00", 60, 58, 300, 700, 350, 800, 900).
					AddRow("2026-10-04 11:00:00", 12, 12, 0, 0, 80, 90, 95))

			body, code, ex := f.get(t, f.metrics, "good", id, tc.query)
			if code != 200 {
				t.Fatalf("status %d: %v", code, body)
			}

			if got := keys(body); got != "from grain mode model monitor_id points service to" {
				t.Fatalf("fields = %s", got)
			}

			if body["monitor_id"] != float64(m.ID) || body["service"] != "acme" || body["model"] != "acme-large" || body["mode"] != "inference" || body["grain"] != tc.wantGrain {
				t.Errorf("header = %v", body)
			}

			if body["from"] != tc.wantFrom.Format(time.RFC3339) || body["to"] != tc.wantTo.Format(time.RFC3339) {
				t.Errorf("window = %v .. %v, want %s .. %s", body["from"], body["to"], tc.wantFrom.Format(time.RFC3339), tc.wantTo.Format(time.RFC3339))
			}

			points := body["points"].([]any)
			if len(points) != 2 {
				t.Fatalf("%d points", len(points))
			}

			first, second := points[0].(map[string]any), points[1].(map[string]any)

			if got := keys(first); got != "bucket n ok total_p50_ms total_p95_ms total_p99_ms ttft_p50_ms ttft_p95_ms" {
				t.Errorf("point fields = %s", got)
			}

			if first["bucket"] != "2026-10-04T10:00:00Z" || first["n"] != float64(60) || first["ok"] != float64(58) ||
				first["ttft_p50_ms"] != float64(300) || first["ttft_p95_ms"] != float64(700) || first["total_p99_ms"] != float64(900) {
				t.Errorf("first point = %v", first)
			}

			// A bucket with no first-token time (a liveness check, an hour of
			// failures) leaves the TTFT fields out instead of reporting 0 ms.
			if got := keys(second); got != "bucket n ok total_p50_ms total_p95_ms total_p99_ms" {
				t.Errorf("a point without TTFT has fields %s", got)
			}

			if ex.ResponseHeader("Access-Control-Allow-Origin") != "" || ex.ResponseHeader("Cache-Control") != "" {
				t.Errorf("a keyed endpoint set CORS or cache headers")
			}

			if err := f.mock.ExpectationsWereMet(); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestARangeOlderThanThePlanAllowsIsForbidden(t *testing.T) {
	f := newFixture(t)
	id := map[string]string{"id": strconv.FormatUint(uint64(monitor(t, f.cat, "acme", "acme-large").ID), 10)}
	f.acc = Access{TeamID: 1, History: 7 * 24 * time.Hour}

	for name, q := range map[string]map[string]string{
		"wholly older":                {"from": "2026-09-01", "to": "2026-09-02"},
		"ending exactly at the edge":  {"from": "2026-09-01", "to": "2026-09-27T15:00:00Z"},
		"ending a second before edge": {"from": "2026-09-01", "to": "2026-09-27T14:59:59Z"},
	} {
		for _, h := range []struct {
			name string
			h    gofr.Handler
			path map[string]string
		}{{"metrics", f.metrics, id}, {"incidents", f.incidents, nil}} {
			body, code, _ := f.get(t, h.h, "good", h.path, q)
			if code != 403 || !strings.Contains(body["error"].(string), "older than your plan's history window") {
				t.Errorf("%s, %s: status %d %v, want 403", h.name, name, code, body["error"])
			}
		}
	}

	if err := f.mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestMetricsWithNoRowsIsAnEmptyList(t *testing.T) {
	f := newFixture(t)
	m := monitor(t, f.cat, "acme", "acme-mini")

	f.mock.ExpectQuery("FROM rollups").WillReturnRows(rollupRows())

	body, code, _ := f.get(t, f.metrics, "good", map[string]string{"id": strconv.FormatUint(uint64(m.ID), 10)}, nil)
	if code != 200 {
		t.Fatalf("status %d", code)
	}

	// [] and not null: a client can iterate without a nil check.
	if pts, ok := body["points"].([]any); !ok || len(pts) != 0 {
		t.Fatalf("points = %#v, want an empty list", body["points"])
	}
}

// I165: an open incident's level now is what its row holds, or its timeline
// says. Where neither does, the field is left out.
func TestI165AnIncidentSaysHowBadItIsNow(t *testing.T) {
	f := newFixture(t)
	acme := f.cat.Service("acme")

	const reopened = `"reopened_at":"2026-10-04T10:00:00Z"`

	f.mock.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows(incidentCols).
		AddRow(1, acme.ID, 4, "2026-10-04 09:00:00", nil, nil, "Eased", `{"level_now":"partial-outage"}`).
		AddRow(2, acme.ID, 4, "2026-10-04 08:00:00", nil, nil, "Eased, stored before", `{"timeline":[{"at":"2026-10-04T08:30:00Z","text":"Status changed to degraded.","tone":"bad"}]}`).
		AddRow(3, acme.ID, 4, "2026-10-04 07:00:00", nil, nil, "Not known", `{`+reopened+`}`).
		AddRow(4, acme.ID, 4, "2026-10-04 06:00:00", "2026-10-04 06:30:00", nil, "Over", `{"level_now":"partial-outage"}`))

	body, code, _ := f.get(t, f.incidents, "good", nil, nil)
	if code != 200 {
		t.Fatalf("status %d: %v", code, body)
	}

	for i, want := range []any{"partial-outage", "degraded", nil, nil} {
		inc := body["incidents"].([]any)[i].(map[string]any)
		if inc["severity"] != "major-outage" || inc["severity_now"] != want {
			t.Errorf("%s: %v, now %v, want %v", inc["summary"], inc["severity"], inc["severity_now"], want)
		}
	}
}

// A database failure must not hand the driver's message to an API client:
// GoFr copies err.Error() into {"error":{"message": ...}}.
func TestADatabaseErrorIsNotShownToTheClient(t *testing.T) {
	f := newFixture(t)
	id := map[string]string{"id": strconv.FormatUint(uint64(monitor(t, f.cat, "acme", "acme-mini").ID), 10)}

	const driver = "Error 1146 (42S02): Table 'opensi.rollups' doesn't exist"

	for _, h := range []struct {
		name string
		h    gofr.Handler
		path map[string]string
	}{{"metrics", f.metrics, id}, {"incidents", f.incidents, nil}} {
		f.mock.ExpectQuery("SELECT").WillReturnError(errors.New(driver))

		body, code, _ := f.get(t, h.h, "good", h.path, nil)
		if code != 500 {
			t.Errorf("%s: status %d, want 500", h.name, code)
		}

		if msg := body["error"].(string); strings.Contains(msg, "1146") || strings.Contains(msg, "opensi.") || strings.Contains(msg, "rollups") || msg == "" {
			t.Errorf("%s: the client is told %q", h.name, msg)
		}
	}
}

var incidentCols = []string{"id", "service_id", "severity", "started_at", "resolved_at", "official_started_at", "summary", "affected"}

func TestIncidents(t *testing.T) {
	f := newFixture(t)
	acme := f.cat.Service("acme")

	const day = 24 * time.Hour

	// Every service, thirty days by default, 500 rows at most.
	f.mock.ExpectQuery(regexp.QuoteMeta("OR resolved_at IS NULL) ORDER BY started_at DESC LIMIT ?")).
		WithArgs(store.T(now.Add(-30*day)), store.T(now), 500).
		WillReturnRows(sqlmock.NewRows(incidentCols).
			AddRow(202610040900000+uint64(acme.ID), acme.ID, 4, "2026-10-04 09:00:00", nil, nil, "Acme AI: major outage", `{"min_success":0.2,"peak_reports":14}`).
			AddRow(77, acme.ID, 2, "2026-10-01 09:00:00", "2026-10-01 10:30:00", "2026-10-01 09:12:00", "Acme AI: slow", `{"min_success":0.91,"sample":true}`).
			AddRow(78, acme.ID, 2, "2026-09-30 09:00:00", "2026-09-30 09:20:00", "2026-09-30 08:50:00", "Acme AI: slow again", `{}`))

	body, code, _ := f.get(t, f.incidents, "good", nil, nil)
	if code != 200 {
		t.Fatalf("status %d: %v", code, body)
	}

	if got := keys(body); got != "from incidents to" || body["from"] != now.Add(-30*day).Format(time.RFC3339) || body["to"] != now.Format(time.RFC3339) {
		t.Fatalf("fields = %s, window %v .. %v", got, body["from"], body["to"])
	}

	list := body["incidents"].([]any)
	if len(list) != 3 {
		t.Fatalf("%d incidents", len(list))
	}

	open, closed, late := list[0].(map[string]any), list[1].(map[string]any), list[2].(map[string]any)

	// Open: no resolved_at; the vendor never acknowledged it, so no
	// official_started_at and no lead.
	if got := keys(open); got != "already_open first_seen_at id min_success peak_reports_per_hour service severity severity_now started_at summary url" {
		t.Errorf("open incident fields = %s", got)
	}

	if open["service"] != "acme" || open["severity"] != "major-outage" || open["severity_now"] != "major-outage" || open["started_at"] != "2026-10-04T09:00:00Z" ||
		open["min_success"] != 0.2 || open["peak_reports_per_hour"] != float64(14) {
		t.Errorf("open incident = %v", open)
	}

	// An open incident's summary is worked out at the request: it says how
	// long the incident has lasted now, not when the row was last written.
	// A resolved one keeps the stored words.
	started := time.Date(2026, 10, 4, 9, 0, 0, 0, time.UTC)
	if !now.After(started) {
		t.Fatalf("the fixture's clock (%v) is not after the open incident", now)
	}

	if want := "ongoing for " + incident.Human(now.Sub(started)) + "."; !strings.Contains(open["summary"].(string), want) || open["summary"] == "Acme AI: major outage" {
		t.Errorf("the open incident's summary is %q, want it to say %q", open["summary"], want)
	}

	if closed["summary"] != "Acme AI: slow" {
		t.Errorf("the resolved incident's summary is %q, want the stored one", closed["summary"])
	}

	// The ID is a 64-bit number; the URL must carry all of its digits.
	if want := "https://opensi.health/incidents/" + strconv.FormatUint(202610040900000+uint64(acme.ID), 10); open["url"] != want {
		t.Errorf("url = %v, want %s", open["url"], want)
	}

	if got := keys(closed); got != "already_open first_seen_at id lead_seconds min_success official_started_at peak_reports_per_hour resolved_at sample_data service severity started_at summary url" {
		t.Errorf("closed incident fields = %s", got)
	}

	// Detected at 09:00, on the vendor's page at 09:12.
	if closed["lead_seconds"] != float64(720) || closed["resolved_at"] != "2026-10-01T10:30:00Z" || closed["severity"] != "degraded" || closed["sample_data"] != true {
		t.Errorf("closed incident = %v", closed)
	}

	// The vendor said so first: there is no lead to claim.
	if _, has := late["lead_seconds"]; has || late["official_started_at"] != "2026-09-30T08:50:00Z" {
		t.Errorf("an incident the vendor reported first = %v", late)
	}

	// One service, by slug or alias; the filter is part of the statement.
	for _, name := range []string{"acme", "acme-ai"} {
		f.mock.ExpectQuery(regexp.QuoteMeta("AND service_id = ? ORDER BY started_at DESC LIMIT ?")).
			WithArgs(store.T(time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)), store.T(time.Date(2026, 9, 2, 0, 0, 0, 0, time.UTC)), acme.ID, 500).
			WillReturnRows(sqlmock.NewRows(incidentCols))

		body, code, _ = f.get(t, f.incidents, "good", nil, map[string]string{"service": name, "from": "2026-09-01", "to": "2026-09-02"})
		if code != 200 {
			t.Fatalf("service=%s: status %d", name, code)
		}

		if l, ok := body["incidents"].([]any); !ok || len(l) != 0 {
			t.Fatalf("service=%s: incidents = %#v, want an empty list", name, body["incidents"])
		}
	}

	for q, want := range map[string]int{"service=nope": 404, "from=soon": 400, "to=never": 400} {
		k, v, _ := strings.Cut(q, "=")

		if _, code, _ := f.get(t, f.incidents, "good", nil, map[string]string{k: v}); code != want {
			t.Errorf("?%s: status %d, want %d", q, code, want)
		}
	}

	if _, code, _ := f.get(t, f.incidents, "good", nil, map[string]string{"from": "2026-10-02", "to": "2026-10-01"}); code != 400 {
		t.Errorf("from after to: status %d, want 400", code)
	}

	if err := f.mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestDrift(t *testing.T) {
	f := newFixture(t)
	id := func(slug, target string) string {
		return strconv.FormatUint(uint64(monitor(t, f.cat, slug, target).ID), 10)
	}

	tests := []struct {
		name string
		id   string
		want int
		msg  string
	}{
		{"not a number", "x", 400, "monitor id must be a number"},
		{"over 32 bits", "99999999999", 400, "monitor id must be a number"},
		{"unknown monitor", "12345", 404, "unknown monitor"},
		// The liveness and official monitors are not models.
		{"a monitor that is not a model", id("acme", "models"), 404, "unknown monitor"},
		{"a model with no drift run", id("acme", "acme-mini"), 404, "no drift runs for this monitor yet"},
		{"a model this instance has no key for", id("acme", "acme-beta"), 404, "no drift runs"},
		// hush has a score; its terms forbid publishing it.
		{"a provider that forbids published comparisons", id("hush", "hush-1"), 404, "drift scores are not published for this provider"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body, code, _ := f.get(t, f.drift, "good", map[string]string{"monitor_id": tc.id}, nil)
			if code != tc.want || !strings.Contains(body["error"].(string), tc.msg) {
				t.Fatalf("status %d %v, want %d %q", code, body["error"], tc.want, tc.msg)
			}
		})
	}

	large := monitor(t, f.cat, "acme", "acme-large")

	body, code, _ := f.get(t, f.drift, "good", map[string]string{"monitor_id": id("acme", "acme-large")}, nil)
	if code != 200 {
		t.Fatalf("status %d: %v", code, body)
	}

	if got := keys(body); got != "average_14d delta last_run_at model monitor_id score trend" {
		t.Fatalf("fields = %s", got)
	}

	if body["monitor_id"] != float64(large.ID) || body["model"] != "acme-large" || body["score"] != 88.4 || body["average_14d"] != 92.5 ||
		body["delta"] != -4.1 || body["last_run_at"] != now.Add(-time.Hour).Format(time.RFC3339) {
		t.Errorf("drift = %v", body)
	}

	if trend := body["trend"].([]any); len(trend) != 3 || trend[2] != 88.4 {
		t.Errorf("trend = %v", trend)
	}
}

func TestReport(t *testing.T) {
	f := newFixture(t)

	// Problem reports switched off for the instance.
	if _, code, _ := f.get(t, f.report, "", map[string]string{"slug": "acme"}, nil); code != 404 {
		t.Fatalf("no Report function: status %d, want 404", code)
	}

	var got []string

	f.Report = func(_ *gofr.Context, slug string) error {
		got = append(got, slug)

		if slug == "limited" {
			return httpx.TooMany("You have already reported this. Thanks, it is counted.")
		}

		return nil
	}

	body, code, _ := f.get(t, f.report, "", map[string]string{"slug": "acme"}, nil)
	if code != 200 || len(body) != 1 || body["counted"] != true {
		t.Fatalf("report: %d %v", code, body)
	}

	// The page form's refusals come through unchanged.
	if _, code, _ = f.get(t, f.report, "", map[string]string{"slug": "limited"}, nil); code != 429 {
		t.Fatalf("a limited report: status %d, want 429", code)
	}

	if strings.Join(got, " ") != "acme limited" || len(f.calls) != 0 {
		t.Fatalf("Report saw %v; key checks %v", got, f.calls)
	}
}

// --- the OpenAPI document against the code -----------------------------------

type route struct{ method, pattern string }

// registered reads the routes out of Register in api.go, so the comparison is
// against what the code registers and not against a list kept in this test.
func registered(t *testing.T) []route {
	t.Helper()

	file, err := parser.ParseFile(token.NewFileSet(), "api.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}

	var out []route

	ast.Inspect(file, func(n ast.Node) bool {
		fn, ok := n.(*ast.FuncDecl)
		if !ok {
			return true
		}

		if fn.Name.Name != "Register" {
			return false
		}

		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}

			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}

			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok {
				t.Fatalf("Register has a route whose pattern is not a literal")
			}

			p, _ := strconv.Unquote(lit.Value)
			out = append(out, route{strings.ToLower(sel.Sel.Name), p})

			return true
		})

		return false
	})

	if len(out) == 0 {
		t.Fatal("found no route in Register")
	}

	return out
}

// queryParams reads every query parameter name the handlers ask for.
func queryParams(t *testing.T) map[string]bool {
	t.Helper()

	file, err := parser.ParseFile(token.NewFileSet(), "api.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}

	out := map[string]bool{}

	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}

		name := ""

		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			name = fun.Sel.Name // ctx.Param("grain")
		case *ast.Ident:
			name = fun.Name // parse("from", &from)
		}

		if name != "Param" && name != "parse" {
			return true
		}

		if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
			p, _ := strconv.Unquote(lit.Value)
			out[p] = true
		}

		return true
	})

	return out
}

var pathParam = regexp.MustCompile(`\{([a-z_]+)\}`)

// The document names every field of the bodies it describes, and holds no null
// where OpenAPI wants a list.
func TestTheOpenAPIDocumentNamesEveryField(t *testing.T) {
	b, err := json.Marshal(newFixture(t).Spec())
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Contains(b, []byte(":null")) {
		t.Error("the document holds a null")
	}

	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]any `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}

	if err := json.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}

	for name, body := range map[string]any{"Service": ServiceJSON{}, "Model": ModelJSON{}, "Incident": IncidentJSON{}} {
		typ := reflect.TypeOf(body)
		for i := range typ.NumField() {
			field, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			if _, ok := spec.Components.Schemas[name].Properties[field]; !ok {
				t.Errorf("%s has no field %q in the document", name, field)
			}
		}
	}
}

func TestTheOpenAPIDocumentMatchesTheRoutes(t *testing.T) {
	f := newFixture(t)

	raw, err := f.openapi(&gofr.Context{Context: httpx.With(context.Background(), &httpx.Exchange{}), Request: request{}})
	if err != nil {
		t.Fatal(err)
	}

	// Raw: GoFr must not wrap the document in {"data": ...}.
	doc, ok := raw.(response.Raw)
	if !ok {
		t.Fatalf("openapi returns %T, want response.Raw", raw)
	}

	b, err := json.Marshal(doc.Data)
	if err != nil {
		t.Fatalf("the document is not JSON: %v", err)
	}

	var spec struct {
		OpenAPI string `json:"openapi"`
		Servers []struct {
			URL string `json:"url"`
		} `json:"servers"`
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name     string `json:"name"`
				In       string `json:"in"`
				Required bool   `json:"required"`
			} `json:"parameters"`
			Security  []map[string][]string `json:"security"`
			Responses map[string]any        `json:"responses"`
		} `json:"paths"`
		Components struct {
			Schemas         map[string]any `json:"schemas"`
			SecuritySchemes map[string]struct {
				Type, In, Name string
			} `json:"securitySchemes"`
		} `json:"components"`
	}

	if err := json.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}

	if spec.OpenAPI != "3.0.3" || len(spec.Servers) != 1 || spec.Servers[0].URL != "https://opensi.health/api/v1" {
		t.Errorf("openapi %q, servers %v", spec.OpenAPI, spec.Servers)
	}

	if s := spec.Components.SecuritySchemes["ApiKey"]; s.Type != "apiKey" || s.In != "header" || s.Name != "X-API-Key" {
		t.Errorf("security scheme = %+v", s)
	}

	// Every $ref points at a schema that exists.
	for _, m := range regexp.MustCompile(`"\$ref":"#/components/schemas/([A-Za-z]+)"`).FindAllSubmatch(b, -1) {
		if _, ok := spec.Components.Schemas[string(m[1])]; !ok {
			t.Errorf("$ref to a schema that is not defined: %s", m[1])
		}
	}

	// Paths: exactly the registered routes, the document itself aside.
	want := map[string]string{}

	for _, r := range registered(t) {
		p := strings.TrimPrefix(r.pattern, "/api/v1")
		if p == r.pattern {
			t.Errorf("route %s is outside /api/v1", r.pattern)
		}

		if p != "/openapi.json" {
			want[p] = r.method
		}
	}

	for p, method := range want {
		ops, ok := spec.Paths[p]
		if !ok {
			t.Errorf("registered route %s %s is not in the document", method, p)

			continue
		}

		if len(ops) != 1 || ops[method].Responses == nil {
			t.Errorf("%s: documented methods %v, registered %s", p, ops, method)
		}
	}

	for p := range spec.Paths {
		if _, ok := want[p]; !ok {
			t.Errorf("the document describes %s, which is not registered", p)
		}
	}

	// Parameters: every {name} of the pattern, required, and the query
	// parameters the handlers read.
	documentedQuery := map[string]bool{}

	for p, ops := range spec.Paths {
		for method, op := range ops {
			inPath := map[string]bool{}

			for _, prm := range op.Parameters {
				switch prm.In {
				case "path":
					inPath[prm.Name] = true

					if !prm.Required {
						t.Errorf("%s %s: path parameter %s is not marked required", method, p, prm.Name)
					}
				case "query":
					documentedQuery[prm.Name] = true

					if prm.Required {
						t.Errorf("%s %s: query parameter %s is marked required but has a default", method, p, prm.Name)
					}
				default:
					t.Errorf("%s %s: parameter %s is in %q", method, p, prm.Name, prm.In)
				}
			}

			inPattern := map[string]bool{}
			for _, m := range pathParam.FindAllStringSubmatch(p, -1) {
				inPattern[m[1]] = true
			}

			if keysOf(inPath) != keysOf(inPattern) {
				t.Errorf("%s %s: path parameters documented %q, in the pattern %q", method, p, keysOf(inPath), keysOf(inPattern))
			}

			// The public endpoints, and only they, need no key.
			public := p == "/status" || p == "/report/{slug}" || p == "/impact" || p == "/impact/{slug}" || p == "/sites/{host}"
			if public == (len(op.Security) > 0) {
				t.Errorf("%s %s: security = %v, public = %v", method, p, op.Security, public)
			}

			if _, has := op.Responses["401"]; has == public {
				t.Errorf("%s %s: 401 documented = %v, public = %v", method, p, has, public)
			}
		}
	}

	if got, want := keysOf(documentedQuery), keysOf(queryParams(t)); got != want {
		t.Errorf("query parameters documented %q, read by the handlers %q", got, want)
	}

	// The category enum is the catalog's.
	if !strings.Contains(string(b), `"enum":["llm-api","gateway","inference","coding","app","media","agents","infra"]`) {
		t.Error("the category enum is not the catalog's list")
	}

	ex := &httpx.Exchange{}
	if _, err := f.openapi(&gofr.Context{Context: httpx.With(context.Background(), ex), Request: request{}}); err != nil || ex.ResponseHeader("Cache-Control") != "public, max-age=3600" {
		t.Errorf("Cache-Control = %q, %v", ex.ResponseHeader("Cache-Control"), err)
	}
}

func keysOf(m map[string]bool) string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}

	sort.Strings(out)

	return strings.Join(out, " ")
}

// Every status a client can be handed must be in the document it codes
// against.
func TestTheOpenAPIDocumentListsEveryStatusTheHandlersReturn(t *testing.T) {
	f := newFixture(t)
	f.acc = Access{TeamID: 1, History: 24 * time.Hour}
	f.Report = func(_ *gofr.Context, slug string) error {
		switch slug {
		case "nope":
			return httpx.NotFound("unknown service")
		case "foreign":
			return httpx.Forbidden("cross-site request refused")
		case "again":
			return httpx.TooMany("You have already reported this. Thanks, it is counted.")
		}

		return nil
	}

	large := strconv.FormatUint(uint64(monitor(t, f.cat, "acme", "acme-large").ID), 10)
	old := map[string]string{"from": "2026-01-01", "to": "2026-01-02"}

	b, _ := json.Marshal(f.Spec())

	var spec struct {
		Paths map[string]map[string]struct {
			Responses map[string]any `json:"responses"`
		} `json:"paths"`
	}

	if err := json.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		path, method string
		h            gofr.Handler
		key          string
		params       map[string]string
		query        map[string]string
		want         int
	}{
		{"/status", "get", f.status, "", nil, nil, 200},
		{"/services/{slug}", "get", f.service, "good", map[string]string{"slug": "acme"}, nil, 200},
		{"/services/{slug}", "get", f.service, "", map[string]string{"slug": "acme"}, nil, 401},
		{"/services/{slug}", "get", f.service, "spent", map[string]string{"slug": "acme"}, nil, 429},
		{"/services/{slug}", "get", f.service, "good", map[string]string{"slug": "nope"}, nil, 404},
		{"/monitors/{id}/metrics", "get", f.metrics, "good", map[string]string{"id": "x"}, nil, 400},
		{"/monitors/{id}/metrics", "get", f.metrics, "good", map[string]string{"id": "7"}, nil, 404},
		{"/monitors/{id}/metrics", "get", f.metrics, "good", map[string]string{"id": large}, old, 403},
		{"/incidents", "get", f.incidents, "good", nil, map[string]string{"from": "x"}, 400},
		{"/incidents", "get", f.incidents, "good", nil, map[string]string{"service": "nope"}, 404},
		{"/incidents", "get", f.incidents, "good", nil, old, 403},
		{"/drift/{monitor_id}", "get", f.drift, "good", map[string]string{"monitor_id": "x"}, nil, 400},
		{"/drift/{monitor_id}", "get", f.drift, "good", map[string]string{"monitor_id": "7"}, nil, 404},
		{"/drift/{monitor_id}", "get", f.drift, "good", map[string]string{"monitor_id": large}, nil, 200},
		{"/report/{slug}", "post", f.report, "", map[string]string{"slug": "acme"}, nil, 200},
		{"/report/{slug}", "post", f.report, "", map[string]string{"slug": "nope"}, nil, 404},
		{"/report/{slug}", "post", f.report, "", map[string]string{"slug": "foreign"}, nil, 403},
		{"/report/{slug}", "post", f.report, "", map[string]string{"slug": "again"}, nil, 429},
	}

	for _, tc := range tests {
		_, code, _ := f.get(t, tc.h, tc.key, tc.params, tc.query)
		if code != tc.want {
			t.Errorf("%s %s: status %d, the case expects %d", tc.method, tc.path, code, tc.want)

			continue
		}

		if _, ok := spec.Paths[tc.path][tc.method].Responses[strconv.Itoa(code)]; !ok {
			t.Errorf("%s %s answers %d, which the OpenAPI document does not list", tc.method, tc.path, code)
		}
	}
}

func TestNewFillsItsDefaults(t *testing.T) {
	a := New(Deps{})
	if a.Now == nil || a.PublicLimit == nil {
		t.Fatalf("New left a default unset: %+v", a.Deps)
	}

	if d := time.Since(a.Now()); d < 0 || d > time.Minute {
		t.Errorf("the default clock is %s away from now", d)
	}

	// Sixty a minute by default.
	for i := range 60 {
		if !a.PublicLimit.Allow("ip") {
			t.Fatalf("default public limit refused request %d", i+1)
		}
	}

	if a.PublicLimit.Allow("ip") {
		t.Fatal("default public limit allowed a 61st request")
	}
}

func TestServiceCarriesItsIncidents(t *testing.T) {
	f := newFixture(t)
	acme := f.cat.Service("acme")

	f.eng.LoadIncidents([]incident.Incident{
		{ID: 9001, ServiceID: acme.ID, Service: "acme", ServiceName: "Acme AI", Severity: status.Major, Current: status.Major,
			StartedAt: now.Add(-10 * time.Minute), Summary: "Acme AI: major outage"},
		{ID: 9000, ServiceID: acme.ID, Service: "acme", ServiceName: "Acme AI", Severity: status.Degraded, Current: status.Operational,
			StartedAt: now.Add(-48 * time.Hour), ResolvedAt: now.Add(-47 * time.Hour), Summary: "Acme AI: slow"},
	})
	f.eng.Build(now)

	body, code, _ := f.get(t, f.service, "good", map[string]string{"slug": "acme"}, nil)
	if code != 200 {
		t.Fatalf("status %d", code)
	}

	if body["open_incident_id"] != float64(9001) {
		t.Errorf("open_incident_id = %v, want 9001", body["open_incident_id"])
	}

	recent, _ := body["recent_incidents"].([]any)
	if len(recent) != 2 {
		t.Fatalf("recent_incidents = %v", body["recent_incidents"])
	}

	// Newest first; the open one has no resolved_at.
	first, second := recent[0].(map[string]any), recent[1].(map[string]any)
	if first["id"] != float64(9001) || first["resolved_at"] != nil || first["url"] != "https://opensi.health/incidents/9001" || first["severity"] != "major-outage" {
		t.Errorf("open incident = %v", first)
	}

	if second["id"] != float64(9000) || second["resolved_at"] != now.Add(-47*time.Hour).Format(time.RFC3339) {
		t.Errorf("resolved incident = %v", second)
	}

	// The list form names the open incident and leaves the history out.
	list, _, _ := f.get(t, f.status, "", nil, nil)
	for _, s := range list["services"].([]any) {
		m := s.(map[string]any)

		if m["slug"] == "acme" && (m["open_incident_id"] != float64(9001) || m["recent_incidents"] != nil) {
			t.Errorf("acme in the list = %v", m)
		}

		if m["slug"] != "acme" && m["open_incident_id"] != nil {
			t.Errorf("%s carries an open incident that is not its own", m["slug"])
		}
	}
}

// A website that answers is not a status and not uptime. A service we only
// load the website of is listed as no-data, with no measurement and no
// uptime figure, whatever its website does and however long it has answered.
func TestAWebsiteCheckIsNeitherAStatusNorAnUptimeFigure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		class probe.ErrClass
		note  status.Status
	}{
		{"the website answers", probe.OK, status.Operational},
		{"the website does not answer", probe.Timeout, status.Major},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			site := monitor(t, f.cat, "ghost", "https://ghost.example/")

			var fed []probe.Result

			for ts := now.Add(-20 * time.Minute); ts.Before(now); ts = ts.Add(time.Minute) {
				r := probe.Result{MonitorID: site.ID, At: ts.Add(5 * time.Second), Region: "bom", Class: tc.class, Total: 900 * time.Millisecond, HTTP: 200}
				f.eng.Ingest(r)
				f.eng.Step(ts.Add(59 * time.Second))

				fed = append(fed, r)
			}

			for _, r := range store.MinuteRollups(fed) {
				f.eng.History().AddMinute(r.Monitor, r.Bucket)
			}

			for d := 1; d <= 3; d++ {
				f.eng.History().Load(site.ID, engine.Grain1d, engine.Bucket{At: now.Add(-time.Duration(d) * 24 * time.Hour).Truncate(24 * time.Hour), N: 1440, OK: 1440})
			}

			f.eng.Build(now)

			// The check ran, and its history is there to make a figure of.
			if v := f.eng.Snapshot().Service("ghost"); v == nil || v.WebsiteCheck != tc.note {
				t.Fatalf("fixture: ghost website check = %+v, want %s", v, tc.note.Slug())
			}

			body, code, _ := f.get(t, f.status, "", nil, nil)
			if code != 200 {
				t.Fatalf("status %d", code)
			}

			var ghost, acme map[string]any

			for _, s := range body["services"].([]any) {
				switch m := s.(map[string]any); m["slug"] {
				case "ghost":
					ghost = m
				case "acme":
					acme = m
				}
			}

			// A service we call has the fields that ghost must not have.
			if acme == nil || acme["measured"] == nil || acme["uptime_24h"] == nil {
				t.Fatalf("fixture: acme = %v; a service we call carries a measurement and an uptime figure", acme)
			}

			if ghost == nil {
				t.Fatal("ghost is not listed")
			}

			if ghost["status"] != "no-data" || ghost["source"] != "none" {
				t.Errorf("ghost: status %v from %v, want no-data from none", ghost["status"], ghost["source"])
			}

			for _, never := range []string{"measured", "uptime_24h", "uptime_90d", "p95_ttft_ms", "open_incident_id"} {
				if _, ok := ghost[never]; ok {
					t.Errorf("ghost carries %q = %v from a website check", never, ghost[never])
				}
			}

			if got := keys(ghost); got != "category name slug source status url user_reports" {
				t.Errorf("ghost fields = %s", got)
			}
		})
	}
}

// A stored row we would not open today is not served, and takes no place in
// the list: the rows behind it are read.
func TestIncidentsLeaveOutWhatNoPageShows(t *testing.T) {
	f := newFixture(t)
	acme := f.cat.Service("acme")
	rows := func(extra int) *sqlmock.Rows {
		r := sqlmock.NewRows(incidentCols)
		for i := range 500 {
			r.AddRow(1000+i, acme.ID, 2, "2026-10-01 09:00:00", nil, nil, "a test", `{"source":"official","official_title":"Test incident"}`)
		}

		for i := range extra {
			r.AddRow(1+i, acme.ID, 2, "2026-09-30 09:00:00", "2026-09-30 09:20:00", nil, "Acme AI: slow", `{}`)
		}

		return r
	}

	q := regexp.QuoteMeta("ORDER BY started_at DESC LIMIT ?")
	f.mock.ExpectQuery(q).WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), 500).WillReturnRows(rows(0))
	f.mock.ExpectQuery(q).WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), 2000).WillReturnRows(rows(2))

	body, code, _ := f.get(t, f.incidents, "good", nil, nil)
	if code != 200 {
		t.Fatalf("status %d: %v", code, body)
	}

	list := body["incidents"].([]any)
	if len(list) != 2 || list[0].(map[string]any)["id"] != float64(1) {
		t.Fatalf("incidents = %v", list)
	}

	if err := f.mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}
