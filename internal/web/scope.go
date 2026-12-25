package web

import (
	"fmt"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Some official pages leave out a product their service is asked about
// (catalog.Excluded): Google reports the Gemini app, not the Gemini API.

// askedView is the service as an answer about the address slug may read it.
// unseen is set when slug asks about the excluded product and nothing of ours
// reaches it: there is then no answer to give.
func askedView(v *engine.Service, slug string) (view *engine.Service, unseen *catalog.Excluded) {
	e := v.Def.Excludes()
	if e == nil {
		return v, nil
	}

	// Calls through a gateway are not calls to the product's own address.
	ours := e.Called && v.Measured != status.NoData && v.MeasuredVia == ""

	if v.Def.Unseen(slug) == nil {
		// The page's own product: our calls to the excluded one say nothing
		// of it.
		if !e.Called || v.Official == status.NoData {
			return v, nil
		}

		app := *v
		app.Measured, app.Status, app.Source = status.NoData, v.Official, engine.SourceOfficial

		return &app, nil
	}

	if !ours {
		return v, e
	}

	return byCalls(v, e), nil
}

// byCalls is the service by our own calls alone, under the name of the
// product they reach: nothing that the official page, which is of another
// product, says is left. With no fresh call it has no status.
func byCalls(v *engine.Service, e *catalog.Excluded) *engine.Service {
	def := *v.Def
	def.Name, def.Short, def.Product, def.Also, def.Official = e.Name, e.Name, e.Name, nil, nil

	api := *v
	api.Def, api.Status, api.Source = &def, v.Measured, engine.SourceMeasured
	api.Official, api.HasO, api.OfficialMsg, api.OfficialTitle = status.NoData, false, "", ""
	api.LongRunning, api.LongRunningMsg, api.LongEvents, api.Open, api.AlsoOpen, api.Recent = nil, "", nil, nil, nil, nil

	return &api
}

// unseenAnswer stands where "No, it is working" would.
func unseenAnswer(e *catalog.Excluded) string {
	return "We can’t see " + theName(e.Name) + "’s status yet"
}

// unseenDetail says why, under unseenAnswer.
func unseenDetail(s *catalog.Service, e *catalog.Excluded) string {
	ours := "we do not check " + theName(e.Name) + " ourselves"
	if e.Called {
		ours += " yet"
	}

	return "The official page we read is for " + s.Official.Covers + ", and " + ours + "."
}

// unseen is the "is it down" page of a product that the official page leaves
// out and that nothing of ours reaches. It gives no yes or no.
func (w *Web) unseen(p *Page, v *engine.Service, e *catalog.Excluded, name, own string) (string, *Page, error) {
	asked := theName(name)
	question := "Is " + asked + " down right now?"
	answer, detail := unseenAnswer(e), unseenDetail(v.Def, e)

	p.Canonical = w.BaseURL + "/is-" + own + "-down"
	p.NoIndex = p.S.Catalog().Named(own) == nil
	p.Title = titled("Is "+asked+" down right now?", "Is "+asked+" down?")
	p.Desc = fmt.Sprintf("Is %s down? We can’t see yet: the official Super Intelligence (AI) status page we read covers %s.", asked, v.Def.Official.Covers)
	p.Nav, p.Live, p.LiveURL = "status", true, "/is-"+own+"-down"
	p.Service = v.Def.Slug
	p.crumbs(Crumb{"Super Intelligence services", "/tools"}, Crumb{v.Def.Name, "/status/" + v.Def.Slug}, Crumb{"Is " + asked + " down?", ""})

	faq := []QA{{question, answer + ". " + detail}}
	p.JSONLD = append(p.JSONLD, JSONLD(faqLD(faq)))
	p.D = map[string]any{
		"V": v, "Unseen": true, "Question": question, "Answer": answer, "Detail": detail, "FAQ": faq,
		"See": "/is-" + e.See + "-down", "SeeName": theName(p.S.Catalog().Asked(e.See)),
	}

	return "isdown", p, nil
}
