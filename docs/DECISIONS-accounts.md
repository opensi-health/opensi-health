# Accounts, billing and alerting decisions

Everything in `internal/account`, `internal/notify`, `internal/store/{account,notify}_repo.go`
and `web/templates/app_*.html` that rests on a choice, an assumption or a
guess. Written **2026-10-04**. Nothing here was run against MySQL, Stripe,
Razorpay, Resend, Google, Slack, X or Bluesky: the SQL was exercised through
sqlmock and every external API through a local fake.

## 1. Not verified (read these first)

| # | What | Why it matters | How to settle it |
|---|------|----------------|------------------|
| 1 | **No statement has run on real MySQL.** sqlmock checks the text and the arguments, not the syntax or the column types. The ones most worth a look: `DATE_SUB(?, INTERVAL p.every_s SECOND)` in `DuePrivateTargets`, the correlated `COUNT(DISTINCT …)` in `MatchingRules`, `IF(? = '', customer_id, ?)` in `UpsertSubscription`, and scanning `secret_enc IS NOT NULL` into a Go `bool`. Two later statements are an exception: the seat subquery `seatPosition` (in `SessionByID`, `Members`, `Memberships`) and the multi-table `UPDATE` in `SwitchSessionTeam` run on the smoke suite's MySQL in `smoke/team_test.go`. | A syntax or type error surfaces only at run time. | The MySQL integration run. |
| 2 | **Stripe request and event shapes are from memory.** Checkout Session form fields (`line_items[0][price]`, `subscription_data[metadata][…]`, `client_reference_id`), the events handled (`checkout.session.completed`, `customer.subscription.created/updated/deleted`) and where `current_period_end` sits (top level or per item; both are read). The signature scheme (`t=…,v1=…`, HMAC-SHA256 over `t.payload`) is pinned against an `openssl` vector, not against a real Stripe delivery. | A renamed field means checkout fails or a webhook is acknowledged without effect. | Stripe CLI: `stripe trigger` against a test-mode endpoint. |
| 3 | **Razorpay is from memory too:** `POST /v1/subscriptions` with `plan_id`, `total_count`, `notes`; the `short_url` in the answer; the webhook payload path `payload.subscription.entity`; the `X-Razorpay-Event-Id` header; the status names. `total_count` is set to 60 monthly cycles because Razorpay requires a finite count. | Same as above. After 60 cycles the subscription completes and the team returns to Free. | A test-mode subscription. |
| 4 | **X posting needs an OAuth 2.0 user-context token** with `tweet.write`; an app-only bearer token cannot post. `X_API_TOKEN` is used as a bearer as given, with no refresh. Endpoint: `POST https://api.x.com/2/tweets`. | A user token expires (about two hours without refresh); posting would then fail and be recorded as failed. | Decide whether to add the refresh flow or use OAuth 1.0a. |
| 5 | **Bluesky** `createSession` then `createRecord` on `bsky.social`, with a link facet. Unverified against the live service. | A wrong record shape is refused. | One post from a test account. |
| 6 | **Resend** `POST https://api.resend.com/emails` with `from`, `to[]`, `subject`, `text`. | Sign-in mail would not send. | One real send. |
| 7 | **Google ID token claims are read without verifying the signature.** See section 3. | Sound only for a token taken from the token endpoint's response. | Design choice, not a gap; do not reuse `googleClaims` for a token from anywhere else. |
| 8 | **Private probes were checked only against a fake prober.** The monitor built from a stored target sets `Kind`, `Mode`, `Target`, `BaseURL`, `KeyEnv`, `Tier`; `Auth` is left empty (bearer). | A kind that needs another field probes wrongly. | Run one private probe per kind with a real key. |
| 9 | Framework behaviour relied on, read in the framework source (v1.62.0, `http/responder.go`): a `response.File` returned beside an error is written with the error's `StatusCode()` (`getStatusCodeForSpecialResponse`); `response.Redirect` answers 303 to a POST and 302 to a GET (`handleRedirect`). | Error pages and post-redirect-get depend on both. | Re-read after any framework bump. |

## 2. Plans (`internal/account/entitlements.go`)

This file is the only place a plan is interpreted. Everything else calls
`LimitsFor` or a `Can*` function.

| Decision | Why |
|----------|-----|
| `Unlimited = -1`, not `0`. | Zero is a real limit: Free has zero private probes. A zero that meant "no limit" would hand Free unlimited probes. |
| Free history is **7 days**. | Not in the pricing table. Assumed; change one number. |
| Free has **0 keyed API calls**, so Free cannot create an API key. | The table gives API calls only from Pro up. The public, unkeyed API is outside this package. |
| Pro has **1 seat**; Team 10; Enterprise unlimited. | The table names seats only for Team. |
| An unknown plan string is Free. | A typo in `teams.plan` must never grant a paid feature. |
| "Email alerts for 3 services" counts **distinct services**, not rules. | A status rule and a drift rule for one service use one allowance. |
| A downgrade keeps every row. Alert rules, channels and private probes beyond the new plan's allowance stay stored and go quiet (`AlertActive`, `PrivateProbeActive`, `CanUseChannel` are asked at send and run time). | Nothing is deleted on a failed payment, and an upgrade restores everything. |
| **Seats after a downgrade.** A team has `SeatLimit(plan)` usable seats, held in one order: the owner, then members by the time they joined, then by user ID (`store.seatPosition`). A member whose seat is beyond the limit cannot act in the team (`SeatActive`); the owner always can. The membership rows stay, so the same members are back the moment the plan includes their seat. | "Members downgraded as well": a team that stops paying for ten seats must not keep ten people working in it. Oldest first is the only order that does not reshuffle when someone is invited. An owner locked out of their own team could not upgrade it. |
| The seat rule is enforced in one place, `Auth.Lookup`, which every handler's session comes from. The plan and the seat are read by the same statement as the session (`SessionByID`), so the request after a plan change already sees it. A session found on a seat that is over the limit is moved to the team `defaultTeam` picks (`Auth.fallBack`) and gets a new CSRF token. | Not per handler: a handler added later cannot forget it. The move is stored, so the session does not jump back by itself when the team upgrades; the switcher offers the team again. |
| A POST that arrives on the request that moved the session is refused (`Handlers.posted`, `Session.LostSeat`), and a form of the old page fails the CSRF check afterwards. | The form was written for the other team's page. Carrying it out in the team the session fell back to would create a key or an alert the visitor never asked for. |
| Someone with no other team who loses their seat gets a personal team, exactly as on a first sign-in (`Auth.home`). Its creation is serialised by a mutex in `Auth`. | No page for "you have no team". **Per instance:** two instances could each create one for the same person in the same moment. |
| The seat rule does not touch API keys, alert rules, channels or private probes. They belong to the team, not to the member who made them (`APIKeyByHash` joins only `teams`). | A key in a CI system must not die because its maker's seat did. **Consequence:** an email alert channel a member added keeps mailing that member while their seat is over the limit; the owner can remove it. |
| The invite form refuses at the seat limit as before (`CanAddSeat` on `CountMembers`), counting every member, over the limit or not. | |
| "Instant" alerts are not a separate tier. Free alerts are sent at the same moment as paid ones. | No delay was specified. |
| `Refusal` carries status 403 and a sentence naming the plan that lifts the limit. | The dashboard shows it as written. |

## 3. Sign-in and sessions

| Decision | Why |
|----------|-----|
| Opening the magic link (`GET /auth/magic`) only checks it (`MagicLinkUsable`, a `SELECT`). It keeps the token in an HttpOnly cookie scoped to `/auth/magic/confirm` for 15 minutes and redirects there; `POST /auth/magic/confirm` ("Sign in") uses it. | Work mail scanners (Outlook Safe Links and similar) open every link before the person does; a link spent on opening would be gone. The confirm page's address holds no token, so the analytics it loads and the `Referer` cannot carry it; the redirect itself sends `Referrer-Policy: no-referrer`. The POST checks `SameOrigin`. |
| Single use is one `UPDATE … WHERE used_at IS NULL AND expires_at > ?`. | Of two concurrent requests exactly one changes the row. |
| Limits: 10 link requests per IP and 3 per email, per 15 minutes, in memory. | Per instance; a second instance doubles them. |
| The answer to `POST /signin` is the same whether or not the address has an account. | No account enumeration. |
| `POST /signin` and `POST /newsletter` check `SameOrigin` instead of a CSRF token. | Nobody is signed in yet, and the newsletter form sits on cached pages. |
| Google: authorization-code flow with `state` and PKCE (S256); both live in a 10-minute HTTP-only cookie scoped to `/auth`. The ID token's claims are read from the token endpoint's response **without signature verification**, and `iss`, `aud`, `exp`, `sub` and `email_verified` are checked. | OpenID Connect Core 3.1.3.7: a token received directly from the token endpoint over TLS, in a request authenticated with the client secret, may be validated by the channel instead of the signature. This keeps JWKS fetching and an RSA dependency out. |
| A Google sign-in whose verified email matches an existing account is linked to it. | One person, one account. |
| The session cookie is `opensi_session`: 32 random bytes, HTTP-only, `SameSite=Lax`, `Secure` when `BASE_URL` is https, 30 days. The table holds SHA-256 of it. | A database read yields nothing replayable. |
| The session lookup joins `team_members`. | Removing someone's seat row ends their session with it. (A seat that is merely over the plan's limit does not end the session; see section 2.) |
| **Where a session starts** (`defaultTeam`, used by `Auth.signIn` through `Auth.home`): the person's own team first; with no team of their own, the team they joined first (lower team ID on a tie). Only a team whose plan includes their seat counts; with none, a personal team is created. `Store.DefaultTeam` is gone: the store lists (`Memberships`), the rule is in one Go function. | An invitation can never take anyone away from their own team, and a second invitation cannot move an invited person out of the team they already work in. Before, a membership as `member` won and the personal team became unreachable. |
| **Team switcher.** Someone in more than one team sees "Your teams" on `/app` (`Auth.Teams`): each team, their role, its plan, and a button per other team. With one team nothing is shown. `POST /app/team/switch` (`Handlers.TeamSwitch`, `Auth.SwitchTeam`) moves **this session only**: `Store.SwitchSessionTeam` is one `UPDATE` that joins `team_members` on the session's own user, so a team the person has no seat row in changes nothing. | A switch is per session so that a phone and a laptop can be in different teams, and so that nobody else's session is affected. |
| A switch replaces the session's CSRF token. | A form rendered for the old team (another tab) cannot be submitted into the new one; it gets the usual "That form has expired" page. |
| A team ID the person does not belong to, one that does not exist, and a value that is not an ID all get the same 403 page (`ErrNotMember`). A team whose plan does not include their seat gets a 403 with the reason (`seatReason`). | The switcher cannot be used to find out which team IDs exist. |
| The invitation mail has two wordings (`Handlers.invite`): an address that already has a team is told that nothing changes for it and to choose the new team under "Your teams". | A new address has one team and no switcher, so the mail must not send them looking for one. |
| `CreateTeam` is two statements without a transaction. | `store.DB` has no `BeginTx`. A crash between them leaves a team with no member, which nothing reads. |

## 4. Credentials

| Decision | Why |
|----------|-----|
| `ENCRYPTION_KEY` unset gives a nil `*Cipher`, which refuses with `ErrNoKey`. A malformed key is logged and treated as unset. There is no default key. | Slack, webhook and private-probe forms are replaced by a notice; nothing crashes. |
| `ENCRYPTION_KEY` is a 32-byte key (64 hex characters or base64), used as it is, or a passphrase of at least 32 characters with at least 10 different characters, from which the key is `HKDF-SHA256(passphrase, info "opensi.health ENCRYPTION_KEY v1")`. A value of only hex digits that is not 64 long is refused, not read as a passphrase. | A passphrase can be made and pasted from a phone's password manager, with no terminal. A random 32-character password has far more than 128 bits, so no slow password hash is needed. A mistyped hex key must not quietly become a different key. The derivation is pinned by a test: changing it would make stored credentials unreadable. |
| Ciphertext is `nonce ‖ AES-256-GCM(plaintext)`, fresh nonce per seal. No key ID is stored. | **Rotating the key makes existing rows unreadable**; they would have to be re-entered. |
| A Slack or webhook channel stores `{"url","secret"}` sealed in `secret_enc`; `target` holds the host and the last four characters. | Write-only in the UI. |
| An email channel always goes to the signed-in person's own address: the one they confirmed for alerts, else the one they sign in with (`Session.AlertAddress`, section 13). | A free-text address would let anyone aim alert mail at a stranger. |
| A webhook with no secret gets a generated one, shown once on the answering page. | The same "shown once" path as a new API key. |

## 5. Billing

