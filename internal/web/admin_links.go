package web

import (
	"strconv"
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
)

// What /admin shows of the links between services.

type adminCause struct {
	Incident          uint64
	Service, Upstream string
	Cause             *incident.Cause
}

type adminLink struct {
	Service, Upstream, Checked, Source string
	Gone                               bool // too old to be shown
}

// adminLinks is every cause an incident of the snapshot names, the providers
// named that we hold no link for, and the links due for a check.
func adminLinks(s *engine.Snapshot, now time.Time) (causes, unlinked []adminCause, due []adminLink) {
	c := s.Catalog()
	linked := map[[2]string]bool{}

	for _, l := range c.Links {
		linked[[2]string{l.Service, l.Uses}] = !l.Expired(now)

		if l.Due(now) {
			due = append(due, adminLink{Service: c.NameOf(l.Service), Upstream: c.NameOf(l.Uses), Checked: l.Checked, Source: l.Source, Gone: l.Expired(now)})
		}
	}

	seen := map[[2]string]bool{}

	for _, inc := range s.Incidents {
		cause := inc.Detail.Cause
		if cause == nil {
			continue
		}

		row := adminCause{Incident: inc.ID, Service: inc.ServiceName, Upstream: c.NameOf(cause.Upstream), Cause: cause}
		causes = append(causes, row)

		if pair := [2]string{inc.Service, cause.Upstream}; !cause.Hidden && !linked[pair] && !seen[pair] {
			seen[pair] = true
			unlinked = append(unlinked, row)
		}
	}

	return causes, unlinked, due
}

// adminHideCause is POST /admin/cause/{incident}/hide: an operator overrules
// a cause the rule read from a status page.
func (w *Web) adminHideCause(ctx *gofr.Context) (any, error) {
	v, page, err := w.adminViewer(ctx)
	if page != nil || err != nil {
		return page, err
	}

	if v.CSRF == "" || !httpx.Equal(httpx.From(ctx).Form.Get("csrf"), v.CSRF) {
		return w.fail(ctx, httpx.Forbidden("This form has expired. Go back, refresh and try again."))
	}

	id, err := strconv.ParseUint(ctx.PathParam("incident"), 10, 64)
	if err != nil {
		return w.fail(ctx, httpx.NotFound("There is no such incident."))
	}

	inc, ok := w.Engine.HideCause(id)
	if !ok {
		return w.fail(ctx, httpx.NotFound("That incident names no cause to hide."))
	}

	// Saved with the next flush. It is not an update anyone is told of.
	if w.Writer != nil {
		w.Writer.AddIncident(incident.Event{Kind: incident.Noted, At: w.Now().UTC(), Incident: inc})
	}

	if w.CauseHidden != nil {
		w.CauseHidden(ctx, id)
	}

	// The list shows the snapshot: build it again with the cause hidden.
	w.Engine.Build(w.Now().UTC())

	return response.Redirect{URL: "/admin?links=open#causes"}, nil
}
