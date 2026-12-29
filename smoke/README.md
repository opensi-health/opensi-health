# smoke

A real-browser smoke test of OpenSI Health: headless Chrome, driven from Go,
against a server this directory builds, isolates and tears down itself.

It is a Go module of its own (`github.com/opensi-health/opensi-health/smoke`), so the browser
driver never enters the main `go.mod`. It builds with the same Go as the main
module.

## Run

```sh
bash smoke/run.sh           # build, boot, test, tear down; exits with the test status
bash smoke/run.sh --serve   # the same isolated server, kept up for writing tests
bash smoke/run.sh --billing  # made-up Dodo settings: what leads to Dodo gets there
bash smoke/run.sh --sites   # SITES_PRIVATE=on: the tests whose pages change with it
bash smoke/run.sh --public-sites  # SITES_PUBLIC=on: Admin's Sites page
bash smoke/run.sh --human-admins  # HUMAN_APPOINTMENTS=admins: nobody else finds that page
bash smoke/run.sh --human   # HUMAN_APPOINTMENTS=on: the page at /human, with a made-up hospital
bash smoke/run.sh --parallel 3  # the default run in 3 parts at once, faster
bash smoke/run.sh --part 1/3    # one of those parts
```

Each part has its own server and database; its pictures go to
`smoke/out/part-I`. `parts.sh` divides the tests by the seconds in `times.txt`;
a test that is not listed there still runs. Because a part starts with a fresh
server, a test must not count on what an earlier test, or time, left behind:
it waits for what it needs.

`go test ./...` in this directory without `SMOKE_URL` skips every test.

`SITES_PRIVATE`, which lets a team have its own website watched, is unset in
the default run, as it is at release, and `on` with `--sites` (`SMOKE_SITES=1`
tells the tests). A test of a page that changes with it checks what is right in
both; a new one belongs in the `--sites` list in `run.sh`. Its pictures go to
`smoke/out/sites`.

Needs on `PATH`: `go`, `mysql` (client), `curl`, `openssl`, `nc`, `lsof`, and
Google Chrome (`SMOKE_CHROME=/path/to/chrome` to choose another).

Every run leaves its pictures in `smoke/out/` (emptied at the start of the next
run, git-ignored): `<order>-<test>-<step>.png` for each page of the sweeps (full
page) and each interaction once it reached its expected state (viewport), and
`FAIL-<test>-<step>.png` taken at the moment an assertion failed. `index.json`
lists them in the order they were taken, with the test, step, URL path,
viewport, status and, for a failure, the assertion's message.

## What run.sh guarantees

| | |
|---|---|
| Database | `opensi_smoke_<pid>`, created and dropped by the script. Never `opensi`. |
| Ports | Two free ports in 31000–38999, picked at run time. Never 8765/2765. |
| Config | The server runs in an empty temp directory under `env -i`: no `configs/.env` is loaded and nothing of the calling shell is inherited. Only `DB_HOST/PORT/USER/PASSWORD` are read from the developer's `configs/.env`, at run time. |
| Keys | Every provider key, `POSTHOG_*`, `RESEND_API_KEY`, `GOOGLE_*`, `STRIPE_*`, `RAZORPAY_*`, `BLUESKY_*`, `X_API_TOKEN`, `INGEST_SECRET`, `MAIN_URL` is empty; the script refuses to start otherwise. `GOFR_TELEMETRY=false`. |
| Secrets | `SESSION_SECRET` and `ENCRYPTION_KEY` are generated per run. |
| Proof | The log must carry the `SIMULATE=true` warning and must not carry `Loaded config from file` or the GoFr telemetry line; `spend_daily` (where every real probe is recorded) must sum to 0 after the first dispatch and again at the end; every connection the server holds must be loopback (`lsof`). |
| Browser | Chrome resolves `127.0.0.1` and nothing else; any request leaving the site fails the page that made it. |
| Teardown | A trap stops the server and drops the database on every exit, and says so. |

`CLIENT_IP_HEADER=X-Smoke-Client` is set so each browser tab is its own
visitor for the per-IP limits (10 sign-in links per 15 minutes would otherwise
cap the whole run).

## What it deliberately does not do