| Decision | Why |
|----------|-----|
| The plan comes from the **price or plan ID** on the subscription, mapped through the env IDs. Metadata is a fallback only for a self-serve plan. | A webhook can never grant Enterprise or a plan with no configured price. |
| `past_due` (Stripe, Dodo) and `pending` (Razorpay) keep the paid plan. | The provider retries and tells us when it gives up. Dodo has `past_due` only where a grace period is set in its dashboard (Settings, Subscriptions; off by default); without one a failed renewal is `on_hold` at once. Its `past_due_ends_at` is not stored: the page says that the payment is late, not until when. |
| A team whose Dodo subscription is `on_hold` or `paused` is on Free and cannot open a new checkout; Billing points to Manage subscription. | Dodo keeps trying to charge a subscription on hold, and a paused one can be resumed. A second one beside it would be billed too. |
| `cancel_at_next_billing_date` (Dodo) is kept in `subscriptions.cancel_at_period_end` from every event, and is false once the subscription is not paying. | The status stays `active` until the period ends, so nothing else tells the page that it ends. |
| `canceled`, `unpaid`, `incomplete_expired`, `completed`, `expired`, `halted`, `paused` return the team to Free. The subscription row keeps the plan that was bought. | |
| The event is inserted into `billing_events` first. If applying it fails, the row is deleted again and the handler answers 500. | A duplicate is acknowledged with 200 and does nothing; a failed delivery is retried by the provider instead of being swallowed as a duplicate. |
| The event insert is a plain `INSERT … ON DUPLICATE KEY UPDATE`, never `INSERT IGNORE`; the provider columns take every value of `account.Providers` (a migration test holds them together). | `INSERT IGNORE` turned a provider the ENUM refused into a warning: Dodo events were stored with an empty provider, reported as new, could not be released, and their retries were answered 200 as duplicates. |
| A Dodo subscription event whose team, plan or status cannot be matched is answered 422 and released, not 200. One that pays for nothing (`cancelled`, `expired`, `failed`, `on_hold`, `paused`) and names a team that is not there is answered 200. | Dodo shows the delivery as failed and retries it; a retry after the operator fixes the cause is applied instead of being lost as done. A deleted account leaves nothing to end. |
| A Razorpay delivery is identified by the hash of its signed body in `Billing.HandleRazorpay`, never by `X-Razorpay-Event-Id`. | The header is outside the signature, so a captured body replayed under a new ID would be applied again. A redelivery is byte-identical. |
| No webhook secret means every webhook is refused. | An unset secret must not mean "signed with the empty key". |
| Events are applied in arrival order, with one exception: while a team's subscription is paying, a non-paying event about a *different* subscription (another provider or another external ID) is ignored in `Billing.apply`. | A team has one subscription row, so an abandoned first checkout expiring a day later must not end the plan the team pays for. **An out-of-order delivery for the same subscription can still leave an older status in place** until the next event. |
| A team with a paying subscription cannot start a second checkout. There is no plan change, cancellation or customer portal in the app. | A second checkout would bill twice. Changes go through the provider's dashboard. |
| Only the Billing page's policy names Dodo's customer portal, and only the one of the mode that is set up (`PortalHosts`). What leads to a checkout, for a plan or for a sponsor, is a link | Browsers hold a form to `form-action` through every redirect, and stop it without a word: "Manage subscription" did nothing in Chrome. They don't hold a link. The journeys' browser and `smoke/run.sh --billing` now stop where a real one does |
| Only the team owner can check out. `GET /app/billing/checkout` creates the session and redirects, only to an `https` URL. Without a `provider` parameter, `Billing.Checkout` uses the first configured provider that sells the plan (Stripe before Razorpay). | The pricing page links to a plan and names no provider. |

## 6. API keys and metering

| Decision | Why |
|----------|-----|
| A key is `opensi_` + 24 random bytes in hex. The table holds SHA-256 and a 12-character prefix. | The prefix makes a leaked key recognisable. |
| `Allow` touches memory only. `Flush` writes the deltas and `last_used_at`. | No write on the request path. |
| Counts are **per instance**. | With two instances a team can use up to twice the quota between flushes of the other. For a few calls during a flush the in-flight delta is not counted. |
| A refused call is not counted. | |
| At most 20 active keys and 20 channels per team. | Safety limits, not plan features. |
| A key belongs to the team. It keeps working when the member who created it is over the seat limit. | See section 2. |

## 7. Private probes

| Decision | Why |
|----------|-----|
| They run on their own `probe.Client` over a guarded transport. | The endpoint is whatever the customer typed. |
| The key reaches the prober through a synthetic `KeyEnv` that exists only in this service's map for the length of the run. The probers' `Getenv` sees nothing else. | A private probe cannot read the server's environment. |
| `official` and `llm.bedrock` cannot be chosen. | Status pages need no key; Bedrock signs with three credentials and a target stores one. |
| Interval between 60 s and 24 h, default 300 s. Four run at a time. | |
| Results go to `private_targets.last_*` only. | They never feed the public status. |

## 8. Alerts

