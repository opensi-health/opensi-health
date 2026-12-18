package main

import (
	"context"
	"net/http"
	"time"
)

// keepWarmPath is what the keep-warm asks for: GoFr's liveness answer, which
// reads no database and renders no page.
const keepWarmPath = "/.well-known/alive"

// keepWarmMin is the shortest KEEP_WARM accepted: the request is there to
// count as traffic, not to load the site.
const keepWarmMin = time.Minute

// keepWarmEvery reads KEEP_WARM: how often the instance asks its own public
// address for its liveness answer, so that a host that stops an instance with
// no traffic (ZopCloud's scale to zero) does not stop this one. A stopped
// instance runs no checks and greets its next visitor with the host's start-up
// page. Empty or "off" turns it off; a value that is not a duration of at
// least a minute is refused, and the instance says so at start.
func keepWarmEvery(v string) (time.Duration, bool) {
	if v == "" || v == "off" {
		return 0, true
	}

	d, err := time.ParseDuration(v)
	if err != nil || d < keepWarmMin {
		return 0, false
	}

	return d, true
}

// keepWarm asks baseURL+keepWarmPath every interval until ctx ends. It goes
// through the public address on purpose: a request the host's front never
// sees would not count as traffic. A failed request is logged and the loop
// goes on; the next one may wake the instance.
func keepWarm(ctx context.Context, client *http.Client, baseURL string, every time.Duration, errorf func(string, ...any)) {
	t := time.NewTicker(every)
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+keepWarmPath, http.NoBody)
		if err != nil {
			errorf("keep-warm: %v", err)

			return
		}

		req.Header.Set("User-Agent", "opensi-keep-warm")

		res, err := client.Do(req)
		if err != nil {
			if ctx.Err() == nil {
				errorf("keep-warm: %v", err)
			}

			continue
		}

		_ = res.Body.Close()

		if res.StatusCode != http.StatusOK {
			errorf("keep-warm: %s answered %d", baseURL+keepWarmPath, res.StatusCode)
		}
	}
}
