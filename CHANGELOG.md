# Changelog

What changed for people who use or run OpenSI Health. The newest release is
first. A new section here, merged to `main`, is a release: CI tags it
`vX.Y.Z` and pushes the image to `ghcr.io/opensi-health/opensi-health` as
`:vX.Y.Z` and `:latest`.

## v0.1.60 (2026-12-31)

### Changed

- **Licence:** from this release the code is open source under the GNU AGPL,
  version 3 only (AGPL-3.0-only). Who hosts a changed version offers its source
  to the people who use it. Releases up to v0.1.59 keep the licence they came
  with.

## v0.1.59 (2026-12-31)

### Changed

- The site says SI, for Super Intelligence, where it said AI: the headline, the
  menu, the buttons and the picture shown when a link is shared. The names of
  other companies' products stay as they are.

## v0.1.58 (2026-12-31)

### Changed

- The sponsor page uses the whole width, with more space: the picture beside the
  headline, the prices beside the form, and the rules folded by question.

## v0.1.57 (2026-12-31)

### Fixed

- A tab left open while a new version went live could show new parts with old
  styles, such as a very large icon under "This week". It now loads the new
  version by itself, and keeps what you were typing.

## v0.1.56 (2026-12-31)

### Added

- Where `AI_CHAT` is on: one box on the home page for a question, an error or
  the address of your site, and one in Error help. An AI picks the answer from
  our own sentences and readings, and can pick the wrong one. It answers about
  services, errors and this site only. The first question needs no account, a
  Free account has 10 a day and Pro 100. Questions go to Anthropic through
  ZopDev's AI gateway, and we don't store them: see /privacy.
- With it, the AI apps that can use OpenSI have a row at the end of home.
- For who runs an instance: `AI_CHAT`, off by default, with a budget for each
  day (`AI_CHAT_DAILY_USD`).

### Changed

- Home on a phone: less empty space under the city where no host is named, and
  the pause button beside its link.

## v0.1.55 (2026-12-31)

### Added

- Admin: with a storage bucket attached (`S3_BUCKET_NAME`, `S3_REGION`,
  `S3_ACCESS_KEY_ID`, `S3_SECRET_ACCESS_KEY`), `/admin/storage` checks it. It
  writes a small test file, reads it back, deletes it and says which step
  failed. Without a bucket nothing changes.
- Home: the company that hosts the site (`HOSTED_BY`) keeps a building with its
  logo in the city, if it is a service we list, and the note under the city says
  that it hosts the site.

### Changed

- Home is shorter and calmer. The week in three figures and seven bars comes
  first, then the services, then what you can do here as three pictures side by
  side that can be read at once. The turning ring, the drawing of the sources,
  the two incident lists and the closing block are gone. The incidents page
  lists every incident, and "How we measure" says where a status comes from.

## v0.1.54 (2026-12-31)

More of Piyush Singh's design is on the public pages.

### Added

- Home: the services people ask about drift past in two rows, each with its
  status. What you can do here is a ring that goes round in three steps, and a
  drawing shows where a status comes from and where it goes. Under the week's
  figures stand the services with the most incidents and the latest incidents.
- One small button stops everything that moves on the page. The rows also stop
  under a pointer and for the keyboard, nothing moves out of view, and nothing
  does with "reduce motion" set.

### Changed

- Words that can't be pressed no longer look like buttons: on home, an
  incident, the incidents list, How we check, About, the error help, the API
  page, the fastest API and the map.
- Pricing and "Compare two services" are centred, and a plan's button stands
  under its list.

### Fixed

- "That page isn’t here" has all its parts on one middle line.
- Home: the link to the open incidents no longer lies over part of the line
  under it.
- Home: "Services affected" counts every service of an incident that hit
  several.
- "Get started" opens on Billing without JavaScript too.

## v0.1.53 (2026-12-30)

### Changed

- The public pages have a new look: one typeface, one set of icons, more room,
  and one left line on every page. White and cool greys as before, light and
  dark. By Piyush Singh, finished with the maintainers.
- Home: a city in green stands beside the words. Below it are this week's
  incidents day by day, what you can do here in three pictures, and the
  services people ask about, each with its status.
- A service's page puts the answer first, beside a tower with one floor for
  each of the last 24 hours. An hour we have no reading of is dark.
- Pricing: both plans start on one line, with the button above the list.
- Billing says when the next payment is, also during the free trial, and no
  longer offers to change the card of a plan that has ended. After a checkout it
  opens under its plain address.
- Drawings move once, when they come into view, and then stand still. With
  "reduce motion" set they don't move.

### Added

- `THIRD-PARTY-NOTICES.md` names the makers of the icons and fonts and their
  licences.

## v0.1.52 (2026-12-30)

### Added

- "Get started": a small card in the corner of the signed-in pages, on a phone
  one line above the menu. It has the next step only: a first alert, a real
  test of it, your own app, your AI app or code. It leads to the page where
  that is done, moves on by itself, can be made small or closed, and is gone
  once everything is set up. Until then `/start` opens it again.
- A new account's overview shows popular services as they are right now, each
  with where that comes from and with "Alert me", and what an alert looks like,
  from a service's own last problem.
- The page that sets up alerts without an account shows the same example.
- The API keys page says what works today without a key.

### Changed

- The privacy page names one more cookie, `opensi_guide`. It is set only when
  you close "Get started" or make it small, and says nothing about you.
- On a phone the copy button stands under a command, not over the end of it.
- The city on the home page keeps to the page: every logo and label stands
  inside its right margin, and the buildings past it fade out softly.
- `/human` says when the hospital's website doesn't let us read its times, and
  then waits a day before it asks again.

### Fixed

- Since v0.1.48, alerts about a change are kept through a restart.
- Since v0.1.48, an incident's page no longer gives an older time as the
  last time we read the official status page, after a restart of ours.

## v0.1.51 (2026-12-30)

### Added

- Admins see what people use, at `/admin/usage`: visits, which features are used
  by how many and which by nobody, how far people come on the way to an alert, a
  plan, a page of their own app, an AI app or a check of their own service, and
  how many come back. The site counts this itself, without a cookie and without
  storing an address; the privacy page says how.
- An admin can give people on the waitlist free Pro from an AI app too:
  `pro_waitlist` and `give_pro` in the MCP server. The admin allows it with a
  tick of its own when connecting the app, and the app is told to show who gets
  it first. Nobody else has these tools.

## v0.1.50 (2026-12-30)

### Added

- **56 more AI services**, each read from the company's own status page. Among
  them Bubble, Framer, Retool, Graphite, Factory, You.com, Heidi, Legora, Black
  Forest Labs (FLUX), Speechify, Recraft, Voiceflow, Botpress, Neo4j Aura and
  Turso. The whole list is on the services page. Those whose page keeps an old
  fault open, or says nothing about its main parts, were left out:
  `docs/DECISIONS-catalog.md`, section 10, names them.
- **31 of the most used services that are not AI**, in a group of their own,
  "Other big services": Slack, Gmail, Zoom, Reddit, Wikipedia, Discord, Twitch,
  Google Drive, Jira, Figma, Docker and more. Each has a status page, an answer
  to "is it down", an incident list, a badge and alerts, like every other. They
  come last in every list, and the home page counts AI services only: one line
  under its list leads to the others and says when one has a problem.
- For people who run a copy: a category `other`, a database change that adds it,
  and a reader for Slack's own status data (`format: slack`).

### Changed

- The services page, the link to it, the list of every incident and the text for
  assistants (`/llms.txt`) say that both kinds are there. The feed of all
  incidents, the monthly report and the weekly email stay with AI services.
- The list of all services that AI apps get says how many have a problem in
  each of the two groups.
- The list of all services that AI apps get stays short enough to be read
  whole. A service with no problem has no link of its own there, the list says
  once where each page is, and when many have a problem their rows are
  shortened and the list says so.
- Where a company's one status page covers many parts or places, maintenance of
  one of them is not shown as maintenance of the whole service, and an open
  incident comes first. An entry about maintenance that tells of a fault is
  shown as an incident. This holds for services listed before too.
- Where nothing we read of a service can show a major outage, an alert for
  major outages only now says so: in your alerts, and to a connected app.
  Where a status page shows one only when every part of it is out, that is
  said too.
- A part of another company that a status page lists beside a service's own no
  longer marks the service on its own. This holds for Amp, Descript, Fly.io,
  Gumloop, Lambda, Netlify, Relevance AI, Vapi, Vercel and Windsurf, listed
  before.

## v0.1.49 (2026-12-30)

### Changed

- Every public page has one look: one page width with one left edge, one set of
  buttons, fields, cards and lists, and the same steps of space between them.
  The dark green panels are gone. On the home page the city stands on the page
  itself, pale by day and lit in the dark theme.
- A page that shows figures gives its answer on the first screen. The speed page
  of a service has its figures, its models and one chart for 24 hours, 7 days or
  30 days side by side; the choice works without scripts too.
- A long list shows its first rows and a button for the rest, and the finer
  figures of a service's page open when they are asked for.
  What has a problem or no reading is shown, or its closed heading says so.
- A service's page has one quiet link under its buttons. The words that name the
  official status page lead to it, in every state, and what the answer means is
  explained beside the sources further down.
- The dark theme is calmer: softer light round the logos of the city, clearer
  cards and a quieter shade over an outage in its chart.
- On a phone the pages are drawn for the phone first: larger text, one column,
  buttons of 44 pixels or more.
## v0.1.48 (2026-12-30)


### Added

- **A connected app can set your alerts** and add Slack, Discord, Google Chat or
  a webhook for them, where private services are on. It removes nothing. An app
  you connected before asks you to allow this first.
- For people who run a copy: with `AGENT_SIGNUP=on`, off by default, an agent can
  open an account when nobody is there to sign in, for a person to take over.

### Changed

- **Adding an app waits for a person less often.** A name close to one people
  know can get its page once its owner has shown that it is theirs, within 7
  days. An app whose title doesn't say that it is an AI app can have its whole
  home page read; where that doesn't settle it, a person looks.
- A page you add for an app that isn't yours no longer calls it yours.
- For people who run a copy: what waits for you on Admin's Sites comes in one
  email a day at most.

### Fixed

- The email of a test alert says that the test may have been asked for in an app
  you connected.
- Changing the address your alerts go to keeps what waits for the daily email.
- **AI apps that show only the data of an answer now get its sentences too.**
  Asked for the incidents of a service whose status page monitors nothing, Claude
  got an empty list without our note that this does not mean there was none. The
  same goes for where your alerts go and what a list leaves out.
- Asked about a misspelt name, the answer to an AI app offers the service that is
  spelled nearly the same.
- Asked about the Gemini API, AI apps no longer get an incident of the Gemini
  app beside the answer, and a list of incidents says what the official page
  reports on.
- The list of all services is about half as long for AI apps, so that they can
  read it whole.
- An AI app is told where you sign in when you ask it to watch your website, and
  that you can add it on our site too. The page for Claude says when it asks you:
  not as you add us, but when you first ask it to watch something.
