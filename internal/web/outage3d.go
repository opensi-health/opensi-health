package web

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The 3D view draws from the page's own lists (web/static/outage3d.js holds
// no data). Both pages that show it carry every service and every link: the
// view says "no public proof" of a provider nothing points at, which would be
// false of a part of the list.

// Outage3D is what the "outage-3d" template writes.
type Outage3D struct {
	// Version changes when a state, a claim, an incident's title or the words
	// of a row do: the script then draws the newer lists.
	Version string
	// Start is the service a provider's page opens on. There the page's own
	// lists (Rest) stand in for the whole one when no script runs.
	Start string
	Rest  *ImpactPage
	Nodes []Node3D
	Links []ImpactRow
}

// Node3D is one service or supplier.
type Node3D struct {
	Slug, Name string
	Floor      int
	State      string // status slug
	Short      string // the catalog's short name, when it is another one
	Alias      string // the other names search knows it by
	Detail     string // the official title of its open incident
	URL        string // its status page, when it has one
}

// The claims as the script reads them.
var claim3D = map[engine.Claim]string{engine.ClaimUses: "uses", engine.ClaimBoth: "both", engine.ClaimNamed: "named"}

func node3D(s *engine.Snapshot, n ImpactNode) Node3D {
	out := Node3D{Slug: n.Slug, Name: n.Name, Floor: n.Floor, State: n.Status}
	if url := pageOfService(s, n.Slug); strings.HasPrefix(url, "/status/") {
		out.URL = url
	}

	if s.MonitoringDegraded {
		out.State = status.NoData.Slug()
	}

	v := s.Linked(n.Slug)
	if v == nil {
		return out
	}

	if v.Def.Short != "" && v.Def.Short != n.Name {
		out.Short = v.Def.Short
	}

	var alias []string

	for _, name := range searchNames(v.Def) {
		if name != "" && name != n.Name && name != out.Short && !slices.Contains(alias, name) {
			alias = append(alias, name)
		}
	}

	out.Alias = strings.Join(alias, " ")

	if v.Open != nil && !s.MonitoringDegraded {
		out.Detail = v.Open.Detail.OfficialTitle
	}

	return out
}

// row3D is one link with its proof. Where the service named the cause, the
// proof is its own sentence, not the words the link rests on.
func row3D(s *engine.Snapshot, u engine.Upstream, l engine.ImpactLink, now time.Time) ImpactRow {
	r := linkRow(s, u.Slug, l, l.Service, now)
	r.Claim, r.UpName = claim3D[l.Claim], u.Name

	if l.Claim == engine.ClaimNamed {
		r.Quote, r.Source, r.According, r.Seen = "", "", "", ""
		r.Words = strings.TrimSuffix("Says "+u.Name+" caused its trouble. "+r.Words, " ")

		return r
	}

	if _, note := standing(s, u.Name, l, now); note != "" {
		r.Notes = []string{note}
	}

	return r
}

// outage3D is the whole world of links as the 3D view reads it.
func outage3D(s *engine.Snapshot, now time.Time) *Outage3D {
	out := &Outage3D{}
	providers, others := impactNodes(s)

	for _, n := range append(providers, others...) {
		out.Nodes = append(out.Nodes, node3D(s, n))
	}

	for _, u := range s.Impact() {
		for _, l := range u.Links {
			out.Links = append(out.Links, row3D(s, u, l, now))
		}
	}

	sum := sha256.Sum256(fmt.Appendf(nil, "%#v %#v", out.Nodes, out.Links))
	out.Version = hex.EncodeToString(sum[:6])

	return out
}
