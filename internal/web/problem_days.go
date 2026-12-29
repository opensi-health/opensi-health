package web

import (
	"strconv"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/problemdays"
)

// problemDaysPath is the calendar of days on which a company's own status
// page had a problem open. It is a record read from those pages
// (internal/problemdays), apart from what this site measures: it sets no
// status and counts in no uptime figure.
const problemDaysPath = "/problem-days"

// problemDaysTTL is how long the page is reused. It is the largest of the site
// and takes the most work, and the record changes with a release only. What it
// says of now is the one line of every page while our own monitoring runs
// late, so that is in its key.
const problemDaysTTL = 10 * time.Minute

func (w *Web) problemDays(ctx *gofr.Context) (any, error) {
	s := w.Engine.Snapshot()

	key := "problem-days"
	if s.MonitoringDegraded {
		key += "|late"
	}

	return w.publicFor(ctx, problemDaysTTL, key, func() (string, *Page, error) {
		y, err := problemdays.Load()
		if err != nil {
			return "", nil, err
		}

		c := y.Count()
		year := strconv.Itoa(y.Year)

		p := w.page(titled("Claude and ChatGPT problem days in "+year),
			"Every day of "+year+" up to "+y.Through.Format("2 January")+" that Claude or OpenAI had a problem posted, with each notice. AI outage history from OpenSI Super Intelligence health.",
			problemDaysPath)
		p.Nav, p.S = "incidents", s.Public() // the one the key speaks of
		// The page's own "Make a picture", saved: it carries the day it runs
		// to, so it stays true when the file goes further.
		p.OG = w.BaseURL + "/static/problem-days.png?v=" + w.version("problem-days.png")
		p.OGAlt = "A calendar of the days that Claude or OpenAI had a problem posted in " + year + "."
		p.crumbs(Crumb{"Incidents", "/incidents"}, Crumb{"Problem days", problemDaysPath})
		p.D = map[string]any{"Y": y, "C": c, "Months": y.Months()}

		return "problem_days", p, nil
	})
}