- Asked to watch our own website, we say why we can't and what to do instead.
- Two admins giving Pro at the same moment are counted one after the other.
- For admins: the pages about free Pro say that a person with no account gets it
  at their first sign-in, the waitlist's page that who was promised one email
  may get one about Pro you give them, and the link in the warning about free
  places can be read in dark.

## v0.1.47 (2026-12-30)

### Added

- An admin sets how many accounts can have free Pro at a time on the page itself.
  `FREE_PRO_LIMIT` is the number until then, and a lower one ends nobody's Pro.
- An admin ticks people on the waitlist for Pro, or all of them, and gives them
  Pro for free together. One page first shows who gets it, who is left out and
  why, how many places are left, the last day and the email. Those who joined
  first get the places. Everybody has Pro at once, and the emails go out over
  the day so that sign-in links and alerts keep theirs.

### Fixed

- The Free Pro page says what more places cost: alert emails, of which the site
  sends 70 a day to everybody together.
- The last 15 alert emails of a day are kept for accounts that pay: those with
  Pro for free no longer use them. An alert that is not emailed for that reason
  says so, and Slack, Discord, Google Chat and webhooks have no such limit.

## v0.1.46 (2026-12-29)

### Added

- A page that is off by default, `/human` (`HUMAN_APPOINTMENTS`): open
  appointment times at one hospital, and an email when a doctor you follow has
  one. See docs/specs/human.md before switching it on.
- The same page can be opened to the site's admins alone
  (`HUMAN_APPOINTMENTS=admins`), who choose there how often it is read, or turn
  that off.

### Fixed

- "Manage subscription" on Billing opens Dodo's page in Chrome. It did nothing
  there before.

## v0.1.45 (2026-12-29)

### Added

- An admin switches between User and Admin at the top of the menu, and in the
  top bar on a phone. Each side has its own menu and its own bottom bar.

### Changed

- The picture shown with a shared link is new: the site's own fonts, the makers'
  logos, how the service is now and the hour that was so. An incident has a
  picture of its own, and ChatGPT's page says ChatGPT.
- A shared link says in plain words what the page is about, and gives the
  picture's size and a description of it.
- On a phone the signed-in and admin pages say more in less room: the button of
  a page stands beside its name, a search beside its button, and an account's
  facts take one line each.
- On a phone an alert is one line with a tick when its service is fine, and a
  press on it opens it. A channel opens the same way, with a test beside it. The
  panel that opens now has Remove too, on every screen.
- The page of one of your services shows its last 90 days and its outages before
  its settings.
- The menu of the admin pages starts with what is used every day: operations,
  messages, the waitlist, websites and corrections. Emails and plans follow,
  then spend, config and the audit log.

## v0.1.44 (2026-12-29)

### Changed

- Pricing and Billing open on the monthly price. The yearly price is one press
  away, and leaving a yearly checkout brings you back to it.
- **A day no longer gives its worst level the whole time.** A day could read
  "major outage for 14 h 35 min" where only a part of that time was a major
  outage. A day now gives each level its own time where we hold
  it, and else says how long an incident was open and how bad it was at its worst.
  The hours of a day, lists of past incidents, the monthly report and the weekly
  email follow the same rule, and so does the summary of an earlier incident we
  found. The file of the report has a last column, `our_level_all_along`, that
  says whether an incident was at one level.
- Where a status page lists several incidents and our checks find something
  worse than all of them, one of them now takes that level and alerts follow.
- Where checks are set to run closer together by a part of a minute, the pages
  now give the interval in whole minutes, as the checks run.
- **Claude is checked with a small real call every 5 minutes** in place of once a
  day. The call goes to Claude Haiku 5.5, the smallest Claude model, from one
  server, and up to every minute while there is a problem, as far as the day's
  budget allows; the pages say so. One missed or slow call changes nothing; two
  in a row show a problem, under the name of that model.
- A summary of a problem we found says "of our requests", so that it doesn't read
  as everybody's.
- For people who run a copy: `configs/cost.yaml` has a new limit,
  `max_call_usd`, the most one call may cost. As shipped it lets only that model
  be called, for at most 8 cents a month, and no month of one running copy can
  cost more than 15.
- One failed call alone no longer gives the share of failed requests in a
  summary. A provider's incident keeps the provider's own words.
- Where the one model we call of several is all that fails, the incident's
  title, its alerts, the feed and the "is it down" page name that model.
- A page is said to still list an incident only while its last reading lists
  one. An incident the page takes off its list is followed to its end while the
  page shows no problem, even if our calls still fail, and they are then told of
  on their own. So is one read from a page's headline or the state of a part, once
  two readings report no problem.
- Where the provider's status page stops reporting a problem that our calls, or
  our checks of its API server, still find, the provider's incident closes after
  10 minutes even if the page can't be read again, or at once when the page has
  twice shown no problem and we find something worse. Ours then starts when only
  our checks began to find it, and claims no lead over the status page, which had
  it first. This holds for every service with a status page that we call or
  check, OpenAI and xAI included.
- While a status page's list of incidents can't be read, or the page shows a
  problem and lists no incident, an open incident still takes a worse level: the
  one we find, or the one the page's headline gives.
- **No logo in the city on the home page hides another.** At some window widths
  two of them stood in line, and one with a problem could be half hidden. Each is
  seen whole now, at every width and whichever services have a problem.
- The Grok app has its maker's symbol beside its name, in place of two letters.
- **Three sponsors can have a sign in the city at once**, once it is sold (it is
  still off). Each has a tower of its own on a computer, and they take turns on a
  phone. A new sponsor starts at once while a place is free. With all three taken
  or booked a secured week takes the place of the sign with the fewest days left.
- The emails to sponsors follow the same rules as every other email, and write
  out the link of the page of their sign, which nothing else leads to.
- When one incident of a service ends and another opens at once, the alert
  that the first is over now arrives before the one about the second, unless it
  had to be sent again later.
- The file of the monthly report gives under `provider_mark` only a mark the
  status page itself gave, not what our checks found. It is empty for incidents
  that ended or were already open before this.
- After a restart that left more than 10 minutes without a reading, an incident
  that was open through it is no longer given its worst level the whole time.
- An incident that was never worse than degraded is named "Degraded", with no
  "now" or "at its worst" after the name, and a service's outage page no longer
  says "now" twice.
- Where a service's last incidents ran at the same time, its outage page names
  the worst of them as the last.
- The list of days on a service's page draws its icons small, and an outage
  page fits the width of a narrow phone.

### Fixed

- An incident read from a Better Stack status page names the parts that the
  company marks as affected.
- A Gemini error pasted on "Got an error message?" leads to our page with
  Google's own words for its error codes. It ended without a link.
- A title that a company wrote in Chinese and in English is shown in its English
  words in the lists, with the title as posted beside it.
- The custom setup on Pricing no longer offers your own services: the plans
  include them.

## v0.1.43 (2026-12-29)

### Changed

- Alerts follow an incident as it changes: each time it gets worse, and less
  often the more it goes up and down.
- The last alert emails of a day are kept for incidents that open or end.
- Alerts still on their way when the server restarts are sent after it.

## v0.1.42 (2026-12-28)

### Changed

- With GoFr v1.67.0, a request trace shows the path the visitor opened,
  without the query string. HTTP metrics group requests by route, so
  different service names share one entry for `/status/{slug}`.
- Successful health checks and keep-warm requests stay out of traces unless
  they are part of a sampled trace. A failed health check can still appear
  even when the server answers 200. MySQL queries stay visible while
  successful connection resets disappear.
- A POST to a path covered only by the site's GET fallback now returns
  405 with the allowed methods. A missing page still returns 404 on GET.

## v0.1.41 (2026-12-26)

### Changed

- A search is compared with the names of services only up to the length of a name.
  The answers are the same as before.

## v0.1.40 (2026-12-27)

### Changed

- **The signed-in pages say less, and say what to do next.** On a phone
  most of them are a quarter to a half shorter: a list shows a name, one line
  about it, how it stands, and what you can do. Every button and every question
  says what happens when you press it.
- Alerts, channels and your own services say in whole sentences who is told, when
  and how often. A refused address says what is wrong with it, a full plan says
  what to do about it, and "Copy it now" is followed by the next step.
- Billing shows your subscription first and folds the comparison of the plans. A
  failed payment puts the button that fixes it in front.
- A service that is checked tells what your calls ran into in plain words, such
  as "Key refused" or "No answer in time".
- Times are in the time zone you picked in Settings on every signed-in page.
- The activity of your account reads as sentences: "Added an alert for OpenAI."
- A page that is not here takes you back to your Overview when you are signed in.
- For people who run a copy: Admin starts with what needs you, each with one
  button, and lists what only needs knowing after it. Its lists are sentences in
  place of wide tables.

### Fixed

- "Pro" on the Billing page listed less than it includes for somebody who has it.
- How to cancel is worded for whoever reads it: only the team owner does it
  under Billing, and the Billing page says it where there is a subscription.
- Removing an alert no longer promises an undo that your plan would refuse.
- Small faults of layout on phones, among them two buttons that touched, a date
  broken over two lines and host names given a capital letter.
- For people who run a copy: Enter in a website's name on the Sites page saves
  that name. A failed payment says whether the plan has stopped. The waitlist
  count leaves out what is open already.

## v0.1.39 (2026-12-26)

### Changed

- **Every email is shorter and says what happened first.** Alerts, sign-in,
  passwords and passkeys, team invites, the weekly and the daily email are
  rewritten and redrawn: the subject carries the news, the line after it in an
  inbox adds to it, and nothing is said twice. Dates read as people say them
  ("4 October, 11:40 UTC"). An email that only confirms what you did yourself
  says first that there is nothing to do.
- The end of an incident says in its subject how long it lasted: "Resolved:
  OpenAI, after 20 minutes".
- The daily email names the services it is about in its subject, and shows each
  alert as a name with what happened beside it.
- The weekly email names the service that had it worst in its subject, and is
  easier to scan: each service stands out, with what happened under it. It
  counts apart what began before the week, and names no worst where two are
  equal.
- An alert about one of your own services says that it is failing our checks.
  It said "is not answering", also where the service had answered with an error.
  Of a service that reports to us by ping it says that no ping came, or that the
  last one said something failed: we make no checks of it.
- After a service failed several times soon after one another, the subject of
  its recovery says how many times.
- An email or chat message gives a time of two days or more in days and hours.
- Admin's page of the weekly email shows it as its readers get it.
- **The city on the home page shows a fixed number of logos: ten on a computer,
  five on a phone.** When a service has a problem, its logo takes the place of
  one that is fine, in the colour of the problem, and gives it back when it's
  over. With more problems than places the worst come first, and others get a
  label. The buildings around them stay where they are.
- The incident lists say how bad a problem is now. Its own page still says how
  bad it was at its worst.
- The API and the answers to AI apps give an open incident's `severity_now`
  beside its `severity`, the worst it got.

Alerts in Slack, Discord, Teams and Google Chat use the same words. The fields
of a webhook are unchanged.

### Fixed

