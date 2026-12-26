// Package official reads a vendor's own status page and reports what it
// says. It never judges the vendor: a page that was fetched and understood is
// an OK probe, whatever state it describes.
package official

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kit"
)

const (
	// Kind is the catalog name of this prober.
	Kind = catalog.KindOfficial

	// bodyLimit bounds a status document. Pages that list every component
	// (Cloudflare has several hundred) run to a few hundred kilobytes.
	bodyLimit = 4 << 20
)

// errFormat means the page was fetched but is not the format the catalog
// says it is.
var errFormat = errors.New("official: unrecognised status document")

func init() { probe.Register(Kind, New) }

type prober struct {
	d probe.Deps

	mu   sync.Mutex
	seen map[uint32]map[string]*closing // by monitor and incident id
}

// New builds the prober.
func New(d probe.Deps) probe.Prober { return &prober{d: d, seen: map[uint32]map[string]*closing{}} }

func (*prober) Kind() string { return Kind }

func (p *prober) Probe(ctx context.Context, m *catalog.Monitor) probe.Result {
	target, component := splitComponent(m.Target)

	r, body := kit.Fetch(ctx, p.d, m, func(ctx context.Context) (*http.Request, error) {
		req, err := kit.Request(ctx, http.MethodGet, target, nil)
		if err != nil {
			return nil, err
		}

		req.Header.Set("Accept", "application/json, application/rss+xml, application/atom+xml, application/xml;q=0.9, */*;q=0.5")

		return req, nil
	}, bodyLimit)

	if r.Class != probe.OK {
		return r
	}

	state, err := parse(m.Format, body, component, p.d.Now(), whose{names: m.Calls, noAPI: m.NoAPI})
	if sc := scopeOf(m); err == nil && sc.set() {
		if m.Format == "statuspage" || m.Format == "incidentio" {
			state, err = parseSummaryIn(body, component, sc)
		} else {
			capNarrow(&state, sc)
			narrowNotices(&state, sc)
		}
	}

	// A feed of a whole platform says in words what happened, not how much
	// of the platform it took: never read as all of it being down.
	if err == nil && m.Whole && m.Format == "rss" {
		state.State = atMost(state.State, probe.OfficialPartial)

		list := probe.UnpackNotices(state.Notices)
		for i := range list {
			list[i].State = atMost(list[i].State, probe.OfficialPartial)
		}

		state.Notices = probe.PackNotices(list)
	}

	if err != nil {
		r.Class = probe.BadResponse

		return r
	}

	p.resolve(ctx, m, target, &state)

	// A feed that never says when an incident ends would hold one open for as
	// long as we choose to believe it: nothing is read from it.
	if m.NoEnds {
		state = probe.OfficialState{State: probe.OfficialUnknown, Description: "We can’t read incidents from this page: its feed never says when one ends."}
	}

	r.Official = &state

	return r
}

// splitComponent reads an optional "#component=<name>" off the catalog URL.
// A fragment is never sent to the server; here it narrows a shared status
// page (GitHub, Cloudflare, Vercel) to the one product the service is.
func splitComponent(target string) (string, string) {
	u, err := url.Parse(target)
	if err != nil || u.Fragment == "" {
		return target, ""
	}

	component := strings.TrimPrefix(u.Fragment, "component=")
	if component == u.Fragment {
		component = ""
	}

	u.Fragment = ""

	return u.String(), component
}

func parse(format string, body []byte, component string, now time.Time, who ...whose) (probe.OfficialState, error) {
	switch format {
	case "statuspage", "incidentio":
		return parseSummary(body, component)
	case "instatus":
		return parseInstatus(body)
	case "rss":
		return parseFeed(body, component, now, who...)
	case "gworkspace":
		return parseWorkspaceAt(body, component, now)
	case "gcloud":
		return parseGCloud(body, now)
	case "awshealth":
		return parseAWSHealth(body, now)
	case "rhealth":
		return parseRHealth(body)
	case "betterstack":
		return parseBetterStack(body, now)
	case "slack":
		return parseSlack(body)
	}

	return probe.OfficialState{}, errFormat
}
