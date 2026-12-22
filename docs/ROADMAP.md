# Roadmap

Product features that are planned and not built yet. Each one moves to the
CHANGELOG when it ships.

## Pro: add your own apps from the dashboard

A Pro team can add an app the catalog does not list, from `/app`, and get the
same health checks and alerts it gets for catalog services:

- **Add by status page.** Paste the app's status page URL. A Statuspage,
  incident.io, Instatus, Better Stack or RSS page is detected and read like
  the catalog's official sources (`official.format`), with a component filter
  for a page that covers several products.
- **Or by endpoint.** An app with no status page is checked over HTTPS, as
  own checks are today: URL, method, expected status and an optional
  credential, stored encrypted.
- **Private to the team.** The app shows on the team's dashboard, never in
  the public directory, the sitemap or the API's public lists.
- **Alerts as for any service.** Rules, channels and the daily digest work
  unchanged. The plan's limits for own checks apply to added apps.
- **Suggest it for everyone.** An added app can be sent as a catalog
  suggestion, which goes through the usual review.

Before this ships, the probe cron's per-minute writes are batched (one
statement per run instead of one per target), so many teams' apps cost
little more than a few.