- **A problem that had eased no longer looks worse after we restart.** For about
  three minutes after each of our updates, one that had gone from a major to a
  partial outage was shown as a major outage again.

## v0.1.38 (2026-12-26)

### Changed

- **A sponsor's sign goes up with nobody in between**, once it is sold (it is
  still off). The sponsor types their website, and we check it in seconds, show
  the sign with the logo found there, and ask for proof that the website is
  theirs: a code by email to admin@, administrator@, webmaster@, hostmaster@ or
  postmaster@ at its domain, or a line on the website or in its DNS. Then they
  pay and it lights. PNG, JPEG, WebP and SVG logos are taken, and large ones are
  made smaller in the browser. The website is checked again every day, and the
  sign is dark while it fails or cannot be checked. After three dark days it
  is over and the days left are paid back, the dark ones too when we could not
  check it. A sponsor who is replaced, or who takes a sign back before it goes
  up, is paid back by itself.
- **The email about a free Pro reads like a gift.** It says why it came, until
  when, what to do first and that nothing is ever charged, in that order, and
  an answer to it reaches a person.
- **Admin shows an email as its reader gets it.** Giving Pro for free, and
  writing to people, showed the plain text of an email; now the email itself is
  on the page before it goes, with its plain text one press away.
- Giving Pro for free has room for a few words of your own, which go into the
  email, and buttons for one, three and six months and a year.

### Fixed

- Emails keep their width in Outlook on Windows.
- The end of an incident is when the problem was first gone, also where we
  restart before it closes, and not earlier than the last of the parts that
  xAI's page dates apart. One whose problem went away and came back is no longer
  shown as over after a restart.
- Where a problem seems to be over, we say when our first reading without it
  was, and no longer how long ago that is: there may be readings we missed.
- A long list of affected parts is folded on an incident's page. Where a page
  names more parts than we keep, the rest are counted as "at least", and the
  monthly report's files count them too.

## v0.1.37 (2026-12-26)

### Fixed

- **We quote a company only for what its page said.** For some pages that show
  a problem but name no incident, we wrote that the page had listed an incident
  under words of our own for its state, such as "Partial outage". Those
  incidents, those of the last 90 days too, now say that the page reported a
  problem. The same holds for a page that covers several products.
- The time at which we first read such a page is no longer given as a start that
  the company stated.
- The monthly report says that services "posted" an incident only where every
  one it counts was named by the company's own page.
- Where such a page shows which of its parts have the problem, the incident
  names them from now on.
- Where xAI's page dates the parts of one incident apart, we take the earliest as
  its start.
- On Get alerts, "Pick at least one service first" goes away once one is picked.
- "Another AI app" has a plus as its sign, no longer "An".

## v0.1.36 (2026-12-26)

### Added

