package engine

import "time"

// The impact of a link as the data API and the MCP server give it. There is
// no field called cause: a claim says what can be said, and only
// vendor_statement holds a page's words.

// ImpactJSON is one provider and the services that use it.
type ImpactJSON struct {
	Slug        string     `json:"slug"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	StatusKnown bool       `json:"status_known"`
	Links       []LinkJSON `json:"links"`
}

// LinkJSON is one link. The incident and start fields are there only on a
// link whose claim is vendor_named_it.
type LinkJSON struct {
	Service                   string         `json:"service"`
	Claim                     Claim          `json:"claim"`
	Strength                  string         `json:"strength,omitempty"`
	Part                      string         `json:"part,omitempty"`
	Region                    string         `json:"region,omitempty"`
	SeenIn                    string         `json:"seen_in,omitempty"`
	Source                    string         `json:"source,omitempty"`
	Quote                     string         `json:"quote,omitempty"`
	SaidBy                    string         `json:"said_by,omitempty"`
	Checked                   string         `json:"checked,omitempty"`
	CanUse                    bool           `json:"can_use_only,omitempty"`
	Note                      string         `json:"note,omitempty"`
	IncidentID                uint64         `json:"incident_id,omitempty"`
	IncidentStartedAt         *time.Time     `json:"incident_started_at,omitempty"`
	UpstreamIncidentStartedAt *time.Time     `json:"upstream_incident_started_at,omitempty"`
	SameIncident              bool           `json:"same_incident"`
	VendorStatement           *StatementJSON `json:"vendor_statement,omitempty"`
}

// StatementJSON is the sentence of a service's status page that names the
// provider as the cause.
type StatementJSON struct {
	Text       string    `json:"text"`
	URL        string    `json:"url"`
	At         time.Time `json:"at"`
	NamesCause bool      `json:"names_cause"`
}

func known(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}

	u := t.UTC()

	return &u
}

// JSON is the provider as the machine formats give it.
func (u Upstream) JSON() ImpactJSON {
	st := "no-data"
	if u.StatusKnown {
		st = u.Status.Slug()
	}

	out := ImpactJSON{Slug: u.Slug, Name: u.Name, Status: st, StatusKnown: u.StatusKnown, Links: make([]LinkJSON, 0, len(u.Links))}

	for _, l := range u.Links {
		j := LinkJSON{
			Service: l.Service, Claim: l.Claim, Strength: l.Strength, Part: l.Part, Region: l.Region, SeenIn: l.SeenIn,
			Source: l.Source, Quote: l.Quote, SaidBy: l.SaidBy, Checked: l.Checked, CanUse: l.CanUse && l.Claim != ClaimNamed, Note: l.Note, IncidentID: l.IncidentID,
			IncidentStartedAt: known(l.IncidentStartedAt), UpstreamIncidentStartedAt: known(l.UpstreamIncidentStartedAt),
			SameIncident: l.SameIncident,
		}

		if s := l.Statement; s != nil {
			j.VendorStatement = &StatementJSON{Text: s.Text, URL: s.URL, At: s.At.UTC(), NamesCause: s.NamesCause}
		}

		out.Links = append(out.Links, j)
	}

	return out
}
