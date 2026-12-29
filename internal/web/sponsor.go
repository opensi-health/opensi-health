package web

import "time"

// SponsorSign is the sign of a sponsor in the city of the home page.
// Nothing else on the site shows it, and it stands in no list of services.
type SponsorSign struct {
	Name  string `json:"n"`
	URL   string `json:"u"`
	Logo  string `json:"i"`
	Until int64  `json:"t"` // when it goes dark, in Unix seconds
	Seat  int    `json:"k"` // which of the places for a sponsor it has
}

// SponsorSpot is what there is of them now, by their places. Open: somebody can ask for the sign,
// so the button under the city is there.
type SponsorSpot struct {
	Signs []SponsorSign
	Open  bool
}

// NewSponsorSign builds one.
func NewSponsorSign(name, site, logo string, until time.Time, seat int) SponsorSign {
	return SponsorSign{Name: name, URL: site, Logo: logo, Until: until.Unix(), Seat: seat}
}

// Sponsor is what the viewer sees of them: nothing where the feature is off, and
// nothing on a plan without ads. Operators see it on every plan, to check it.
func (p *Page) Sponsor() SponsorSpot {
	if p.sponsors == nil || (p.Viewer.NoAds && !p.Viewer.Admin) {
		return SponsorSpot{}
	}

	return p.sponsors(p.Viewer.Admin)
}

// HasSponsors reports whether the operators have a page about sponsors.
func (p *Page) HasSponsors() bool { return p.sponsors != nil }

// SellsSign reports whether anybody can ask for the sign: the terms and the
// refund policy then speak of it.
func (p *Page) SellsSign() bool { return p.sponsors != nil && p.sponsors(false).Open }
