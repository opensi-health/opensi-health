# Decisions and unverified facts

What was decided while building OpenSI Health, why, and what is still
unverified. Two longer lists live beside this file:

- [`docs/DECISIONS-catalog.md`](DECISIONS-catalog.md): every model ID,
  status-page URL and format, base URL and provider-terms note, each marked
  verified (and how) or unverified.
- [`docs/DECISIONS-accounts.md`](DECISIONS-accounts.md): accounts,
  billing, entitlements and alert delivery.

Checked on 2026-10-04 against the web framework **v1.62.0** (the version in `go.mod`),
read from the module source, not from documentation.

## Not verified with real provider keys

No inference call was made against any real provider: there were no keys.
What was verified instead:

| Path | How it was verified |
|---|---|
| Probers (OpenAI-compatible, Anthropic, Gemini, Bedrock) | Unit tests against `httptest` servers; SigV4 against two AWS test-suite vectors |
| Official status pages and http checks | Real fetches of all 28 official and 14 http monitors returned a parsed state |
| The whole live path with a real key | A local OpenAI-compatible mock behind `OPENROUTER_API_KEY`: 21 real probes in the first minute, measured data within 30 seconds, an incident opened, escalated, survived a restart and sent an alert |
| Stripe and Razorpay | Signature checks against `openssl` vectors and a locally signed webhook; request and event shapes are from memory, never a real delivery |

**Found with a real OpenRouter key (2026-10-04):** 10 of 20 models failed the
5-token probe and 7 services showed a false "partial outage". 8 models reason
before answering and returned no text (`finish_reason: length`); they needed
15 to 74 output tokens. Perplexity rejects `max_tokens` under 16 with a 400.
Fixed in two ways:

- Those models now carry `max_tokens: 256` (Perplexity `16`) in the catalog.
  Measured through OpenRouter; the same models on their direct APIs got the
  same value by analogy and are unverified. After the change 21 of 21 models
  passed.
- A new result class, `inconclusive`, covers a refused request (a 4xx that is
  not about the key) and a reply the provider says it stopped at our limit
  before any visible text. It is left out of success rates, like `401` and
  `429`, so a wrong model ID or a short limit shows as no data, not an outage.

**Fixed on 2026-12-13 (see "The daily budget", below):** the spend estimate
was far too low. After about 40
minutes OpenRouter reported $0.22 used; our estimate said $0.004. It counted
visible tokens at a default price, not reasoning tokens at the model's real
price, so the daily budget guard did not protect the budget. Part of the $0.22
was manual test calls and repeated restarts during development. The free
allowance then ran out and OpenRouter answered 402, which is read as a
refused key (`auth_error`, like 401 and 403; see below), not as an outage.
Models on the other 19 keys are still untested.

**Found with the same key after its credit ran out (2026-10-05, one day,
43,001 probe rows).** Three defects, all fixed:

- Every model call answered HTTP 402 (17,584 rows) and was stored as
  `inconclusive`. A 402 is a statement about our account, exactly like a 401:
  `probe.ClassifyStatus` now reads it as `auth_error`, and `probe.Reread`
  reads the rows already stored the same way from the HTTP status beside
  them, so nothing is rewritten.
- Each model was called 860 to 1,040 times that day, where the lean profile
  asks for 288 (cheap) or 96 (flagship). The gateway's website check timed
  out about every 25 minutes (49 times); each timeout started a 30-minute
  burst on the service, and a burst calls every model once a minute. The
  calls could only answer 402. A failed website check now starts no burst, a
  refused monitor is never burst, and it backs off to one call an hour
  (`sched.Backoff`): 24 calls a day for a dead key.
- The home page showed "OpenRouter, Operational, Uptime 24h 0.00%" and the
  same 0.00% for OpenAI under "Measured directly". The 402 answers were left
  out of the rate, as intended, so the only calls left to count were the 279
  that timed out or could not connect: 0 of 279. A monitor whose key is
  refused is now not a measurement at all (`engine.RefusedAfter`).

## Architecture

| Decision | Why |
|---|---|
| Service and monitor IDs are FNV-32a hashes of the catalog entry, not auto-increment | A `ROLE=probe` instance agrees with the main instance without sharing a database; IDs are stable across restarts and reloads |
| Incident IDs are minted by the engine (`start time × 100000 + service`) | The incident needs a URL before the batch writer has written the row |
| `internal/httpx` middleware carries request headers, cookies, the client IP, raw webhook bodies and response headers/status | The framework's `Request` exposes none of these and `response.File` cannot set a header. Handlers stay plain `func(*Context) (any, error)` |
| Times are written as UTC strings and scanned by wall clock | The framework opens MySQL with `loc=Local`; converting the driver's value shifted every timestamp by the machine's UTC offset (found in local testing, covered by `TestTimeScanKeepsTheStoredWallClock`) |
| History for pages lives in memory (minutes for 24 h, hours for 30 d, days for 90 d), loaded at boot | "The live path never reads MySQL": a page render touches no database |
| Hourly and daily rollups are written from that in-memory history, not by SQL | Percentiles are computed in Go, so MySQL holds exactly what the pages show |
| The p95 of an hour is the 95th percentile of its minutes' p95s, weighted by call count; a day likewise from its hours | A mean of p95s hides the slow tail. It is still an approximation of the true p95 and is labelled so in the methodology |
| Raw probe rows do not store the vendor's page state; on restart an official monitor is restored from `official_events` | Keeps `probes` at the spec'd columns |
| Extra tables: `spend_daily`, `billing_events`, `suggestions` | The cost guard must survive a restart; webhook idempotency needs a key; "Suggest a service" needed somewhere to go (since 2026-12-25 it writes to `issue_reports`) |
| Asset URLs carry a content hash (`/static/app.css?v=…`) | A new build was being served from the browser's cache of the old stylesheet |
| `/internal/ingest` takes a signed request once: verified signatures are remembered until they stop verifying (`replayGuard`, 4096 at most), and a result stamped more than 5 minutes ahead or 24 hours behind is dropped | A signed request was otherwise good for the whole signature window to anyone who saw it, and a future timestamp trims a monitor's history |
| What is still buffered is written when the process stops: the `last-flush` cron job waits for SIGTERM or SIGINT and then flushes, the minute in progress included (`lastFlush`) | The framework has no shutdown hook, but its shutdown joins the cron jobs already running before it closes MySQL. Without it every restart lost the current and the previous minute of probes and rollups |

## Status rules: where the spec needed a decision

