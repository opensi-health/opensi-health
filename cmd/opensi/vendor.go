package main

import (
	"context"
	"fmt"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/vendor"
)

// loadVendor puts the stored records in the book at boot. The incidents that
// have one name it already: no incident is changed here.
func loadVendor(ctx context.Context, st *store.Store, book *vendor.Book, now time.Time) error {
	list, err := st.VendorIncidents(ctx, "", now.Add(-vendor.Horizon), now.Add(time.Hour))
	if err != nil {
		return fmt.Errorf("load vendor incidents: %w", err)
	}

	book.Load(list)

	return nil
}

// applyVendor puts what the records say on our incidents and saves those that
// changed. It is no event: no alert is sent.
func applyVendor(eng *engine.Engine, book *vendor.Book, writer *store.Writer, now time.Time) {
	eng.ApplyVendor(book, now, func(inc incident.Incident) {
		writer.AddIncident(incident.Event{Kind: incident.Noted, At: now, Incident: inc})
	})
}

// vendorReader reads the incident lists of the catalog's official pages.
func vendorReader(st *store.Store, book *vendor.Book, eng *engine.Engine, writer *store.Writer, holder *config.Holder,
	now func() time.Time, logf func(string, ...any)) *applier {
	return &applier{
		Reader: &vendor.Reader{
			Client: probe.NewClient(nil), Now: now, Logf: logf,
			Keeper:  &vendor.Keeper{Book: book, Store: st, Logf: logf},
			Catalog: func() *catalog.Catalog { return holder.Get().Catalog },
			Busy:    func(service uint32) bool { return eng.BusyOfficial(service, now().Add(-vendor.BusyFor)) },
		},
		apply: func() { applyVendor(eng, book, writer, now()) },
	}
}

// applier applies the book to our incidents after every run of the reader:
// an incident of ours can open after its record was read.
type applier struct {
	*vendor.Reader

	apply func()
}

// Run reads the lists that are due and applies what is known.
func (a *applier) Run(ctx context.Context) {
	a.Reader.Run(ctx)
	a.apply()
}