- **The Grok app is a service of its own.** xAI's status page lists the app's
  problems on the web, iOS and Android apart from its API's, so
  [/status/grok](https://opensi.health/status/grok) now shows them, with
  alerts, a badge and a history of its own from today. "Is Grok down?" is
  answered there; until now it said that we could not see the app.

### Fixed

- An incident that xAI's page files once for each part it touched, such as the
  web and the phone apps, is one incident and one alert from now on. It could be
  shown several times, for Cursor too. It is over once it is over for each part.
- Where an open incident has eased, the sample alert on the home page says the
  level it has now, and the incident's own page says "Major outage at its
  worst". The alert used to give the worst level as if it still stood.

### Changed

- **Pages open faster, most of all when many are asked for at once**: a page
  that is made anew takes about a third of the work it did, and one that was
  just made for somebody else goes out ready compressed.
- **The program needs at least 80 MB less memory.**
- The status page, badge and feed (`/rss/grok.xml`) with "grok" in their address
  now are the Grok app's. Those of the API have "xai". Alerts you set up for xAI stay as
  they are, and do not tell you about the app: add Grok for that.
- When many people open one page in the same moment, as in an outage, it is
  made once and all of them get it.
- The calendar of problem days is made at most once in ten minutes. It shows no
  status. Every page that does is still at most 15 seconds old.
- Pricing says how many of your own websites and APIs each plan watches, and
  that an email about them goes out at once on every plan. About, Guides, the
  page about our checker and `llms.txt` speak of watching your own website too.
- An address typed on the home page is filled into the sentence for the app you
  connect.
- When you come to sign in from an app, or to have a website watched, "Create an
  account" stands at the top.

## v0.1.35 (2026-12-26)

### Fixed

- **Partial outage where a provider's own page says that part of it works.**
  Mistral's page marked an incident critical while six of its parts were partly
  out and ten were up, and we said Major outage. Where a page lists its parts,
  some have a problem, none is fully out and one or more is up, we now say
  Partial outage at most, for the service and for the incident. Docs or a website
  that are up don't count for that, and where a page also lists other companies'
  parts its own mark stands. An incident that was shown as Major outage
  keeps that as its worst.
- The methodology page says rightly how a title with only "outage" or
  "downtime" is read: as Partial outage.
- The weekly email's waitlist page says that you get one email from it. It said
  that every email has a link to leave the list, which its one confirmation
  email doesn't have.
- On a tablet, an address under My services no longer breaks in the middle of
  a word.
- The admin's audit log no longer scrolls sideways on a tablet or a laptop: each row
  is shown in full.
- On the narrowest phones, the button on the page of a service we don't watch
  yet shows all of its text, and Undo stays beside the thanks for a report.
- Pressing Escape while you edit an alert takes you back to its Edit button.

## v0.1.34 (2026-12-26)

### Added

- Every email to a waitlist has a link that takes your address off the list,
  without signing in.

### Changed

- The waitlist says what you get: an email when the feature is ready, and
  before that only news about it. It said one email and nothing else. Those who
  joined before keep that promise: they get the one email, and nothing written
  to the list, unless they join again. So do the weekly email's list and the
  button in a signed-in account, whose words promise one email. The CSV export
  says who may be sent news.

### Fixed

- Under the Gemini app's name, a status from our own calls says that they are to
  the Gemini API.
- The city on the home page no longer tries to draw before it is built, which
  gave an error in the browser's console when you came back to the tab early.

### For whoever runs OpenSI Health

- **Write to people from Admin**, on `/admin/write`: to those on a waitlist, or
  as the answer to a message. The site sends it, one email for each person,
  with a preview first and a record after. Answers go to `CONTACT_EMAIL`, and
  without it nothing is sent.
- **A sponsor's sign in the city, off until `DODO_PRODUCT_SPONSOR` is set.**
  Without the setting no visitor sees anything of it. With it, one company at a
  time can pay for a lit sign with its logo in the city on the home page, marked
  "Sponsor", on a tower of its own. Paying never changes a status, a ranking or
  what is tracked, a company whose status we show can't buy it, and the sign
  covers no service that has a problem. Pro has no sponsor. `/sponsor` has the
  prices and the rules, and `/admin/sponsors` the asks, the prices, the refunds
  and a switch for all of it.

## v0.1.33 (2026-12-26)

### Changed

- The release checks run faster: the browser tests run in three parts at once,
  each with a server of its own, and more tests run at the same time. Every test
  still runs.
- Sample data is made in less than half the time.

### Fixed

- Our own model calls are named by the Gemini API, not the Gemini app, where the
  site says which models it calls and on the cards of `/fastest-llm-api`.
- The check that a service is yours closes its connection to your site when it
  is done.

## v0.1.32 (2026-12-26)

### Added

- **Compare any two services you pick**, on `/compare`, where at least two
  have figures of our own checks.
- A search that looks like an error message ("gpt 429", "overloaded_error") leads to the page that
  says what the error may mean.
- The home page names ChatGPT, Claude and Cursor under its line about what is
  happening now, where nothing speaks against them, each a link, and says which
  services we check ourselves.
- The home page and the pages of the OpenAI and Anthropic APIs and Claude Code
  lead to the page that reads an error message.
- The waitlist for Pro leads to the alerts that are free today.
- `/about` says why not just read a provider's own status page.

### Changed

- **Fewer things in the menu.** The top of a desktop page has Services,
  Incidents, Error help, Pricing and, where this site takes websites, Add your
  app. The rest is under More, under names that say what they hold: "Who uses
  whom", "Monthly report", "Fastest API", "Model changes", "Connect your AI",
  API, Guides and "Talk to us". The logo is the way home.
- On a phone, Error help takes the place of the map in the bar at the bottom,
  and the first button is Home.
- **The footer lists more pages**, among them Error help, the problem days and
  the comparison of two services.
- **One page of guides.** Guides and use cases are on `/guides`; `/use-cases`
  leads there, and the page of each use case stays where it was.
- `/status`, `/outages`, `/uptime`, `/latency`, `/errors` and `/alternatives`,
  each a bare list of links, lead to the page that answers the same question.
- The page of alternatives gives each service's uptime and speed once, each
  with its name.
- Rankings and comparisons are of the Gemini API, by our own calls alone. A
  comparison with it counts only the incidents our own checks saw, on both sides.
  Google's status page is about the Gemini app, and stays on the app's pages.
- The home page calls an incident "just ending" where the service is fine
  again, not "open", and it leads to setting up alerts.
- **Alerts is calmer.** The bar for several alerts at once shows only after you
  tick one, and on a desktop it stays in sight as you scroll. Search and filters
  show for more than eight alerts, or while a filter is set. The Type column
  shows only when there is a model drift alert.
- The Overview shows your own lists before the offer of the weekly email.
- A list of up to eight of your own services has no search above it.
- "Your own calls" has one empty state, not two, and the link to Channels on a
  service's page reads "Test your channels".
- The terms speak of offers only while one is on or an offer's price is still
  paid.
- The email about a new password also names passkeys and "Continue with GitHub"
  among what to check.
- The email about a free Pro counts in the day's emails.

### Fixed

- The rank numbers of a ranking are no longer in a tall box.
- A copy button that the browser refuses says "Couldn’t copy" and marks the
  text beside it, to copy by hand. It said nothing before.
- A list opened near the right edge of the screen stays on the screen.
- On a phone, the two filter lists of your alerts share a line, and a set-up
  step shows its button before "How to".
- "Select all" is no longer offered where your plan has no room for all of them.
- Open messages about billing, an account or security from before v0.1.31 are
  listed as waiting for a person. None is emailed.
- Activity says when an email about a way of signing in could not be sent, or
  when we could not confirm that it was.
- `/admin` counts a yearly plan whose price is not known by the year.
- `make test` allows 40 minutes.

## v0.1.31 (2026-12-26)

### Added

- **An email address and a password** sign you in, beside Google and the link by
  email. "Create an account" makes a strong random password at one press, or
  takes your own: at least 10 characters, and not one that is easy to guess. An
  account opens once its address is confirmed.
- **Password** in Settings sets one for an account that has none, or changes it.
  "Forgot password?" sends a link and then asks for a new one. Setting a password
  signs you out in every other browser, and we tell you by email.
- **Passkeys** sign you in with your face, your finger or your device's PIN. Add
  one in Settings and name it; the sign-in page then offers it in the email
  field and under the form. Adding or removing one takes a fresh sign-in or
  your password, and we tell you by email. Removing one signs you out in your
  other browsers.
- **"Continue with GitHub"** for those who run their own instance: it is there
  once `GITHUB_CLIENT_ID` and `GITHUB_CLIENT_SECRET` are set. It goes by your
  primary confirmed address. An account that is there already is linked after
  the usual sign-in email, or from Settings. Linking it there, or removing it,
  takes a fresh sign-in or your password, and we tell you by email. Removing it
  signs you out in your other browsers, and it is linked again only from
  Settings.
- **Talk to us** (`/contact`), from the menu, the foot of the page, the pricing
  page, the sign-in page and error pages: a question, a fault, a larger plan or
  working together. No account is needed. The message goes to the people who
  run the site: it is listed on `/admin/issues`, and emailed to `CONTACT_EMAIL`
  where there is room in the day's emails.
- **An operator can give Pro to somebody for free**, up to a last day, from the
  waitlist or for any address (`/admin/free-pro`). It starts when that person
  signs in with the address. There is no card and no charge: after the last
  day the team is on the Free plan, nothing it set up is deleted, and the
  dashboard says so 14 days ahead. A paid plan is never touched by it. The
  operator sees the whole email about it before it is sent.
  `FREE_PRO_LIMIT` (10) is how many may have it at once.
- **Offers on Pro** (`/admin/offers`): a lower price for those who start within
  its days, for everybody or for the people who have a link. The pricing page,
  its questions, the refund page, Billing and the checkout all name the same
  price, and next to it the last day, how long it stays and the full price.
  After the last day the full price is back by itself. One offer is ready as a
  draft; nothing is offered before an operator turns it on.
- **The lowest price of Pro is set on the same page**, and starts at $9 and $79.
  No offer and no checkout goes below it. Beside it stands what is left of it
  after the payment provider's fee. An offer that is on, and people who pay,
  keep their price when it changes.
- `PRO_PRICE_USD` and `PRO_PRICE_YEAR_USD` set the full price. Empty keeps $9
  and $79.
- **Billing says what a subscription costs**, and for how long.

### Changed

- **A new sign-in page.** It says what you are signing in for, and stands
  beside the city of the home page; on a phone the form is a sheet under it.
  The page after it shows a large field for the code and a link to your inbox.
  A link that no longer works says so, and the same page sends a new one.
- The emails have the look of the site, and the sign-in email shows its code
  large.
- **`/admin` starts with what needs you**: the server at its limit, checks that
  stopped or start late, results that are not saved, a refused key, a message
  that waits, a payment that failed, an alert that did not go out. A provider's
  own incident stands under "Going on now". "Busy times" says where the
  processor's time went when the server was at work for long.
- **Before checkout opens, the payment provider is asked what it will charge.**
  When that is not the price the buyer saw, they see the true one first and
  decide. When the provider does not confirm the price, checkout does not open,
  and the buyer is asked to try again in a minute.
- Monthly revenue on `/admin` adds up what each subscription was sold for,
  and after an offer's years the full price. Once the full price is raised, a
  plan whose price is not known is left out, and the page says how many.
- An offer needs Dodo Payments to be the only provider that sells Pro. The
  other providers' checkouts open at the full price.
- The line about Pro in the daily email names no price while an offer runs.
- A payment is matched to a team by our own checkout. One it does not match is
  logged and emailed to `ADMIN_EMAILS`. So is a team that pays for two
  subscriptions.
- When you confirm a new alert address, we email your sign-in address to say
  where alerts went, where they go now and how to undo it.

### Fixed

- The weekly email's switch on the Alerts page works again.

## v0.1.30 (2026-12-26)

### Added

- **A service's page opens on the answer.** What is wrong and since when stands
  first, beside the last 24 hours as a tower: one floor for each hour, in the
  colour of what that hour had. It takes the place of the hourly bars.
- **Undo.** Alerts or a channel you removed can be taken back for ten minutes.
  An alert you put back or change during an outage tells you of that outage,
  unless the channel heard of it already.
- **Names for channels**, such as "On-call Slack".
- **"Sent alerts"** lists what was sent and how each one went. One that did not
  arrive can be sent again for three days.
- **A time zone** in Settings, for every time on the signed-in pages. The
  public pages and the emails stay in UTC.
- **Another address for alert email**, confirmed from a link sent to it.
- **Delete your account** in Settings. It lists what goes before it asks.
- **Add your app**, for those who run their own instance and set
  `SITES_PUBLIC=on`: anyone can add an app at `/add`, and it gets a public
  page and a badge. It is off by default. `SITES_MAX` says how many pages are
  kept at most.

### Changed

- The list of services shows what has a problem first, then every service by
  its logo. The switch between list and grid and the "problems only" box are
  gone: the first section is that list.
- Setting up alerts asks its two questions side by side, with logos.
- The pricing page says the same in fewer lines.
- **An incident's page shows what the provider posted**: every update in its
  own words, with its time, and a link to the incident on the provider's page.
  Our own readings are still there, under "How we recorded this".
- **The times people were affected**, where the provider states them in its
  page's fields or in one plain sentence we know.
  A period that fits the incident is then its start, end and duration on every
  page, and is what a report counts. Otherwise the times are the provider's, and a time
  that is only when it posted is called that.
- **The incident list is grouped by day and can be narrowed** by service,
  category, severity and dates. One incident of a shared status page is one
  row that names the other services the provider names.
- **The signed-in pages have the new look.** Overview, Alerts, Checks, Team,
  Billing, Settings and the sign-in pages share the public pages' type, colours
  and logo, in a light and a dark theme, and lists show each service's own logo.
- **The overview starts with what needs you**: a payment that failed, a website
  or API of your own that does not answer, then the services you watch.
- **An alert can be changed in place**: what it alerts from, and which channels
  it goes to. Until you choose, it goes to every channel of the team.
- **A check we run with your key** (paid plans) calls the provider from our
  server with the key you stored for it.
- Leaving a team also removes your email channel there.
- Alerts go to members. A channel to someone who has left the team stays in
  the list, marked "Not sent", until the team removes it.
- Billing says when a plan was cancelled and until which day it stays, and
  when a payment is late.
- A plan cancelled before this release is read from Dodo Payments when the
  Billing page is opened or the account is deleted.
- An account cannot be deleted while a payment is not confirmed yet, for up to
  24 hours. A payment for a team that does not exist is logged and emailed to
  `ADMIN_EMAILS`.
- An alert email to another address for alerts has a link that stops alerts to
  that address without signing in. Each person whose alerts it moves is emailed
  at their sign-in address, and the activity log says the link did it. A later
  confirmation of an address is not undone by an earlier link.
- Sign-in emails, links that confirm an alert address and the weekly email's
  confirm email are counted together for one network's daily limit. An email
  that could not be sent is not counted.
- Links that confirm an alert address, and invitations to a team, have a limit
  for each day and come out of the day's emails. A person invited past the
  limit is added, and the page says that no email was sent.
- Keeping and removing submitted websites is written to the activity log.

### Fixed

- **A word in the body of a feed's notice is no longer read as a major
  outage.** "The dashboard may be unavailable for some users" was. The title or
  the text says it of the whole service, such as "the API is down" or "the
  whole platform is facing a major outage". "Outage" or "downtime" in a title
  is by itself a partial outage at most, and "some instances are unavailable"
  is too. Another company's outage, or the status page's, is no outage of the
  service. "Down" or "unavailable" in a title is a major outage only where the
  title is about the whole service: "Dashboard down" is not.
- **A time people were affected is left out where its end is in doubt:** the
  provider opened the incident again, wrote that it was still investigating
  after that time, or gave a second time in brackets that does not agree.
- **An incident of one route of a gateway is read as that in more titles**,
  such as "Microsoft Azure is down on OpenRouter". A route is named only when
  it is a provider we know: "Login upstream is failing" names none.
- Settings names each way to sign in, and Activity says "check", as the other
  pages do.
- For those who run their own instance: a server stopped in the middle of a
  migration starts again.
- With `SITES_PRIVATE=on`: an alert about your own website that a channel did
  not take is sent there again, and never after the one that says it is
  answering again.

## v0.1.29 (2026-12-25)

### Added

- GitHub's mark at the top of every page, beside "Sign in", and "Source on
  GitHub" in the "More" menu on a phone and a small tablet. The foot of the
  page has a line for whoever wants to give the project a star.

### Changed

- **A shorter weekly email in a busy week.** With more than three incidents it
  tells the three worst in full, gives each other service one line, and links
  the list of all of them. One incident that several services share on one
  status page, with the same times, is told once.
- When we had no readings for part of a week, the subject says so.
- Your mail program can offer its own unsubscribe button for the weekly email.
- Long addresses wrap in our emails on a narrow screen.

### Fixed

- The home page has "Get alerts" at the top again.
- The home page on a phone: long names and statuses of services stay inside
  their place.

## v0.1.28 (2026-12-25)

### Added

- **A new home page.** It says which services have a problem, in words and as
  a city at night: one building for each service, lit while it is fine, with a
  light over it while it is not. The best-known ones carry their logo.
- Claude, ChatGPT and Cursor on the home page: one press opens the app with
  OpenSI Health filled in, or with the address copied where it can't be.
- **Add OpenSI Health to the AI app you use.** The new page `/ai` asks which
  app you use and shows its one step.
- The weekly email has a page of its own, `/weekly`.
- The sign-in email has a code beside the link, for when you read your mail
  on another device.
- **Problem days.** `/problem-days` shows every day of 2026 on which Claude or
  OpenAI had a problem notice open on its own status page, with a link to each
  notice and the rule for what counts.
- **Is it down, a limit, or you?** `/down-or-me` reads an error message from
  Claude or OpenAI in your browser and says what it likely means, with the
  company's own page. The message is never sent to us.
- **Every service shows its own logo.** For those who run their own instance:
  `LOGOS_OFF` takes logos down without a new build. The logos belong to their
  owners; see `docs/LOGOS.md`.
- **Report an issue.** Tell us that something is wrong, missing or unclear at
  `/report-an-issue`, linked from the footer of every page. It is one box and
  one button, with no account, and the page you came from is filled in. What
  you write is never shown on the site and changes no status.
- **Operators read them at `/admin/issues`**: filter, search, select many,
  close, open again, or remove for good. The overview shows how many are open.
- **Error names in the company's own words for DeepSeek, Azure OpenAI and
  Claude Code**, with the page each was read on.
- The error pages of Anthropic, OpenRouter, AWS Bedrock, DeepSeek and Azure
  OpenAI say which of two similar errors you have, such as a 529 or a 429, and
  how long to wait.
- **How uptime is counted**, a page on why two uptime figures don't compare.
- A service's status page can be read as text: add `.md` to its address.
- For those who run their own instance: `OPENAI_APPS_CHALLENGE` and
  `MCP_REGISTRY_AUTH` show the proof that OpenAI's plugin directory and the MCP
  Registry ask for.

### Changed

- The home page is much shorter. The list of all services, the reports and the
  map keep their own pages.
- Reading the status pages takes less processor time and memory.
- "Suggest a service" writes to the same list as reports. Earlier suggestions
  are copied there.
- Sign-in emails and the weekly email's confirm emails have a daily limit for
  each address and each network. A sign-in link opened in another browser than
  the one that asked shows a "Sign in" button first.
- The privacy page says what a written report holds. An address counted for a
  limit is forgotten once its time is over, also when nobody else comes.

### Watching your own website

- **Off until `SITES_PRIVATE=on`.** Everything in this part is for people who
  run an instance and set it. It is off by default.
- **Watch your own website or API.** Type its address at `/watch`: the first
  check shows on the page at once. Then say where to tell you, by email or
  with Google, and we check it every 5 minutes and alert you when it stops
  answering and when it answers again. Free for 20 websites and APIs. Only
  you see them.
- Type your own app's address on the home page, and the answer, and the
  question where to tell you, come in the same place.
- **The same from the AI app you use.** Say "watch myapp.com and tell me when
  it breaks" in Claude, ChatGPT, Cursor, VS Code, Codex, Claude Code and
  others. Our MCP server has four new tools, `watch`, `my_services`,
  `stop_watching` and `send_test_alert`, which ask you to sign in once; there
  is no key to copy. The tools that were there need no sign-in, as before.
- **Is it my app or the service it uses?** Say which services your app uses,
  and each alert says what they report at that moment.
- Alerts about your own websites go by email at once, on Free too: up to 4 a
  day there, 20 on Pro and Team. The last one of the day says so. Slack,
  Discord, Google Chat and webhooks have no daily number. Several alerts of one
  team within a few minutes come as one message.
- "Send a test" on each website's page, and the list of the apps you
  connected, each with a Disconnect button.
- With it on, the MCP guide, the API page and the privacy page say what an app
  you connect can see and do, and what the new cookies are for.

## v0.1.27 (2026-12-25)

### Added

- **A monthly report has its incidents as a file.** `/reports/<month>.csv` has
  one line per incident: times in UTC, whose they are, the provider's own mark
  and the level we show, and whether it was already open, long-running or opened
  again.
- A monthly report lists the longest outages of the month.

### Changed

- **The monthly report is easier to read.** The month stands alone as the
  heading, one line under it says how many services and incidents, and
  everything about how the figures are made is in one note at the foot. On a
  phone each service is one short entry.
- Page titles are shorter and never break inside a date, a number or a name.
- "Continue with Google" shows Google's logo.

### Fixed

- A service whose status page can't be read at the moment a month's report is
  made keeps its row and its incidents. While the month runs, the page says how
  many services have no status at that moment.
- The refund page promises no free trial before Pro can be bought.
- The privacy page names everybody who handles data for us.
- Signing in for email alerts says that Slack, Discord, Google Chat and
  webhooks need no account, and the webhook step says that a code comes first.
- A day we could not read is shown as "No data", also when a minor notice falls
  in it.
- The overview counts a service by the status its page shows.

## v0.1.26 (2026-12-25)

### Added

- **“Is this your service?” on every service’s page.** Show that the domain is
  yours, with a DNS record or a small file, and you can send corrections. The
  page then says that somebody in control of the domain confirmed it. A claim
  changes no status and no place in a list, and nobody can pay for one.

### Changed

- The badge code’s link now ends in `?utm_source=badge`, so that we can count
  visits from badges. Badges already in place keep working.

## v0.1.25 (2026-12-25)

### Fixed

- The overview counts problems only among the services with a status, and says
  how many have no data.
- Billing names the payment company as it writes itself.
- An outage page counts the incidents that are open now.
- Just after a restart, a page no longer names an incident that is over as the
  one the provider's status page lists.

## v0.1.24 (2026-12-25)

### Added

- **Alerts without an account.** Pick up to three services, press Slack,
  Discord or Webhook, paste the address and a test arrives. Each message in
  Slack, Discord or Google Chat has a link that changes or stops the alerts. A
  webhook of your own first has to answer with a code we send it. Alerts that
  were stopped are deleted after 90 days.
- **Buttons that add OpenSI Health to Claude, Cursor, VS Code and Kiro**, on
  the MCP guide, and one-line commands for Claude Code, Codex and Gemini CLI.
- For those who run their own instance: "Add to Slack" and "Add to Discord",
  once an app of yours in each is set (`SLACK_CLIENT_ID`,
  `SLACK_CLIENT_SECRET`, `DISCORD_CLIENT_ID`, `DISCORD_CLIENT_SECRET`).

### Changed

- "Alert me about …" on a service's page opens the setup page with that
  service ticked, instead of the sign-in page. Email still needs signing in.

## v0.1.23 (2026-12-25)

### Fixed

- **After a team goes back to Free, the dashboard says what is not sent.** An
  alert beyond the plan is marked "Alert not sent", and the overview counts
  only the services whose alerts are sent.
- Checks and API keys made on Pro stay listed after that, and can be removed.
- A late payment in Dodo's grace period is recorded, and the team keeps Pro.
  The dashboard says the last payment failed, with no "Paid through" date.
  A late notice of it no longer brings back a plan that has ended.
- While a subscription is on hold after a failed payment, the Billing page
  points to its payment method and does not sell a second one.
- A model drift alert that is not sent says that it needs Pro.

## v0.1.22 (2026-12-25)

### Fixed

- **The home page says where readings come from more exactly:** official
  status pages. A few services are read from the page of the company that
  runs them, not from a page of their own.
- The methodology page no longer mentions a "Coming soon" list, which is gone.
- A monthly report says "already open on" for an older incident that had
  begun before we started watching, not a start date we do not know.
- An outage page says that our own checks can open an incident only for a
  service that we check ourselves.
- **What an incident lasts into a later month is counted there.** An outage
  page no longer gives a month more hours of trouble than it has, and says how
  long an older incident ran into it.
- An incident that is over is no longer called ongoing, and an incident's page
  says its start once.
- A long-running event of one region names that region alone.
- The points of a model's speed chart stand at their own time on the axis.
- The card to embed fits the frame its snippet asks for.
- The report's table is easy to read on a tablet, and four numbers in a row
  stack without an empty box on a phone.
- Labels over the lights on the first page stay on one line.
- The guides and use cases no longer end their trail in their own name.
- The cookie notice keeps its two buttons together on a phone and leaves room
  for the last line of a page.
- The badge shown on a page has the colours of the real badge, in the dark
  theme too, and on a phone the map's first view has no text over text.

## v0.1.21 (2026-12-25)

### Changed

- **Every block of a page starts and ends on the same two lines** on a wide
  screen. Lists and tables that stopped halfway now use the whole width, and
  a page to read, such as methodology or a guide, stands in the middle.
- **What we track is called a service everywhere**, also in the menu, where
  "Tools" is now "Services". The addresses stay the same.
- **The home page has less small print.** The number of problems is said once,
  a problem that lasts for weeks in some regions names the service it is of,
  and the three cards keep their distance from the panel above on a tablet.
- The box to suggest a service says what it is for above the field.
- **Nothing is said twice.** The breadcrumb no longer ends with the name of
  the page under it, a past incident is not also called "Resolved", an open one
  has one icon, a list under a heading does not repeat the heading in each
  row, and no box over a row or a source says the words already there.
- A row in the list of services is one line for the name and one for the
  source. The 30 days are on the service's own page.
- The page for a wrong address starts with the search.
- Two services side by side show the same lines in the same places, with a
  dash where one has no figure.
- The header's search is on the comparison pages too.
- Links, rows and tables that answer the pointer do so in one way.
- **The signed-in pages are tidier.** Buttons end every row on one edge,
  fields, cards and headings line up, and on a phone names and addresses have
  the whole width.
- **The visitor's address can be read behind one or more proxies.** For those
  who run their own instance: `CLIENT_IP_HOPS` is the visitor's place in the
  header, counted from the right, and `/admin/config` shows which number is
  right. If `CLIENT_IP_HEADER` is already `X-Forwarded-For` and your proxies add
  more than one address, set it too.

### Fixed

- The error tables leave a cell empty, and out on a phone, where the provider's
  page gives no meaning or suggestion.
- On a phone "ago" and a tier's name no longer stand alone on a line, long
  names wrap instead of being cut, and the map's legend is clear of its edge.
- The footer reaches the bottom of a tall screen on a short page.
- **A status page we read only a part of is named by that part.** Replicate's
  page no longer says that Cloudflare reports no problem while another part of
  Cloudflare's page shows one.
- A day in a service's history holds only its own part of an incident that
  runs over midnight.
- The guides, the API description and the feeds say what works today.
- An incident that is recovering is counted to when its page first showed no
  problem, so its length no longer drops when it closes.
- **A failed check of ours is called a check.** Where we only test that a
  service answers, its pages, incidents and alerts no longer say that calls to
  a model failed.
- An alert says each fact once, and a feed names only the sources we read.
- The menu on a phone lies over the cookie bar, which hid its last links on a
  first visit.
- A guide's Copy button stands under its code again; it covered the last line.
- The overview tells a drift alert from a status alert, and "Get set up"
  counts every step you have done.

## v0.1.20 (2026-12-24)

### Changed

- **The end of the Tools page is shorter.** The box to suggest a service is
  right under the list, then the folded "Is it down?" checks, then the footer.
- The Tools page no longer lists services we have no status source for.
  Searching for one says so and links to its page.

## v0.1.19 (2026-12-24)

### Changed

- **The home page says what the site does.** The first screen is a headline,
  one line, the search and then the answer. Under it are three things to do:
  check a service, get told when one breaks, and ask from your own app or
  code. The paragraph about how we measure is on `/methodology`, one link
  away.
- **The home page is shorter.** After the first screen it has one list of
  problems, the most watched providers and one block about alerts. A provider
  with a problem is named once below the first screen, with its incident and
  when it began. What ended in the last 24 hours is one line, and long-running
  regional events are one line with a link to their list.
- **The block about alerts says what you get:** an alert when a service you
  use has a problem and again when it recovers, free for up to 3 services. The
  weekly email is folded under it, and there is one button.
- **An incident that is still open is listed or counted.** When a provider's
  status shows no problem but its page still lists the incident, when the page
  can't be read, or when a provider has a second one open, it has a row of its
  own under "Problems now".
- **Nothing was dropped, some things moved.** The provider cards with our own
  figures and the gateway tabs are on `/fastest-llm-api`, now linked in the
  footer. The README badge is on `/docs/api`. The questions are on
  `/methodology` and `/about`. "Popular checks" are links in the footer. What
  we noticed first is on `/incidents`.
- The Channels page says when a channel has nothing to send because no alert
  is set.

## v0.1.18 (2026-12-24)

### Added

- **The time we had no readings is said.** Until now only the hourly graph of
  a status page said it, for the last 24 hours. It is now on the monthly
  report, a service's monthly page, the day's text on the bars, the incident
  list and the weekly email. A stretch counts from 10 minutes, or from three
  missed checks where that is longer.
  Uptime figures are unchanged: they are made of the checks that ran, so time
  without one was never counted as up. The record reaches back to the oldest
  minute rows held when this version first starts, about three days, and the
  pages say from what day it runs. The database gets one new table, `unread`.

## v0.1.17 (2026-12-24)

### Changed

- The API docs and `/llms.txt` start with what needs no key: `GET /status`
  and the MCP server, with setup to copy.
- The error pages for OpenAI, Anthropic, Gemini, OpenRouter and AWS Bedrock
  give each provider's own error names, with the source and the date read.
- Those five are the error pages offered to search engines. The others still
  answer and are linked from `/errors`.
- The container image runs on arm64 as well as amd64.
- Building needs Go 1.27.5 or later.

## v0.1.16 (2026-12-24)

### Fixed

- **The "More" menu when signed in.** "Sign out" now lines up with the rows
  above it and has their color, weight and height, on a phone too. On a wider
  screen the menu starts under the word "More".
- **Hover boxes are no longer cut off.** They stay inside the window and below
  the header, and no longer run past the edge of a list.
- **The small provider cards on the home page are all the same height.** Each
  shows the name, the status and any incident. The 30-day bars, the source
  and the last check are on the provider's own page. Lines divide the cards
  again.
- **The name of an open page is no longer repeated above its heading**, as
  "Map" was on the map page.
- **Questions fill the width of their page** instead of stopping part of the
  way across.
- **The panel beside the map has its whole edge** in light theme.

## v0.1.15 (2026-12-24)

### Added

- **96 more services: 199 in all.** They sell AI, or AI products run on them:
  model makers, inference and GPU clouds, coding tools, apps, voice, image and
  video, agent tools, and cloud and data platforms. Each is read from its own
  official status source. Of the 142 planned, 46 are left out, most because
  their reading was wrong or unclear or because they are not close enough to
  AI; `docs/DECISIONS-catalog.md` has the reason for each. A new service's
  status page is in `/llms.txt` from the start, and in the sitemap once it
  holds an incident, a check of ours or a quoted source.
- **A weekly look for new AI services.** A workflow reads open lists and
  official status pages, and leaves what it finds on the `finder/results`
  branch for a person to check. It adds nothing to the site.

### Changed

- **With several services down, the home page names two and counts the rest**,
  inside the answer, so the search stays on a phone's first screen.
- The history kept in memory for a service we know only from its status page
  is about a quarter of the size.
- The two letters beside some names changed, because no two services share a
  pair while another is free.

## v0.1.14 (2026-12-24)

### Added

- **A switch for the weekly email**, on Alerts and in Settings. Until now only
  the form on the home page could add anyone, so signing in did
  not. It is off until you turn it on, it is offered once, and it needs no
  second confirmation. The unsubscribe link in each email turns it off.

### Changed

- The confirm and unsubscribe links of the weekly email open a page with one
  button, and only the button acts, because mail programs can open links by
  themselves.
- The weekly email quotes the provider's page and then says what we show it
  as, in the sentence the incident's page uses; an incident we measured has
  the word the list of incidents gives it. A start or an end that is our
  own reading is called that. An incident that began before the week and was
  open in it is listed apart from those that started in it. No weekly email is
  sent before the server has read its history after a start.
- For those who run their own instance: `/admin/digest` says what became of
  the latest slot, how many tries failed, and why nothing went out. The log
  has one line for a slot with nobody on the list.

### Fixed

- **A long email address or name no longer makes a signed-in page scroll
  sideways.** On a phone it wraps; on a wider screen a table too wide for its
  box scrolls inside it.
- The weekly email uses at most half of the day's emails, so alerts always
  have the rest.

## v0.1.13 (2026-12-24)

### Changed

- **A new look for the public pages.** The home page, tools, a service's
  status, incidents, the map, reports, pricing, the API docs and methodology
  share one layout with more room between parts, a light and a dark theme
  that follows the device, and no sideways scroll on a phone. Signed-in pages
  keep their layout.
- **The home page answers first.** The three names of the question, the answer
  for all services and the search come before anything else. What a page has
  said once it does not repeat: with nothing down there is no second "nothing
  is down". A phone leaves out the parts that repeat others.
- **Where a status comes from is said in words** in the tools list, with when
  it was read, in place of the letters M, A, O and R.
- Sign-in and "check your inbox" have the new look.
- On a phone links in a row wrap instead of running off the screen.
- On a phone every button, menu, form field and link that stands on its own
  is at least 44 px tall; a link inside a sentence is the height of its line.
  On a wider screen most are 36 to 40 px.
- A row in the tools list names the category, not the product.
- The 3D map follows the page's theme.
- A new logo: four bars, one out of line. The dot beside our name looked
  like a live status.
- **The map shows which way each link runs.** An arrow points from a service
  to what it uses, and the small lights travel the same way. It does so also
  where a level line is seen end-on.
- **Gateways have a floor of their own** in the 3D picture, above the models.
- **Each link is titled with both names**, the user first, such as "Part of
  Notion uses Anthropic". Vercel AI Gateway is said to be able to send Claude
  requests to a provider, not to use it outright.
- **"Can use" is not "uses".** Where a source shows only that a service can
  use a provider, the titles, counts, lead lines and headings say so.
- **Some links are said more narrowly.** Anthropic on AWS, Baseten and
  LangSmith on Google Cloud, Cursor on OpenAI and Azure OpenAI on Azure are
  now "part of", with the part their source names.
- **A note beside a quote** names the product, or says whose page it is, where
  the quote does not.
- What get_impact says of what a provider itself uses has the same titles,
  words and notes as the rest.
- A link a service named as the cause, with no other proof, says so once.
- **New words of proof for the three Claude routes of Vercel AI Gateway**,
  from the example of a chosen provider order on its documentation page.
- The map's title is "Who uses whom" (it was "What runs on what").
- A service's page heads its list "What it uses" (it was "What it runs on").
- The impact API gives `can_use_only` and `note` on a link that has them, and
  `/api/v1/services/{slug}` gives `can_use_only` too.
- **The Contribute page asks for an email.** The form is gone where the site
  has a contact address.
- The locked "Your own calls" and "API keys" pages no longer name a number
  that the Pro card does not.

### Fixed

- **Time we could not read is not called time without a problem.** After a gap
  in our own readings the hours of a service page say "No data", its headline
  says "No problem recorded", and the note says how long the gap was.
- **One count of providers.** A status page that gives no status is not in the
  number of pages we read, as its provider is not in the list beside it.
- **A service we track is never called untracked.** While nothing about it
  could be read, its page says so and answers 503, not 404.
- **The service you came for is kept through sign-in**, also when you are
  signed in already or need a second link, and the list opens with it ticked.
- **The Alerts and Channels pages say what is sent**: problems and recoveries,
  and that nothing is sent when no channel is left.
- A list of incidents says once that start and length are as posted on the
  official page, and a row for which that is not so says what is ours.
- The privacy page says that a newsletter address is stored when you enter it.
  The report page offers the weekly email as it is.
- "Report a problem" is on the home page also when no model provider has
  trouble.
- **A total outage alerts on a busy status page too.** When a Better Stack page
  says it is down and every part it monitors is down, the open report of that
  downtime counts as a major outage. It opens as one at the second reading that
  shows it, even after many small incidents that hour.
- **A month's list of days says what it holds.** It is headed "Checked days
  with a problem": it lists the days our checks cover that had a failed check
  or a status other than operational, so one can read 100.00%. A day only the
  official page reports on is not in it.
- **A provider's page that quotes a past outage is offered to search engines
  again.** "What is affected" pages that quote a company's own notice naming
  the provider as the cause are indexed and in the sitemap, though we recorded
  no incident that names it. Today those are the pages of AWS and Cloudflare.
- **One sentence for how bad an incident is.** "We show it as major outage.",
  "We show it as degraded now, major outage at its worst.", or "The provider
  marks it minor; we show it as degraded." A list reads "Minor (provider's
  mark)".
- **An end we worked out is called our own reading**, and nothing is said of
  what the official page gave.
- **The test call's interval is said the same everywhere** ("one model call
  every 24 h").
- **A page that monitors nothing is not read as a clean record.** Such a
  service is not said to have had no incident.
- **Each long-running event keeps its own title and start.** Two events on one
  page are two incidents. The API and MCP add `long_running_events` when more
  than one is open.

## v0.1.12 (2026-12-23)

### Changed

- **Search engines are offered fewer pages that repeat each other.** Outage
  histories with no incident, most error code pages and "What is affected"
  pages of a provider that no incident we recorded names as the cause now say
  noindex and are not in the sitemap. So is the status page of a service we add from now on, until
  it holds an incident, a check of ours or a source we quote. Every one of
  them still answers, and the lists on the site still link to them.
- **"Is it down?" pages point to the status page** of the same service as the
  main address, since both give the same answer. ChatGPT, Claude, Gemini, Grok
  and Perplexity keep a page of their own.

## v0.1.11 (2026-12-23)

This release corrects v0.1.10: what the site, the API, the MCP server and the
alerts say now goes no further than the source behind it.

### Changed

- **An incident is the provider's own incident.** Each one on a status page is
  followed by the provider's id, with its own title, severity, start, end and
  address. A second one opens beside the first. A rename and a corrected
  start are followed.
- **The provider's times are the ones shown.** The start is the provider's,
  with "we first read it at" beside it when ours is later. The end is the
  notice's own: a component that turns green no longer ends it. Where a page
  gives no end, the page says that it is our own reading. A start is never
  later than the first update or the end. Incidents that had already closed
  start at the provider's time too where we had stored it, so some lengths
  change; their titles stay. Where we had no start from the provider, the
  length says "(by our own readings)" and not "(as posted)".
- **A reopened incident continues** under the same address. The time it was
  closed is not counted, and an alert says that it is open again.
- **Two outages are related only when one company's own notice names the
  other.** Two linked services that are down at the same time are no longer
  shown as related, on the pages, in 3D, in the API or in MCP. The status,
  times and incident of a linked service are shown beside a provider only
  when its own page names that provider as the cause.
- **A cause that is in doubt is not one.** "Appears to be", "possibly", a
  question, or a correction names nobody, and a later update that takes the
  cause back removes it.
- **"Working" needs our own calls:** at least 100 in 24 hours, all successful.
  Otherwise the answer is that the provider's status page reports no problem,
  with the time we read it, or that we could not read it.
- **A provider's page is quoted**, and then we say what we show it as. Our
  labels are no longer worded as the provider's, on pages, in the API, in MCP,
  in alerts or in posts. A product that shares its company's status page
  names that company's page as the source.
- **A resolved alert names the incident that ended**, and says when the page
  still lists another one or when only our own calls still show a problem.
- An incident's text gives the page's headline and our status as they are
  now, and as they last were once it is over.
- A page that lists many incidents at once can open only 5 of them in a
  reading and 20 in an hour, and hold 20 open, the most severe first. The last
  5 of each 20 are kept for major outages.
- An incident that a page lists twice is one incident.
- **No uptime figure from fewer than 100 calls.** A check that runs once a day
  is called one test call a day.
- **Search says when we do not track something**, and offers close names only
  as other services we do track.
- Alert timing, plan and home page texts say what happens: alerts go out
  within minutes of the provider posting, and history starts at our first
  reading.
- The methodology page explains how a status page's mark becomes our status.
- "Hugging Face Inference" is now "Hugging Face", as its status page covers
  the Hub, Git hosting, Spaces and the CDN. Ten more services say what
  their status page covers.
- AWS incidents are titled with the event's own summary.

### Added

- `uptime_90d_days` in the API: how many days `uptime_90d` covers.

### Removed

- **`both_in_trouble`** from `GET /api/v1/impact`, `GET /api/v1/impact/{slug}`
  and the MCP tool `get_impact`. `incident_id`, `incident_started_at`,
  `upstream_incident_started_at` and `vendor_statement` are sent only for a
  service whose own page names the provider.
- **21 of the 66 links between services**, because their source does not
  support them or could not be opened. Others are narrowed to what their
  source says. A provider left with no link has no page.
- **The status of Fireflies**, whose feed never says when an incident ends.
  Entries that a page titles "Test incident" are no longer read, and a page
  with nothing else open and every part up reports no problem. The API leaves
  out the stored incidents of both.

### Fixed

- Updates and ends are read from Better Stack pages as those pages give them.
- A part that a Better Stack page marks "not monitored" is no longer read as
  working. A page that monitors none of its parts, as Smithery's, gives no
  status, and we say why.
- The end of an incident in an RSS feed is the date of the entry that closed
  it.
- After the upgrade, what a page already listed beside an incident we had open
  sends no new alert unless it is worse, and that incident is not said to be
  renamed.
- A model tested once a day has its own page again; the links to it from the
  drift page led nowhere.

## v0.1.10 (2026-12-22)

### Added

- **Who uses whom.** `/affected-by/{provider}` lists the services that use a
  provider such as AWS, Cloudflare or Anthropic, each with a quote and its
  source. During an incident it leads with the services whose own status
  page names that provider as the cause, in their own sentence. `/map` lists
  every provider. A service's page shows what it runs on, and the home page
  has one line when a cause is named. A cause is never inferred: with no such
  sentence the page says that nobody we track has said so. How it is read is
  on the methodology page. `/map` and each provider's page draw the links in
  a 3D view you can turn and search, with the proof for each link beside it.
  Without a script they are plain lists.
- **The same for programs:** `GET /api/v1/impact`, `GET /api/v1/impact/{slug}`,
  `uses` and `used_by` on a service, and the MCP tool `get_impact`. An alert
  gains one line, and the webhook a `vendor_statement`, when the service's own
  page names a cause.
- **An operator can hide a named cause** on `/admin`. It stays hidden.
- **Vercel** is a service of its own, read from its status page.
- **Use cases and how-to guides** at `/use-cases` and `/guides`: the first
  alert, channels, checks of your own calls, API keys, the MCP server, and
  badges.
- **Alerts, many at once.** The Add alert panel has a category filter and
  Select all. The alerts table has pages of 25, a search and filters, and
  removes or changes many alerts in one step.
- **Report a problem with any service**, from a search on the home page, and
  take a report back within five minutes.

### Changed

- **Every removal in the dashboard asks first:** an alert, a channel, a check,
  an API key, a team member, and leaving a team.
- **Google Gemini is now called Gemini app**, because its status page covers
  only the app. `/is-gemini-api-down` says that the API's status can't be seen
  unless our own checks run, and `/is-grok-down` says the same of the Grok app.
  Addresses are unchanged.
- **An incident the vendor marks minor** is listed as Minor and no longer
  colours a day.
- **An incident's page goes by the vendor's own title**, with the parts it
  names.
- **Search** goes straight to a service only on its exact name or another name
  it is known by. Anything else is listed.
- **A long-running event in named regions**, such as AWS in Bahrain and the
  UAE, is listed apart and no longer counted as down.
- **The advice on a cloud platform's page** is about a cloud platform, and
  names the region of the incident.
- **Drift scores and drift alerts are hidden** until a model has a score.
- **The Pro card, Pricing and Billing** list the same things and say the same
  about cancelling.
- **The alerts pages say when you will hear:** on Free, email is one digest a
  day, and Slack, Discord and webhooks are at once.
- On a phone, the monthly report folds the providers with no incidents.
- The alias `vercel` now leads to the platform, not to Vercel AI Gateway.
- Checks no longer follow redirects to another site.
- For those who run their own instance: a catalog of your own that leaves out a
  service named in `catalog/links.yaml` needs its own `links.yaml` too, or the
  server does not start.

### Fixed

- A maintenance announced for a later day no longer reads as maintenance
  today, and no longer hides an outage that is open now.
- A service shows no history from before we first read its status page.
- An incident already open at our first reading is dated from the provider's
  start, not from ours.
- Two alerts added at the same moment can't pass the Free plan's limit.
- The alert picker finds ChatGPT and Grok, leaves out services that nothing
  gives a status, and keeps what was picked when it refuses.
- The bars of a short history end over "Today".

## v0.1.9 (2026-12-22)

### Added

- **Many more Super Intelligence apps and tools.** The catalog has 102
  services in eight categories: LLM APIs, gateways, inference platforms,
  coding tools, apps, voice, image and video, agent and context tools, and
  cloud and data. Among the new ones are OpenAI Codex, Replit, Bolt, Lovable,
  v0, Warp, Sourcegraph, Amp, CodeRabbit, NotebookLM, Notion, Canva, Gamma,
  HeyGen, Synthesia, Deepgram, AssemblyAI, Qdrant, Chroma, Zilliz, Exa,
  Tavily, Firecrawl, Browserbase, E2B, Composio, Langfuse, Supabase, Neon,
  Upstash and ZopDev. Each is read from its official status page; `docs/DECISIONS-catalog.md` lists every source and
  the apps left out, with the reason.
- **Cloud and developer platforms:** AWS, Microsoft Azure, Google Cloud,
  Cloudflare, GitHub, DigitalOcean and Netlify, each read from its own
  status source. These pages cover many products and regions, so an
  incident is shown with the product or region it is on, and one in a
  single product or region never reads as the whole platform being down.
  AWS goes by how many regions are disrupted, Google Cloud by how many
  products an incident touches, and the others by the page's own headline.
- **Five more status source formats:** Better Stack pages, rhealth.dev
  pages, Google Workspace's and Google Cloud's incident lists, and AWS
  Health's current events (`official.format` `betterstack`, `rhealth`,
  `gworkspace`, `gcloud` and `awshealth`).