| Decision | Why |
|----------|-----|
| The SSRF guard lives in `internal/netguard`; `internal/account/netguard.go` keeps its old names. | `notify`, private probes and My services all need it. |
| Rule and channel management is `notify.Manager`, used by the handlers through the `account.Alerts` interface. | Same import direction. |
| Customer URLs must be `https`, with no user info, and every address the host resolves to must be public. The check runs at save time and again in the dialer's `Control` hook, on the address actually dialled. | DNS can answer differently later. |
| Outbound alert calls follow **no redirect at all** and ignore proxy settings. | Stricter than "no redirect to a private address"; a 3xx is a failed delivery. |
| The delivery row is inserted before sending; a duplicate key means nothing is sent (but see `claimAgain` and `Resume` below). A second attempt is made inside the same claim only for a 5xx, a 429 or a transport error (`retryable`); any other answer, a blocked address or a bad secret fails at once. Then `failed` is recorded, under a context that outlives the caller (`recording`), so a cancelled send does not leave the row `pending`. | **A failed delivery is not retried later**: the key is spent. |
| `dedupe_key = SHA-256(rule\|channel\|incident\|event[\|severity\|current[\|again n]][\|period n])`. `n` counts how often the step (worst level with level now) was told since the incident last opened, from the timeline's lines; the first has no number, as in the keys stored before. | Counting stored lines gives the same answer after a restart, and on a second server that read the same changes. The time of sending would not. |
| Whether an `updated` alert goes is decided on the last level told (`Incident.LevelNews`). A worse level is told at once. A milder one is told unless an easing to that level was told within the wait, and then the last level told stays the worse one. The wait is 30 minutes after the first easing told to a level and doubles with each further one, to 8 hours at most; opening again starts it anew. The same level is not told. The opening counts as told, and a change that alerted nobody (`Detail.Unsent`) does not. | A page that keeps going up and down costs fewer emails the longer it does so. A worsening is never held, and any 30 minutes hold at most one easing to each level. |
| An easing held back is not sent when the wait is over: only a new change brings it. | Until then the reader has a worse level than the real one, which is the side to err on. The end is told as before. |
| "Told" means that the alerts were claimed, per incident and not per follower. One that failed or was capped counts ("Sent alerts" shows it), and so does one claimed and not sent, until the server is started again or `Resume` takes it up (see below). | The claim is what makes an alert go out once. A record per follower would be another table. |
| An `updated` alert goes by what the channel last heard too: the level in the subject of its latest delivery about the incident (`LastSaid`, `levelHeard`). A channel that heard the level of now is sent nothing. A change held back is still sent to a channel that heard a milder level, under a key with the time of the change (`late <unix>`). | A team that adds its alert while an easing is held back hears the milder level, and everyone else still has the worse one. The subject is already stored, so there is no new column. A guest's delivery now stores it too. |
| `updated` emails stop 20 short of the day's cap when the level is worse than the channel last heard, and 35 short when it is milder (`leaves` in `internal/notify/digest.go`; never more than half of a smaller cap). Openings, ends and the first word of an open incident may use all of it. The weekly email counts in the day, so once it has used its 35, no easing is emailed that day. One held back is recorded as capped with `store.CappedKept`, which "Sent alerts" and the channel list show; sending it again counts as what it was to the channel then (`useFor`). | An incident that goes up and down can have many followers, and the day has 70 emails for everyone. What is new or over matters more than a step in between, and a step up more than a step down. |
| Every delivery about a change is claimed before any of them is sent, and the calls about one incident claim in the order they came (`run`). A send is never waited for by the next claim. | What a channel last heard is read from the claims, so it has to be written before the next change asks. |
| A channel gets the alerts about an incident in the order of their claims (`lines`; guests' channels, for all incidents, as before). A later alert that is ready sends the one still waiting ahead of it in its own workers, and then itself. | A later alert must not arrive before an earlier one, nor wait for other channels' sends. Nothing is dropped. |
| A claim about an incident that was not sent is sent later by `Dispatcher.Resume`, a job run every minute: of each channel and incident only the latest row, if it is pending, older than `staleClaim` (1 minute) and claimed before this run or 10 minutes ago, and at most 6 hours old. A row this process is at work on, or is sending again for its team (`Retry`), is left alone. The channel and rule still have to be there and on. One guarded `UPDATE` takes the row (`Retake`), so of two servers one sends it. The rows are read again once it is their turn: a channel that newer news was claimed for meanwhile is left to that. | A server can be killed or deployed between the claims and the sends. Ten minutes is far longer than a server at work needs. After 6 hours the news is history, which the pages tell, and the mail service keeps a key for 24. |
| What is sent late is about the incident as it is then: an open one with its level now, to a channel that last heard another (or whose unsent row named a milder one, as it may have gone without being marked); one that is over as resolved, only to a channel that heard of it and only within an hour of the end. Other words take another dedupe key and free the old one. | Old news is worse than none. A send and its mark are two steps, so a pending row may have arrived. |
| An email about an incident carries the idempotency key `<dedupe key>/<row>`. A conflict (409) for a row taken up again counts as sent. | The mail service then drops the second of a send that went but was not marked. By the row too, because the same dedupe key can come round again. Chat channels and webhooks have no such key and can get a message twice. |
| Where a claim about an incident finds its key taken although the channel last heard other news, a row that the channel has heard other news since gives the key up, and a pending one that nobody is at work on is claimed again (`claimAgain`). | A server that ended before it stored the incident counts the same change again. |
| A claim about an incident that the delivery log does not take in time is asked for again after 2, 4, 8, 16 and 32 seconds (`claimLate`), in line with the other calls about the service's incidents and on a goroutine of its own. Newer news claimed for that channel about the same incident takes its place. News about another incident of the service does not wait for it, and can arrive first. A channel that such news waits for hears the level of now also where it heard it last. A process told to stop asks once more and ends. A database that answers again after that, or a server killed while it waits, leaves those channels without a row and without this news. | Without a row nothing else would send it. |
| The daily digest and the emails of the `mail` job are sent on a context GoFr does not cancel; a stop ends each between two emails. | GoFr cancels a cron job's context as soon as it is told to stop, which cut off the email in flight. |
| A process told to stop starts no send about an incident after 8 seconds, still claims, and waits up to 20 seconds for those under way (`Stop`), beside the last flush. | GoFr gives a shutdown 30 seconds, and the last flush has 20 of them at the same time. It cancels a cron job's context at once, so `Resume`'s sends are not on it. What is held back is sent by `Resume`. A process stopped within its first minute has no job waiting yet (see `lastFlush`): what it was sending is cut off and left to `Resume`. |
| Each question to, and claim in, the delivery log about an incident has 5 seconds; what the channels of a change last heard is one query per 500 (`LastSaidAll`). | One that hangs must not hold up everyone else's alert. |
| A change of the provider's mark alone (`Event.Marked`) sends nothing. | Rules go by the level, which the mark leaves as it was, so no rule newly matches. |
| The incident is stored once every delivery of an alert about it is claimed (`Options.Keep`), without waiting for the minute's flush. A failed write stays buffered for the next flush. | A server stopped after sending knows what it told. Stored before the claims, a stop between the two would count as told what nobody was sent. Every claim is written before the first send, so the incident is stored as the sending starts; a stop before that write ends is still possible. |
| Two servers that read different things, as around a deploy, each decide on their own lines, and the row keeps those of the one that wrote last: a later return to a level can then go untold. | One server runs at a time; the overlap is short. |
| An incident open before this rule kept no opening level: it may tell one easing more, and while old and new servers run side by side one alert may go twice. What the version before read and did not send counts as told. After a rollback the older version drops the new fields when it writes the row and tells by its own rule, and the incident then counts as one open before this rule. | Better an alert twice than a key used twice. |
| The stored error text drops the URL. | For Slack and webhooks the URL is the credential. |
| Webhook signature: `X-OpenSI-Signature: sha256=` + hex HMAC-SHA256 of `timestamp + "." + body` under the channel secret; `X-OpenSI-Timestamp` is unix seconds. | Signing the timestamp lets a receiver refuse a replay. |
| The incident ID is a JSON **string** in the webhook body. | It does not fit a JSON number. |
| A Slack channel must be a `hooks.slack.com` or `hooks.slack-gov.com` URL (`slackHost`). | |
| A duplicate Slack or webhook channel is the same URL, compared against the sealed endpoint in `Manager.duplicate`, not the same display hint. | Two endpoints on one host whose URLs end alike share a hint. |
| `HandleIncident` returns after every delivery was tried, eight at a time. | Call it from a goroutine if the caller must not wait. |
| Default links: `BASE_URL/incidents/<id>` and `BASE_URL/<slug>`. | **Guesses** at the public routes; set `Options.IncidentURL` and `Options.ServiceURL`. |

### Without an account

| Decision | Reason |
|----------|--------|
| `/alerts` sets up alerts with no account: services, then Slack, Discord, Google Chat or a webhook. Signed in it leads to `/app/alerts`. | An account proves an email address, which none of these needs. |
| Such alerts are a team with `owner_id` NULL and no member, one channel, its rules, and a row in `guest_links`. | Everything that sends, limits and records alerts works on teams, so nothing has a second path. No session can open on a team without members, and `/admin` does not count it. |
| The link that manages them holds a random token; `guest_links.token_hash` is its SHA-256. The link itself is in the channel's sealed secret, because each message carries it. | It is the only way back in. Anyone in the channel can use it, and the page says so. |
| `guest_links.where_hash` is unique: the hash of Slack's team and channel, Discord's channel, or the address. Setting a place up again replaces what it had. | One place would otherwise hear each thing twice. |
| An address of one's own (not Slack, Discord or Google Chat) must answer with a six-digit code sent to it. The waiting address travels sealed in the form. | Those three hold a secret only a member has; any other address can be typed by anyone. Nothing is stored for an address nobody confirmed. |
| Slack (`incoming-webhook`) and Discord (`webhook.incoming`) can hand over the webhook on their own page. Off until `SLACK_CLIENT_ID`/`_SECRET` or `DISCORD_CLIENT_ID`/`_SECRET` is set. Only the webhook's address is kept, not the access token. | It takes an app registered in each. The narrowest scope each has posts to one channel and reads nothing. |
| Two answers of 404 or 410 in a row, or five failures in a row with at least 24 hours from the first to the last, stop a channel without an account. It is sent to apart from signed-in teams. | Nobody looks at its list of deliveries, and anyone can point it at an address that never answers. One failure can be a restart, and several close together can be one outage. |
| Email needs an account, and so does more than Free covers. | The address has to be shown to be the visitor's; sign-in does that. |

## 9. Social posting

| Decision | Why |
|----------|-----|
| Posted: an incident reaching Major outage while open, and the resolution of one that reached it. | "On Major-outage open and on resolve". |
| Each moment is claimed in `alert_deliveries` with team, rule and channel 0 and event `social-<network>-<moment>`. | One post per network per moment across restarts and instances, with no new table. |
| With the flag off nothing is claimed either. | A claim made while off would block the post forever. |
| One text of at most 280 characters serves both networks; the link is never cut. | |

## 10. Newsletter

| Decision | Why |
|----------|-----|
| The token is `HMAC-SHA256(SESSION_SECRET, "newsletter\|" + email)`; the table holds its hash. | The digest sender can rebuild the unsubscribe link (`Newsletter.UnsubscribeURL`) without the table holding a usable token. After `SESSION_SECRET` changes, the unsubscribe link in a weekly email sent to an address subscribed before the change does not work until that address turns the weekly email off and on again in its account. |
| With `SESSION_SECRET` unset the token is random and `UnsubscribeURL` reports that it cannot build a link. | **The digest must not be sent without an unsubscribe link**; set the secret. |
| Confirm and unsubscribe use the same token. `Store.ConfirmNewsletter` confirms nothing for an address that has unsubscribed; coming back takes a new signup. | One column. An old confirm link must not undo an unsubscribe. |
| Opening a confirm or unsubscribe link (`GET /newsletter/confirm`, `GET /newsletter/unsubscribe`, and so `HEAD`) only reads the row and shows one button; the `POST` to the same path acts, with the token as its only permission. It does not check `SameOrigin`: no session or cookie is used, and a tab opened from a webmail's frame posts as cross-site. The page loads no analytics script and sends `Referrer-Policy: strict-origin`. The emails carry no `List-Unsubscribe` header. | Mail programs can open links by themselves. |
| Five signups per IP per hour, in memory. | |

## 11. Audit log

Planned and built **2026-10-06**. One table (`audit_log`, migration
`20261006120001`), one service (`account.Audit`), two readers. It is not
analytics: `Deps.Track` counts what succeeded, per person, in PostHog; the
audit log is durable, per team, in MySQL, and also records what was refused.

### Goal and out of scope

| | |
|---|---|
| Goal, customer | "What happened in my team": an Activity section on `/app` for the team the session is acting in. |
| Goal, operators | `GET /admin/audit`: every row, filtered by team, actor, action prefix, outcome and a UTC date range. |
| Out of scope | Export (CSV, API). Editing or deleting a row. An audit of read access (page views, API calls). Alert deliveries (`alert_deliveries` already holds them). Newsletter signups. Tamper evidence (hash chain). A per-member activity index. A link from `admin.html` (owned elsewhere; see "Not done"). |

### Events

Every action string is a constant in `internal/account/audit.go`. `team` is
the `team_id` of the row; 0 means the row belongs to no team and only
operators see it. `actor` 0 is the system.

| Action | Written by | Team | Actor | Target | Outcomes | Detail keys |
|--------|-----------|------|-------|--------|----------|-------------|
| `signin` | `Handlers.signedInAs` (magic link, Google); `Handlers.Magic`, `MagicConfirm` and `GoogleCallback` when sign-in failed on our side | the team the session starts in; 0 for a failure | the user; 0 for a failure | `user`, user ID; none for a failure | ok, error | `method` |
| `signin.refused` | `Handlers.SigninPost`, `Magic`, `GoogleCallback` | 0 | 0 | none | refused | `reason`: `link_invalid`, `rate_limit`, `cross_site`, `google` |
| `signout` | `Handlers.Signout` | session team | the user | `user`, user ID | ok, error | |
| `team.switch` | `Auth.SwitchTeam` (and `Handlers.TeamSwitch` for a value that is not an ID) | ok: the team switched **to**; refused: the team the session stays in | the user | ok: `team`, team ID; refused: none | ok, refused, error | `reason`: `not_member`, `seat` |
| `apikey.create` | `Handlers.KeyAdd` | session team | the user | `apikey`, key ID | ok, refused, error | `name`, `reason` |
| `apikey.revoke` | `Handlers.KeyRevoke` | session team | the user | `apikey`, key ID | ok, refused, error | `name`, `reason` |
| `probe.add` | `Handlers.ProbeAdd` | session team | the user | `probe`, probe ID | ok, refused, error | `name`, `reason` |
| `probe.delete` | `Handlers.ProbeDelete` | session team | the user | `probe`, probe ID | ok, refused, error | `name`, `reason` |
| `alert.add` | `Handlers.AlertAdd` | session team | the user | `alert`, rule ID | ok, refused, error | `name` (service and kind), `reason` |
| `alert.delete` | `Handlers.AlertDelete` | session team | the user | `alert`, rule ID | ok, refused, error | `name`, `reason` |
| `channel.add` | `Handlers.ChannelAdd`, and `Handlers.addAlert` when the first alert adds the email channel | session team | the user | `channel`, channel ID | ok, refused, error | `name` (kind and masked target), `reason` |
| `channel.delete` | `Handlers.ChannelDelete` | session team | the user | `channel`, channel ID | ok, refused, error | `name`, `reason` |
| `team.invite` | `Handlers.TeamInvite` | session team | the user | `invite`, no ID | ok, refused, error | `name` (the invited address, masked), `reason` |
| `billing.plan_changed` | `Billing.apply`, only when the stored plan really changes | the team | 0 | `team`, team ID | ok, error | `from`, `to`, `provider` |
| `seat.lost` | `Auth.fallBack` | the team whose plan no longer includes the seat | 0 | `user`, user ID | ok | `name` (the member, masked), `plan` |
| `admin.config_reload` | `config.Holder.OnChange`, wired in `cmd/opensi/accounts.go` | 0 | 0 | `config`, no ID | ok | |
| `alert_email.change` | `Profiles.auditMoved`, once for each team a channel of the person's moved in; `Handlers.AlertEmailAsk` and `AlertEmailAgain` when refused; `AlertEmailConfirm` for a form of another site | that team; session team when refused; 0 for another site's form | the user; 0 for another site's form | `user`, user ID | ok, refused, error | `name` (the new address, masked), `reason` |
| `account.delete` | `Profiles.DeleteAccount` | 0 | 0 | none | ok | |
| `admin.issues_close`, `admin.issues_open`, `admin.issues_remove` | `Web.adminIssuesSwitch`, wired in `cmd/opensi/accounts.go` | session team | the operator | `issues`, no ID | ok | `name` (how many reports, never which) |
| `csrf.refused` | `Handlers.posted` | session team | the user | `route`, the route of the request (`routeOf`: `/app/keys/{id}/revoke`) | refused | `reason`: `csrf` |

| Decision | Why |
|----------|-----|
| A refusal is the action's own row with outcome `refused`, plus two actions that exist only as refusals (`signin.refused`, `csrf.refused`). | Nobody is signed in when a link is refused, and a form with a bad token never reaches its action. |
| The reason is a **class**, never the submitted value: `plan_limit` (a `Refusal`), `forbidden` (403), `not_found` (404), `rate_limit` (429), `csrf`, `not_member`, `seat`, `link_invalid`, `cross_site`, `google`. | The value an attacker typed is theirs to choose; a log that stores it stores whatever they want it to. |
| Two things a visitor sent are kept, both after being reduced to something that cannot carry text: the row ID in the path of a refused revoke or delete (parsed as a number first; `target_id`), and the route of a refused form with every segment that is not one of the route's own words replaced by `{id}` (`routeOf`). | The ID is what makes "someone tried IDs that are not theirs" visible to the team. A raw path would be a free-text field. |
| A sign-in that failed on our side (storage, Google not answering) is a `signin` row with outcome `error`, no team and no actor. | It is not a refusal, and nobody is signed in to attribute it to. |
| **A cross-team ID is recorded as `not_found`.** | The statements bind `team_id`, so another team's row and a row that does not exist are the same answer (section 2 and `TestEveryTeamStatementIsScoped`). The log cannot tell them apart either, and must not. |
| An invalid, an expired and a reused sign-in link are one reason, `link_invalid`. | `ConsumeMagicLink` is one `UPDATE`; it does not say which. |
| A 400 (a name too long, a URL that is not https, a duplicate) writes **no row**. | It is a typo, not a security event, and it would let any signed-in visitor fill the table one row per keystroke. |
| A refused `team.switch` never stores the team ID that was asked for. | Same rule as the switcher's one answer: the log must not confirm which IDs exist. |
| `billing.plan_changed` is written only when `teams.plan` changes (the plan is read before it is set). A renewal that keeps the plan writes nothing. | "What happened" is the change, not the webhook. |
| `admin.config_reload` has no actor and no refusals. | It hangs on `Holder.OnChange`, which fires after every successful reload, the admin button and SIGHUP alike, and does not know who asked. Naming the admin needs one call in `internal/web/reports.go`. **Cost:** the callback runs inside the holder's lock, so a reload waits for the audit write (at most its 300 ms deadline). |
| Two requests of one session that both find its seat gone each write `seat.lost`. | `Auth.fallBack` is not serialised (only the creation of a personal team is). The second row is true, and rare. |
| Hints are read with the statements the dashboard already uses, before a delete and after a create (`Handlers.keyName`, `newestKey`, `newChannel` and so on), and only when the audit log is on. | `Keys.Create`, `Probes.Create` and `Alerts.AddRule` return no ID, and changing them would have changed every caller. **Cost:** one extra list statement per recorded change. **Limit:** with two creations of the same name in the same instant the row can name the other one's ID. |

### What a row holds

| Column | Type | Holds |
|--------|------|-------|
| `id` | `BIGINT UNSIGNED AUTO_INCREMENT`, primary key | |
| `at` | `DATETIME(3)` | UTC, written with `store.T` like every other time. |
| `team_id` | `BIGINT UNSIGNED` | 0: no team. |
| `actor_user_id` | `BIGINT UNSIGNED` | 0: the system (a billing webhook, a seat fall-back, a config reload). |
| `action` | `VARCHAR(48)` | One of the strings above. |
| `target_type`, `target_id` | `VARCHAR(24)`, `VARCHAR(64)` | What was acted on; both empty when there is none. |
| `outcome` | `VARCHAR(8)` | `ok`, `refused`, `error`. |
| `detail` | `VARCHAR(512)` | A small JSON object built from a fixed struct (`name`, `reason`, `method`, `from`, `to`, `plan`, `provider`). `name` is cut to 120 characters before it is encoded, so the JSON is never cut in half. |

| Decision | Why |
|----------|-----|
| No foreign key, no `CHECK`, no `ENUM`, no default. | A row must outlive the user, the key and the channel it names; the code writes every column; a new action must not need a migration. |
| Two indexes: `(team_id, at DESC, id DESC)` and `(at DESC, id DESC)`. | One per read path, in the order both read: newest first. `id` breaks ties between rows of the same millisecond. |
| Rows are immutable. There is no `UPDATE` and no soft delete; the only `DELETE` is retention. | |
| **Never in a row:** an API key or its prefix, a webhook or Slack URL, a signing secret, a magic-link token, a session ID, a CSRF token, a provider key, a mail body, an error text. | `detail` is built from the struct above and nothing else; an error contributes its class only. `TestAuditRowsHoldNoSecret` scans every row of the lifecycle for the secrets that test used. |
| **No IP address and no user agent.** | "The visitor IP is a 10-minute in-memory rate-limit key and is never written anywhere" (`DECISIONS.md`, Site). That rule stays true for requests this program answers itself: the IP is the key of the flood limit below and goes nowhere else. |
| A target is its ID plus a display hint: the key's name, the probe's name, the service and kind of an alert, the channel's kind and target **as the dashboard shows it**. An email address is masked with `MaskEmail` (an email channel's target, an invited address, the member of `seat.lost`). | The hint lets the row be read after the target is gone. The dashboard shows a teammate's full address to the team; a table that outlives the membership does not need it. |

### Who can read what

| Reader | Sees | How it is enforced |
|--------|------|--------------------|
| Team owner | Every row of the team the session acts in, system rows included. | `Store.AuditByTeam` has `a.team_id = ?` in the statement; the team ID is `Session.TeamID`, never a request value. |
| Team member | Their own rows in that team (`actor_user_id` = their ID). No system rows. | The same statement with `AND a.actor_user_id = ?`. |
| Member whose seat is over the limit, or anyone not on the team | Nothing. | `Auth.Lookup` never returns a session on such a team (section 2), so no handler can ask. |
| Signed out | Redirect to `/signin`. | `Handlers.signedIn`. |
| Operator (`ADMIN_EMAILS`) | Every row, `GET /admin/audit`. | `Handlers.IsAdmin`; anyone else signed in gets the site's 404 page with "There is nothing here.", as `/admin` does. |

| Decision | Why |
|----------|-----|
| Newest first, 20 a page for the customer and 50 for operators, `LIMIT n+1` to know whether an "Older" link is needed. No `COUNT`. | A count over a year of rows is the slow query of this feature. |
| The cursor is the ID of the last row shown (`?before=`). The store looks up that row's time **with the same team filter** and continues at `(at, id)`. | A cursor that is another team's ID, a deleted row or not a number finds no position: the page is empty (customer: the first page is shown for a value that is not a number). Rows of another team are unreachable whatever the cursor is. |
| The list statement reads `audit_log` alone. The names of a page's actors come from a second statement, `SELECT id, name, email FROM users WHERE id IN (…)`, once per page. | **Found on MySQL 8, not guessed:** with `LEFT JOIN users` in the list, `EXPLAIN` showed `Using temporary; Using filesort` for every read and a full table scan for the unfiltered one. Without the join every read walks its index in order and the engine hands over one page of rows (measured with `Handler_read_*`: 21 rows for a page of 20, 51 or 52 for a page of 50, out of 10,094). |
| A member's page filters `actor_user_id` on the team index; there is no `(team_id, actor_user_id, at)` index. | In a large team a member with few rows makes MySQL walk that team's rows until a page is full. One team's rows, never the table; add the index if a team grows that large. |
| The customer sees who (the member's name, or their masked address; "OpenSI Health" for the system; "A former member" when the user row is gone), what (a sentence, never the action string alone), when (`2 Jan 15:04 UTC`, in the reader's own time zone since section 13), and the outcome (Done, Refused, Failed). | |
| The Activity section is absent while the team has no visible row. | A fresh dashboard has no empty box (the rule in `DECISIONS.md`, Site). |
| A filter that does not parse is a 400 with the rule in the message (`The "from" date must look like 2026-10-06 (UTC).`). | A wrong filter must not silently show everything. |
| `/admin/audit` also shows two counters since the process started: refusals not recorded (flood limit) and writes that failed. | An operator must be able to tell that the log has a hole. |

