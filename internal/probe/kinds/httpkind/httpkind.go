// Package httpkind is the plain endpoint check: is this URL answering, and
// does the page still say what it should.
package httpkind

import (
	"bytes"
	"context"
	"net/http"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kit"
)

const (
	// Kind is the catalog name of this prober.
	Kind = catalog.KindHTTP

	// bodyLimit is how much of the page is searched for the expected text.
	bodyLimit = 256 << 10
)

func init() { probe.Register(Kind, New) }

type prober struct{ d probe.Deps }

// New builds the prober.
func New(d probe.Deps) probe.Prober { return &prober{d: d} }

func (*prober) Kind() string { return Kind }

func (p *prober) Probe(ctx context.Context, m *catalog.Monitor) probe.Result {
	r, body := kit.Fetch(ctx, p.d, m, func(ctx context.Context) (*http.Request, error) {
		req, err := kit.Request(ctx, http.MethodGet, m.Target, nil)
		if err != nil {
			return nil, err
		}

		req.Header.Set("Accept", "text/html,application/json;q=0.9,*/*;q=0.8")

		return req, nil
	}, bodyLimit)

	// No reply at all: the transport class stands.
	if r.HTTP == 0 {
		return r
	}

	// A redirect that the client did not follow still means the endpoint is up.
	if r.HTTP >= 200 && r.HTTP < 400 {
		r.Class = probe.OK

		if m.Expect != "" && !bytes.Contains(body, []byte(m.Expect)) {
			r.Class = probe.BadResponse
		}
	}

	return r
}