- **Mistral AI is read from its official status page**, and **Google Gemini
  shows the Gemini app's incidents** from the Google Workspace status page;
  the page says it covers the Gemini app, not the Gemini API.
- **Google Chat alerts.** A webhook channel with a Google Chat incoming
  webhook URL is sent the text Chat reads, with no signing secret to keep,
  and is listed as Google Chat.

### Changed

- **The directory is grouped by category.** `/tools` shows a few services of
  each category, those with a problem first, with a link to see all of
  them. A category page is cut into pages of 18, each its own address.
- **The home page stays short on a bad day:** it lists up to 12 providers
  with a problem and links to the rest, and offers every category.
- **On a phone, the report's Uptime cell says "Not enough calls yet"** in
  words where a desktop shows a dash with a tooltip.

### Fixed

- **An old incident link finds its service.** A link to an incident no
  longer held moves to that service's outages, or its status page.
- **Alerts for a busy service read the channels of every watching team in
  one query,** and a channel's latest delivery is found by an index.

## v0.1.8 (2026-12-19)

### Changed

- **The home page promises an alert, not an email,** when a provider goes
  down: on Free, email alerts come as one daily digest.
- **The report's month picker shows once there are two months to pick.**
- **A provider we call with too few calls for an uptime figure** says "Not
  enough calls yet" in the report's Uptime column.