| Decision | Why |
|---|---|
| A status changes only with at least **2 failed calls** in the window | At the lean profile a 5-minute window holds one or two calls; a single failed call read as "0% success" and opened an incident. In the first seed this produced 852 incidents in 90 days; with the rule, 88. The failed call still starts an adaptive burst, so a real problem shows its second failure within a minute |
| A "consecutive window" needs a result that was not counted before | Windows slide; without this one failed probe is counted three times and declares a major outage |
| `401`/`402`/`403`/`429` on our key are left out of success rates. `402 Payment Required` is in the same class as 401 and 403 (`auth_error`, `probe.ClassifyStatus`). An error body or stream frame that says the same thing is read the same way (`kit.Account`): a 400 whose body is about billing, credit or the key, an error frame with code 402 or 429 in a stream that opened with 200 | They say our key is bad, unpaid or throttled, not that the provider is down. Seen live: a gateway key without credit answered 402 on every model call for a day |
| A monitor whose answers were about our key 3 times in a row, with none about the provider in between, is not a measurement until the first answer that is (`engine.RefusedAfter`, `Engine.judge`). Its timeouts and connection errors are excused like those of our own outage (`Engine.Excused`, which the batch writer asks), it starts no burst, and its history represents neither its model nor its service (`refreshSlow`). The service is shown on the signals it still has: a gateway whose model list and website answer is "Operational" from those, with their uptime and no first-token time, and its card says "We can reach its API. We are not testing its models right now." (`Service.EndpointOnly`, `web.EndpointOnlyNote`); a provider reached only through that gateway falls back to its official page | Such a monitor can never record a success, so the only results left to count were the calls that got no answer: "0 of 279" was shown as 0.00% uptime for a gateway and every provider behind it. One 429 does not do this: the run must reach 3 |
| A monitor whose key is refused backs off: after 3 refusals in a row its interval doubles with each further one, up to one hour, and it is never burst. A timeout or connection error neither counts nor resets; the first other answer restores the normal interval at once (`sched.Backoff`, `BackoffAfter`, `BackoffMax`, `Scheduler.observe`, `Scheduler.effective`). The streak is kept in memory, so after a restart a dead key gets 3 calls at the normal interval again | A dead key was called at the full rate, and at one call a minute in a burst: 17,584 calls in a day that could only answer 402. Now 24 a day per monitor. `/admin` lists each refused key by the name of its environment variable (never the value) with the status, since when, how many monitors and the back-off in effect (`Scheduler.KeyProblems`) |
| A failed website (`http`) check starts no burst; a failed API liveness check, a failed model call, a vendor incident and a report spike still do (`Engine.Ingest`) | A burst speeds up the paid model calls, not the website check that failed (`sched.Interval` changes inference intervals only). Seen live: one website timeout about every 25 minutes kept twenty models at one call a minute all day |
| A gateway is judged per upstream provider: bad only if at least 2 providers and at least half are failing | One provider's outage made OpenRouter look partly down (313 of the 852 false incidents) |
| A provider with no direct data is measured through a gateway's models, labelled "measured through OpenRouter" | This is what makes a single `OPENROUTER_API_KEY` light up many providers |
| A monitor probed less often than the window is long keeps its last result for one interval + 2 minutes. The interval is the one in effect, after bursts, the cost guard and the refusal back-off (`Engine.every`, wired to `Scheduler.Effective`) | Otherwise a flagship model probed every 15 minutes shows "no data" for 10 of them. With the configured interval, a monitor that the cost guard had slowed to 30 minutes showed "no data" for 13 of every 30 |
| A monitor whose due minute was missed runs at the next dispatch, in its slot, when it is overdue and its interval has not changed since it last ran (`Scheduler.Plan`, `ranEvery`) | Scheduling was by minute phase alone: after a skipped tick or a machine that slept, a 15-minute monitor waited a whole interval more. An interval that has just changed is not a missed run; its new phase comes within one interval |
| Lead time uses the vendor's own start time when it is after ours and in the past, else the moment we first saw the page say so; a vendor that backdates, or whose page already showed the problem in our first bad window or before the incident opened (`acknowledged` in `internal/incident`), gets no lead attributed | Honest in both directions |
| A latency baseline needs 30 calls over 6 hours of history; without one a monitor is not judged on latency | On a new deployment the baseline came from two or three calls and one slower call read as "Degraded" (seen on Mistral and Cohere at 100% success) |
| A service known only through its official page has no uptime figure or sparkline | Those came from whether we could fetch the status page: one failed fetch showed Fireworks at 87.5% uptime |
| A website (`http`) check never sets the headline of a service that has an official status page (2026-10-07). Calls and endpoint checks still decide over the page; the page decides over the website check; the website check is the source only for a service with no `official:` entry (`engine.Fuse`, `websiteOnly`, `Service.Website`). The rule is the catalog's, not the moment's: while the page cannot be read the service has no headline, as a service known through its page alone. A website check that fails while the page reports no problem moves nothing and opens no incident: it is a line of its own on the status page and in the failed-checks table. Such a service has no uptime figure and no days of ours (`displayMonitors`), so its history card is "Status by day". In the web layer `measuredHow` is the one place that decides "is this a website check" | The owner's rule: "we are checking models, not the website", "loading a website does not guarantee uptime". A passing website check hid a partial outage that the provider's own page reported, and the report showed nine providers as "W". A failed fetch of a marketing site is as often a bot wall or our own path as an outage (Midjourney answers probes with 403), so it does not get the weight of an endpoint failure. Falling back to the website while the page is unreadable would let an answering website close an incident the page had opened: an incident neither worsens nor heals on "no data", and status pages are hardest to reach during an outage |
| A website (`http`) check is never the source of a status (2026-10-07, later the same day; this replaces "the website check is the source only for a service with no `official:` entry" in the row above, and `websiteOnly` and `Service.Website` named there are gone). Two signals decide a status: our calls and endpoint checks, and the official status page; user reports raise a flag. A website check is kept apart from both in `Engine.evalService`: it is not part of `Measured`, sets no `HasM`, is never picked by `displayMonitors` (no uptime figure, no days, no sparkline), does not make a gateway "troubled" (`gatewayBad`) and reaches no incident. Its result is `Service.WebsiteCheck`, set only for a service with no result of a call or an endpoint check, and shown as a note on that service's own two pages (`websiteNote`) with the failed-checks table. A service with a website check and nothing else (Midjourney today) has no status and is shown as "coming soon" (the owner's second decision, the same day): it is `Present`, so `/status/<slug>` and `/is-<slug>-down` answer 200 with the page `soon.html`, headed or answered "<Name> status is coming soon", which says that it publishes no status page we can read and that we do not call it (`noSource`, `noSourceWhy`), shows the website note, and links to `/contribute`. The page has no status dot, figure, history or incident list, and `/outages/<slug>` does not exist. Its form is the `service-alerts` partial with the button "Tell me when <Name> is watched": a row on the alerts waitlist with the service, taken also when alerts are live (`Waitlist.Coverage`), whose one mail waits until the service is watched. Its badge says "coming soon" in the no-data grey; the widget and the share image say "Coming soon"; a search for its name opens its page; the sitemap keeps its two pages. On `/tools` it is in the section `#coming-soon` under the tiles, outside `#live`, so it is not a provider tile (`listed`) and is in no count, board or report. The API gives it `no-data` from `none`, with no `measured` and no uptime. A provider that has an official page shows no status while that page cannot be read: there is no fallback. The monitors keep running and keep their data; no catalog entry and no row was removed. The tag W, its legends and every "Website answered" label are removed | The owner, in order: "loading a website does not guarantee uptime", "we are checking models not the website", a website check "is of no use", and of the report's W legend: "remove this then". A status that stands on a page loading is a claim about the product that the check cannot support. Known limit: an incident that a website check opened before this change stays in the incident history, and one that was open at the change stays open, since an incident neither worsens nor heals on "no data" |
| Timeouts and connection errors are set aside when calls to 4 or more unrelated services failed the same way while under 20% of calls got an answer. Each region is judged on its own calls (`Engine.blind`) | That pattern is our own uplink, and each region has its own: a `ROLE=probe` worker that is cut off must not be excused, or accused, by what got through from the main instance. One gateway carrying twenty models is one service, so a gateway outage never qualifies |
| A provider measured only through a gateway gets no verdict while that gateway is failing (its own checks, or at least 2 and half of the providers behind it) | Seen live: OpenRouter stopped answering for about 100 seconds and Anthropic was marked "partial outage" |
| After a restart, monitors with a result in the last 30 minutes are not "never run", and the `dispatch` cron does nothing until the `OnStart` hook has finished (`booted` in `cmd/opensi`) | Each restart probed all 20 models again at once. The framework starts the cron ticker when the job is added, before boot has read history |
| A monitor that has never run is due immediately | "Measured data within 60 seconds" of adding a key |
| At 80% of the budget a burst's 60-second interval doubles too | "Double inference intervals" is applied after the burst |

## Site

