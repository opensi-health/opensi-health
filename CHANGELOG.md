# Changelog

What changed for people who use or run OpenSI Health. The newest release is
first. A new section here, merged to `main`, is a release: CI tags it
`vX.Y.Z` and pushes the image to `ghcr.io/opensi-health/opensi-health` as
`:vX.Y.Z` and `:latest`.

## v0.1.2 (2026-12-15)

### Fixed

- **A Dodo payment now makes the team Pro.** The provider columns of
  `subscriptions` and `billing_events` took only `stripe` and `razorpay`, so
  a Dodo `subscription.active` could not be stored: the first delivery
  failed with a 500, and Dodo's retry was answered 200 as a duplicate with
  the team left on Free. A migration adds `dodo` to both columns and removes
  the event rows that were stored with no provider, so Dodo's next delivery
  of each is applied. A test holds the columns to every provider the billing
  code knows.
- **A webhook event is never recorded under a provider the database
  refuses.** The event insert no longer uses `INSERT IGNORE`, which turned
  a refused value into a warning and reported the row as new; such an
  insert is now an error and the delivery is retried.
- **A Dodo subscription event that changes nothing is no longer answered
  200.** An event whose team, plan or status cannot be matched is answered
  422 and is not recorded as done: Dodo shows the delivery as failed and
  retries it, and a retry after the cause is fixed is applied. Payment,
  refund and dispute events are still acknowledged.

## v0.1.1 (2026-12-15)

### Fixed

- **A once-a-day model check no longer loses its day to one non-answer.**
  When the day's one call got a 429 or was cut off by the token limit before
  any word, nothing was stored and nothing was tried again, so the day held
  no result. Such a call is now retried on the check's ladder (after 5, 15
  and 60 minutes), as a failed call is. Only a refused key (401, 402, 403)
  is not retried (I43).

### Added

- **A `user_signed_up` product event**, sent once when a sign-in creates an
  account, with how the person signed in (`magic_link` or `google`). It is
  tied to the account's opaque id, never to the address.

### Changed

- **Our own automated browsers are no longer counted as visitors.** Pages
  do not load PostHog in a browser driven by a program (`navigator.webdriver`),
  and the server sends no product event for a request whose User-Agent is a
  headless or automation browser or carries `opensi-walk`.

## v0.1.0 (2026-12-15)

The first public release of the code, as it runs on opensi.health.

### What is in it

- **One Go binary (`opensi`) and one MySQL 8 database.** `make dev` gives a
  complete local site with sample data and simulated checks, with no API key
  and no network. `opensi migrate` applies the migrations; the server also
  applies them at start. `opensi version` prints the release it was built
  from.
- **A catalog of services in YAML** (`catalog/`): LLM APIs, gateways,
  inference platforms, apps and infrastructure. Adding a service whose
  status page is a kind we read is a YAML change.
- **Three signals per service, always labelled**: our own model calls and
  endpoint checks (measured), the provider's status page (official: Atlassian
  Statuspage, incident.io, Instatus, RSS and Atom), and user reports
  (crowd), which raise a flag but never decide a status. Every key is
  optional; a missing key means no calls for that provider.
- **Pages**: the live board, a page per service, model and incident, the
  incident list, a history by day, monthly reliability reports, methodology,
  badges, an RSS feed, a status API at `/api/v1` with an OpenAPI document,
  and a read-only MCP server at `/mcp`.
- **Accounts, alerts and plans** are optional and each turns on only when
  its settings are present (Google sign-in, Resend mail, payment
  providers); otherwise the feature is shown as coming soon with a
  waitlist. Pro checks of your own key can run without handing the key
  over: your script calls the provider and reports only the outcome.
- **Probe regions**: the same image runs as a probe in another region and
  reports to the main instance (`ROLE=probe`, `MAIN_URL`, `INGEST_SECRET`).
- **The promises the code keeps** are listed in `docs/INVARIANTS.md`, each
  pinned by a test.

### Fixed before this release

- **One route of a gateway is not a gateway outage.** OpenRouter's status
  page files most notices about one upstream provider or model ("Elevated
  errors on Meta Provider"). Such a notice makes OpenRouter degraded at
  most, never a partial or major outage (catalog flag
  `per_route_incidents`). A feed's "elevated errors" reads as a partial
  outage, not a major one.
- **The footer's "Weekly email" says it is coming soon** while the weekly
  email is not sent, and leads to its own waitlist.
- **The weekly email says how much data each uptime figure covers** ("7
  days of data", "3 of 7 days with data"). An incident read from a
  provider's status page is given in the page's own words, names the one
  model it was about, marks a posted-to-resolved duration "(as posted)",
  and an incident of another product on a shared page is not listed.
- **/contribute and /about link to this repository**, and the footer links
  to the source.

### Releases

- Releases are made by CI from this file: when a new version reaches
  `main`, the `release` workflow runs the full suite (unit tests, MySQL
  integration tests, browser smoke tests) and, only when it is green, tags
  the commit, pushes the image and publishes the GitHub Release with the
  image digest.
- Issue forms for a bug, a provider request and a data correction.