### Retention

| Decision | Why |
|----------|-----|
| `AUDIT_RETENTION_DAYS`, default **365**; `0` keeps rows forever. A value that is not a whole number of days ≥ 0 is logged and treated as 365. | A typo must not turn into "delete everything" or "keep forever". |
| Pruned by the existing `retention` cron (00:10 UTC): `DELETE … WHERE at < ? ORDER BY at LIMIT 5000`, repeated until a batch is short, at most 200 batches a night. | No single statement locks a year of rows; a backlog of more than a million rows drains over several nights. |
| Retention removes rows by age. Deleting an account (section 13) removes the rows of the teams that go with it. Nothing else removes one: a person's rows in a team of someone else stay. | There is no foreign key, so the delete names the table itself. |

### Failure behaviour

| Decision | Why |
|----------|-----|
| **Synchronous, with a 300 ms deadline**, on a context detached from the request's cancellation. Not a queue. | The dashboard a POST redirects to must already show the row; a queue flushed by the minute cron would show it a minute late or need the reader to merge memory with MySQL, and would lose the rows of a crash. One indexed `INSERT` costs about a millisecond. **Cost:** with MySQL down or slow every recorded action takes up to 300 ms longer. |
| `Record` returns nothing. A failed write is logged at error level with the action and the driver's error, never the row's detail, and counted. | An audit write must never fail the action it describes. |
| The action comes first; the row is written after the outcome is known. | A failed action never writes `ok`. **Consequence:** a crash between the two loses the row. |
| Rows that are not `ok` are limited to 10 per visitor IP and action per 10 minutes (`httpx.Limiter`, in memory, per instance). What is over the limit is counted, not written. | A refusal costs an attacker nothing; without the limit a loop of bad sign-in links fills the table. Rows without an IP (webhooks, crons) share one bucket per action. |
| `ok` rows are not limited. | Each one is a real change a signed-in member made. |
| A nil `*Audit` records nothing and shows nothing. | The feature is one field of `Deps`. |

### Privacy

| Decision | Why |
|----------|-----|
| The privacy page says an activity log of account actions is kept for the team, what a row holds, that it holds no IP address, and for how long. | A claim on the page the code keeps. |
| Email addresses are masked in `detail`. The actor is an ID; the name shown is read from `users` at display time. | Deleting a user row removes the name from the log without touching the log. |

### Test plan

| Layer | File | Proves |
|-------|------|--------|
| SQL text | `internal/store/audit_repo_test.go` (sqlmock) | The insert, both list statements with the team filter and `LIMIT n+1`, the cursor, every filter, the prune batch, storage errors. |
| MySQL 8 | `internal/store/audit_integration_test.go` (tag `integration`, database `opensi_it_audit_<pid>`, created and dropped by the test) | The migration applies and the table is what this section says (columns, no default, no foreign key, no `CHECK`, both indexes descending); insert, both reads and prune work on real tables, with three rows per millisecond so the ID breaks ties; `EXPLAIN` of both reads names the intended index with no full scan, no temporary table and no filesort, and the rows really read are one page. **Run on MySQL 8 on 2026-10-06**; this is the one part of this document that was. |
| Wiring | `cmd/opensi/accounts_audit_test.go` | A config reload writes its row; the retention job runs the bounded delete until a batch is short, and nothing with retention 0. |
| Service and handlers | `internal/account/audit_test.go` | One row per action with the right team, actor, target and outcome, through the real handlers; rows follow a team switch; system rows; refusals; no secret in any row; owner and member views; no cross-team read; page boundaries at 0, 20, 21 and 41 rows; a failed action writes no `ok`; a failed audit write fails nothing; the flood limit; the section hidden with no rows; `/admin/audit` signed out, as a member, as an admin; bad filters. |
| Browser | `smoke/audit_test.go` | The Activity section after real clicks, newest first, in plain words, with no secret on screen; another team sees none of it; the operator page and its filter. |

### Rollback

| Step | Effect |
|------|--------|
| Remove the line `d.Audit = account.NewAudit(…)` in `cmd/opensi/accounts.go`. | Nothing is recorded, the Activity section is gone, `/admin/audit` answers 404. Every hook is a call on a nil `*Audit`. |
| Leave the table. | The migration is additive and nothing else reads it. |

### Not done

| What | Why |
|------|-----|
| ~~A link to `/admin/audit` on `/admin`.~~ **Done 2026-10-06** with section 12: the link sits beside the waitlist link in the "Capabilities and waitlist" section of `admin.html`. | It was left out because `admin.html` was being changed elsewhere. |
| The admin who pressed "Reload config", and a refused reload. | See `admin.config_reload` above. |
| `checkout_started`, newsletter signups, a failed alert delivery. | Not account changes; the first two are analytics events, the third has its own table. |

## 12. Capability switches, the waitlist and the weekly email

Planned **2026-10-06**, before any code. Three connected parts: one type that
says what this instance can do, a "coming soon" state with a stored waitlist
wherever it cannot, and the weekly email job that sends through `Mailer`.

This section changes one rule of `DECISIONS.md` (Site): sign-in, alerts,
newsletter and pricing entry points were shown only when a sign-in could
complete. They are now always shown, live or as "coming soon".

### Goal and out of scope

| | |
|---|---|
| Goal | No hidden link, no dead end and no 400 for a feature that is not connected yet. Every such place says "coming soon" and takes an address, so the owner knows the interest. When the capability arrives the same place is live, with no template or handler change. |
| Goal | The weekly email is built and sent by this program, through `account.Mailer`. |
| Out of scope | A new mail transport. The external notification service is connected later, behind `Mailer` (see "The transport seam"). |
| Out of scope | An HTML mail. A send button for operators. A per-subscriber digest (every subscriber gets the same text, plus their own unsubscribe link). A waitlist export. (Leaving the waitlist by link came with "Writing to people" below.) Changing a capability without a restart. |

### The capability table (`account.Capabilities`, `internal/account/capabilities.go`)

Computed once, by `Deps.Capabilities()` in `NewHandlers`, from the same
configuration the services are built from. Templates and handlers ask it and
nothing else; the site (`internal/web`) reads it through the two-method
interface `web.Capabilities`, so it still does not import `account`.

| Capability | True when | Read from |
|------------|-----------|-----------|
| `Dev` | `MODE=dev` | `Deps.Dev` |
| `Mail` | a transport is configured (`Deps.Mailer` set by the program, or `RESEND_API_KEY`), **or** `Dev` (the log) | `Deps.transport()` |
| `Google` | `GOOGLE_CLIENT_ID` and `GOOGLE_CLIENT_SECRET` | the rule `Auth.GoogleEnabled` uses |
| `SignIn` | `Mail` or `Google` | derived |
| `Payments` | `Billing.Configured()` | a `Billing` built from `Deps.Billing` |
| `CanBuy(plan)` | some provider of `Billing.Providers()` has `Billing.Offers(provider, plan)` | the same |
| `Unsubscribe` | `SESSION_SECRET` is set, so `Newsletter.UnsubscribeURL` can build a link | `Deps.SessionSecret` |
| `Vault` | `ENCRYPTION_KEY` is usable | `Deps.Cipher.Enabled()` |
| `Delivers()` | `Mail` and not `Dev`: mail on a schedule reaches a mailbox | derived |

One question for every entry point, `Live(feature)`. The feature keys are
the waitlist keys.

| Feature key | Live when | Why |
|-------------|-----------|-----|
| `signin` | `SignIn` | |
| `alerts` | `Mail` | The free alert is an email; `Mail` implies `SignIn`. |
| `weekly_email` | `Mail` and `Unsubscribe` | The digest is never sent without an unsubscribe link, so without `SESSION_SECRET` "we send one email a week" would be false. |
| `plan_pro`, `plan_team` | `SignIn` and `CanBuy(plan)` | Checkout needs a session and a price. |
| `api` | `SignIn` and a paid plan can be bought | Free has no keyed API calls. |
| `private_probes` | the same, and `Vault` | A probe stores the customer's key. |
| any key | `Dev` | `MODE=dev` forces every entry point on for local work, as it forced `Accounts` on before. Payments are **not** faked: a plan button in dev still ends at "Billing is not configured" unless a provider is set. |

| Decision | Why |
|----------|-----|
| The set is logged once at start, names and on/off only. Operators see it on `/admin`. | "Why does it say coming soon" must be answerable without reading the environment. |
| Deleted: `Accounts` in `web.Deps` and `web.Page`, and the expression in `cmd/opensi/main.go` that computed it. | Derive, never duplicate. |
| A capability changes only at start. | All of them are configuration, and configuration is read once. |

### Every entry point and its two states

| Entry point | Feature | Live (as before) | Coming soon |
|-------------|---------|------------------|-------------|
| Header "Sign in" | `signin` | link to `/signin` | the same link; `/signin` is the coming-soon page |
| Header "Get alerts" | `alerts` | link to `/#alerts` | link to `/waitlist?feature=alerts` |
| Nav and footer "Pricing", sitemap entry `/pricing`, home question about plans | none | shown | shown (were hidden) |
| Footer "Weekly email" | `weekly_email` | link to `/#alerts` | the same link; the block is in its coming-soon state |
| Home block `#alerts`, form | `weekly_email` | form to `POST /newsletter`, button "Get free alerts"; while `alerts` is live too, a line under it says the form is the weekly email and links "sign in and choose your services" | "The weekly email is coming soon." and the waitlist form, button "Join the waitlist" |
| Status page "Alert me about {service}" | `alerts` | button to `/signin` | the same button to `/waitlist?feature=alerts` |
| Is-it-down step "Turn on alerts" | `alerts` | link to `/signin`, "so you hear the moment it recovers." | "Alerts are coming soon." with the link "Join the waitlist" |
| Incident list and incident page "Be first to know next time" | `alerts` | link to `/#alerts` | link to `/waitlist?feature=alerts` |
| `GET /signin` | `signin` | the sign-in form; the email form only with `Mail`, the Google button only with `Google` | heading "Sign-in is coming soon", the waitlist form |
| `POST /signin` | `signin` | emails the link | with `Mail` absent: the same coming-soon page, 200, nothing mailed, nothing stored |
| Plan card Free | `signin` | "Start free" to `/signin` | "Coming soon — join the waitlist" to `/waitlist?feature=signin` |
| Plan card Pro, Team (pricing page and home) | `plan_pro`, `plan_team` | "Choose Pro" to `/app/billing/checkout?plan=pro` | "Coming soon — join the waitlist" to `/waitlist?feature=plan_pro` |
| `/docs/api`, the key sentence | `api` | "Create keys in your account; a key is shown once." | "API keys are coming soon." with the link "Join the waitlist" |
| Dashboard, API keys notice (no plan with keys) | `api` | the notice as before | the notice, then "Paid plans are coming soon." and "Join the waitlist" |
| Dashboard, private probes notice | `private_probes` | the notice as before | the same addition |
| Dashboard, billing section without a provider | `plan_pro` | cannot occur (a provider is configured) | "Paid plans are coming soon." and "Join the waitlist" (was "Billing is not configured") |
| `POST /newsletter` | `weekly_email` | confirm mail, "Check your inbox" | the address joins the waitlist, "The weekly email is coming soon" |
| The seven weekly promise texts | `weekly_email` | "We send one email a week." | "The weekly email is coming soon." |

The seven texts, all from `Capabilities.WeeklyPromise()`: the lead of the
home block; the home block's "check your inbox" notice; the pricing question
"Is the public dashboard really free?"; the answer to `POST /newsletter`;
the "You are subscribed" page; the Free plan's feature line ("Weekly digest",
"coming soon" appended); the confirm mail.

| Decision | Why |
|----------|-----|
| `GET /waitlist?feature=…` is one page for every feature: a heading, one sentence, the form. `?joined=…` is its thanks state. An unknown feature is the site's 404. | A link from a cached page cannot carry a form for each plan. |
| A feature that is live has no waitlist: `GET` redirects to where the feature is, `POST` stores nothing and redirects there too. | Nobody can be put on a list that will never be read, and the form cannot be used to queue a "ready" mail for a feature that is already open. |
| Labels of inline links stay the same in both states where the label is not a promise; the page they lead to says "coming soon". | Fewer words that can be wrong. |

### The waitlist row (`waitlist`, migration `20261006120002`)

| Column | Type | Holds |
|--------|------|-------|
| `id` | `BIGINT UNSIGNED AUTO_INCREMENT`, primary key | Also the order and the cursor. |
| `email` | `VARCHAR(255)` | Normalised by `NormalizeEmail`. |
| `feature` | `VARCHAR(24)` | One of the seven keys. |
| `source` | `VARCHAR(64)` | The page the form was on, reduced to a route pattern by `sourceOf` (`/status/{slug}`); empty when it is not one of ours. No query. |
| `service` | `VARCHAR(64) NOT NULL DEFAULT ''` | Added by migration `20261006120004`. The slug of the service an alerts form or link named ("Alert me about OpenAI"), checked against the catalog by `Waitlist.About`; `''` when there is none or the catalog does not know it. |
| `created_at` | `DATETIME(3)` | UTC. |
| `claimed_at` | `DATETIME(3) NULL` | Set while a go-live notice is being sent. |
| `notified_at` | `DATETIME(3) NULL` | When the go-live notice was sent. |

