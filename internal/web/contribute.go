package web

import (
	"net/mail"
	"regexp"
	"strings"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/analytics"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
)

// The three things a visitor can offer. The form stores the offer and an
// address to answer it at, and nothing else: a key is handed over later, by
// a channel we agree on, never through this form.
var contributeKinds = map[string]bool{"tokens": true, "code": true}

// looksLikeAKey matches what a pasted credential looks like: a known key
// prefix, or one unbroken run of 40 or more key characters.
var looksLikeAKey = regexp.MustCompile(`(?i)\b(sk|pk|rk|phc|ghp|gsk|xai|hf|r8)[-_][A-Za-z0-9_-]{16,}|AIza[A-Za-z0-9_-]{16,}|[A-Za-z0-9_-]{40,}`)

func (w *Web) contribute(ctx *gofr.Context) (any, error) {
	sent := httpx.From(ctx).Query.Get("sent") != ""

	key := "contribute"
	if sent {
		key += "|sent"
	}

	return w.public(ctx, key, func() (string, *Page, error) {
		p := w.page(titled("Contribute"),
			"Help keep independent Super Intelligence (AI) status measurements running: offer API credits, or help with the code on GitHub.",
			"/contribute")

		calls := calledCount(p.S, w.Config.Get().Cost) > 0
		if !calls {
			p.Desc = strings.Replace(p.Desc, "Help keep independent Super Intelligence (AI) status measurements running", "Help start independent Super Intelligence (AI) status measurements", 1)
		}

		p.Nav = "contribute"
		p.crumbs(Crumb{"Contribute", ""})
		p.D = map[string]any{"Sent": sent, "NotCalled": notCalled(p.S), "Calls": calls}

		return "contribute", p, nil
	})
}

// notCalled is the model APIs on the site that this instance does not call:
// each is known through its official page, its endpoint or user reports
// alone. A key or credits for one is what would turn it into measurements.
func notCalled(s *engine.Snapshot) []*engine.Service {
	var out []*engine.Service

	for _, v := range s.Services {
		if v.Def.Category == catalog.CatLLM && present(v) && measuredHow(v) != howCalls {
			out = append(out, v)
		}
	}

	return out
}

func (w *Web) contributeSend(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	if !ex.SameOrigin(w.BaseURL) {
		return w.fail(ctx, httpx.Forbidden("cross-site request refused"))
	}

	kind := strings.TrimSpace(ex.Form.Get("kind"))
	raw := strings.TrimSpace(ex.Form.Get("email"))
	provider := strings.TrimSpace(ex.Form.Get("provider"))
	note := strings.TrimSpace(ex.Form.Get("note"))

	if !contributeKinds[kind] {
		return w.fail(ctx, httpx.BadRequest("Please choose what you would like to offer."))
	}

	addr, err := mail.ParseAddress(raw)
	if err != nil || addr.Address != raw || len(raw) > 254 || !strings.Contains(raw[strings.LastIndex(raw, "@")+1:], ".") {
		return w.fail(ctx, httpx.BadRequest("Please give an email address we can answer you at."))
	}

	if len(provider) > 120 || len(note) > 1000 {
		return w.fail(ctx, httpx.BadRequest("Please keep the provider to 120 characters and the note to 1,000."))
	}

	if looksLikeAKey.MatchString(provider) || looksLikeAKey.MatchString(note) {
		return w.fail(ctx, httpx.BadRequest("Do not put a key in this form. Tell us what you can offer and we will write to you to arrange the rest."))
	}

	if !w.contributeLimit.Allow(ex.IP) {
		return w.fail(ctx, httpx.TooMany("That is a lot of offers. Please try again in an hour."))
	}

	if w.Store != nil {
		if err := w.Store.SaveContribution(ctx, kind, strings.ToLower(raw), provider, note, w.Now()); err != nil {
			ctx.Logger.Errorf("save contribution: %v", err)

			return w.fail(ctx, err)
		}
	}

	// Tied to the browser's anonymous id, so an offer can end a funnel.
	w.track(ex, analytics.BrowserID(w.PostHogKey, ex.Cookie), "contribution_offered", map[string]any{"kind": kind, "has_provider": provider != ""})

	return response.Redirect{URL: "/contribute?sent=1"}, nil
}

// track sends a product event, unless the request is from a browser driven
// by a program (analytics.Automated): our own release walks are not visitors.
func (w *Web) track(ex *httpx.Exchange, distinctID, event string, props map[string]any) {
	if analytics.Automated(ex.Header.Get("User-Agent")) {
		return
	}

	w.Track(distinctID, event, props)
}
