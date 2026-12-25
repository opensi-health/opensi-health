package main

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sites"
	"github.com/opensi-health/opensi-health/internal/sites/sitestest"
	"github.com/opensi-health/opensi-health/internal/store"
)

func TestTheNamesOfThisSiteCannotBeSubmitted(t *testing.T) {
	for base, want := range map[string][]string{
		"https://opensi.health": {"opensi.health"}, "https://WWW.Status.example.com:8443/x": {"status.example.com"}, "": nil, "::": nil,
	} {
		if got := ownHosts(base); !slices.Equal(got, want) {
			t.Errorf("%q: %v", base, got)
		}
	}
}

// Only reads of official pages say whether our own connection works: a
// website or a model that fails says nothing about it.
func TestOurConnectionIsJudgedByOfficialPagesOnly(t *testing.T) {
	h, err := loadConfig(settings{})
	if err != nil {
		t.Fatal(err)
	}

	c := h.Get().Catalog
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	var official, other *catalog.Monitor

	for _, m := range c.Monitors {
		if m.Mode == catalog.ModeOfficial {
			official = m
		} else {
			other = m
		}
	}

	if official == nil || other == nil {
		t.Skip("the catalog has only one kind of check")
	}

	report := func(m *catalog.Monitor, class probe.ErrClass) *uplink {
		u := &uplink{}
		for i := range 40 {
			u.watch(c, probe.Result{MonitorID: m.ID, At: now.Add(-time.Duration(i) * time.Second), Class: class})
		}

		return u
	}

	if !report(official, probe.OK).Trusted(now) {
		t.Error("with every official page read our connection is not trusted")
	}

	if report(official, probe.Timeout).Trusted(now) {
		t.Error("with no official page read our connection is trusted")
	}

	if report(other, probe.OK).Trusted(now) {
		t.Error("checks of another kind make our connection trusted")
	}
}

// The settings reach the service: how many pages are kept, which names are
// ours, and whether owners can show that a site is theirs. What it asks, it
// asks through the guarded client built for it.
func TestTheSettingsReachTheSites(t *testing.T) {
	h, err := loadConfig(settings{})
	if err != nil {
		t.Fatal(err)
	}

	var own []string

	was := websiteClient
	websiteClient = func(names ...string) *netguard.Client { own = names; return was(names...) }

	t.Cleanup(func() { websiteClient = was })

	for _, tc := range []struct {
		max, want int
		secret    string
	}{{0, sites.MaxSites, ""}, {-1, sites.MaxSites, ""}, {40, 40, "a secret of this test"}} {
		s := settings{baseURL: "https://www.opensi.health", sitesMax: tc.max, getenv: func(k string) string {
			if k == "SESSION_SECRET" {
				return tc.secret
			}

			return ""
		}}

		v := newSites(s, &store.Store{}, h, &uplink{}, time.Now, &lines{})

		if got := v.Overview().Max; got != tc.want {
			t.Errorf("SITES_MAX %d: %d are kept, want %d", tc.max, got, tc.want)
		}

		if v.CanProve() != (tc.secret != "") {
			t.Errorf("secret %q: owners can prove themselves: %v", tc.secret, v.CanProve())
		}

		if !slices.Equal(own, []string{"opensi.health"}) {
			t.Errorf("the client was built for %v", own)
		}

		for _, name := range []string{"opensi.health", "www.opensi.health", "status.opensi.health"} {
			if got := v.Submit(context.Background(), name, sites.Visitor{Addr: "203.0.113.7"}); got.Outcome != sites.NotAddress {
				t.Errorf("%s can be added: %+v", name, got)
			}
		}
	}
}

// Before the stored sites are read nobody can add one.
func TestNothingIsAddedBeforeTheSitesAreRead(t *testing.T) {
	h, err := loadConfig(settings{})
	if err != nil {
		t.Fatal(err)
	}

	v := newSites(settings{getenv: func(string) string { return "" }}, &store.Store{}, h, &uplink{}, time.Now, &lines{})
	if got := v.Submit(context.Background(), "acmebot.ai", sites.Visitor{Addr: "203.0.113.7"}); got.Outcome != sites.FullHour {
		t.Errorf("%+v", got)
	}
}

func TestTheDataAPIOfWebsitesFollowsTheSwitch(t *testing.T) {
	if siteAPI(settings{}, nil) != nil {
		t.Error("the endpoint is there with the switch off")
	}
}

// Off, the tables of submitted websites are neither read nor written: not at
// the start, not after a reload of the catalog and not by the daily job.
func TestWithSubmissionsOffTheirTablesRest(t *testing.T) {
	ctx, now := context.Background(), time.Date(2026, 12, 24, 0, 10, 0, 0, time.UTC)

	h, err := loadConfig(settings{})
	if err != nil {
		t.Fatal(err)
	}

	for _, on := range []bool{false, true} {
		repo := &reads{Repo: sitestest.New()}
		v := sites.New(sites.Options{Repo: repo, Catalog: func() *catalog.Catalog { return h.Get().Catalog }, Now: func() time.Time { return now }})
		root, stop := context.WithCancel(ctx)
		log := &lines{}

		startSites(ctx, settings{sitesPublic: on}, v, root, log)
		stop()

		if got := repo.n > 0; got != on || len(*log) > 0 {
			t.Errorf("on %v: read at the start: %v, log %q", on, got, *log)
		}
	}

	// With no database behind it, any statement would panic.
	if err := pruneSites(ctx, settings{}, &store.Store{}, now); err != nil {
		t.Error(err)
	}

	if err := reloadSites(ctx, settings{}, nil); err != nil {
		t.Error(err)
	}
}

// lines is a log.
type lines []string

func (l *lines) Infof(f string, a ...any)  { *l = append(*l, fmt.Sprintf(f, a...)) }
func (l *lines) Errorf(f string, a ...any) { *l = append(*l, fmt.Sprintf(f, a...)) }

// reads counts the reads of a start.
type reads struct {
	sites.Repo
	n int
}

func (r *reads) LoadSites(ctx context.Context) ([]store.Site, error) {
	r.n++

	return r.Repo.LoadSites(ctx)
}