| Decision | Why |
|----------|-----|
| `UNIQUE KEY uq_waitlist_email_feature (email, feature)`; the insert is `INSERT IGNORE`. | One row per address and feature. A repeat changes nothing and is answered like a first join. Same habit as `uq_newsletter_email`. |
| `KEY ix_waitlist_feature (feature, id)` and `KEY ix_waitlist_pending (notified_at, feature)`. | The filtered operator list, and the minute job's read of what is still to notify. |
| The service is a column, not part of the unique key. | One row per address and feature stays true. A second join by the same address for another service is answered like the first and leaves the first row as it is: the one go-live notice is about alerts, not about one service. |
| No foreign key, no IP address, no user agent, no account. | A join creates no account and is not tied to one. The IP is the in-memory limit key only (`DECISIONS.md`, Site). |
| `claimed_at` is not in the list the owner asked for. | Two overlapping runs need a claim that is one `UPDATE`, and `notified_at` must mean "sent". |
| Weekly sends are claimed in a second table of the same migration, `digest_sends (subscriber_id, week, claimed_at, sent_at)`, primary key `(subscriber_id, week)`. | An insert on a primary key is the atomic claim `billing_events` and `alert_deliveries` already use, a delete releases it, and `CREATE TABLE IF NOT EXISTS` can be run twice. A column on `newsletter_subscribers` needs `ALTER TABLE`, which cannot, and a release would have to put the old week back. |

### `POST /waitlist`

| Step | Rule | Answer when refused |
|------|------|---------------------|
| Origin | `Exchange.SameOrigin(BASE_URL)` | 403, "Please use the form on this site." |
| Size | the form is at most 1 KiB (the middleware already refuses a body over 1 MiB with 413) | 413 |
| Feature | one of the seven keys | 400 |
| Address | `NormalizeEmail` | 400, "That does not look like an email address." |
| Limit | 10 joins per visitor IP per hour, and 1,000 per hour for the whole instance; in memory, never stored | 429 |
| Live feature | nothing stored | redirect to the feature |
| Store | `INSERT IGNORE` | a storage error is a 500 page; nothing is said about the address |
| Answer | HTMX: a thanks fragment, 200. Otherwise: 303 to `/waitlist?joined=<feature>`. The same for a new and a known address. | |
| Analytics | `waitlist_joined` with `feature`, no address, no identity | |

### The go-live notice

| | |
|---|---|
| Trigger | The minute cron job `mail`. No stored "previous state": a row with `notified_at IS NULL` whose feature is live is owed a notice. |
| When it runs | Only with `Delivers()` (a real transport, not dev). Otherwise nothing is read, claimed or sent. |
| One row | `UPDATE … SET claimed_at = ? WHERE id = ? AND claimed_at IS NULL AND notified_at IS NULL`; one row changed means this run owns it. Send. Then `notified_at`. A failed send clears `claimed_at`, and the row is taken again next minute. |
| Batch | 20 rows read per statement, at most 100 mails a run, 50 ms apart; stops when the process is told to stop. |
| The mail | The subject says what can be done now, "You can now get OpenSI Health Pro". A sentence and one link (`/signin`, `/#alerts`, `/pricing`, `/docs/api`, `/app`). It has a link to leave the waitlist; where none can be made it says that this is the one mail the waitlist sends. |
| `weekly_email` rows | `Newsletter.Invite`: the normal double opt-in confirm mail, without the per-IP limit. An address that already confirmed gets nothing. Then `notified_at`. Nobody is subscribed without pressing the button on the page the link opens. |
| Crash between claim and mark | The row keeps its claim and is **not** sent again. `/admin` counts such rows as "claimed, not sent". At most one row per running job. | 
| Dev mode | No notice: the log is not a mailbox. Rows wait for a real transport. |

### The weekly email job (`account.Digest`, `internal/account/digest.go`)

| | |
|---|---|
| Schedule | `WEEKLY_EMAIL_AT`, a weekday and a UTC time, default `Mon 09:00`. A value that does not parse is logged and replaced by the default. |
| How it runs | From the same minute job, which does nothing until boot has read history. The slot is the latest scheduled instant at or before now; the job works for 24 hours after it, then waits for the next. The week of a send is the ISO week of the slot. |
| Content | One text per slot, built in memory from the engine snapshot (`digestFacts` in `cmd/opensi`): the incidents that started in the 7 days before the slot, and apart from them those that began earlier and were open in those days, with duration, and the lead over the provider's page where there was one; the lowest and highest measured uptime over the whole UTC days; the three fastest ranked APIs and drift findings, both as at the time of writing. Sample data is never in a mail. A week with nothing says so in one line. |
| No database read per subscriber | Recipients are read 50 at a time; the text is built once per run. |
| Recipients | `confirmed_at IS NOT NULL AND unsubscribed_at IS NULL` and no `digest_sends` row for the week. |
| Unsubscribe | `Newsletter.UnsubscribeURL(email)` in every mail. If it cannot be built the job sends nothing and logs why. |
| Who is asked | A signed-in person has a switch on Alerts and in Settings, off until they turn it on, and one offer of it on the overview and Alerts until they answer (`users.weekly_asked_at`). Nobody is added by a release or a sign-in. |
| A week with no mail | The reason is kept in `digest_weeks`, logged once and shown on `/admin/digest`, with the failed tries. |
| One per week, nearly always | Insert `digest_sends` (claim), send, set `sent_at`. A failed send deletes the claim and is tried again later. So a send that fails here after the provider had accepted it (a timeout, a lost answer, a stop in the middle) is sent twice. A crash leaves the claim: that subscriber is skipped for that week (at most one per running job). |
| Share of the day's emails | The site sends at most 70 emails a day (`notify.DailyEmailCap`), alerts and the weekly email together. The weekly email may use at most half (35), counted from `digest_sends` after a restart; alerts and the daily alert digest may use whatever is left of the whole, except that `updated` alerts leave the last ones to incidents that open or end (section 8). A list longer than two days' halves is not all reached in its 24 hours, and `/admin/digest` says so. |
| A failed send | It ends the run. The next try waits 5, 10, 20, 40 and then 60 minutes, until a send goes out, and goes on with the next subscriber, so one refused address does not hold the list. The email it spent is given back only when the provider answered with an error status (`account.Refused`): after a timeout or a lost connection the mail may have gone. The wait is in memory. |
| Bounds | 200 mails a run, 50 ms apart, so about 12,000 an hour; resumed every minute until the list is done or the 24 hours are over; stops when the process is told to stop. |
| `Mail` absent, or dev | Nothing is read, claimed or sent. In dev the text is rendered on `/admin/digest` only. |
| Operator preview | `GET /admin/digest`: the mail as it would be sent, the number of recipients, how many of this week's are sent, and the last send. No send button. |

### The transport seam

| Question | Answer |
|----------|--------|
| What sends mail | `account.Mailer`: `Send(ctx, Message{To, Subject, Text}) error`. Sign-in links, alert mail, newsletter confirmations, go-live notices and the weekly email all go through the one value in `Handlers.Mailer`. |
| Where it is chosen | `Deps.transport()` in `internal/account/capabilities.go`: `Deps.Mailer` if the program set one, else `Resend` when `RESEND_API_KEY` is set, else none (and `LogMailer` takes its place). |
| What an adapter must do | Deliver the message. Return a non-nil error when it was not accepted: every claim (alert delivery, waitlist notice, weekly send) is released on an error and kept on nil. Honour the context. Never log the body or the full address. |
| How to connect the service | Add the adapter type, add its settings to `ConfigFrom`, and return it from `Deps.transport()` when they are set. `Capabilities.Mail` follows from that one function. |
| What else changes | Nothing. The entry points turn live at the next start, the waitlist is notified by the minute job, and the weekly email starts at its next slot. |

### Privacy and abuse

| Decision | Why |
|----------|-----|
| The privacy page says: the address and the feature are stored, why, that operators read the list, what is sent to it (one notice; news before it only to who joined under words that say so), and how to be removed. | A claim the code keeps. |
| Removal is by the link in what is mailed to the list, or by an operator (until 2026-12-26 by an operator alone, and still so where no link can be made; the page then says "There is no removal form yet"). **The about page names no address today**, so no page sends a reader to one: the account paragraph of `/privacy` says what can be removed in the dashboard (`TestPrivacyDoesNotPointAtAnAddressThatIsNotThere`). Since section 13 deleting an account also removes the waitlist rows of its address, and the page says so. | Reported as a gap; no address is invented here. |
| `/admin/waitlist` shows addresses in full. | It is the operator's list. The log masks them (`MaskEmail`) outside dev. |
| **An address on the waitlist was not confirmed.** Anyone can type someone else's. That person gets a mail at go-live (for `weekly_email`, the confirm mail), before it only what an operator writes to the list, and can leave by a link in each of these but the confirm mail. | Double opt-in for a list that sends about one mail would send that many anyway. The per-IP and per-instance limits bound it. |
| The request log shows `/waitlist?feature=…` and `?joined=…`. | Neither is a secret or an address. The address travels in the POST body only. |

### Test plan

| Layer | File | Proves |
|-------|------|--------|
| Capabilities | `internal/account/capabilities_test.go` | Every configuration combination; `Live` per feature; the weekly promise in both states. |
| Handlers | `internal/account/waitlist_test.go` | The form in every refusal and both answer paths; the answer for a known address is byte-identical; `source` is reduced; `/signin`, `POST /signin` and `POST /newsletter` in both states; the admin views. |
| Notice and weekly job | `internal/account/notice_test.go`, `digest_test.go` | Off sends nothing and marks nothing; one mail per row; failure, retry, restart, two runs at once; double opt-in; dev; cap and resume; unsubscribe link per recipient; no secret. |
| Site | `internal/web/caps_test.go` | Each entry point rendered with the capability on and off. |
| Wiring | `cmd/opensi/digest_test.go`, `accounts_test.go` | The digest's figures equal the engine fixture's; plan cards in both states. |
| SQL text | `internal/store/waitlist_repo_test.go` | Every statement. |
| MySQL 8 | `internal/store/waitlist_integration_test.go` | The migration on top of the others; duplicate insert; counts; paging; 20 concurrent claimers; the weekly claim. |
| Browser | `smoke/waitlist_test.go`, `bash smoke/run.sh --coming-soon` | Every entry point without any capability; the form with and without JavaScript; 390 px. |

### Rollback

| Step | Effect |
|------|--------|
| Remove the `mail` cron job in `cmd/opensi/main.go`. | No notice and no weekly email. Nothing else changes. |
| Leave both tables. | The migration is additive; nothing else reads them. |
| The entry points cannot go back to "hidden" by configuration. | That was the rule this section replaces; reverting it is reverting the templates. |

### As built (2026-10-06)

Where the code differs from, or adds to, the plan above.

| What | As built | Why |
|------|----------|-----|
| The site's question | `Page.Can(feature)` in templates (`Live` was already the name of the 30-second refresh flag), backed by `web.Capabilities{Live, WeeklyPromise}`. | |
| Dashboard billing section in dev mode | Still "Billing is not configured" when `MODE=dev` forces the plans live and no provider is set. "Paid plans are coming soon." is shown when no plan is live. | A link to a waitlist that redirects back to `/pricing` would be a loop. |
| A refused join | The page does not put the typed address back into the field. | A refusal then reads the same whatever was typed. |
| Order of the notice job and the weekly job | Both keep, in memory, the last row they tried and continue behind it in the next run (`WaitlistPending` and `DigestRecipients` take `after`). | Rows whose send keeps failing cannot hold up the rest of the list. The cap of a run counts attempts. |
| One run at a time per process | `Waitlist.Notify` and `Digest.Run` return at once while another run of the same process works. | The cron starts one every minute; other processes are kept apart by the claim. |
| `digest_sends` | Also `KEY ix_digest_sends_week (week, sent_at)`. | The preview counts a week. |
| A week with many incidents | More than three: the three worst in full (how bad, then how long in the week, one for each service, what the provider marks minor last), then one line for each of eight services, and the names of the others. | A line on each of forty is a mail nobody reads. Every incident is on the site's list, which the mail links. |
| What the operators' overview asks for | "Needs attention" holds only what the person who runs the site can do something about: the server at its limit, checks that stopped or start late, results that are not saved, a refused key, a status page out of reach for an hour, a report, a correction, a failed payment, an alert that did not go out. A provider's own incident is under "Going on now". | A list that is never empty is not read. |
| The server's figures on `/admin` | Read once a minute from the container's control group (`internal/vitals`) and kept in memory; with no limit there, the process's own. The processor is marked when the mean of the last ten minutes is over 85% of its limit, memory over 90%, pages when one in twenty takes over a second. | It costs a few small reads, and one busy minute says nothing. |
| Drift in the weekly email | Only a score that moved by `drift.Threshold` or more, at most five, rounded to one decimal. | The snapshot lists every scored model; a move of 0.01 points is not a finding. |
| Speed ranking | The snapshot's own region, three lines, "when this was written". | It is the one part of the text that is the present, not the week. |
| Preview outside the 24 hours | The text that would go out if the next slot were now. On a simulated instance it may hold sample data and says so; such a text is refused by `Digest.Run`. | |
| Feature of the home block | `weekly_email`: its form was the newsletter form. | |
| `POST /newsletter` while coming soon | Stores on the waitlist through `Waitlist.Join` (same limits) and records `waitlist_joined`, not `newsletter_subscribed`. | Nobody subscribed. |

### Not done

| What | Why |
|------|-----|
| A way to leave the waitlist without an operator. | No token is stored for a row. The privacy page says exactly that. |
| A contact address. | None exists in the product. The privacy page pointed at "the address on the about page", which names none; that sentence is gone. "Contact us" in `CanAddSeat`, `Billing.Checkout` and the dashboard's Enterprise line still has no address behind it. |
| Retention for `waitlist` and `digest_sends`. | Rows are kept. `digest_sends` grows by one row per subscriber and week. |
| A claim that expires. | By decision: a row or a weekly send whose process died after the claim is not sent again. It is counted on `/admin`, `/admin/waitlist` and `/admin/digest`; clearing `claimed_at` (or deleting the `digest_sends` row) by hand releases it. |
| The pricing questions about paying and cancelling. | They describe how paid plans work and are shown while the plans are "coming soon". |

## 13. "Is this your service?"

Every service's page links to `/status/{slug}/owner`. Whoever runs the service shows that its domain is theirs, and can then
send corrections, take the badge code, and have the page say that it was confirmed.