- **No real probe, mail, payment, analytics or social call.** Billing is
  unconfigured, so checkout is tested for its "not configured" answer only.
- **No webhook, Slack channel or private probe is ever stored.** A stored one
  would be called later. Only their refusal paths are tested (private
  addresses, plain http, credentials in the URL, missing fields).
- **No Google sign-in** (unconfigured: the routes are checked to answer 404).
- **No link that leaves the site is followed.** `https://gofr.dev` and the
  vendors' official status pages are checked for `https` and `rel=noopener`.
- **No waiting 30 seconds.** The tab that watches the live refresh runs
  30-second timers in 300 ms; the polling code is the page's own.
- **One write to the database:** `promote` sets a throwaway team's plan to Pro
  or Team, because with billing off no page can. Everything else goes through
  the pages.
- The clipboard test writes to the real clipboard (headless Chrome shares it)
  and puts back what was there.

A product behaviour that looks wrong is asserted as it should be and reported
with the prefix `PRODUCT BUG:`; the run then fails on purpose.

## Control inventory

From `grep` over `web/templates/*.html` for `<a>`, `<form>`, `<button>`,
`hx-*`, `data-copy`, `data-chart`, `data-tip`, `data-event`, `<details>`.

### Every page

- [x] Every GET route loads: 200, `<title>`, `<h1>`, no console error, no failed request, no request off-site — `TestPublicPagesLoad`
- [x] Every URL in `/sitemap.xml` (about 580) answers 200 with a heading — `TestEverySitemapURLLoads`
- [x] Every `<a>` on every page, signed out and in: the destination answers, the fragment exists — `TestEveryLinkOnEveryPageResolves`
- [x] One link of every kind is clicked and lands where it says (cards, rows, chips, breadcrumbs, cross-links) — `TestLinksLeadWhereTheySay`
- [x] Slug that names nothing gives the styled 404 with working links — `TestNotFoundIsAStyledPage`
- [x] Path that matches no route — `TestUnknownPathIsAStyledPage`
- [x] Badge, embed, OG image, sitemap, robots, RSS, API docs, OpenAPI, `/api/v1/status`, static files, keyed API without a key — `TestMachineEndpoints`
- [x] Cross-site POST to `/signin`, `/newsletter`, `/suggest`, `/report/<slug>`; unsigned webhooks and ingest — `TestCrossSitePostsRefused`
- [x] `/problem-days`: the months, a day, one company, the link, the picture and every fold, at 1440 and 390 px, light and dark; and without scripts — `TestProblemDays`, `TestProblemDaysWithoutScripts`
- [x] `/down-or-me`: an answer of each kind, a key taken out, no request made, every message opened, at the same sizes — `TestDownOrMe`

### layout.html (header, footer)

- [x] Logo; Status, Services, Incidents, Drift, Reports, API, Pricing; `aria-current` — `TestHeaderAndFooterNavigation`
- [x] Sign in; Get alerts (`/#alerts`) — `TestHeaderAndFooterNavigation`
- [x] Footer: Methodology, API, RSS, Weekly email, About, Contribute, Source on GitHub, Privacy, Terms — `TestHeaderAndFooterNavigation`
- [x] Footer: Built with GoFr — attributes only, not followed — `TestHeaderAndFooterNavigation`
- [x] Skip to content — `TestHeaderAndFooterNavigation`
- [x] Mobile `Menu` (`<details>`) and its links — `TestMobile`
- [x] Signed-in header: Your alerts, Admin, Sign out — `TestSignInAndOneTimeLink`, `TestAdmin`, `TestSignOut`
- [x] `data-copy` click handler — `TestCopyButtons`, `TestCopyButtonWhenClipboardRefuses`
- [x] Phone header: logo and actions on one row, signed out and signed in; the first screen of `/` holds the live answer, the search box and both buttons — `TestUXFirstScreenHoldsTheAnswer`, `TestUXSignedInHeaderFitsAPhone`
- [x] `site.js` puts back what was typed and which `<details>` was open after a swap of the block they are in — `TestUXLiveRefreshKeepsTyping`
- [x] Tab titles of the sign-in page and the dashboard — `TestUXAccountPagesNameThemselves`
- [ ] `data-event` / PostHog snippet — not covered: analytics is off by design. The tests assert the attribute is present and that no PostHog script is loaded.

