package web

import (
	"sort"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/engine"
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
		p.Nav = "errors"
		p.crumbs(Crumb{"Error help", downOrMePath})

		groups := make([]errorGroup, 0, len(errorwords.Companies)+1)
		for _, c := range errorwords.Companies {
			groups = append(groups, errorGroup{c, errorwords.Of(c.ID)})
		}

		groups = append(groups, errorGroup{errorwords.Company{Name: "Any other company"}, errorwords.Of("")})

		p.D = map[string]any{"Groups": groups, "Others": errorwords.Others, "NotYet": errorwords.NotYet, "Codes": codePages(p.S)}

		return "down_or_me", p, nil
	})
}

// codePages are the services whose errors page quotes the company's own
// error codes, by name.
func codePages(s *engine.Snapshot) []*engine.Service {
	var out []*engine.Service

	for _, v := range s.Services {
		if errorPagesKept[v.Def.Slug] && errorsOf(v) {
			out = append(out, v)
		}
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].Def.CallsName() < out[j].Def.CallsName() })

	return out
}
