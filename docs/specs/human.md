# Appointment alerts at /human

## Goal and boundaries

Let a visitor browse the next two weeks at Superhealth Koramangala and follow a doctor or specialty by email. The visitor completes booking on Superhealth. We never sign in there, hold a slot, take a patient ID, or change AI service status, ranking, team entitlements or subscriptions.

## Shape and precedents

- Reuse the account session, Google return path, site layout, mail transport, daily mail budget, GoFr cron and Dodo signed event inbox. No second login, crawler per user, billing provider or mail queue.
- One shared poll reads the public directory and bounded, batched availability pages. Only a complete snapshot can trigger mail. Keep the last good view with a stale warning. Keep one shared polling lease.
- Watches belong to a user. Match in chronological order and send to the account mailbox. Stopping a watch leaves the account's usage intact. A unique key covers the account, doctor, local date and start time even if the provider changes the slot ID. A second key limits usage across watches. A failed send releases its claim. Use the same delivery key on retry. Openings found in one scan are one email. Leave out times that start within two hours. A claim of a server that was killed is given back after ten minutes.
- Appointment emails, free and paid together, have a quarter of the day's site budget (17 of 70), out of the half that the weekly email may use, and never the last emails of the day. Alerts about outages come first.
- One free email ever per account. It waits for a time that opens after its watch was saved: one that a reading made since then did not list. Times that only came within the two weeks we read count once nothing is left of what was listed at the save. A pass also emails what is listed already. A one-time ₹99 pass lasts 336 hours from confirmation and permits the first ten distinct matches per calendar day in India. No renewal. An unused free email remains after expiry. Separate test checkouts from live purchases. Follow the sponsor checkout precedent of matching a signed payment to a saved session.
- Keep watch choices out of analytics and query strings. Persist identifiers and usage hashes, cascade on account deletion. Email contains appointment details. No booking history. An emailed opening is forgotten after 30 days; that an account had its free email stays with the account. The privacy page says all this while the page is on.

## Review and rollout

Leave HUMAN_APPOINTMENTS off until the operator confirms permission and polling limits with the provider, reviews privacy and refund terms, and verifies email capacity. A provider schema change or rate limit can interrupt monitoring. Set HUMAN_APPOINTMENTS=on on the main server with simulated probes off. Use the same feature and billing settings on every web replica so any of them can accept callbacks. Use existing Google and mail settings. Only configure DODO_PRODUCT_HUMAN after verifying a dedicated one-time, tax-inclusive INR 99 product with currency switching and discounts disabled. Use existing Dodo test mode and an administrator first. Verify payment, replay, refund and expiry before selling. A redirect never grants access.

A quarter of the budget serves one or two busy passes. Raise the mail plan and this share before selling, and let the refund and terms pages speak of the pass.

To run the page with nobody asked, set SIMULATE=true and point HUMAN_STAND_IN at a made-up provider on 127.0.0.1, as `bash smoke/run.sh --human` does. Outside a simulated run the setting is not read.

An admin chooses on the page how often the times are read while somebody follows a doctor: every 1 (the default), 2, 5, 10, 15, 30 or 60 minutes, or off. It is one setting in the database for every replica, and it counts from the next minute on. With off nothing is read, no email is claimed or sent, and the last times stay on the page with their date. What the provider asks for (Retry-After, a 429, an authorization failure) and the pause after a failure go before the choice.

HUMAN_APPOINTMENTS=admins opens the page to whoever is signed in with an address on ADMIN_EMAILS, for a trial. Everybody else, signed in or not, gets what an address with nothing at it gives, whatever the method, and no public page speaks of it. Only the watches of admins count, each day up to ten openings each, so an unused free email stays unused. The pass is not sold. Whoever leaves ADMIN_EMAILS has no page and no emails from the next start on; their watches stay in the database, unread, until they delete the account or are an admin again. A request names the contact page, because this one is not there for the provider.

## Acceptance and rollback

Test partial feeds, pagination, duplicate openings, overlapping rules, daily limits at midnight IST, expiry, failed mail and signed payment routing. Check the site with and without a session. Disable sales by clearing the product setting. Honor outstanding passes before turning off polling. Leave additive tables in place on rollback.

## Source protection

All replicas compete for one MySQL lease. The winner makes at most 16 requests per scan, serially, at least three seconds apart. The cron runs once a minute for accounts with alerts remaining, and reads as often as an admin chose. With only visitors it refreshes at most once per ten minutes. With neither it stops. Cache the directory for six hours. Page views never fetch upstream. A missing database or failed lease means no outbound request. A timeout, bad payload or failed page discards the scan. Back off exponentially with jitter and honor longer Retry-After dates and seconds. A 429 pauses for at least one hour. A refusal (401, 403, or 405 to a plain GET) pauses for at least a day, and the page says that the provider doesn’t let us read. We don’t look for a way round it. Only one scan may probe again.

- For a source outage, retain the last snapshot, pause mail and check the provider before the next automatic attempt.
- For a changed directory or repeated partial pages, disable polling and update fixtures before resuming.
- For a mail failure, check the site budget and mail provider. Failed sends release their quota and retry on a fresh scan.