### partials.html

- [x] `live` (`hx-get` + `hx-trigger="every 30s"`) on home, tools, status, model, is-down, incidents, incident, fastest, compare — `TestLiveRegionsRefresh`
- [x] Live refresh after a tab was chosen — `TestLiveRefreshKeepsTheChosenTab`
- [x] `seg` tabs (`hx-get`, `hx-push-url`): Gateway and Region on home, Range on status and model, Region on fastest — `TestSegmentedTabs`
- [x] `data-chart` sparkline (provider card, compare) and tall chart (first-token) with a mouse — `TestChartHover`
- [x] `data-chart` with a finger — `TestMobile`
- [x] `data-chart` incident success-rate chart and model drift trend — `TestChartHover`, when the sample data has them (logged when not)
- [x] `data-tip` uptime day bars, signal tags, reports-per-hour bars — `TestHoverTips` (the bars only when the sample data has reports)
- [x] `faq` `<details>` rows — `TestDisclosures`
- [x] `plans` buttons — `TestCheckoutWithBillingUnconfigured`
- [x] `provider-card`, `incident-row`, `crumbs` links — `TestLinksLeadWhereTheySay`
- [ ] `ad` slot — not covered: `ADS_PROVIDER` is empty, the slot is not rendered.

### home.html

- [x] Search form — `TestHomeSearch`
- [x] The first screen: the headline, the line of now and the box for your own address — `TestUXFirstScreenHoldsTheAnswer`
- [x] What was typed is kept across the live refresh — `TestUXLiveRefreshKeepsTyping`
- [ ] What the box answers, the picture and the list of AI apps — not covered yet.
- [x] Copy snippet — `TestCopyButtons`
- [x] All Super Intelligence services, Full ranking, All incidents, drift leaderboard, See Pro plans, cards and rows — `TestLinksLeadWhereTheySay`, `TestCheckoutWithBillingUnconfigured`
- [x] "What … means" on a status page, "How we measure" on the home page — `TestUXStatusLinksToItsMeaning`
- [x] A search with a typing slip; a search that finds nothing — `TestUXSearchForgivesAndExplains`

### weekly.html

- [x] The form; confirm and unsubscribe links from the mail — `TestNewsletter`

### fastest.html

- [x] "Report" on a card, with HTMX, across the live refresh, without JavaScript, by plain POST, from the keyboard, at 390x844 — `TestReportFromACard`

### tools.html

- [x] Category chips (`hx-get` into `#directory`) — `TestToolsDirectoryFilter`
- [x] Suggest-a-service form: empty, blank, bad link, valid — `TestSuggestAService`
- [x] Service cards — `TestToolsDirectoryFilter`
- [x] A service with no status source: on no list; the filter and `?q=` say so and link its page — `TestToolsDirectoryFilter`
- [x] `?q=` that matches nothing: the notice, its link to `#suggest`, the suggest form holding the words — `TestUXSearchForgivesAndExplains`

### isdown.html

- [x] "I’m having a problem" with HTMX, again by the same visitor, without JavaScript, by plain POST, by the API — `TestReportProblem` (fails until the limit of 3 reports for each visitor is decided)
- [x] Turn on alerts, full status, related chips, All Super Intelligence services — `TestLinksLeadWhereTheySay`
- [ ] Official status page link — external, not followed; shape checked.
- [x] The page of a named alias (`/is-chatgpt-down`) at 1280 and 390 px: the app's name in the heading and the answer, whose status it is, its own canonical; `/status/chatgpt` is the provider's page; the directory has one tile for the provider, with a one-line tooltip, and the home board has it when the provider is down or among its twelve — `TestNamedAliasPage`

### status.html, model.html

- [x] Range tabs — `TestSegmentedTabs`
- [x] Copy snippet — `TestCopyButtons`
- [x] Alert me, model rows, is-it-down link, related chips, comparison chips, reliability report, breadcrumbs — `TestLinksLeadWhereTheySay`
- [x] "What “<status>” means" (to `/methodology#statuses`) — `TestUXStatusLinksToItsMeaning`
- [x] Links in table rows (models, `/drift`, `/reports`) as 44px targets — `TestUXTableLinksAreTouchTargets`
- [ ] A report button on the status page — there is none; `TestReportProblem` asserts that and follows the link to the page that has it.
- [ ] Official status page button — external, not followed; shape checked.