| Decision | Why |
|---|---|
| Public pages cannot carry a CSRF token (they are cached for 15 s and shared); state-changing public POSTs check `Sec-Fetch-Site`/`Origin` instead, except the two of the weekly email's links, which the link's token alone proves | Same protection, compatible with the cache. Signed-in forms carry a per-session token |
| The visitor IP is an in-memory rate-limit key and is never written anywhere by this program: not to MySQL (the audit log included) and not to the request log. That holds for requests this program answers itself; the framework answers `OPTIONS` (the technical request a browser may send before a call from another site, never when a page is opened) before any of this program's code, and its address is logged. The framework's request log takes the address from `X-Forwarded-For`, else from `RemoteAddr` (`getIPAddress` in the framework's `http/middleware/logger.go`, v1.62.0), after the handler has returned; `httpx.ForLog`, the outermost of this program's middleware, empties both on the request that logger holds (`hideAddress`) and passes inward a copy that still carries them, which `clientIP` reads for the limits. What the request log does hold for each request: method, URI (link secrets redacted, `redactURI`), status, duration, trace IDs and the `User-Agent`. The address stays in memory for as long as the longest limit window (`Limiter.Window`: 10 minutes for reports, up to an hour for suggestions and newsletter sign-ups), which is what `/privacy` states (`Web.facts`, `account.Kept`). Checked by `TestTheVisitorAddressIsKeptOutOfTheRequestLog` and, end to end, by the last assertions of `smoke/run.sh`. Not covered: a reverse proxy or load balancer in front has its own access log, and a header other than `X-Forwarded-For` is not something the framework logs | The spec: counts only, never IPs. `/privacy` said "never written to disk" while the framework logged the address of every request |
| `CLIENT_IP_HEADER` is empty by default | Trusting a forwarded header without a proxy lets any client choose its rate-limit key. Behind Cloudflare set it to `CF-Connecting-IP` |
| In a header that holds a list, the visitor's address is counted from the right, by `CLIENT_IP_HOPS` (1 when it is not set). When that place does not fit, one log line says so once, with no address in it; a list that is too short gives its last address | Proxies add at the right, usually one address each. What a visitor writes into the header before the first proxy stays left of that. A server that can also be reached past its proxies must not set the header |
| `/admin/config` lists the ways to read the operator's own address from their own request, and loads no analytics | The right number is read off, not guessed. The address is on that one answer only: not stored, not logged |
| A visitor's problem report for a service is counted once in ten minutes (`reportLimit` in `internal/web`) | The count is a signal of how many people have a problem, not of how often one person clicks |
| One form takes every kind of written report (`/report-an-issue`, `internal/web/issues.go`): one box and one button. Nobody is asked to pick a subject: the page the report is about gives it, and the operators can filter by it. That page is taken from the `Referer` of our own pages, without its query, and shown as a tick that can be taken off. "A service is down for me" stays the one-click counter. "Suggest a service" on `/tools` writes to the same list. The thanks are the answer to the form, not an address | A wrong status or a fault of the site could be told only through a GitHub issue or by email. A question before the box is one more thing to think about. A query can hold a sign-in link's secret. An address that says thanks can be opened by somebody who sent nothing |
| A written report has no column for an address, a browser or an account, only a note that the email given is the one signed in with. `/admin` shows how many are open. Text that looks like a key, a sign-in secret or a card number is taken out before anything is stored. The form and the list load no visit statistics: their pages hold what people wrote | The spec: counts only, never IPs. An operator must be able to tell a request about an account that comes from its owner. The mail allowance is for alerts and sign-in links |
| "Talk to us" (`/contact`) is the same form and the same list, with one choice of four and an address to answer at. A question is picked when the page opens, or what the link to it names. Its messages, and reports about billing, an account or security, are mailed to `CONTACT_EMAIL` by the minute job (`internal/account/letters.go`), with the sender as `Reply-To`; other reports are not. At most 10 such emails go out in a UTC day. A signed-in sender's message can be any of the 10, an anonymous report about billing or security one of the first 9, and any other anonymous message one of the first 7; they are read and sent in that order, and the 7th, 9th and 10th say who is still emailed that day. An email that failed is kept in memory and tried again unchanged under the same key, without being counted twice in a day; a restart forgets it, and its messages are written anew. Where more messages wait than there are emails left, one email stands for all of them and gives their number. One read holds at most 500 messages: more than that take one email for each 500, in the same run while the day has emails left, else later | One list to read. A message that waits for a person must reach one, and an operator answers from a mailbox. A wrong status reported by many during an outage would use up the mail |
| At most 10 of those emails go out in a UTC day, inside the site's 70 and never out of the 15 kept for paying teams' alerts. When more messages wait than the day has emails left, one email stands for all of them. One that fails is tried for about ten hours; after that, or when the server stops in the middle of sending, the message is on the list alone | The mail service's free tier sends 100 a day in all. A flood of messages must not stop alerts or sign-in links, and what is left over costs the next day one email |
| Only `GET /api/v1/status` answers `Access-Control-Allow-Origin: *`. `securityHeaders` removes the header the framework's CORS middleware puts on every other response | A page or a keyed endpoint is not for a script on another site |
| For requests this program answers itself, the request log never shows the value of a `token`, `code` or `state` query parameter (`redactURI` in `internal/httpx`) | A sign-in, confirm, unsubscribe or OAuth link carries its secret in the query, and the framework logs the request URI. A link in a log signs in whoever reads the log |
| Outside `MODE=dev` the log never carries a mail body or a full address (`LogMailer`, `MaskEmail`) | The body of a sign-in mail is a credential and the address is personal data |
| Every response carries `Content-Security-Policy` (`Web.CSP`): `base-uri 'self'`, `object-src 'none'`, `form-action 'self'`, `frame-ancestors 'none'` (`*` under `/embed/`), and `script-src 'self'`. With `POSTHOG_KEY` set it adds the one origin PostHog's library is loaded from to `script-src`, and `connect-src 'self'` plus the one origin events are sent to. No page has an inline script: the copy button is `static/site.js`, and the analytics bootstrap is `static/pulse.js`, which reads the project key, the two hosts and the signed-in visitor's `user_<id>` from `data-posthog-*` attributes of its own tag in `layout.html`. `Strict-Transport-Security` is sent only when `BASE_URL` is https | Nothing may frame a page but the embed widget; a script that reaches a page any other way does not run, with analytics on or off. A script whose text names the visitor differs per visitor, so no hash can allow it; an attribute is data, and the script that reads it is one fixed file. Styles and images are not restricted (the pages use `style` attributes), and connections only where there is another origin to name. A plain-http instance has no https to pin a browser to |
| The two PostHog addresses pass through `analytics.Endpoint` before a page or the policy carries them (`Web.browserAnalytics`). A `POSTHOG_HOST` that is not a plain http(s) address switches the browser side off, tag and policy together, and is logged at start | The value is written into a response header and an HTML attribute; a `;` or a quote in it must not become a directive. A page must never ask for what its own policy refuses |
| Fonts are self-hosted from `web/static/fonts` (taken from the design bundle) | No third-party request; the site renders offline |
| The share image uses the site's own fonts, one weight each as TrueType in `internal/web/sharefonts` (2026-12-29; before, the Go fonts) | The design fonts are WOFF2, which Go cannot rasterise. The picture is most people's first look at the site, so it has to look like it |
| Charts are static inline SVG; `static/charts.js` adds hover (crosshair, values) as progressive enhancement | Every page stays complete with JavaScript off |
| Tooltips on bars are CSS, not the `title` attribute | The native tooltip waits a second or more |
| Mobile navigation is a `<details>` menu | Works without JavaScript; the design canvas hides the nav under 760 px and shows no replacement |
| The home page shows the three self-serve plans; Enterprise is a strip on `/pricing` | The canvas has three cards |
| Each service page lists its failed checks of the last 24 hours: when, what was called, what happened. Kept in memory (200 per service), reloaded from `probes` at boot | An error rate alone does not say what failed. Failures on our side (401, 402, 403, 429, inconclusive, our own outage, a call that got no answer on a key that is being refused) and status-page fetches are not listed |
| The home grid has one section per gateway (a switcher appears with two or more), a separate one for providers called directly, and a third, "Reported by the provider", for a provider that has no measurement of ours and is on the grid only because its official page reports trouble (`measuredApart` in `internal/web`, `Reported` in `home.html`) | A time that includes a gateway is not comparable with one that does not. A provider known through its page alone was listed under "Measured directly" |
| A database with seeded history labels every service "Sample data" | Live probes may be real while the charts behind them are generated |
| Services and models with no data are not shown on any page, list or sitemap; they appear with their first result. The data API still lists them as `no-data` | A grid of "Not monitored" rows reads as broken. `Snapshot.Public()` is the one place this is decided |
| The same rule inside a page: a figure, chart, chart range, signal card, table column or section with nothing to show is left out, never drawn as a dash or an empty box | Found by walking the site on a fresh deployment: placeholders read as broken |
| Charts and sparklines scale to the history there is (minute points in the first hours); the uptime strip shows the days since the first one with data, from the first day; the long-run uptime figure starts at two days and is labelled with its real span | They assumed an hour or a day of history and stayed blank on a new deployment |
| "Report a problem" is a primary action on the home page, in three places: the filled button of the hero card (a link to `#report`; "Check status" becomes the outline button), a panel of its own above the provider grid with one button per service on the grid (`reportAsks`: the first 12, the rest behind "More services"), and a "Report" control on every provider card (`provider-card` with `Report`, a sibling of the card's link, never inside it). Each is a plain form to `POST /report/{slug}` (template `report-form`) and shows "N reports in the last hour" when N > 0 (`ReportsNote`). The wrapper of each form has `hx-preserve`, and the form sets `hx-target="this"` and `hx-select="unset"`. The panel (`#report`, class `report-panel`) is closed until the hero button names it and has a "Close" link to `#status`: CSS `:target`, no script. In it a count shares a box with its own button (`report-ask-counted`). None of it renders when the crowd flag is off | A report action that is visible where people land is what makes visitors contribute to the crowd signal; it was one page deep, on `/is-{slug}-down` only. The page is cached and shared, so the forms carry no token and no per-visitor state: the same-origin check and the per-visitor limit are unchanged. The controls sit inside `#live`, which is replaced every 30 seconds and whose target and select are inherited: without the three HTMX attributes the answer wiped the whole block, and the thanks pill turned back into a button at the next refresh. The panel was first a section that was always open: with the cards that made about 35 report controls, and it moved "Providers right now", the page's main content, from 816 px to 1345 px on a 1280 px screen and from 1273 px to 2313 px on a phone, where a count also read as the next button's (`the usability review`). Closed, the page still asks in two places: the hero and every card |
| Sign-in, alerts, newsletter and pricing entry points are always shown. Each asks `account.Capabilities.Live(feature)` (through `Page.Can`): live, it is what it was; otherwise it says "coming soon" and leads to a waitlist form (`POST /waitlist`), never to a form that mails nothing. `MODE=dev` forces every entry point live for local work. **Changed 2026-10-06:** until then these entry points were hidden unless a sign-in could complete (`RESEND_API_KEY` or `GOOGLE_CLIENT_ID`); the plan is section 12 of `docs/DECISIONS-accounts.md`. Drift is still linked only once a model has a score | A hidden link tells nobody that the feature is coming and collects no interest; a sign-in that mails nothing looks broken. The capability set is derived in one place, so connecting a transport turns the entry points live with no template change |
| The wording rule (replaces the two-term rule, 2026-10-06). Everything a visitor, a screen reader, a feed reader or a mail reader can read names the subject "Super Intelligence" in full or as "SI" for short, and never says "AI" or "artificial intelligence": page text, headings, navigation, buttons, labels, `alt`/`aria-label`/`title` attributes, the `<title>`, `og:title`/`twitter:title`, JSON-LD `name`/`headline` and FAQ text, the badge (`BadgeName`), the share image (`Share`, whose headline says "SI" as the home page's does), the feed (`Web.rss`), the embed widget, the dashboard and operator pages, the OpenAPI document (`API.Spec`), every email, alert, social post, incident text, plan card, refusal and activity line. The searcher's words live only where a search engine reads them: `<meta name="description">`, `og:description`, `twitter:description` and the JSON-LD `description`/`keywords`/`alternateName`. Each description says "AI" once and "Super Intelligence" once ("Super Intelligence (AI)"), may say "SI", and the home, `/about` and WebSite entries also say "artificial intelligence". A page whose lead used to be its description now has both (`incidentsLead`/`incidentsDesc`, the four-part table in `Web.static_`). A third party's name stays as its owner spells it (OpenAI, Vercel AI Gateway, Mistral AI, every catalog `name`). A page title says "Super Intelligence" once and names OpenSI; `titled` (in `internal/web`) takes the same query from longest to shortest and ends it with the longest of `tails` that keeps it within `TitleGuide` (60) | The owner's rule: "on the website AI should not exist, AI is only for SEO, use Super-Intelligence in full". People still search for "AI", so the fields a search engine reads answer in their word and the page speaks in ours. `internal/wording` states the rule once (`Slips`, `Misspelt`); `TestNoPageShowsAIOrSI`, `TestTitlesSayTheTermAndDescriptionsCarryTheSearchTerm`, `TestTheHomeHeroSaysTheTermInFull`, `TestFeedBadgeAndWidgetSayTheTermInFull`, `TestShareImagesFitAndSayTheRightWords`, the `wording` tests of `internal/account`, `internal/notify`, `internal/incident` and `internal/api`, and the browser sweep `TestNoPageShowsAIOrSIInTheBrowser` hold it |
| The term is spelt "Super Intelligence": two words, both capitalised, in every position, never one word, hyphenated or in lower case; the brand expands to "Open Super Intelligence". Where a headline must not break between the two words they are tied with a non-breaking space | The owner asked for the form the United States government uses. The source is Executive Order 14434, "Inaugurating the Era of Super Intelligence", of 29 September 2026 (https://www.whitehouse.gov/presidential-actions/2026/09/inaugurating-the-era-of-super-intelligence/), read on 6 October 2026: it writes the term as two words, both capitalised, in its title and in running text, and directs the executive branch to use "Super Intelligence" and "SI" in place of "Artificial Intelligence" and "AI". `wording.Term` is the one spelling and `wording.Misspelt` refuses the others |
| Five page families are generated from what is already in memory, one search each: `/outages/{slug}`, `/latency/{slug}`, `/fastest/{category}`, `/uptime/{slug}/{YYYY-MM}`, `/alternatives/{slug}`. `seoFamilies` holds them: a row is the route, the handler and the sitemap lister, and every link to a family is built through `famOn` (`Web.familyLinks`), so deleting a row removes the family whole | People search for an outage history, a latency figure, a month's uptime or an alternative, not for "status page". Each page shows figures no other page has; none reads the database |
| A family page exists only where it has something true to say, and is the styled 404 otherwise: an outage history needs an incident or 7 days of history (`outageMinDays`), a month 7 days with data (`uptimeMinDays`), a ranking 3 services (`fastestMin`), alternatives 2 measured peers (`alternativesMin`), a latency page one model with a first-token figure. The same functions decide the page, the sitemap entry and the link (`outagesOf`, `Web.latencyRows`, `fastIn`, `Web.monthRow`, `alternativesOf`) | "No outage in 2 days" is not a history, and a monthly mean over three days is one bad day away from another answer. A link, a sitemap entry and a page that disagree produce 404s in the index |
| Latency, performance and speed are one page, `/latency/{slug}`; a model's speed is a section of its own page (`Web.latencyRow`), not a second URL. Total response time is read from the hourly rollups in `Engine.History()` (`Bucket.T50`, `T95`), which the snapshot does not carry. No tokens per second: the probe asks for five tokens | Three URLs would hold the same table. The rollups already had the total time; no page showed it |
| A month's page shows the service's row of the site report (`Reports.Get`), so the two can never disagree; the day bars are drawn while the month is inside the 90 days in memory | One definition of monthly uptime |
| An alias of a family URL answers 301 to the main slug (`Web.moved`), as `/fastest/llm-api` does to `/fastest-llm-api`; neither is in the sitemap. The older `/status/{alias}` and `/is-{alias}-down` still render with a canonical link | An alias is another address, not a second page. The framework's `response.Redirect` is a 302 on GET at v1.62.0 (`handleRedirect`), so the status is set through `Exchange.SetStatus` |
| One service per provider (2026-10-07). An app is not a service: ChatGPT, Claude, Gemini and Perplexity are named aliases of their provider (`also:` in `catalog/llm.yaml`, `catalog.Named`), a slug and a name. `Catalog.Resolve` and `Snapshot.Service` answer for them like for any alias. `/is-{named}-down` is its own indexed page under the alias's name (`Web.isDown`, `namedFrom`), in the sitemap, and shows the provider's one status; `/status/{named}` is the provider's page with a canonical link, and a family URL moves to the main slug. A tile, a report row and an incident row carry `Service.FullName` ("OpenAI · ChatGPT"); the tooltip is one line for the one check. The catalog field `family` and the folding it needed (`foldIncidents`, the report's row merge, the two-status tooltip) are gone. Rows of the four removed services stay in the database: `SyncCatalog` disables them, `Store.Incidents` skips an incident whose service left the catalog, and history is read by the monitor IDs the catalog has | `openai` and `chatgpt` read the same address: one check done twice, shown as one tile by folding, and still two statuses in the tooltip. People search for the app's name, so the name keeps a page; the status behind it is one |
| The home board has two parts (2026-10-07; before, a tile for every service with a status). "What is down right now" holds only the providers with a problem, the worst first, or one sentence when nothing is down; under it one line names the providers whose incident ended in the last 24 hours. The second part holds at most 12 tiles (`watchedMax`) of the rest, ordered by `interestScore` in `internal/web/board.go`: 1 × page opens and 2 × searches of the last 7 days, 5 × problem reports of the last 24 hours, 3 × incidents of the last 30 days; ties keep the catalog's order. Its heading is "Most watched" only when an open or a search was counted. `/tools` still has every service | The owner asked why the home page had 24 to 30 green tiles when nothing was down, and for an order that follows the data |
| Opens of `/status/{slug}` and `/is-{slug}-down` and searches that find one service are counted per service per UTC day in memory (`engine.Interest`), written by the minute's flush and the flush on shutdown as additions (`Store.SaveInterest`, table `service_interest`), read back for the week at boot and pruned by the retention job after `RETENTION_DAYS`. `countable` leaves out everything but a GET, a request with no User-Agent or a crawler's, and HTMX requests. A process that is killed loses at most the counts since the last flush, a minute of them | Counting must not put a database write on a page request, and a restart must not reset the order. A row is a day, a service and two numbers: no IP address, cookie or User-Agent is stored, and there is no per-visitor limit, so one person who reloads a page moves its count |
| A provider with `HideComparisons` has no alternatives page, is on nobody else's, is in no ranking, and its latency page has no category median (`measured`, `categoryMedian`, `fastIn`) | The same rule as `/compare` and `/fastest-llm-api`: its own figures are shown, never beside another's |
| The status page names its sections with the words people search for and gives them ids: `#uptime`, `#latency` (the chart keeps `#ttft`, which the range tabs swap), `#models`, `#outages`, with a nav of in-page links above them | A searcher who lands on "openai uptime" finds the word on the page, and a result can link to the section |
| Every status page of a service with a status has the history card (2026-10-07). What we measure shows our days ("Uptime"; the label "Website answered" for a website check was removed the same day, when a website check stopped being a source of anything). A provider known through its official status page shows "Status by day" (`historyOf`, `statusDays` in `internal/web/history.go`): one bar per day since we started watching (`sinceFor`, at most 90), as bad as the worst incident that touched the day, with no percentage. The bars are built in the web layer; nothing is written to `engine.Service.Days` | A page without the card read as a broken page. A status can be drawn from the provider's incidents; an uptime figure cannot be made up from them |
| `/outages/{slug}` of a provider known through its official page counts the days we watched, not days of data: it exists after `outageMinDays` watched days with no incident, and its span is the days watched instead of a fixed 90 | The same rule as for a measured provider, said of what we hold |
| The monthly report lists every service with a status (`watched` in `internal/web/tiles.go`, the list the home board counts), not only those with an incident or a figure of ours (2026-10-07). Order: trouble first, then what we measure, then the rest in catalog order. A month the snapshot holds no day of data and no incident for has no report; a stored month is shown as stored. An uptime-by-month page still needs `uptimeMinDays` days of our own data | The report showed 4 rows while the board counted 27, with nothing saying why. A quiet month is a row that says 0 and None |

## Local development

| Decision | Why |
|---|---|
| `MODE=dev` is the one switch for local work: it forces every entry point live (`Capabilities.Live`), turns simulation on, and writes each mail, sign-in link included, to the server log. Nothing is sent on a schedule in dev mode: no waitlist notice and no weekly email (the log is not a mailbox). The server warns at start | One setting to remember, and one that must never be set on a public instance |
| `SIMULATE=true` generates results for monitors that cannot run (no key), and for official/http checks; a monitor with a real key still makes real calls | "Every page must look complete locally with no keys and no network", without faking what can be measured |
| `opensi seed` replays the simulator through the real engine and incident state machine | Seeded incidents agree with the seeded charts, and the seed exercises production code |
| The seed generates 90 days by default (`-days=30` for the spec's 30) | The 90-day strip would otherwise be two-thirds grey |
| Raw probe rows are seeded for 2 days, rollups for the full range | 90 days of raw rows is millions of rows the pages never read |
| `SIMULATE_INCIDENT=<slug>` forces an episode 2 minutes after boot | Makes an open incident reproducible for a demo |
| `SIMULATE_CAUSE=<service>:<upstream>` does the same and has the service's simulated status page name the upstream as the cause | Makes a named cause reproducible: the pages, `/admin` and Hide can be tried with no real outage |
| `SIMULATE_DEAD_KEY_OF=<slug>` makes the simulator refuse every model call of one service with HTTP 402, from six hours before the process started; its model list still answers (`Sim.DeadKey`, `sim.DeadKeySpan`). `opensi seed` and the server both read it | Stages a key without credit with no real call. The smoke server sets it for one service (`smoke/deadkey_test.go`). The name does not end in `_KEY` on purpose: the smoke runner refuses to start a server with a value in any `*_KEY` setting |

## Analytics

PostHog is off unless `POSTHOG_KEY` is set. When on: page views and a
handful of action events. Problem reports and suggestions are sent without
any identity; signed-in events use `user_<id>`, never the email address.
Region was verified by sending the project token to both ingestion hosts
(US accepted it, EU answered 401). Subscription activation is not tracked
server-side yet (the webhook handler has no visitor identity).

In the browser, `layout.html` loads `static/pulse.js` only when the key
is set. It loads PostHog's library from `<assets>/static/array.js`, where
`<assets>` is `Tracker.AssetHost` (`us.i.posthog.com` becomes
`us-assets.i.posthog.com`; any other host serves both), and the policy
(`Web.CSP`) allows scripts from that origin and connections to the ingestion
origin, nothing wider.

What PostHog's library needs from a Content-Security-Policy is **unverified
against vendor docs**: this repository cites none, and none were fetched. The
tighter policy was chosen. Proved here, with a stand-in for PostHog on
127.0.0.1 in real Chrome (`bash smoke/run.sh --analytics`,
`TestAnalyticsOn`): the tag, the bootstrap, both origins, the page view, the
copy click, `user_<id>` and no email address in any request. Not proved, and
to re-check on the public instance whenever PostHog's library or the
project's features change (the list is also at `Web.CSP`):

- the real `array.js` runs without `eval` and loads its further scripts from the assets origin only;
- it connects to the ingestion origin only. If it also fetches from the assets origin, that origin has to be added to `connect-src`;
- session replay, if switched on in the PostHog project, may start a worker from a `blob:` URL, which `script-src` refuses (there is no `worker-src`).

## Known gaps

- An unknown URL gets the HTML error page only for a GET, through a catch-all route registered last. Other methods, anything under `/api` and under `/.well-known`, and paths that start with a dot still answer the framework's JSON 404.
- `/internal/ingest` and API metering assume one main instance.
- With `POSTHOG_KEY` set, the policy's two PostHog origins are what the library is expected to need, not what its vendor documents (see "Analytics"). A feature of PostHog that needs more is blocked by the browser and shows as a Content-Security-Policy error in the console; page views and the events of `static/pulse.js` do not depend on it.
- The flush on shutdown (`lastFlush` in `cmd/opensi`) starts waiting at the first cron tick, so a process stopped within its first minute still loses what it buffered. GoFr v1.67.0 cancels cron contexts before it waits for running jobs and closes MySQL. The final database writes keep the job's trace and have their own 20-second timeout within the default 30-second shutdown grace period. The alerts under way are waited for beside them, for as long at most.
- Drift evaluation supports the OpenAI-compatible, Anthropic and Gemini kinds; Bedrock models are not evaluated.
- No `component:` field on `official:` yet; a shared status page is narrowed with a `#component=` URL fragment.
- Rollup rows written before 2026-10-05 for a monitor whose key was refused hold only the calls that got no answer ("0 of N"). They are hidden while the key is still refused. Once it works again they count until they age out (minutes after 1 day, hours after 30, days after 90), unless the rows are deleted by hand.
- A timeout or connection error from our own host is excused only when 4 or more services fail together (`Engine.blind`) or the monitor's key is refused. A single timeout of one check still counts against that service; on a host with a poor uplink that is most of the "errors" shown.
- An adaptive burst still calls every model of the service once a minute for `calm_after` after each trigger. With a working key and a check that fails every 25 minutes that is 1,440 calls a day per model against 288; only the cost guard bounds it.
- A stream exception from Bedrock other than throttling (`validationException`, an access or quota exception) is still read as a bad response (`exceptionClass`), which counts against the provider.

## A provider with no source is always shown as coming soon (2026-10-08)

A service that waits for its first result is still hidden. A service that
nothing can give a status (we read no status page of its own and we do not
call it) is not hidden: it has a page that says "coming soon" and is in the
"Coming soon" group of the directory (the group left the directory on
2026-12-24: see "The end of the Tools page"). Until this change that was true only
while a website check of the service had a fresh result, so the service left
the pages when the check was late, and a service with no website check had no
page at all. Whether a service has a source comes from the catalog and the
keys (`engine.Service.Sourceless`), never from a result.

## A page with no status is not offered to search engines (2026-12-12)

It changes one part of the
2026-10-08 decision above. The page of a provider that is coming soon still
exists, answers and can be found by searching the directory. It now says `noindex` and is in
neither the sitemap nor `/llms.txt`, because it cannot answer "is it down?".
It returns to both by itself with the first status. To undo: drop `noSource`
from the two loops of `SitemapPaths` and from `llms.go`, and `NoIndex` from
`Web.soon`.

In the same change: the sitemap gives `lastmod` only to an incident that is
over (`lastChanges`; since replaced: every page now has one, dated by what
changed it or by the build time, I38), and the home questions, `/about`, the footer, the share
image and `/llms.txt` no longer say we make calls when `calledCount` is 0.

## The daily budget (2026-12-13)

Spend has to stay at zero until there is revenue, and a key that works must
not run up a bill. Decided:

| Decision | Why |
|---|---|
| Usage is read from the provider's reply, and the stream is read to its end for it | It is the last thing a provider sends. OpenAI and the APIs compatible with it send it only when `stream_options.include_usage` is set |
| A call that gave no count (a timeout, a broken stream) is charged 64 tokens in and its whole output limit | It may have been generated and billed. Too high stops calls; too low costs money |
| A refused request (any status but 2xx) is charged nothing | Providers do not bill it. Charging it let an account without credit use up the budget |
| A call reserves the most it can cost before it starts | The plan reads the budget once a minute, and the calls of one minute could pass it together |
| A model without a price is charged $50 in and $250 out per 1M tokens | A missing price must stop calls, not hide their cost |
| `daily_budget_usd: 0.00004` | The most one Haiku 5.5 probe can cost is $0.0000089 (64 in at $0.10, 5 out at $0.50 per 1M). One daily check and the three retries of `sched.RetryAfter` come to $0.0000356. Since 2026-12-26: see below |

Prices were read from Anthropic's pricing page on 2026-12-12. They are copied,
not fetched: a price that goes up has to be changed in `cost.yaml`. The limit
that does not depend on this code is a spend limit in the provider's console.

Unverified: that each OpenAI-compatible provider in the catalog accepts
`stream_options`. One that refuses it answers 4xx, which is `inconclusive` and
not an outage.

### A small call every 5 minutes (2026-12-26)

| Decision | Why |
|---|---|
| Claude Haiku 5.5 is called every 5 minutes (`every: 5m`) | A call a day says nothing of an outage in between. 288 calls cost at most $0.00257 a day at the price read on 2026-12-26 (unchanged), 8 cents in a month of 31 days |
| `daily_budget_usd: 0.0048` | Each running instance has its own budget: a month of 31 days of one instance can't pass 15 cents, whatever happens |
| `max_call_usd: 0.00001`, the most one call may cost | A budget that holds 288 calls to the cheapest model also holds a few to the dearest, or a weekly evaluation. The limit keeps every other call from starting |
| A closer look (a call a minute after a miss) starts only while what is left also covers the regular calls until midnight, below the 80% at which the guard slows them down | An outage of some hours would use up the budget, and the calls would stop when they are needed most |
| One slow call is no slowdown: it takes two, as for failures. A lone bad or slow call is judged with the regular call before it | A window of 5 minutes holds one call at this pace. One slow answer would show "Degraded" several times a day, and an outage without closer looks would never show |
| Where the page shows no problem and our calls, or our check of the API server, still find one, the page's incident closes after 10 minutes whether or not the page can be read again, or at once when two readings of it showed no problem and we find a worse level. The same holds for a page with only the API server check beside it (OpenAI, xAI) | The page's incident would otherwise stay "just ending" and nobody would be told what we find |
| The incident we open after it is dated from the first reading at which only our checks found the problem, and claims no lead over the page | No time of the trouble is left out, and the page had it first |
| Not stored, and so lost at a restart: a list read with a problem once, which opened nothing, and that our calls recovered before the incident of ours that follows the page's one opened. After a restart a lead over the page may be claimed for the first; what is taken over for the second is kept 5 minutes | Both need a restart inside a minute or two |
| Each restart more than 10 minutes into the wait of a recovering incident counts the 10 minutes again, so after two restarts close together one can stay "just ending" for over 12 minutes of failing calls | How long nothing was read is not stored, and closing on a gap would give an end nobody saw |
| A status page that keeps swapping which incidents it lists can leave up to 9 minutes of failing calls in no incident | A new listing opens on its second reading, and ours is never dated before it |
| With one of several models called, the service's figures stay "API endpoint answered", the pages name the model, and its failure alone shows Partial outage at most | One small model answering is not Claude working, and one failing is not Claude down |

## Honest copy after the v0.1.0 walkthrough (2026-12-13)

A walkthrough of the live site found Anthropic at "Uptime · 68 days 100.00%,
measured by us" through an official outage. Decided by the CEO:

| Decision | Why |
|---|---|
| A figure of checks that the API server answers is "API endpoint answered", never "Uptime", and never the page's headline number | It does not run a model, so it cannot see an outage of the models (I17) |
| No "Measured by us" or M tag for a provider whose only check of ours is that its API server answers, until model probes run | The same: one helper, `measuredByUs`, decides it on every page (I17) |
| What the site does is one sentence, counted from the catalog, the keys and the profile; the model schedule is "Planned" while no model is called | The copy claimed model calls that did not run (I18) |
| /pricing shows no price for Pro and Team until they can be bought; email alerts and the weekly digest say "coming soon"; no card says "No ads" | A price for features that do not exist is a promise the site cannot keep |
| A coming-soon page is noindex and never in the sitemap, under any of its addresses | Pinned as I19; the behaviour is from 2026-12-13 above |

## Which generated pages a search engine is offered (2026-12-23)

Only a page that holds a fact of its own. A page that differs from its
neighbours by a name still answers and keeps its links, but says noindex, or
names the page it repeats as its canonical, and is not in the sitemap.
`internal/web/index_rules.go` decides it for the pages and the sitemap.

| Page | Offered when |
|---|---|
| `/outages/{slug}` | the history holds an incident |
| `/errors/{slug}` | the page quotes the provider’s own error names (`ownErrors`) |
| `/is-{slug}-down` | the name is a product of its own (`also:` in the catalog). For any other the canonical is `/status/{slug}`, which answers the same question |
| `/status/{slug}` | the service was in the catalog of v0.1.9, or its page holds an incident, a check of ours or a quoted source for what it runs on |
| `/affected-by/{slug}` | three links, and a company’s notice naming it as the cause: a past one the page quotes when nothing is going on, or one in an incident we recorded (I94). It does not turn on the live state |
| `/uptime/{slug}/{month}` | the month has an uptime figure |

## Apps that people add (2026-12-25)

Anyone can add an app, without an account. It gets a page at `/site/{host}` and
a badge. Decided:

| Decision | Why |
|---|---|
| Who can see it is the one question of the form | Public and private are two different things to two different people; everything else can wait |
| Public pages are for Super Intelligence apps and what they run on. That is decided by whole words in the page's title, description and first heading, never by a model | It can be explained to the visitor, costs nothing and answers the same way twice |
| Where those words don't say so, an owner who shows that the site is theirs and names a service it runs on gets the page at once. Anyone else can have all of its home page read; where that doesn’t settle it, a person looks | Many small apps have a title that says what they do, not what they are made with |
| The words, the ordinary names and the domains of the catalog's services are data (`catalog/fits.yaml`) | They grow from what people add, without a change of code |
| The page never says "Operational", "up" or "uptime" of our own check, and says that OpenSI Health runs it | We open one page from one server. That shows that a website responds, not that the app works |
| The name of a page comes from its owner or a reviewer of ours, and what the app runs on from its owner only | What a stranger says of somebody's app could be false, and the page would repeat it |
| A name on a page can't be close to the name of a service of the catalog. The address always stands with it | A page of ours must not lend trust to a copy |
| An address close to a name people know can get its page once its owner has shown that it is theirs. It waits 7 days for that, and some then wait for a person | As above |
| A new name on a page that a person has looked at puts it back on the review list, with no link and no listing | The person said yes to the old name |
| Whoever added a page can take it down from the same browser for 30 days (the browser whose request put it in the queue, not one that sent the same address after it), until its owner or a person of ours has confirmed it | It was theirs to make; nobody should need a DNS record to undo a click |
| An owner shows that a site is theirs with a tag in the head of the home page, a file or a DNS record (`internal/proof`). Only the head counts | A tag is the easiest for apps made with a builder. What visitors write on a site stands in the body |
| A status page of the website's own domain is read in place of our check. One that an owner names elsewhere is read unless its own owner said no, the safety filter lists it, its name looks like a known one, or 100 are read already | The owner's word about the product is worth more than our look at the front page |
| Only a `robots.txt` rule that names `opensi-health` is a no; a general `*` rule is not | We open one page as a visitor would, follow nothing and keep nothing |
| Nothing links to the website, and search engines may not list its page, before a person has looked at it | The page stands alone until somebody has seen it |
| No alerts on public pages: "Tell me" leads to the private watch, with the address filled in | One kind of alert to understand, to limit and to stop |
| 100 new pages a day, 75 of them for anyone, the next 15 for people who are signed in and the last 10 for owners who have shown that a site is theirs | Owners always have room |
| An IPv6 /48 has three times the limits of one visitor, who is a /64, and a visitor has 3 submissions in the queue at a time | Limits count networks, not single addresses |
| As much as possible settles by itself, and the operators get one email a day at most for the rest | A list that somebody has to look at every day is not looked at. What is left is what a rule can't tell |
| A report has us look again and never takes a page down. One that says the page is off topic closes where its website says otherwise; the others wait for a person. The list is bounded by having one entry a page, and by keeping the latest 300 of pages that are gone; a report never keeps a new name off the list | A report nobody has read is not settled. When a list is full, what is dropped must not be what is still on show |
| "Answers with an error" and "Not answering" are two sentences for one state | A website that says 502 does answer. For alerts, counts and the data API nothing changes |
| 1,000 pages at most (`SITES_MAX`), 200 of them every 5 minutes and the rest once an hour | Known load on a small server; a full site says so in plain words |
| "Only me" sends the same form on to `/watch`, which checks the address before it asks for a sign-in. A host picked on a private service reaches `/add` in a cookie of 10 minutes (`opensi_draft`), never in the address | Addresses end up in logs, statistics and referrers |

To undo: leave `SITES_PUBLIC` unset. The tables stay, and are neither read nor
written. The one exception is `site_optouts`, which My services reads while that
is on.

## A vendor's incident as the vendor tells it (2026-12-22)

The pages dated an incident by when we read it: one that Anthropic says
affected people from 15:08 to 15:27 UTC on 18 December was shown as 15:29 and
30 minutes on one page, and 15:30 and 4 minutes on another.

| Decision | Why |
|---|---|
| The vendors' incident lists are read by their own reader (`internal/vendor`), beside the probe that reads the current state | The state and the alerts must not depend on a second, larger document. A list that cannot be read changes no status |
| A page is asked every 30 minutes, and every 2 minutes while it has an incident or closed one in the last two hours. A page two services share is asked once | A vendor corrects and closes an incident after we have seen it end |
| One record for each vendor incident, in `vendor_incidents`. Our incident holds its key and its times, not its text | The same words were stored, and could differ, once for each service |
| `Keeper.Keep` is the only way in, for what the reader reads and for history that is imported. `origin` says which, `first_read_at` and `read_at` say when | One rule for what is merged and what is kept |
| Each time of an incident has one source, in the order of I122, and the pages, the counts, the API, MCP and later alerts all read it there (`internal/incident/vendor.go`). The list adds only what the reading of the status did not give | Two readers of one page would otherwise show two starts, ends or durations of one incident |
| A record is found by the id the status reading keeps (I100), and both write it the same way | Titles are used again, and are changed |
| Times are read by a small parser that refuses what is not plain, and refuses two different windows in one text | A wrong time is worse than a posting time that is called one (I122) |
| A word such as "down" in the body of a feed's notice is no longer a major outage. The title says that, or a whole phrase in the body ("the API is down") | Notices about one model or a dashboard read as an outage of the whole service |

A service has no list when its page offers none we can read (LangSmith's
summary, a server that only answers "ok"). Its incidents are shown as before.

## The time we had no readings (2026-12-24)

A month with hours unread still read "100.00%", as if we had watched all of it.

| Decision | Why |
|---|---|
| The gaps of the last day are written to a table, `unread`, once a minute by the flush: one record per service and one for the time nothing at all was read | The rollups cannot give a month afterwards: minute rows are kept 3 days, hourly rows cannot show a stretch under an hour, and raw results are kept `RETENTION_DAYS` (14) |
| When the record starts, and after a stop of more than 23 hours, boot works the gaps out from the stored minute rows | The history in memory reaches one day back. It is one read at boot, never on a request |
| Where a page gives a figure for a time that starts before the record, it says from what day the record runs. Nothing is said of earlier gaps, and nothing at all where no gap is recorded | Hourly rows would give only a lower bound, and only for whole hours |
| A gap starts no earlier than the first reading we can show of the monitors the service has now, and where only an hour or a day is known, at its end | A gap we cannot show is not claimed; an incident's start, or a status page address that has since changed, shows nothing about these monitors |
| Uptime figures and time in incident are as before | A figure is made of the checks that ran, so time without one is neither up nor down. An incident's time is its own start and end |

Limits: while raw results cannot be written, their minute rows are written
again with the next flush. A minute row that fails when the raw results did
not, or that is still unwritten when the process stops, is lost, and a later
boot that reads the rows can record a gap that was not one. A stretch is measured from the minute of the last
reading, so it can read a minute long.

## A shorter home page (2026-12-24)

| Decision | Why |
|---|---|
| The home page is five blocks: the first screen, "Problems now", "Most watched", one block about alerts, the footer. A provider with a problem is in one list, with its open incident's title and start; what ended in the last 24 hours is one line under it (at most 5 names), and the long-running regional events are another, with a link to their list on `/incidents`. The list shows at most 8 rows (`downMax`) and links to the rest | A service with a problem was shown in five places, and the categories and the "is it down" links twice each |
| The cards with our own figures, the gateway tabs and "Report" on a card are on `/fastest-llm-api`; the badge snippet is on `/docs/api`; the questions are on `/methodology` and `/about`; "Popular checks" are in the footer; what we noticed first is on `/incidents` | Nothing that was only on the home page is lost |
| The home page asks for a problem report in one place outside the panel, the hero button. This replaces "in three places" above; "Close" goes to `#board` | The cards of the home page are links only |
| The alerts block has one filled button. The weekly email is folded under it, and `/#weekly` opens it (`unfold` in `look.js`; browsers without scripts open a folded row for its fragment) | An alert and a weekly email are two things; side by side people took one for the other |
| The first screen says what the site does, then answers: headline, one line, search, three products, how many have a problem. The words are in one place (`heroHeadline`, `heroLine`, `useWithAI` in `copy.go`) and the number in the line is the services whose status page we have a reading of now. Three links under it name what a visitor can do today | A new visitor could not tell from the old headline, a question about three products, what the site is for |
| A visitor reads "Super Intelligence" or, for short, "SI", and never "AI", the first screen and the title included; "AI" stays in the descriptions that only a search engine reads, and in other people's own names (the owner, 2026-12-31, in place of the exceptions of 2026-12-24) | The name of the site, OpenSI, says it, and it is the term the United States government uses since Executive Order 14434 |
| Every open incident is named under "Problems now", or counted with a link to the list: one whose provider shows no problem now or can't be read, a second one of a provider that is down, and one of another product on its page (`stillOpenOf`, at most `stillMax` rows). "None" is not said beside one | A page can turn a part green and keep the incident open |
| `/fastest-llm-api` answers with the cards alone where there is no ranking, and is then kept out of search | A site that calls only through a gateway has cards and no ranking |
| What we track is a "service" everywhere a visitor reads, also in the menu ("Services", `/tools`). "Provider" is the company, its own status page or its own API, and what other services run on | One thing had three names: services, providers and tools |
| The first screen says nothing of long-running regional events. The line under "Problems now" names the services they are of (`LongLine`) | Nobody new knows what a regional event is, or whose |
| Under "Problems now" stands only where the list is from; the count is on the first screen. How "Most watched" is ordered is not said on the page | Small print nobody needed, and a number said twice |

## The end of the Tools page (2026-12-24)

| Decision | Why |
|---|---|
| `/tools` has no "Coming soon" group. A service with no status source is on no list there: a search for it by name, on the server or as the visitor types, says that we have no status source for it yet and links to its page. An exact name of such a service stays on `/tools` with that line; every other exact name still goes to its page | A list of services with nothing to say filled the end of the page; whoever wants one of them searches for it |
| The suggest box is under the list, in the list's column; "Is it down?" follows it, folded, with a small heading, and the footer follows that. The bar with the search box stops where the list ends | The end of the page was mostly empty, and a bar that stayed would cover the suggest box |

## The monthly report (2026-12-25)

| Decision | Why |
|---|---|
| The heading is the month alone, on one line. Over it stands what the page is, and "so far" while the month runs; under it one line with the services, the incidents and, in a part month, the day the data starts | The old heading broke in the middle of the month's name and carried four things |
| Everything a reader who quotes a figure has to know is in one note at the foot, "About this data", which that line links to: the figures in sentences, the time without readings, what is not counted, what each source means, how a length and the worst day are chosen | Small print over a table hides the table; nothing of it is lost |
| A report keeps its own copy of each incident (`ReportIncident`, in the stored JSON; no migration). The sentences, "The longest outages" and `/reports/{month}.csv` are computed from it. A report stored before the copy was kept shows its rows and has no file | An incident is kept 90 days, a report for good |
| "The longest outages" goes by the level we show, partial or major, five at most, without what the provider marked minor. The file has the provider's mark ("minor", "above minor") and our level in two columns | A page's own "major" is a partial outage here: our word must not read as theirs (I108) |
| An incident that was already open at our first reading, one of an earlier month and a long-running event are in the file, marked `already_open` or `long_running`, and never among the longest | How long they lasted in the month is not known, or not the month's |
| A service has a row when we have read it, also when its page can't be read at the moment the report is made | One failed reading took a service and its incidents out of a stored month |
| While the month runs, the number of services is the home page's, and those without a status at that moment are counted beside it | Two pages gave two numbers |
| A service whose page monitors none of its parts, with no incident held, has no row; with one, its row says that others may be missing | A row would say that it had no incident, which nobody checked |
| On a phone a row of the table is a line: the name and the time in incident, then the number and the worst day. The source and the category are left to the service's page and the note | A table of labelled boxes was a screen per four services |

## Error pages that tell look-alikes apart (2026-12-25)

| Decision | Why |
|---|---|
| One errors page per provider, at one address. What its own pages say beyond the table (which of two errors it is, how long to wait) stands above the table in the same page | A second page about the same errors would be a near-copy of the first |
| Everything there is quoted or retold from the provider's own pages, each linked with the day it was read. A provider we read nothing more of has none | The page must be right for someone who acts on it |
| Claude Code's table goes by message: most of its messages carry no code | A person has the message in front of them, not a status |
| Azure's table has the three causes of a 429 that Microsoft's page gives; the other codes keep their standard meaning, folded under it | Microsoft's page covers the 429 alone |
| `/how-uptime-is-counted` says how two companies count, in one page, without ranking them. The methodology and the monthly report link to it | Two uptime figures side by side are often not the same measure |
| `/status/{slug}.md` is the status page as text: the answer, the time it was read, the newest ten incidents. It names the page as its canonical, and is there only for a page that a search engine is offered | A program needs no layout; a page with nothing of its own needs no copy |

## One look on every public page (2026-12-29)

| Decision | Why |
|---|---|
| One page width (1200px) and one left edge for the header, the page and the footer. A text page keeps short lines but starts at the same edge; nothing but a dialog is centred | Pages with widths of their own look unaligned beside each other |
| Space comes in steps: 4, 8, 12, 16, 20, 24, 32, 40, 48, 56, 64, 80 and 96px, and `--gap` between the parts of a page. Corners are 8, 12, 20 or round; buttons are 44 or 52px high. A new part takes one of these | Small differences read as mistakes. When a page needs room, something leaves it |
| No coloured panels. Ink, greys and white; green, amber, orange and red only say how a service is | A status colour has to mean a status |
| The city has a daylight palette for the light theme (`sun` in `city.js`) and stands on the page without a panel | A dark stage in a white page looked like a picture from another site |
| What someone came for stands on the first screen at 1440x900 and 1280x720, and the answer itself at 390px wide. The rest folds (`.fold`), is cut after 15 rows, 8 on a phone (`.cut`), or stands below | People look once and leave |
| A fold, a cut list and the ranges of a chart work without scripts: `details`, and checkboxes and radio buttons read by `:has()`. A range in the address opens the part that its chart is in | The pages have to work before and without scripts |

## What people use (`/admin/usage`)

| Decision | Why |
|---|---|
| The site counts by itself, in `usage_days`: a number per UTC day and measure (`internal/usage`) | The page works without an analytics key, and the numbers leave out what we know to be our own |
| A visit is one browser on one day. What tells two apart is an HMAC of the network address and the browser's name, with a random key held in memory for the day | Nothing is stored that could be turned back into an address or joined with another day. The price: a restart, another day or another device starts a visit anew, and the page says so |
| A visit counts once `static/site.js` saw a person move, scroll, touch or type (`POST /here`) | Most requests with a browser's name are programs |
| Each way is counted by its furthest step, and so at each before it | A share of a step can't be above 100%, and nobody has to take the steps in order |
| The last step of each way, and all about accounts, comes from the tables that are there anyway | It happens on another day, or on nobody's page |
| `usage_people`: the days on which an account was used, for 100 days | To see who comes back. The audit log has only sign-ins and changes |
| Admins, their `+word` addresses, test domains and every browser on a network an admin signed in from that day don't count; `?ours=1` keeps a browser out for a day | Our own checks were most of the visits |
| People's own services show as sums. A listed service that they depend on is named once 3 accounts name it | "Only you see it" is on their page |
| At most 20,000 visitors are held at a time, and one write a minute at most | The server is small. A day that was too full is marked on the page |
| From v0.1.60 the code is under AGPL-3.0-only, in place of PolyForm Noncommercial 1.0.0 (the owner, 2026-12-31) | It is open source, and who hosts a changed version shares the changes |
