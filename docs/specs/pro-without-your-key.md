# Pro without handing over your key

Status: building (PR on `claude/project-thread-utqec7`).

## Why

Many buyers will not give a production API key to a status site, and they
are right to hesitate. Pro's lead path therefore needs no key: the customer
runs the check on their side, with their own key, and sends us only the
result. Key mode stays, for people who would rather we run the check.

## What the customer does

1. On the dashboard, under "Your own calls", they add a check they run: a
   name, the provider and the model. The provider decides how the call is
   made (OpenAI-style, Anthropic or Gemini) and which official status sits
   beside it. They get a report token, shown once.
2. They store the token as a secret (`OPENSI_REPORT_TOKEN`) beside their
   provider key, and paste one of two snippets shown on the dashboard:
   - a GitHub Actions workflow that runs every 10 minutes (each run uses
     a few seconds of the customer's Actions minutes), or
   - a shell script for cron, every minute or longer.
   The snippet makes one minimal call to the provider (one-token answer)
   with their own key, times it, and posts the outcome to OpenSI.
3. The dashboard shows each check's latest result next to the provider's
   official status, the same table as key mode. Three failed reports in a
   row alert their channels once, and again when a report passes, exactly
   as key mode does.

## What is sent

`POST /api/v1/checks/results` with `Authorization: Bearer <report token>` and a
JSON body of at most 1 KB:

    {"status": 200, "latency_ms": 812, "error": ""}

- `status`: the provider's HTTP status code, or 0 when there was none.
- `latency_ms`: how long the call took, 0 to 600000.
- `error`: `"timeout"` or `"network"` when status is 0, else empty.

Nothing else is accepted: no prompt, no answer, no key, no headers. An
unknown field is refused, so a snippet cannot leak more by mistake. The
provider and model are already on the check the token names.

The class is ours to work out, with the same rules as our own checks:
2xx ok, 429 rate limited, 401/402/403 key refused, 408/504 timeout, 5xx
server error, other 4xx bad response; status 0 is a timeout or a network
failure.

## Answers

- 202 and `{"class": "ok"}` (or the class) when stored.
- 401 for a missing, unknown or removed token.
- 400 for a body that is not exactly the shape above.
- 403 when the check is beyond the team's plan (after a downgrade).
- 429 when a report for the same check arrives within 30 seconds of the
  last stored one; the next one counts.

## Rules (pinned by tests)

- The token is 32 random bytes; only its SHA-256 is stored, as for API
  keys. It is shown once and never logged (the request log redacts the
  Authorization header).
- A reported check stores no credentials, is never run by our cron, and
  counts against the same allowance as key-mode checks (Pro 5, Team 15).
- Reports reach only the owning team's dashboard and alerts; they never
  feed the public status, the snapshot or any public page.
- No-key mode needs no `ENCRYPTION_KEY`. Pro is sold wherever payments and
  sign-in work; key mode appears only where keys can be stored.

## Copy

- /pricing, the Pro card, the home page answer and the Pro line in the free
  outage email lead with the no-key path: "Your key stays with you: a small
  check you run sends us each call's status and latency, and we show it
  next to the official status and alert you when it fails."
- Key mode follows as the option, recommending a separate key with a low
  spending limit.

## Not in this version

- Alerting when reports stop arriving (silence). The dashboard shows when
  the last report came.
- Rotating a token in place: remove the check and add it again.
- Snippets for every probe kind: OpenAI-compatible, Anthropic and Gemini
  calls are written out; other kinds get the reporting half and a line
  saying where their own call goes.
