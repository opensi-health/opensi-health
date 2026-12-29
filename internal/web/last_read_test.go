package web

import (
	"context"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/vendor"
)

// writes counts what is given to be stored.
type writes int

func (n *writes) SaveVendorIncidents(_ context.Context, list []vendor.Incident) error {
	*n += writes(len(list))

	return nil
}

// I170 in docs/INVARIANTS.md: after a restart the time held of a reading is an
// older one, and no page calls it the last. The first reading that follows is
// said at once, though nothing changed and nothing is stored.
func TestI170ATimeFromBeforeTheStartIsNotCalledTheLast(t *testing.T) {
	t.Parallel()

	const (
		going, over = 901, 902
		from        = "Read from the official status page"
	)

	w := vendorSite(t)
	svc, now := w.Config.Get().Catalog.Service("anthropic"), w.Now()
	stored, began := now.Add(-7*time.Hour), now.Add(-9*time.Hour)

	record := func(id string, end time.Time) vendor.Incident {
		return vendor.Incident{Page: "status.claude.com", VendorID: id, Title: "Errors " + id, PostedAt: began, ResolvedAt: end,
			Updates: []vendor.Update{{At: began, State: "investigating", Text: "Looking."}}, FirstReadAt: began, ReadAt: stored}
	}

	records := []vendor.Incident{record("going", time.Time{}), record("over", began.Add(time.Hour))}

	ours := func(id uint64, key string, end time.Time) incident.Incident {
		return incident.Incident{ID: id, ServiceID: svc.ID, Service: svc.Slug, ServiceName: svc.Name, Severity: status.Partial, Current: status.Partial,
			StartedAt: began, ResolvedAt: end, OfficialStartedAt: began,
			Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Errors " + key, VendorID: key, VendorStarted: began}}
	}

	// The restart: the book holds what was stored, and nothing is read yet.
	w.Vendor = &vendor.Book{}
	w.Vendor.Load(records)
	w.Engine.LoadIncidents([]incident.Incident{ours(going, "going", time.Time{}), ours(over, "over", records[1].ResolvedAt)})
	w.Engine.ApplyVendor(w.Vendor, now, nil)
	w.Engine.Build(now)

	mustHave(t, "open, not read yet", incidentBody(t, w, going), from+"</p>")
	mustHave(t, "over, not read yet", incidentBody(t, w, over), from+" on "+stored.Format(stampLayout)+"</p>")

	// A minute on, past the pages' cache, their page is read and says the same.
	now = now.Add(time.Minute)
	w.Now = func() time.Time { return now }

	for i := range records {
		records[i].FirstReadAt, records[i].ReadAt = now, now
	}

	var saved writes

	k := &vendor.Keeper{Book: w.Vendor, Store: &saved}
	if err := k.Keep(context.Background(), records); err != nil || saved != 0 {
		t.Errorf("a reading with nothing new stored %d records: %v", saved, err)
	}

	for name, id := range map[string]int{"open": going, "over": over} {
		mustHave(t, name+", read again", incidentBody(t, w, id), from+", last on "+now.Format(stampLayout)+"</p>")
	}
}