| Decision | Why |
|----------|-----|
| The domain is the registered domain of the service's official status page (`catalog.Service.OwnerDomain`). | It is the one address in the catalog that we checked is the company's own. A page on a status host's domain, or on another company's page (`official.owner`), proves nothing, so those services ask people to write to us. |
| The proof is a TXT record at `_opensi.{domain}` or a file at `/.well-known/opensi-health.txt` (also tried at `www.`), read once when the person presses Check. No redirect is followed. | Only the owner can put either there. A redirect may lead to a page that anyone can write. |
| `internal/proof` knows no accounts and no services. | Any feature that has to know whose a domain is can use it with `proof.New(account.GuardedClient(…), nil)`. |
| A value is worked out from `SESSION_SECRET`, the person, the service and its domain, and a claim is stored only once the value was found. | The page shows it at once, with nothing to press first, and opening the page writes nothing. A record that is left in place proves nothing for anybody else. A new secret gives new values; proven claims stay. |
| A claim is a person's, not a team's, and several people can claim one service. | People change teams. The page shows the first proof. |
| Claims live in tables that the engine never reads. Pages read them from memory, loaded at start and after each change. | A claim can't reach a status, and a page never waits for the database. |
| A correction is answered by an operator on `/admin/owners`; nothing is applied by itself. A reading that differs is listed first. | The site says only what somebody compared with its source. |
| Emails: the badge code when asked for, one reminder when ticked, and the answer to a correction. The operators hear of new corrections at most once an hour. | Nobody gets an email they didn't ask for. |
| Every such email leaves a row in `owner_mails` that holds only its time. The day's cap of 20, the weekly email's half and the site's cap count it. | A count taken from the claims would start over when a claim is given up. |
| An email that failed is tried seven times in about ten hours, always with the same `Idempotency-Key`. After that the code can be asked for again; an answer is on the page either way. | One email never arrives twice, and nobody is told that something was sent that was not. |
| The link of a badge's code ends in `?utm_source=badge`. | It is the only way to know whether badges bring anybody. It says nothing about the visitor, and the page it opens is the same. |

To switch it off, remove the line `a.wireOwners(app, holder)` and `Owned:` in `cmd/opensi`; the tables can stay.

## 14. The person's own settings: time zone, alert address, deleting the account

Built **2026-12-22**. `internal/account/{zone,profile,account_delete,handlers_profile}.go`,
`internal/store/profile_repo.go`, migrations `20261228010004` and
`20261228010005`. Every statement was run on MySQL 8
(`internal/store/profile_integration_test.go`).

### Time zone

| Decision | Why |
|----------|-----|
| `users.time_zone`, `''` for UTC. It is the person's, not the team's. | Two members of one team can be in two places. |
| The list is UTC and the names of the IANA `zone.tab`, embedded as `zones.txt`. A name is stored only if it is on the list and `time.LoadLocation` loads it. | `LoadLocation` alone takes `Local`, and names that are not places. |
| `cmd/opensi` imports `time/tzdata`. | The image is distroless and has no zone files. It adds about 450 KB to the binary. |
| The older names some browsers give (`Asia/Calcutta`) are taken for the present one (`zoneAliases`). | Chrome gives them for the zone of all of India. |
| Written by `Session.When` and `Session.Day` and nothing else. A row carries its zone's short name; a column heading does not. | Summer time: two rows of one page can carry two names. |
| Alerts, emails, webhooks, the public pages and the operators' pages stay in UTC. | An alert goes to a channel many people read, and public pages are cached for everyone. |

### Alert address

| Decision | Why |
|----------|-----|
| `users.alert_email`, `NULL` for "the sign-in address". | The sign-in address is never stored twice, so it cannot go stale. |
| A new address is a row of `alert_email_links` (SHA-256 of the token) until it is confirmed, and is read by nothing that sends. | An address nobody proved must never get an alert. |
| `GET /alert-email?token=` checks the link, keeps the token in an HttpOnly cookie for 15 minutes and redirects to `/alert-email/confirm`; the `POST` there uses it. The page never submits itself. | As for sign-in links: mail systems open every link. The reader may be a stranger to the account, so they press the button themselves. |
| The page and the email show the account's address masked. | Whoever reads that mailbox may not be the account's owner. |
| One address waits at a time; "Send again" makes a new token, and the older link stops working. | Only the hash is stored, so the old link cannot be sent twice. |
| Limits: 5 requests per person, 3 per address and 10 per visitor address, an hour, in memory. | Tighter than sign-in links: this mail goes to an address someone else may have typed. Per instance, like the others. |
| Confirming moves the person's email channels in every team in one transaction. A team that has the new address already loses the old channel. A moved channel keeps its ID, and so its record of alerts. | |
| A channel to an address another member of the team uses too is that member's as well. It stays, and the person gets a channel of their own beside it. | People share mailboxes. |
| Slack, Discord and webhook channels do not move. | They are the team's, not an address of the person. |

### Leaving a team

| Decision | Why |
|----------|-----|
| `Store.RemoveMember` takes the person's email channel in that team with the seat, in one transaction. | The team's alerts are the team's. |
| A seat that is only over the plan's limit keeps its channel (section 2). | Nothing is removed on a downgrade. |

### Deleting an account

`POST /app/settings/delete`, behind `Handlers.posted`: a session cookie and
its form token. The first press (`ask=1`) shows the list; the second carries
the typed address. `Store.DeleteAccount` locks the person and their teams,
reads what they hold, asks `mayDelete`, and deletes, in one transaction.

| Rule | Why |
|------|-----|
| Refused while a team they own has other members. | They would lose their team without a word. There is no transfer of a team yet. |
| Refused while a team they own has a subscription for which `stillPaying` is true: `active` and `trialing` unless set to end with the period, `past_due`, `pending`, and at Dodo also `halted` (on hold) and `paused`. | The provider could still charge for a team that is gone. A plan already cancelled is not charged again, so it does not make anyone wait. |
| Both are asked again inside the transaction. An invitation or a subscription for the team waits for the lock and then finds no team. | Otherwise someone could join in between. |
| No event is sent to analytics about it. | It would be a new record of someone who has just asked to have none. |

Every table, and what happens to a row that holds the person's address or an
ID of theirs. `TestITI63DeleteAccountLeavesNoTrace` reads the schema and
fails for a table that is added and not decided here.

| Table | Decision |
|-------|----------|
| `users` | Deleted. |
| `teams` | Those they own: deleted. |
| `team_members`, `sessions`, `alert_email_links`, `app_grants`, `owner_claims` | Deleted with the person (foreign key), and with a claim its corrections (`owner_requests`). `Owners.Load` then reads the claims again, so that the page of the service stops saying so. |
| `human_watches`, `human_deliveries`, `human_passes` | Whom they follow at `/human`, the openings they were emailed about, and passes: deleted with the person (foreign key). |
| `subscriptions`, `alert_rules`, `alert_channels`, `private_targets`, `api_keys` | Of teams they own: deleted with the team (foreign key). |
| `alert_channels` of other teams | Email channels to their sign-in or alert address: deleted, unless another member of that team uses the address. Any other channel they added is the team's and stays. |
| `alert_rules`, `private_targets`, `api_keys` of other teams | Stay: they are the team's. `alert_rules.user_id` then holds a number that leads to nobody. |
| `alert_deliveries` | Deleted for teams they own, and for the channels removed from other teams. No foreign key. |
| `alert_messages` | The text of alerts that did not arrive, kept three days. Deleted with the team (foreign key), and in other teams for the channels removed there. |
| `removed_items` | Alerts and channels that can still be put back, kept ten minutes. Deleted with the team (foreign key). In other teams, a removed channel to their address is deleted. |
| `api_usage` | Deleted for teams they own. Counts still in memory are dropped (`APIKeys.Forget`), or the next flush would write the row again. |
| `audit_log` | Deleted for teams they own, and their rows that belong to no team. Rows in teams of others stay: the actor is a number that leads to nobody ("A former member"), and a detail may hold their address masked. One new row says that an account was deleted, with no team, actor or target. |
| `magic_links`, `newsletter_subscribers`, `digest_sends`, `waitlist`, `contributions`, `issue_reports` | Deleted for the sign-in address, and for the alert address unless another account signs in with it or gets its alerts there. |
| `alert_email_links` of other people that name their address | Stay until they expire, a day at most, and are swept that night. They are that person's request. |
| `users.alert_email` of another account that is their address | Stays: it was confirmed from that mailbox for that account. |
| `billing_events` | Stays: a provider and an event ID, no team and no person. It keeps a repeated webhook from being applied twice. |
| `suggestions` | Stays: a service name and a link, no address. |
| `services`, `monitors`, `probes`, `rollups`, `incidents`, `official_events`, `crowd_reports`, `eval_runs`, `eval_results`, `spend_daily`, `reports`, `service_interest` | Hold nothing about a person. |

### Editing alerts, where they go, taking back, and the history

| Decision | Why |
|----------|-----|
| `alert_rules.channel_ids` is NULL for every channel, else a JSON list of IDs. | Every alert made before is unchanged, and a channel added later is in "every channel" without a write. |
| A channel that is removed stays in the lists that name it. | Taking the removal back then needs no second write. An ID is never used again. |
| An alert whose channels are all gone goes nowhere, and says so. | Sending it to channels nobody chose for it could show it to the wrong people. |
| "Send to" is asked only from the second channel on. | With one there is nothing to choose. |
| Removing writes the rows to `removed_items`, with the sealed address of a channel as it was, for ten minutes. | The tables that send stay free of rows that must not send. |
| `alert_deliveries` keeps the service, the heading and what the channel was called. | The history can name an alert and a channel that are gone. Older rows are listed by their kind of event. |
| The text of an alert is kept in `alert_messages` only when it did not arrive, for three days. | It is needed for nothing else. |
| Sending again first takes the row (`TakeFailed`), so that two presses send once. A crash in between leaves it "Not known: we stopped while sending it", and it cannot be sent again. | Sent twice is worse than asked about. |
| On Free, an email sent again goes to the next daily email. | The plan's email is one a day. |
| What the pages do is in `internal/account/alert_jobs.go`, which takes a session and plain values, not a form. | Another caller does the same thing in the same way. Removing and taking back are for a signed-in person alone. |

### Not done

| What | Why |
|------|-----|
| Handing a team to another member. | The owner removes the members first. |

## My services (2026-12-23)

A team's own websites and endpoints, at `/app/services`. On with
`SITES_PRIVATE=on`; without it the page of own calls is as before.

| Decision | Why |
|----------|-----|
| A service is a row of `private_targets` with `service = 1`; what the checks saw is in `private_live`, `private_days` and `private_outages`. | The checks of model calls share the allowance and the page, so they share the table. |
| Its checks have a runner of their own (`internal/myservices`): at most 2,400 calls a minute for all teams, 256 at once. | A slow website must not hold up the provider checks or the minute's write. 2,400 is 10,000 services every five minutes and a fifth more; `scripts/loadtest.sh` measures what that costs inside the production container's limits. |
| When there is no room left, a new service is refused and the page says so. A check that is over a minute late is shown as late. | We take on nothing we would not check. |
| When an address is checked follows from the address: a hash of it, modulo the interval. | The load is even without a list of places, a restart does not bunch the checks, and everybody who watches one address is served by one call. |
| A call is on its way without a worker of its own to wait for it. At most half of the places go to sites that were slow the last time, 32 to one team, and teams take turns when there is not room for all. | A hundred sites that take ten seconds hold up nobody. |
| A site's certificate chain that was verified is remembered for a day at most, by everything in it. The handshake still proves the key each time. | Verifying the chain again was nearly half of the cost of a check. Another certificate, name or issuer is verified in full. |
| The plan is asked when a check is due. Past the plan's number, the oldest services run and the others wait. | As for alerts and private probes: a downgrade deletes nothing. |
| A first failure is tried again each minute. 2 to 5 in a row (3 unless the team picks another number) mean "Not answering"; two answers in a row end it, counted from the first. | One lost packet is not a problem worth an alert. |
| A 401, 403, 429 or a check for robots is "No reading", not a failure. | The site answered; it turned our check away. |
| While 30% or more of the catalog's official pages cannot be reached, in the last three minutes or in the last one, a private check that got no answer is held against nobody and made again in its turn. The same when our own process was held up. | The trouble is ours then. Nothing a visitor adds can cause it. Not sooner than in its turn: thousands of second looks would be the next trouble. |
| When many of one team's services change within minutes, the first three are told of one by one and the rest together. | A big host that fails is one event for the team, not thirty. |
| A service that has not answered for a day is checked every 15 minutes at most. | Nobody waits for that minute, and the calls are better used elsewhere. |
| Counts are of checks. No page or answer says "uptime". | One server, one check every few minutes: it does not measure that. |
| Email goes out at once on every plan: 4 a UTC day on Free, 20 on Pro and Team. The 4th says that the next ones go only to the chat channels. All teams together have a limit for the day too, so that other alerts and the weekly email keep a part; past it an alert waits for the daily email. An end waits up to 10 minutes, so that a site that comes and goes is one outage. | An alert that waits for tomorrow's digest is no alert, so the limit is said when a service is added and before it is reached. |
| The list is searched with a POST, and a service is addressed by its number. | A name or an address in a URL ends up in logs and histories. |
| A change of state, and the first failure, is written at once, in one write with the others of that moment. Counts are written once an hour, each service at a time of its own, and when the process stops. | A crash loses at most an hour of counts, no state change and no second look. An alert is stored as sent only once it was, and comes again where it could not be. A failure's end is told also where the start may not have been. |
| The runner reads all services when it starts, one team's when that team changes something, and compares one checksum of each team once a minute. | Reading 10,000 rows every minute to find that nothing changed was most of the database's work. |
| A check of a model call has no pause and no place in the bulk actions. | It is a different form and a different page part; only websites and endpoints are services here. |

To take it back, unset `SITES_PRIVATE`: the pages and the checks stop, and the
rows stay. The migration only adds columns and tables.

## Watching from any AI app (2026-12-25)

On with `SITES_PRIVATE=on`, together with the above.

