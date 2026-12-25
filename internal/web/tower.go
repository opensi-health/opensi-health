package web

import (
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The picture of a service's page: a tower with a floor for each of the last
// 24 hours, the newest on top, in the colour of the worst that hour had. It
// says what the hourly bars said, and is the same tower the home page shows.
const (
	// towerTop is where the newest floor starts in the drawing, floorHeight
	// how far each older one is under it, and floorKinds how many patterns of
	// windows look_tower.html has.
	towerTop    = 172
	floorHeight = 14
	floorKinds  = 4
)

// tower is what look_tower.html draws.
type tower struct {
	Def    *catalog.Service
	Status status.Status
	// Say is what the 24 hours had, in words, and More what they do not
	// cover.
	Say, More string
	Floors    []hourFloor
}

// hourFloor is one hour.
type hourFloor struct {
	Y, Kind int
	Status  status.Status
	Tip     string
}

// towerOf is the tower of a service, or nil when nothing is known of its last
// hours.
func towerOf(s *engine.Snapshot, v *engine.Service, now time.Time) *tower {
	c := hoursOf(s, v, now)
	if c == nil {
		return nil
	}

	t := &tower{Def: v.Def, Status: v.Status, More: c.NoData}

	switch {
	case c.Always:
		t.Say = "An incident was open all the time."
	case c.Any:
		t.Say = "An incident was open for " + c.Total + "."
	default:
		t.Say = c.Quiet + "."
	}

	// The oldest hour is drawn first, at the bottom.
	for i, b := range c.Bars {
		t.Floors = append(t.Floors, hourFloor{
			Y: towerTop + (len(c.Bars)-1-i)*floorHeight, Kind: (i*3 + int(v.Def.ID%7)) % floorKinds,
			Status: b.Status, Tip: b.Tip,
		})
	}

	return t
}

// answerOf is the first thing a service's page says. What we read of a
// provider's own page is said to be reported, not to be so.
func answerOf(v *engine.Service) string {
	switch {
	case v.Status == status.NoData:
		return "We can’t tell"
	// "Degraded" is our word for it, and stands beside this.
	case v.Status == status.Degraded && v.Source == engine.SourceOfficial:
		return "Problem reported"
	case v.Status == status.Degraded:
		return "Problem found"
	// With an incident open beside it, "no problem" would not be true.
	case v.Status != status.Operational, v.Open != nil, v.LongRunning != nil, unconfirmed(v):
		return v.Status.Label()
	case v.Source == engine.SourceOfficial:
		return "No problem reported"
	}

	return "No problem found"
}
