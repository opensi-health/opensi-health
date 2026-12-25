package web

import (
	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/errorwords"
)

// downOrMePath is the page that says what an error message likely means. It
// takes nothing from a visitor: a pasted message is matched in the browser,
// and this handler never sees it.
const downOrMePath = "/down-or-me"

// readsErrors reports whether that page knows the messages of a service: the
// pages of these services lead to it.
func readsErrors(slug string) bool {
	return slug == "anthropic" || slug == "claude-code" || slug == "openai"
}

// errorGroup is the messages of one company, as the page lists them.
type errorGroup struct {
	Company errorwords.Company
	Rules   []errorwords.Rule
}

func (w *Web) downOrMe(ctx *gofr.Context) (any, error) {
	return w.public(ctx, "down-or-me", func() (string, *Page, error) {
		p := w.page(titled("Claude, ChatGPT errors: down, limit or me?"),
			"Paste an AI error message from Claude or OpenAI and see if it’s them, a limit or you. By OpenSI Super Intelligence health.",
			downOrMePath)
		p.Nav = "incidents"
		p.crumbs(Crumb{"Incidents", "/incidents"}, Crumb{"Down, limit or me", downOrMePath})

		groups := make([]errorGroup, 0, len(errorwords.Companies)+1)
		for _, c := range errorwords.Companies {
			groups = append(groups, errorGroup{c, errorwords.Of(c.ID)})
		}

		groups = append(groups, errorGroup{errorwords.Company{Name: "Any other company"}, errorwords.Of("")})

		p.D = map[string]any{"Groups": groups, "Others": errorwords.Others, "NotYet": errorwords.NotYet}

		return "down_or_me", p, nil
	})
}