| Decision | Why |
|----------|-----|
| One address, `/mcp`, for everybody. The tools that only read stay open; the four about one's own services answer 401 with `WWW-Authenticate` until there is a sign-in. | Nobody has to choose between two servers, and an app that knows how to sign in starts it by itself. ChatGPT reads the same fact from the tool's `securitySchemes` and from `_meta` in the answer. |
| Our own small OAuth 2.1 server in `internal/account/oauth.go`: authorization code with PKCE (S256), clients register themselves, no client secret. The client's number holds its own registration, signed, so a registration stores nothing. | Each app registers without us knowing it first. A table anybody can fill is a table somebody fills. |
| A token opens `/mcp` and nothing else: one hour, renewed with a token that is replaced each time, 90 days unused at most. A renewal repeated within a minute is served again; later it ends the connection. | Apps lose answers on bad networks and ask again. A token that turns up much later is somebody else's. |
| An app may add, see and pause a service and send a test. Removing is done on the page. | A mistake of an app can be taken back. |
| `/watch` shows the first check before it asks who you are, then asks for one thing: Google or an email address. | The answer is worth more than a form. |
| A sign-in email has a code beside the link. The code works only in the browser that asked, and ends with the link. | People ask on a computer and read on a phone. |
| `/ai` lists apps in the words of their makers' own documentation; an app without a page there on adding a server and signing in is not listed. A link opens the app where its maker has one, otherwise there is one line to copy. | A step that is not true costs more than a missing app. |
| Of the site's emails of a day, a part always stays for alerts, and tests take only a few. | An alert matters more than a test. Sign-in with Google needs no email. |

### Rollback

An older version does not show a pause or undo one. After a rollback, start what is paused again, for the teams whose plan covers every alert they have. The last statement lists the other teams: leave their alerts paused, and write to them. Accounts of agents that nobody claimed stay as they are.

```sql
UPDATE alert_rules SET enabled = 1 WHERE enabled = 0 AND team_id IN (SELECT id FROM (
  SELECT t.id FROM teams t JOIN alert_rules r ON r.team_id = t.id
  WHERE NOT EXISTS (SELECT 1 FROM agent_accounts a WHERE a.team_id = t.id AND a.claimed_at IS NULL)
  GROUP BY t.id, t.plan HAVING t.plan <> 'free' OR COUNT(DISTINCT r.service_id) <= 3) AS fits);
UPDATE alert_channels c JOIN teams t ON t.id = c.team_id SET c.enabled = 1 WHERE c.enabled = 0 AND t.owner_id IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM agent_accounts a WHERE a.team_id = t.id AND a.claimed_at IS NULL);
SELECT t.id, t.owner_id FROM teams t JOIN alert_rules r ON r.team_id = t.id
  WHERE t.plan = 'free' AND NOT EXISTS (SELECT 1 FROM agent_accounts a WHERE a.team_id = t.id AND a.claimed_at IS NULL)
  GROUP BY t.id, t.owner_id HAVING COUNT(DISTINCT r.service_id) > 3 AND SUM(r.enabled = 0) > 0;
```

## Pro for free (2026-12-25)

An operator gives Pro to an address, up to a last day (`/admin/free-pro`,
table `free_pro`).

| Decision | Why |
| --- | --- |
| It is given to an address, not to an account | Most people on the waitlist have no account. It starts at the first sign-in, which is what proves that the address is theirs; an operator cannot start it for somebody who never signed in |
| `teams.plan` stays the only place that says which plan a team has | Every limit already reads it. `free_pro.raised` only records that the free Pro, and not a payment, put it there |
| A paid plan always wins | The free Pro starts only on a team that is on Free, and its end leaves a team alone that has a subscription. A payment that ends while free days are left goes back to the free Pro, not to Free |
| Each change locks the team's row first, like a payment event does | A payment event and the end of the free days can come in the same second |
| The minute job sets right what a sign-in or a payment missed | Nothing depends on one event arriving |
| No provider is called | There is no subscription, no trial and no card, so nothing can turn into a charge. The monthly revenue on `/admin` leaves these teams out |
| The last day is in the dashboard 14 days before, and 14 days after | The same length as the trial. At the end the team goes to Free the way any downgrade does: what it set up is kept |
| The email is shown whole and goes only on the operator's press | It is about one person. Somebody who has Pro for free is left out of the "Pro can now be bought" notice |
| The page shows the email itself, in a frame with no scripts and no links | Its plain text is not what most people see. The frame is of our own origin, so that the page can make it as tall as the email; nothing in it can run (`Message.Page`) |
| The operator's own words (`free_pro.words`) and the note only operators see (`note`) are two fields | One goes into the email and the other never does. The words are kept with the row, so that an email that did not go out is sent later as it was written |
| 10 at once (`FREE_PRO_LIMIT`), or the number an admin sets on the page (`free_pro_places`) | A free place costs email, not money, and some of a day's emails have to stay for everybody else. Those accounts use the day's alert emails as paying ones do, except for the last 15, which stay for who pays (`notify.PaidReserve`; whether a team pays is read only once the others are used). So more places leave fewer for everybody, and none of them takes a paying account's. The page says so. A lower number ends nobody's Pro |
| A row is deleted a year after it ended, and with the account | It holds an address and a note |

### From an AI app

An operator can give it from an app they connected (`internal/account/freepro_app.go`,
the tools `pro_waitlist` and `give_pro`).

| Decision | Why |
| --- | --- |
| A tick of its own on the page that connects an app, empty each time | A connection from before, or one made in a hurry, gains nothing by itself |
| To everybody else the tools are unknown ones | There is nothing for them to ask for |
| Two calls, and a code that gives what it was shown with | An app has no page of ours where a person presses a button. A list, a day or an email that changed since is shown again and gives nothing |
| An app sees the ends of each address, of its domain too, and the row's number | The addresses were given to us and not to the maker of an app. Who it is exactly stands on the waitlist page. What a stranger typed as an address can't speak to the app either |
| The limits, who is left out, the emails and the log are the page's | It is the same code. The log names the app |
| An access token of such a connection is kept for a month after it ran out | It opens nothing. With it the app is told to renew it when it asks what tools there are, instead of getting the short list |

### Rollback

Before a rollback that lasts past a free Pro's last day, set the teams that have Pro for free to Free by hand (`teams.plan`, for each `free_pro` row with `raised` and no `ended_at` whose team's plan is `pro` and has no subscription that is active, trialing, past_due or pending): an older version does not end it.

### Several people at once

| Decision | Why |
| --- | --- |
| Pro for many at once is all or nothing | `GiveFreePros` gives it to everybody the page showed in one transaction, each with an email that waits. If somebody on it got Pro or paid in between, or a place is missing, nobody gets it and the page is shown again |
| A press gives what the page showed and nothing else | The form carries a hash of the people, the day, the words and the email's sender. Where they differ now, the page comes back with what is there now. A second press of the same form gives nothing and sends nothing |
| Those emails wait with the written ones (`written_mails`, feature `free_pro`) | They share that queue's part of the day, so sign-in links and alerts keep theirs, and one that fails doesn't stop the others. Just before each is sent it is checked again: no email to somebody whose free Pro ended, who pays by then, or who was written to from the Free Pro page |

## Signing in with a password (2026-12-25)

| Decision | Why |
| --- | --- |
| A password typed at `/signup` waits, hashed, in `pending_passwords` under the hash of a value only that browser holds. It becomes the account's when that browser proves the address with the link or the code; anywhere else the link signs in without it | An address is anybody's to type. Whoever reads its mail must never end up with a password somebody else chose |
| argon2id, 19 MiB, two passes, one lane, a salt each; the cost is in the hash and an older one is replaced at the next sign-in. One hash runs at a time, up to 12 wait up to 8 seconds, the rest are asked to try again. Browsers we do not know get 8 of the 12 places and 60 hashes a minute together, and one network (`httpx.Site`) 10 of those. Many networks together can still fill the 60; a browser that was signed in there before, the email link and Google do not need them | OWASP's setting; one at a time keeps a burst of sign-ins from taking a small server's memory from the checks |
| At least 10 characters, at most 256, no rule on symbols. Refused: about 65,000 common passwords, English words and names, alone, doubled or with a few digits beside them, keyboard runs, numbers, and the address itself (`GoodPassword`). The list is kept as the first five bytes of each SHA-256, made from the word lists of zxcvbn 4.4.2 (Copyright (c) 2012-2016 Dan Wheeler and Dropbox, Inc., MIT licence) | Length and not being common are what counts; as hashes the list is small and nobody has to read it |
| "That email and password don't match" is the one answer, after the same work, for an address with no account, one with no password and a wrong password. Sign-up and "Forgot password?" answer the same for every address | The form does not say who has an account |
| Tries in 15 minutes: 30 from one connection, 10 from one connection at one address, 60 at one address from everywhere. A browser that was signed in there has a mark (`opensi_known`, good until the password changes) and 10 tries of its own, 30 for all such browsers of one address | Guessing from many places ends, and does not keep the owner out |
| Setting a password takes the one now, or having signed in by email or with Google in the last 15 minutes (`opensi_proved`, bound to the session). It gives this browser a new session, ends every other one and the sign-in links already sent, and sends an email (three a day at most). It goes through only while the password and the session are still those it started from (`SetPassword`). Apps connected by the person stay, and the page says so | A session taken from a browser is not enough to keep an account |
| No analytics script is on a page where a password or a code is typed | What is typed there is for us alone |

## Passkeys (2026-12-25)

| Decision | Why |
| --- | --- |
| WebAuthn with `github.com/go-webauthn/webauthn` (BSD-3), not our own reading of CBOR and signatures | Checking them is where home-made versions go wrong |
| A passkey is the whole sign-in: discoverable, with user verification required, at the sign-in and when it is added | It stands in place of a password, so having the device is not enough |
| It is added in Settings by somebody signed in, and never opens an account. Adding or removing one takes the same proof as setting a password, and sends an email; removing one ends the other sessions | An account needs an address that works. A session taken from a browser must not become a way in that stays |
| What a browser is asked to sign goes out sealed with `SESSION_SECRET` (`seal`) and comes back with the answer: 15 minutes, once, for a sign-in or for one person's new passkey. Nothing is stored for a visitor who only opens the page | The sign-in page is anybody's to open, any number of times |
| We store the public key, its counter and a random handle, no attestation. A counter that goes back is refused | We don't choose which devices are good, so what one says of itself is not ours to keep |
| At most 10 for one person. Each has the name its owner gives it, or the kind of device and the day; setting a password leaves them, and that page says so | |
| Off where `BASE_URL` is an address of numbers or plain http (but for localhost) | Browsers give no passkeys there |
| On the sign-in page the email field offers them (`autocomplete="username webauthn"`), and one line under the form has a button. Google, and an email with a password, stay the only two ways on the first look | People who have one are offered it where they type; the others are not asked to choose |

## GitHub (2026-12-25)