### incidents.html, incident.html

- [x] Rows, RSS, Get an alert next time, breadcrumbs, service status — `TestLinksLeadWhereTheySay`
- [x] Share this incident (`data-copy`, `data-done`) — `TestCopyButtons`

### compare, fastest, drift, report, docs_api, about, privacy, pricing, embed, error

- [x] Their links — `TestLinksLeadWhereTheySay`, `TestEveryLinkOnEveryPageResolves`
- [x] `/docs/api` "your account" lands on `/app#keys` — `TestUXAPIDocsLandOnTheKeys`
- [x] `/privacy`, "Deleting your data" — `TestUXPrivacySaysWhatCanBeDeleted`
- [x] Pricing plan buttons, Enterprise — `TestCheckoutWithBillingUnconfigured`
- [x] Error page links — `TestNotFoundIsAStyledPage`

### outages.html, latency.html, uptime.html, alternatives.html (generated families)

- [x] One page of each family at 1280 and 390 px: heading, figures, canonical, JSON-LD, links, no sideways scroll, a full-page picture — `TestFamilyPages`
- [x] Every chart of the latency page with a mouse and with a finger — `TestFamilyPages`
- [x] Links between the families and from status, is-down and the monthly report; the status page's in-page nav — `TestFamilyPages`
- [x] Complete without JavaScript — `TestFamilyPagesWithoutJavaScript`
- [x] Alias URL answers 301 to the main slug; `/fastest/llm-api` to `/fastest-llm-api`; a page without data is the styled 404 — `TestFamilyPagesOnlyExistWithData`
- [ ] `/fastest/{category}` as a page — not covered: the seeded catalog has fewer than three measured gateways or inference platforms in the ranking, so no such page exists. Its 404 is asserted; the page is covered in `internal/web` (`TestFastestInACategory`).

### app_signin.html, app_signin_sent.html, app_message.html

- [x] Sign-in form: empty, not an address, valid, the link, the link twice, three links per address — `TestSignInAndOneTimeLink`
- [x] Send another link — `TestSignInAndOneTimeLink`
- [x] Back to the dashboard, Go to the status page — `TestFormsNeedTheirToken`, `TestNewsletter`
- [ ] Continue with Google — not covered: unconfigured, not rendered; the routes answer 404 (`TestMachineEndpoints`).

### app_dashboard.html

- [x] Add alert, Remove alert, duplicate, plan limit, drift option — `TestFreePlanDashboard`, `TestProPlanKeysAndRefusals`
- [x] Add channel (email), Remove channel, duplicate — `TestFreePlanDashboard`
- [x] Add channel (webhook, Slack) — refusal paths only — `TestProPlanKeysAndRefusals`
- [x] Create API key, shown once, used against the API, Revoke, dead afterwards — `TestProPlanKeysAndRefusals`
- [x] Add private probe — refusal paths only — `TestProPlanKeysAndRefusals`
- [ ] Remove private probe — not covered through the page: no probe is ever stored. Its POST is covered for the missing token (`TestFormsNeedTheirToken`).
- [x] Invite: plan gate on Free and Pro, the form on Team, duplicate, member view — `TestFreePlanDashboard`, `TestTeamPlanInvite`
- [x] Billing section and checkout links with billing unconfigured — `TestCheckoutWithBillingUnconfigured`
- [ ] Pay buttons, SLA report "Open" links, subscription details — not covered: they need a configured payment provider or a full period of data.
- [x] Sign out (dashboard and header) and the dead cookie — `TestSignOut`
- [x] Every POST form without its token, with a made-up one, with another session's — `TestFormsNeedTheirToken`

### admin.html

- [x] The page as admin, as someone else (404), signed out (sign-in) — `TestAdmin`
- [x] Reload config, and without its token — `TestAdmin`

### Mobile, 390x844

- [x] 18 public pages, the dashboard and the signed-in home page do not scroll sideways — `TestMobile`
- [x] Menu, charts by touch, a form submitted by touch — `TestMobile`