- **Is it down pages say "No open incidents"** for an official status page
  with nothing open.

### Fixed

- **A model's day bar follows that model.** Only incidents filed for the
  model, or opened by our own calls to it, colour its days, so a model at
  100% is no longer shown beside an outage of the whole service.
- **The first-token chart draws no line from a few calls.** Below 5
  answered calls in 24 hours, each measured time is a dot, with no p50 or
  p95 line, and the hover names no percentile.
- **The monthly report fits a phone.** Its rows stack, each cell named, so
  Incidents, Time in incident and Worst day stay on screen.

## v0.1.7 (2026-12-18)

### Changed

- **Speed figures follow one rule everywhere.** A model's speed, on its own
  page and in the provider's latency figures, shows only once we have at
  least 5 answered calls in the last 24 hours. Below that the page says
  "Not enough data yet" and how many calls we have.
- **The monthly report shows the API check beside an official status page.**
  A provider we read from its status page and whose API endpoint we also
  check every 60 seconds (OpenRouter, for one) carries both tags, O and A.
- **About and pricing say what Free includes.** About no longer mentions
  sponsors. The pricing line says Free sends alerts for up to 3 services
  to Slack, Discord or a webhook the moment one has trouble, and by email
  once a day; Pro covers every service and emails at once.
- **Your own calls offers two equal choices:** "Run it yourself" and "We
  run it with your key", side by side (stacked on a phone), each with one
  line of help and its own button, marked Pro where it applies.
