# Changelog

What changed for people who use or run OpenSI Health. The newest release is
first; a release is a `v*` tag, and the image for it is pushed to ghcr.io.

## v0.3.7 (2026-12-14)

### Fixed

- **One route of a gateway is not a gateway outage.** OpenRouter's status
  page files most notices about one upstream provider or model ("Elevated
  errors on Meta Provider"). Such a notice now makes OpenRouter degraded at
  most, never a partial or major outage, whatever words its body uses. The
  catalog flag is `per_route_incidents`. Separately, a feed's "elevated
  errors" was read as a major outage because only the singular "error"
  matched; it now reads as a partial outage.
- **The footer's "Weekly email" says it is coming soon** while the weekly
  email is not sent, and leads to its own waitlist instead of the alerts
  form at the top of the home page.
- **The weekly email says how much data each uptime figure covers**, as
  "7 days of data" or "3 of 7 days with data", in the text and the subject.
  An incident read from a provider's status page is given in the page's own
  words, names the one model it was about, and marks a posted-to-resolved
  duration "(as posted)". An incident of another product on a shared page,
  such as one of Anthropic's other products, is no longer listed.
- **/contribute and /about link to the code.** They said the code would be
  published later; they now link to
  github.com/opensi-health/opensi-health, its contributing guide and its
  good first issues, and the footer links to the source.

### Changed

- **Releases come from `CHANGELOG.md`.** On a `v*` tag, `ci` runs the unit
  tests and the full release-check suite (MySQL integration tests, browser
  smoke test); only then does it push
  `ghcr.io/opensi-health/opensi-health:vX.Y.Z` and `:latest` and publish the
  GitHub Release from the tag's changelog section with the image digest.
  The `docs/releases` notes and the `release-publish` workflow are gone.
- **Issue forms** for a bug, a provider request and a data correction.

## v0.3.6 (2026-12-13)

### Added

- **Pro without handing over your key.** On the dashboard, "Add a check you
  run" gives a report token, shown once, and a ready GitHub Action, shell
  script and cron line. Your script calls your provider with your own key,
  which never leaves you, and sends OpenSI only the status code, how long it
  took and an error class to `POST /api/v1/checks/results`. The result shows
  next to the provider's official status and alerts exactly like a check we
  run. Letting us run the check with a key is still there, under it, with a
  note to use a separate low-limit key. Pro can now be sold without
  `ENCRYPTION_KEY`; key mode needs it. Migration 20261213190001 adds two
  nullable columns to `private_targets`.

### Fixed

- **The broken sign-in link page says its point once.** While accounts
  are closed, its notice repeated the page's own lead; it now only says the
  link does not work while accounts are closed.

## v0.3.5 (2026-12-13)

### Fixed

- **Work mail no longer uses up the sign-in link.** Many workplaces' mail
  systems open every link in a message to check it before you see it, and
  that visit used the one-time link, so it said "expired or was already
  used" when you clicked it. Opening the link now leads to a page with a
  "Sign in" button, and only pressing it uses the link. The email says so.
- **A sign-in link that doesn't work no longer leads nowhere while accounts
  are closed.** It showed "Request a new one" on a page with no way to
  request one. It now shows the coming-soon page with the waitlist form.

## v0.3.4 (2026-12-13)

### Changed

- **`ENCRYPTION_KEY` can be a passphrase.** Besides a 32-byte key (64 hex
  characters or base64), it now takes a passphrase of at least 32 characters
  with at least 10 different ones, such as a password from a password
  manager, so it can be made and pasted from a phone. The AES key is derived
  from it with HKDF-SHA256. A hex or base64 key is used exactly as before,
  so what is stored under one still opens. A shorter or repetitive value,
  or one of only hex digits that isn't 64 long, is refused and storing keys
  stays off, as for any malformed key.
- **Tags and GitHub Releases make themselves.** When a release's notes
  (`docs/releases/vX.Y.Z.md`, first line naming the commit that went live)
  merge to `main`, the `release-publish` workflow tags that commit, publishes
  the Release, and starts `ci` and `release-check` on the tag. No release
  step needs a developer machine.

## v0.3.3 (2026-12-13)

### Fixed

- **Pro is sold only where your key can be kept.** Pro is checks of your
  own API key, so on an instance without `ENCRYPTION_KEY` the Pro button
  could open a checkout for a plan whose every line said "coming soon".
  Pro is now bought only where the key can be stored; elsewhere its button
  leads to the waitlist, as before checkout opened.
- **Signing in from "Choose Pro" lands on the checkout.** A signed-out
  visitor who chose a plan on the pricing page was signed in and left on the
  dashboard, with the plan they chose forgotten. The sign-in page, the
  emailed link and Google sign-in now carry where the visitor was going, so
  they land on the checkout. Only a page under `/app` is carried; anything
  else lands on `/app` as before.
- **Mail comes from the site's own domain.** With `RESEND_API_KEY` set and
  `EMAIL_FROM` unset, mail went from `alerts@localhost`, which a mail service
  refuses, so no sign-in link would arrive. It now comes from `alerts@` the
  domain of `BASE_URL`. A sender on a local name turns mail off and says so
  in the log, and sign-in stays "coming soon" instead of failing.
- **A model's day bars start where its figure does.** A model's page counted
  "Uptime · 67 days" over a strip titled "69 days of uptime" that began with
  two days of official incidents before our first call. The strip now starts
  at the first day we measured, as the service page's does.

## v0.3.2 (2026-12-13)

### Fixed

- **A service's figure follows what most of its days measured.** Model calls
  that ran on fewer days than the API endpoint checks no longer make the
  long-run figure "Uptime": it reads "API endpoint answered" until the calls
  have run on as many days. The figure and the day bars under it count the
  same days, and a month whose model calls ran on fewer than half its days is
  titled by its endpoint checks. On opensi.health Anthropic's model calls ran
  on most days, so its figure and its October 2026 page stay uptime.
- **Pro is described as coming soon until it works.** The pricing page's
  description and its answer to "What does Pro check?", and the home page's
  answer about your own API keys, said Pro ran checks and sent alerts on an
  instance where neither did yet. Each now says what the Pro card says:
  coming soon until the checks run, alerts coming soon until mail is set
  up. The home page no longer speaks of private probes against your
  endpoints, which Pro is not sold for.

### Added

- **Free alert emails name Pro in one line.** Where Pro can be bought, an
  email alert to a team on the free plan carries one line saying that Pro
  checks your own API key on the models you use, with its price and a link
  to the pricing page. Slack messages and webhooks are unchanged.
- **Pro checks up to 5 models.** Pro includes 5 checks of your own key, up
  from 2: one per model you use, as often as every minute. Rupee prices show
  on the dashboard only where Razorpay sells the plans.
- **How your key is kept.** The privacy page says how a private probe's key
  is stored and used: encrypted with AES-256-GCM under a key kept in the
  server's settings, decrypted only for each check's call, never logged,
  alerted or shown, and deleted with the probe. It suggests a separate key
  with a low spend limit, and the dashboard's form links to it.

## v0.3.1 (2026-12-13)

### Fixed

- **The Pro card says what Pro is.** On `/pricing` the Pro card listed
  private probe, API call and history allowances. It now says what Pro is
  sold as: checks of your own API key, as often as every minute, on the
  models you use, and an email, Slack or webhook alert when your own calls
  fail. Each line says "coming soon" until it works on the instance. The
  page's description and its question about Pro say the same.
- **The "not here" page's alerts bar keeps its height** when the waitlist
  form is sent, so the page no longer jumps (#23).

### Added

- **Alerts when your own key fails.** When a check of your own API key fails
  three times in a row, your team hears it once, on each alert channel your
  plan includes: email, Slack or a signed webhook (`check.failing`). When the
  check passes again you hear that once too (`check.recovered`). A result the
  check could not judge neither counts nor ends the streak. The alert names
  the check, the model and what the last check saw; no part of the key is in
  it.

## v0.3.0 (2026-12-13)

### Added

- **Dodo Payments checkout and webhooks** for OpenSI Pro, monthly or yearly.
  Settings: `DODO_MODE` (test or live), `DODO_API_KEY`, `DODO_WEBHOOK_SECRET`,
  `DODO_PRODUCT_PRO_MONTHLY`, `DODO_PRODUCT_PRO_YEARLY`; webhooks arrive at
  `/webhooks/dodo`, signed as Standard Webhooks and applied once each. Test
  mode opens checkout to operators on `ADMIN_EMAILS` only. A subscription
  that names no known team changes nothing and is logged; one on hold ends
  the paid plan until it is paid.
- **Prices say tax comes on top.** While the plans are sold, the pricing and
  refund pages say prices are in US dollars and that Dodo Payments adds sales
  tax or VAT where it applies, showing the total before you pay.
- **A refund and cancellation policy at `/refund`**, for an instance that
  sells its paid plans. With `SELLER` (who sells, for example "Ada Example,
  an individual in India"), `MAKER_NAME` and `CONTACT_EMAIL` set, the footer
  links it from every page; the terms and privacy pages say who you pay (Dodo
  Payments, the merchant of record) and what it gives us; and while checkout
  is not open the pricing page shows the free plan and Pro ($19 a month, or
  $190 a year), the one plan sold, with one line saying nobody can be charged
  yet. Dodo Payments checks these pages before it lets
  a site take a payment. With `SELLER` unset the site sells nothing and says
  nothing about purchases.

## v0.2.0 to v0.2.2 (2026-12-13)

Everything below went live in v0.2.1 and v0.2.2; v0.2.0 was tagged but not deployed.

### Added

- **An MCP server at `/mcp`** for coding agents: `list_services`,
  `get_status` and `get_incidents`, free, with no key, read-only. Each answer
  is the site's own sentence and says whether it comes from the official
  status page or our own checks. Setup for Claude Code, Claude Desktop, Cursor
  and VS Code is in `docs/MCP.md`.

### Changed

- **Claude Haiku 5.5 is called once a day, as shipped.** The catalog gives it
  `every: 24h` (a model may now set its own interval), so the shipped budget
  of $0.00004 pays for each call it starts and its retries. The pages say "We
  call Anthropic’s Claude Haiku 5.5 every 24 h." where they said no model
  calls run, and name the one model instead of "the models of" its provider.
  `PROBE_INTERVALS` still wins on an instance that sets it.
- **The daily budget ships at $0.00004, not $1.00.** That is one daily check
  of Claude Haiku 5.5 and its retries. To call other models, raise
  `daily_budget_usd` and add their `prices` in `CONFIG_DIR/cost.yaml`.
- `daily_budget_usd: 0` now makes no model call. It used to switch the limit
  off.
- Claude Haiku 5.5 is called with thinking off, so that the five tokens of a
  probe are left for the answer. The catalog sets it: `thinking: disabled`.
- The home and methodology pages state the intervals of the models that are
  called, not those of the cost profile.

### Fixed

- **Cursor no longer counts other xAI products' outages.** status.x.ai
  titles with no "[Product]" prefix, such as "Elevated error rates affecting
  Grok Bot" and "Degraded performance affecting Grok models" (5 to 11 Dec),
  were filed as "product not known" and counted against Cursor. They are now
  "Other xAI product" there, and "Grok Bot" is on xAI's own page too
  (migration 20261213120002).
- **A service whose model calls are less than a day old shows "API endpoint
  answered", not uptime.** Anthropic's "Uptime · 69 days" mixed a day of
  model calls with two months of endpoint checks. Its figures say what they
  measure until the first call is a day old, and every "· N days" label now
  counts only the days that have a figure of ours.
- Another product's incident no longer colours a day of the service's strip.
- **www.opensi.health sends you to https://opensi.health**, same path and
  query (301).
- A check that a provider's API server answers is no longer called uptime or
  "measured by us". Its figure reads "API endpoint answered: 100.00% of checks
  (68 days)", says that it runs no model, and is not a headline number.
- Every page that says what the site does says one sentence, counted from the
  catalog, the keys and the profile. No page claims model calls that do not
  run; the methodology lists the model schedule under "Planned".
- No page says "We call the models of … every 5 to 15 min" while the daily
  budget cannot pay for a day of those calls, or while the results are sample
  data. The shipped budget holds one small call a day, so the pages say that
  no model calls run until the budget is raised.
- An incident read from status.x.ai before it was split by product says
  "From the shared page; product not known" on its own page too. The page said
  "From the official page" while its row in the list said the other.
- The methodology no longer says that a check is "never retried". A model
  check that runs an hour or more apart is tried again after 5, 15 and 60 min
  when a call fails; the page now says so, from the scheduler's own values.
- /pricing shows no price for a plan that cannot be bought yet, marks email
  alerts and the weekly digest "coming soon", and no card says "No ads".
- Spend is counted from the usage each provider reports, reasoning included,
  at the price of the model. It was a count of visible words at one price, and
  once read $0.004 where the provider had counted $0.22.
- The budget is a hard limit: a call starts only if the most it can cost still
  fits the day. Weekly evaluations share the budget; they used to pass it by.
- A model that the budget never calls shows no figure, instead of an uptime
  of 0.00% from old timeouts.

## v0.1.0 (2026-12-13)

The first tagged release: everything on `main` on that day.

### Added

- The sitemap gives each incident that is over the date it last changed.
- One incident feed per provider at `/rss/{slug}.xml`, linked from each
  status page, so one API's outages can be followed with no account.
- `docs/INVARIANTS.md`: the twelve promises the site keeps, each with the
  test that pins it.

### Changed

- The home questions, the about page, the footer, the share image and
  `/llms.txt` say how many providers this instance calls today, and no
  longer claim calls that do not run.
- The page of a provider that is coming soon is `noindex` and is not in the
  sitemap or `/llms.txt` until it has a status. It still answers.
- The methodology page says plainly when this instance calls no provider
  itself, instead of describing a probe schedule that is not running yet.
- Anthropic's flagship check calls Claude Fable 5.2, Anthropic's current
  flagship, instead of Fable 5.1.