| Decision | Why |
| --- | --- |
| "Continue with GitHub" is there once `GITHUB_CLIENT_ID` and `GITHUB_CLIENT_SECRET` are set: an OAuth app with the callback `BASE_URL/auth/github/callback`, asked for `user:email` alone, with `state` and PKCE (S256) in a cookie of its own | Nobody is shown a button that leads nowhere, and we ask for nothing we don't use |
| Only the primary address counts, and only once GitHub calls it verified. Its made-up `@users.noreply.github.com` addresses don't | Another address on a GitHub account can be an old one that is somebody else's by now |
| GitHub opens a new account, never one that is there already: the usual sign-in email goes to the address, with its limits, and the link is made once the address is proved in the browser that asked. Or the person links it on `/app/password/github`, after the same fresh proof as a passkey | GitHub's word says who held the address once, the email says who reads it now |
| A removal is kept (`github_removals`, GitHub's number and the person): that account is linked again only from `/app/password/github`. Removing it takes the same proof, ends the other sessions and sends an email | What was taken away does not come back by a press |
| After the first time the account is found by GitHub's number for the person (`github_accounts`) | An address there can change |
| Somebody who has an account already gets an email when a GitHub account first signs in to it. Settings lists those accounts and removes them; the page that sets a password says that they stay | An address that changed hands must not leave a way in that nobody knows of |
| GitHub's key is used for its two questions and not stored | |
| The first look has at most three ways: Google, GitHub, and an email with a password. The link by email and a passkey are one line under them | |

## Offers on Pro (2026-12-25)

A full price, and for a time a lower one (`/admin/offers`, tables `offers` and
`subscription_prices`).

| Decision | Why |
| --- | --- |
| The full price is a setting, and has to be the price of the products at Dodo Payments | The two are compared before an offer is turned on and before each checkout, so neither can be changed alone |
| The least that Pro is sold for is a row in the database (`offer_floor`), $9 and $79 at first, changed on `/admin/offers` | It may go lower later without a release. No setting, form, stored offer or price at the provider goes below it; checked when an offer is saved, turned on, shown and sold (`account.Floor`). It counts at once on the instance that changes it, and within a minute on others |
| Changing it names the old and the new price, asks once and is in the audit log. It cannot go above the full price, nor above an offer that is turned on | People were told that offer's price until its last day |
| Beside it stands what Dodo's fee leaves, and a price that leaves nothing is refused | Pricing page of Dodo Payments, read on 25 December 2026: 4% and 40 cents, 1.5% more from outside the US, 0.5% for a subscription, 3% for PayPal or paying later, 5% of a recovered payment; the percentage is taken of the total with tax. That is 6% for a usual card and 14% at the most. What the site costs to run is not in it |
| No page says "was", strikes out a price, counts down or says how many are left | A former price has to be one that was really asked for a good while (16 CFR 233.1), and a price that is announced as an introduction has to go up afterwards (233.5). India's guidelines on dark patterns (2023) forbid false urgency. The page says the full price, which everybody else pays, and the last day |
| An offer to everybody runs 62 days at most, and the full price then stands for at least as long as it ran | A price that is always there is the price |
| Once on, an offer can be stopped but not changed | People were told its price and its last day |
| At Dodo an offer is two flat discounts, one for each product | A flat amount gives the exact price ($12 less $3); a percentage would have to be rounded. Checked in Dodo's test mode on 25 December 2026: the free trial does not use up a payment of a discount that is limited to some, and checkout shows full price, discount and total |
| Checkout has no box for a code | Two offers never add up. With an offer to everybody and one behind a link, each period has the lower price of the two |
| The discount has no last day at Dodo, and stopping an offer changes nothing there. The site names its code only in a checkout it opens while the offer runs, which ends after an hour. A payment link of Dodo's takes a code in its address (`discountCode`), so whoever has a code can use it there, after the offer too, until the discount is deleted in Dodo's dashboard or its usage limit, where a number of buyers is set, is reached | Dodo's guides (docs.dodopayments.com/features/discount-codes and /features/subscription, read 25 December 2026) do not say whether a discount that expires during the free trial is still taken off the first payment |
| What Billing and `/admin` say a subscription was sold for is taken from the metadata only with the mark of a checkout the site opened (an HMAC under `DODO_WEBHOOK_SECRET`) | A payment link takes metadata from its address |
| A subscription that is not known yet changes the row of a team with one that has not ended (paying, on hold or paused) only with that mark, which covers the team. Without it an event that would take that row (active) is not applied, is logged and goes to `ADMIN_EMAILS`, once a day; an event that pays for nothing leaves the row as before. A team whose subscription has ended, or that has none, takes it, and a known one is found by its ID | A checkout opened before a deploy, and every later event of a subscription, keep working |
| A marked event of another subscription takes the row from a paying one and is applied; `ADMIN_EMAILS` gets both IDs, to refund or cancel one, once a day for the two. A team has one row, so the site does not keep the other ID: if the one in the row ends while the other is still paid, the team is on Free until the other is billed again, which puts its plan back. The email says so | Keeping a second subscription and asking the provider about it is a table change and a second source for the plan, for a case someone has to settle by hand anyway |
| While Stripe or Razorpay sells Pro there is no offer, and their checkout opens only at the full price | Only Dodo can charge the lower price |
| A checkout whose price Dodo does not confirm (4 s, twice) does not open | A buyer is not sent on at a price nobody checked |
| Once the full price is raised, a subscription whose price was not noted is read from Dodo, once an hour at most. Without a plain price in dollars it is left out of the revenue on `/admin`, and Billing says that receipts have it | The new price is not what they pay |
| The price goes along as metadata and is stored with the subscription | Billing can say what this team pays and until when. After a change between monthly and yearly it is not known, and nothing is said |
| Turned on in test mode, or against another full price, an offer is not shown | What it takes off is not known to be right |
| An offer shows only while checkout is open | Nobody could take it |

## Writing to people (2026-12-26)

An operator writes to those on a waitlist, or answers a message, on
`/admin/write` (tables `written_messages` and `written_mails`,
`account.Outbox`). It replaces two links that opened the operator's own mail
app.

| Decision | Why |
| --- | --- |
| One email for each person, through the site's own mailer | A link to a mail app put everybody in Bcc of a private mailbox, and nothing on the site said who was written to |
| Answers go to `CONTACT_EMAIL` with `Reply-To`; nothing is sent while it is empty | The sender's address has no mailbox. An answer that bounces is worse than no email |
| The press stores the text and an email for each person in one transaction, and sends after | Whatever stops in between, nobody is lost. The minute's mail job carries on |
| The key at the mail service is made of the text, the email and a round. A new round starts only where the email surely did not go out, or a day after it may have | The service knows a key for 24 hours. A new key for one that arrived is a second email |
| An email that got no answer is tried again under its key for 23 hours at the most, then it says "Not sure" | After that nobody can tell whether another try is a second email. A person decides |
| Those to a waitlist come out of the weekly email's half of the day and get at most half of it (17 of 35), answers out of what alerts leave | 100 emails a day is all there is, for sign-ins too. The weekly email has one day to go out, so a long list must not take its share |
| An error of the mail service itself (5xx) counts as no answer | The gateway in front of it can give up on an email that arrives |
| What waits can be stopped, and stops by itself when the feature opens | With a long list the rest waits for days, and may be out of date by then |
| A written email does not use up the notice that a feature is ready | That one was promised, and goes by itself |
| Somebody with Pro for free is not on the page for the Pro plan, and is left out if they get it before the email goes | It would tell them to buy what they have |
| Only lists of features that are not open yet can be written to | That is what the operators' page lists. Who waits for a service we do not watch was promised one email and nothing else |
| The waitlist no longer says "one email and nothing else", but only where a link to leave can be made | It has to be true |
| Who joined when it did say so keeps that: `waitlist.news_ok` is 0 for them, and `/admin/write` never offers, takes or sends to them. It says how many it leaves out. The notice that a feature is ready goes to them as before | A promise is kept, not passed on to an operator to remember |
| A join sets `news_ok` only where the words that answer it allow news: not where no link can be made, for a service we do not watch, on the weekly email’s list (one confirmation link and nothing more) or by the one-press button of a signed-in account (“We’ll email you when it’s ready”). Joining again under such words sets it; nothing clears it | The mark is what the person was told. One yes of theirs for a feature counts for it |
| An answer repeats what the visitor wrote, with no web address that opens, and never what was written about security | The form can be sent with somebody else's address. What they wrote is not made into a link in our name |
| Plain text, 200 people at a time, no attachment, no open or click tracking of ours | |
| Texts and whom they went to are kept for a year; earlier they go with the account, the waitlist entry or the message | |

## The sponsor's sign (2026-12-25)

Up to three companies at a time pay for a sign with their logo in the city on
the home page (`/sponsor`, `/admin/sponsors`, tables `sponsor_*`).

| Decision | Why |
| --- | --- |
| The sign is in the city and nowhere else, on a dark tower with no windows and no ring, with the word "Sponsor" under it. The code that sells it does not touch the engine | What is paid for must never look like a status, or change one |
| It has one of the fixed places for a logo in the city (10 on a wide screen, 5 on a narrow one, `settle` in `static/city.js`) and keeps it for the whole paid time, however many services have a problem. Those share the other places | Who pays gets what they paid for, and the picture never fills up |
| It hides nothing that has a problem: a building with one that would stand behind the sign changes places with the nearest one that doesn't, and no label lies over it or under it | A sign that hides an outage would cost the page its use |
| Without a sponsor the service whose place it was has its logo back. Every other building stays where it is | Switching it off takes nothing with it |
| Checks decide whether a sign can be paid, not a person (2026-12-26). One that can't run lets nobody through and says to try again. A company whose status we show cannot buy it | Nobody pays for a no, a sponsor waits seconds and not days, and no reader has to ask whether we were paid by whom we measure |
| Whoever asks shows that the website is theirs: a code to admin@, administrator@, webmaster@, hostmaster@ or postmaster@ at the registered domain (the five of the rules for certificates), or a value on the website or in its DNS. The website's own logo needs that too | Else anybody could light another company's sign: an ordinary address at a domain may belong to anybody who was given one. Domains where everybody can have an address or a website don't count. A code and no link, because mail filters open links |
| The website has to open over https, is followed to where it leads, may not be a page on another website, and its name may not have a tracked service's in it. The name on the sign has to stand on it, and may not be taken for a tracked service, a well-known company or us. A well-known company's name, in the name or the address, stands only on a domain of its own from a table in `internal/sites/vet.go`. A bank's or a payment or crypto-exchange company's name is refused wherever it stands off those; another everyday name also beside that company's products and everyday words. A host of more than twelve words is not read | A sign must say who paid for it |
| What a page at a longer address says is checked at the home page of its host too, and only that one can hold the line that shows whose it is. A redirect to another host, other than with or without "www", counts as another website | Many people can have a page at one host |
| The answer to an ask writes everything it checked in one statement. A form that failed keeps the name and the logo, never the address | Two forms at once must not mix what one of them proved with what the other one typed |
| Banned kinds are told by words of the home page (`internal/sponsor/kind.go`) and by Cloudflare's filter for harmful and adult websites. No model is asked | Free, and it can say why |
| A logo that is a copy of one of ours in `web/static/logos` is refused, by its shape | It would be taken for that service. The operators get an email about each sign, with the way to take it down |
| The website is looked at again before the payment and once a day. A website has to stay at the domain that was proven. Closed for a day, or at once for a broken rule, the sign goes dark; after three dark days it is over and the days left are paid back. While our own connection is bad nothing is counted, and a website is asked again in an hour | A machine's no must not keep anybody's money |
| Looks that can't tell are counted: at two in a row the operators get an email, at three the sign is dark until a look passes, and its sponsor gets an email. After three dark days it is over, and the days left are paid back, the dark ones too | What can't be checked is not shown, it says nothing of the website, and it may be our fault |
| An ask whose website passed, but whose owner can't show that it is theirs, can be approved by hand, and the checks then leave that website alone. A website that never passed is not stored: its owner is told why, and a refusal for a name says where to write | A check can be wrong. Nothing of a refused website is kept |
| A secured week for a later date sends no money back to the sponsor it replaces before that date. When the week is off before it starts, that sign stays | Else somebody could end another's sign for nothing |
| Codes are capped for everybody (8 a day), for one website and for one place they are asked from, none goes once half of the day's mail that alerts on Free share is used, and one visitor has one website checked at a time. The daily look has a turn of its own | One visitor must not use up what is there for all |
| The logo is decoded and drawn anew as a PNG of 256 pixels, and served from our own address. PNG, JPEG and WebP only, 2 MB and 2048 pixels a side at most | What a stranger sent is never served, an SVG can hold a script, and no visitor's browser asks the sponsor's server for anything |
| One payment for a fixed number of days, 7 or 30. It never renews | A sign nobody watches should not go on costing. No length is longer than the 30 days in which Dodo takes a refund |
| The price is ours and goes to Dodo with each checkout; the product there is one that takes any price | A price can change on `/admin/sponsors` without a second product. Dodo has such a price in USD, EUR and GBP only |
| Before a checkout opens, Dodo is asked what it will charge, and a price that is not ours opens none | A product set up in another way would take the wrong sum |
| A payment counts only when it is of a checkout that we opened and stored, and once | An event can come twice, and another product's payment is none of ours |
| Every change of the signs locks the one row of the settings first | Two payments at once are taken one after the other, and the second sees what the first did |
| There are three places (`sponsor.Seats`, 2026-12-26), and an order keeps the one it starts in (`sponsor_orders.seat`). An order starts in the first place that is free for all of its days, at once if one is | More would fill the picture. A refund, a dark sign or one that is taken down touches nobody in another place |
| One website has one place at a time: what is bought again starts after what is paid for already, and no later change of dates puts two of its signs on the same days | Else one company could have all three, and somebody who renews early would pay twice for the same days |
| When a place comes free, a secured week that waits goes there on its date, and the sign that was to end for it stays | Nobody makes room while there is some |
| A secured week replaces nobody while a place is free. With all three taken or booked it is the sign with the least time left that isn't secured. Those that wait get a later date, or another place where that is sooner. While all three are secured the next one waits for the first of them | It is what a secured week is for, and the page says so beside the prices. The one with the least time left loses the least, and gets that back |
| Of places that are free at the same time, and would cost nobody anything else, an order takes the one that stood empty for the shortest time | A longer gap stays whole, so that somebody else can use it |
| A sign can be cut short a second time, so one payment can be owed back in several parts for one reason. What is owed is counted under the lock of the settings, less what is owed already. A part that waited for the later day is due with the earlier one | Each day is paid back once, when the sign goes dark |
| A date can be more than 30 days after its payment, where Dodo takes no refund any more. The pages and emails say that such money is paid back another way | No limit on how far ahead one buys would hold for a sign whose date a secured week moves |
| A narrow picture has one place for a sponsor. The signs that are up take turns there, 10 seconds each, and the first of them is picked at random for each visit. With reduced motion that pick stays | Five logos fit there, and four stay with the services. Each sponsor gets the same share, and `/sponsor` says so before anybody pays |
| Days that come free (before a date a secured week moved, or of a sign taken down) go to whoever pays next and fits there. Nobody who waits is moved up | A later date is already what they were told. The rules say a later buyer can get those days |
| A day that has begun counts as unused, and tax is paid back with it | In doubt the sponsor gets the money |
| Money that is owed goes back by itself within minutes, once. A refund that Dodo took and can no longer be found there waits for an operator. One with no answer from Dodo is looked up there before another is made; one that surely was not sent is tried again five times, then an operator hears of it | Two refunds cannot be taken back, and nobody should wait for one |
| Dodo takes a refund for 30 days after a payment. After that the page says to pay it back another way and to record it | The days count from the payment, and somebody who waits pays before their sign goes up |
| An order's page has no sign-in: whoever has its link sees it. It is not indexed, sends no referrer and is left out of the logs | One payment is no reason for an account |
| Subscribers without ads do not see it | They pay for that |

## Get started

| Decision | Why |
| --- | --- |
| The guide (`internal/account/guide.go`) is a card in the corner of the signed-in pages, not a page of its own | A person learns the product by seeing it. A step leads to the page where that thing is always done |
| The overview of an account with nothing in it shows the popular services as they are, each with "Alert me", until three have an alert, the plan is full, every step is done, or the card is closed with something set up | An empty page explains nothing, and one press there is a first alert |
| What is done is read from the account: an alert exists, a place other than email exists or a test to the email went out, a website is watched, an app is connected | A step done on another page, by a teammate or by an AI app counts too, and nothing has to be stored |
| The card is open where its step is done and on the overview, small on every other page, and one line on a small screen. Closed or made small is kept in a cookie, `opensi_guide`, for a year | It has to stay out of the way, and it is a matter of one browser |
| "Alert me" changes its row in place (`guide.js`); without scripts it loads the page | Several can be pressed one after another |
| The example of an alert is the last real problem of the service that was picked (`web.LastProblem`). One we came late to has no times, and a service with none says since when we have seen none | An invented outage of a real company would be untrue |
| The steps are counted by the server (`guide_shown` on the overview only, `guide_step_started`, `guide_closed`, `test_alert_sent`). What was done keeps the event it has on other pages, with `from: guide`. An event holds the step and the kind of place, never a name or an address | A card on every page must not count every page |
