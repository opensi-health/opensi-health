# Changelog

What changed for people who use or run OpenSI Health. The newest release is
first; a release is a `v*` tag, and the image for it is pushed to
`ghcr.io/opensi-health/opensi-health` as `:vX.Y.Z` and `:latest`.

## v0.1.0 (2026-12-14)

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

- On a `v*` tag, `ci` runs the unit tests and the full release-check suite
  (MySQL integration tests, browser smoke test); only when all of it is
  green does it push the image and publish the GitHub Release from the
  tag's section of this file, with the image digest.
- Issue forms for a bug, a provider request and a data correction.
