package web

import (
	"strings"
	"testing"
)

// "vercel" was another name of Vercel's AI Gateway and is now the slug of
// Vercel itself. The gateway's other names still lead to it.
func TestTheVercelNameMovedFromTheGatewayToVercel(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	c := w.Engine.Snapshot().Catalog()

	if s := c.Resolve("vercel"); s == nil || s.Slug != "vercel" || s.Category != "infra" || !s.Platform {
		t.Fatalf("vercel resolves to %+v", s)
	}

	for _, name := range []string{"vercel-gateway", "ai-gateway"} {
		if s := c.Resolve(name); s == nil || s.Slug != "vercel-ai-gateway" {
			t.Errorf("%s does not name the gateway", name)
		}
	}

	for _, path := range []string{"/status/vercel", "/is-vercel-down"} {
		h, params := route(w, path)
		res := do(t, h, in{url: path, path: params})

		if res.code != 200 || res.location != "" || res.ex.ResponseHeader("Location") != "" {
			t.Errorf("%s: %d, moved to %q", path, res.code, res.ex.ResponseHeader("Location"))
		}

		// Its status page is the canonical of both.
		if m := canonicalLink.FindStringSubmatch(res.body); m == nil || !strings.HasSuffix(m[1], "/status/vercel") {
			t.Errorf("%s: canonical %v", path, m)
		}
	}
}