- **One set of sizes, spacing, corners and colours for every page,** with
  shared components (frames, titles, links, buttons, grids) in place of
  one-off values. The app stylesheet uses the same palette as the public
  pages. Tests now refuse a one-off value, an inline style, a colour
  outside the palette or a class no stylesheet defines.

- **A failed alert says why in Last alert:** the status code the endpoint
  answered, that it did not answer in time, refused or closed the
  connection, failed the secure connection or does not resolve. It names
  the endpoint's host and nothing else of its address.
- **The licence and its contact are links** on About and Contribute.
- **The monthly report's email box says monthly:** the report comes once a
  month, in the weekly email.
- **The privacy page's summary is exact:** we never write your IP address
  to our database, and it names who else receives it.

### Fixed

- **Signing in from /admin brings you back to /admin.** A signed-out visit
  to an admin page now goes to the sign-in with the return path kept.
- **"Alert me about X" comes back to Add alert with X ticked** after
  sign-in, as does "Turn on alerts" on the is-it-down pages.
- **A model's figures are named for the model calls.** On a provider we
  measure by its API endpoint, the "Models we probe" rows and the model
  page said "API endpoint answered"; they now say Uptime, and the day
  strip's text matches its heading.
- **The model chart draws no p95 line, and names none in its legend,**
  when there are too few calls for a p95 figure.

## v0.1.6 (2026-12-18)

### Changed

- **Licence:** from this release the code is under the PolyForm
  Noncommercial 1.0.0 licence (free to self-host for non-commercial use;
  commercial use needs a licence). Releases up to v0.1.5 stay under MIT.
- **A model page says how many calls its speed figures come from.** The
  speed section reads "from our N calls in the last 24 hours" (and how many
  answered). A model called once in the window shows one time to first
  token and one total time, not a p50 and a p95. A model called once a day
  says in its header that a failed call is tried again after 5, 15 and 60
  minutes.
- **The monthly report counts what we call as measured by us,** as the home
  page does: a provider whose models we called in the month is counted and
  tagged M, even when the calls are too few to be its uptime figure. Its
  uptime column still stays empty.
- **The contribute page no longer offers sponsorship.** It offers API
  credits and help with the code.
- **A new API key or report token wraps in full** in the box that shows it
  once, with the Copy button under it. On a phone the confirmation message
  stays above the panel's buttons.
- **Every email is a designed page** with a plain-text copy: a header, one
  button with the link written out under it, and a footer with a link to
  manage or stop it. Alerts show the service, a status chip, when it started
  in UTC and the affected models.
- **A sign-in link lands straight in the dashboard,** or on the page you
  started from. The page it opens signs you in on its own; without
  JavaScript it shows a Sign in button. The link still works once and
  expires in 15 minutes.
- **Joining a waitlist inside the dashboard happens in place:** one press,
  a confirmation, and the button turns into "You're on the list".
- **Form controls are restyled:** dropdowns open a styled list (with search
  when it is long) that works with the keyboard, checkboxes, radios and
  inputs have clear focus, hover, disabled and invalid states, a field that
  is refused says why under itself, and a button shows it is working after
  you press it.
- **The dashboard and sign-in pages follow the device's dark mode.**
- **`/waitlist` on its own** opens the pricing page instead of a missing
  page.
- **The Add alert dialog asks less.** An alert covers any problem by
  default; one "Only serious problems" switch limits it to partial and major
  outages. Status alerts are always on, and on Pro one box, "Also tell me
  when a model's answers change", adds a drift alert for the picked services
  we run drift checks on. Services you already have alerts for fold into
  one "Already alerting" line.
- **An outage already under way is alerted at once.** Adding an alert for
  a service that has an open incident at its severity or worse now sends
  one alert right away, marked "already in progress". Before, nothing came
  until the incident changed. It is sent once per incident and channel,
  even if the alert is removed and added again. Webhooks receive it as
  `incident.ongoing`.
- **Channels show whether alerts arrive.** Each channel on the Channels page
  shows its last alert: delivered, failed with the reason (for example
  "endpoint answered 404"), or nothing sent yet. A **Send test** button sends
  a test alert at once, signed like a real one, and says whether it went
  through. Failed deliveries are now also written to the server log.
- **No team settings on one-seat plans.** Free and Pro have one seat, so
  Settings no longer shows a Team tab, seat counts or an invite form, and the
  sidebar names the account by its email address. A team on the Team plan,
  or someone who already shares a team, sees them as before.
- **Admin waitlist is one list.** Each feature not open yet is one row with
  "Waiting" and "Not emailed yet" counts; the row opens in place to its
  newest addresses, an **Export CSV** and an **Email them** link. Live
  features and the Team plan are no longer listed, and an empty list says
  "No one is waiting yet".

### Added

- **`KEEP_WARM`**: set it (for example `5m`) and the instance asks its own
  `BASE_URL` for `/.well-known/alive` that often. A host that stops idle
  instances then keeps this one running, so its checks go on and the first
  visitor does not wait for a start. Off unless set; at least one minute.
- **Manage subscription** on the Billing page: the team owner can change the
  card or cancel the plan on Dodo Payments' own pages.

### Fixed

- **Sample data** (`opensi seed`) no longer probes a once-a-day model faster
  during a burst, as the scheduler never does.

## v0.1.5 (2026-12-18)

### Changed

- **The signed-in app has its own layout.** /app and /admin open in an app
  shell with a left sidebar (Overview, Alerts, Channels; Pro: Your own
  calls, API keys; Account: Billing, Settings; and an Admin group for
  operators) in place of the site's header and footer. On a phone the
  sidebar is a menu that slides in, table rows stack with every value
  labelled, add forms open full screen and every control is at least 44px
  tall.
- **One page per section.** Overview, /app/alerts, /app/channels,
  /app/checks, /app/keys, /app/billing and /app/settings (profile, team
  and activity) each have a page header and one main action. Adding opens
  a side panel, an empty section says what to do next, and a short message
  replaces the notice banner after a change.
- **Several alerts at once.** The alert picker takes a search and several
  services in one go, and shows how many of the Free plan's 3 services are
  left.
- **Admin is three pages**: Operations (heartbeat, spend today, users, MRR
  and what needs attention), Spend (the last 7 days) and Config (the
  running config, reload, capabilities and the waitlist per feature). While
  payments run in test mode, operators see a bar that says so.
- **Sign-in stands on its own**, centered, without the site's header.
- **Pricing and billing offer Free and Pro.** Pro is $9 a month or $79 a
  year (save 27%) with a 14-day trial; billing opens on yearly. Each plan
  lists only what it includes today. The pricing page is titled "Pricing"
  and says what is free and what Pro adds.
- **Old addresses still work.** /account goes to /app/settings, /alerts to
  /app/alerts when signed in, and /app#keys and the other old section links
  to their new pages. Alert emails link to /app/alerts, emails about your
  own checks to /app/checks, and the API docs to /app/keys.

## v0.1.4 (2026-12-18)

### Changed

- **A figure that only shows the API server answers is called API
  reachability everywhere.** Status page titles, the model table, the model
  page, the alternatives and compare pages and the monthly figures hub say
  "API reachability" or "API endpoint answered" for such a service, and the
  methodology is titled "how we check Super Intelligence services". The
  monthly report shows its Uptime column only while some row has an uptime
  figure.
- **The count of official status pages is the count of providers.** The
  home page, /tools, /about and /methodology say "N providers' official
  status pages", counted from the providers that show one.
- **One name per provider.** An incident page, its breadcrumb and the home
  page's "When we noticed first" list name a provider as its tile does
  ("OpenAI · ChatGPT").
- **The pricing card promises a trial only where it can be bought.** While
  Pro's button says "Coming soon", its card shows the price and no trial
  line.
- **Tables on a phone.** On a status page the model table and the failed
  checks list each row as a block with every value labelled, so no column
  is off the screen. A model without a figure says "not enough data".
- **Sign-in** has room between its heading and the line under it.

### Added

- **An "A" tag on /tools**, "API checked by us", for a provider whose API
  server we check without calling its models, such as OpenRouter.
- **The privacy page names who handles your data**: the email service
  (Resend, while mail is sent) and the host, from the new `HOSTED_BY`
  setting. The terms and the privacy page say when they last changed.

### Fixed

- **An image built from `main` without a tag** reports the newest release
  of CHANGELOG.md as its version, not "dev" (`scripts/version.sh`).

## v0.1.3 (2026-12-16)

### Changed

- **Pro is $9 a month or $79 a year.** The pricing page opens on the yearly
  price, which saves 27%, and a switch shows the monthly one. Both start
  with a 14-day free trial, charged when the trial ends. With Dodo Payments
  the trial is set on the Dodo product, and the checkout adds none. Prices
  are shown in dollars; checkout shows an Indian buyer the total in rupees
  with GST.
- **The Pro card lists only what works.** Alerts for unlimited services
  (Free: 3), instant email alerts, drift alerts, 10,000 API calls a month
  and 90 days of history in the data API. A card no longer marks a
  line "coming soon": a feature that does not work here is left out.
- **Pricing questions** answer the trial, cancelling, refunds, tax and
  paying from India. They appear only where a plan can be bought, and the
  refund policy states the trial.
- **Your dashboard offers the yearly price** next to the monthly one.
- **Free alerts go to Slack, Discord or a webhook at once, or by email
  once a day.** A free team's email alerts wait for one daily digest
  (07:31 UTC), one email per address. Instant email alerts are part of Pro.
- **The site sends at most 90 emails a day** (UTC): email alerts, alert
  digests and the weekly email together, counted from the database so a
  restart does not reset it. Past that, an email alert is recorded as
  capped and logged once, and the team's Slack, Discord and webhook
  channels still get it. The weekly email stops and goes on after 00:00
  UTC.
- **The free digest's line about Pro** names what Pro adds to it: each
  email alert when it happens.
- **More room on the public pages.** The home page, pricing, status pages,
  the tools board and sign-in have more space between sections, a body
  line height of 1.6 and softer card borders. Sign-in is one centred
  column, and on a phone no text is smaller than 14px.
- **A figure from once-a-day model calls is no longer called uptime.** A
  service whose model calls run once an hour or less (Anthropic's daily
  Haiku check) shows its API endpoint checks as its figures, labelled "API
  endpoint answered", on its status page, its "is it down" page and the
  home page. Its pages no longer say "measured with real calls" (I44).
- **Scheduled maintenance is not a problem.** Maintenance a provider's page
  announces shows as operational with a "Scheduled maintenance" note. It is
  not "Degraded", opens no incident and is not counted among the providers
  with a problem.
- **Alerts and the weekly email are apart.** "Get alerts" leads to the
  alerts of your account (`/alerts`, through sign-in). The footer's "Weekly
  email" leads to the home page's weekly email box, whose button now says
  "Subscribe".
- **The drift section waits for data.** The home page's drift section, the
  header's Drift link and `/drift` in the sitemap appear once 5 models have
  4 weeks of runs.
- **The home page says what you get**, in the hero's first sentence, and
  its questions no longer offer checks of your own calls.
- **On a phone the header is one row**: the name and a Menu button. Your
  account's links are in the menu.
- **An incident title posted in Chinese** (DeepSeek's page) is shown beside
  an English line that says what the page reported, not as the row's only
  words.
- **The admin page on a phone**: each day's spend folds, with the newest
  open, and rows that cost nothing are counted, not listed.

### Added

- **Discord alert channels**, on every plan: a channel webhook from
  `discord.com/api/webhooks/`. A Discord alert pings nobody.
- **Test-mode billing for operators.** With `DODO_MODE=test`, an admin's
  dashboard shows a "Test mode" bar and a test card that opens Dodo's test
  checkout, monthly or yearly. Visitors still see that checkout is not
  open, and `/admin` lists Dodo test mode among the capabilities.

### Removed

- The "Give API credits or sponsor a provider" link on the home page and
  the sponsor sentence on About.
- The Team plan upsell from the dashboard, the plan refusals and the pricing
  waitlist: only Pro is sold.
- The dashboard's second Admin and Sign out buttons; they are in the header.
  The webhook signing detail moved from the dashboard to
  `/docs/api#webhooks`.

### Fixed

- `/alerts`, `/account`, `/app/alerts`, `/app/billing` and `/app/settings`
  no longer answer 404: each leads to its part of the dashboard.
- `/status`, `/outages`, `/uptime`, `/latency`, `/errors`, `/alternatives`
  and `/compare` are pages that list what is under them; `/report` goes to
  `/reports`.
- Your own actions in the activity log say "You", not your address masked.
- `/app` and `/admin` have a meta description, and sign-in links the Terms
  and the Privacy policy.
- robots.txt gives each answer-engine crawler a group of its own.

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
