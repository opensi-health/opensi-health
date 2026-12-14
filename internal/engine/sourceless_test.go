package engine

import (
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/status"
)

// A provider that nothing can give a status (no status page we read, no API
// we call) is in the catalog on purpose: it is shown as "coming soon". That
// must not depend on a website check having a fresh result. It did: the
// provider left the pages each time the check was late, and a provider with
// no website check had no page at all.
func TestAProviderWithNoSourceIsAlwaysPresent(t *testing.T) {
	def := &catalog.Service{Slug: "acme", Name: "Acme"}

	tests := []struct {
		name string
		v    Service
		want bool
	}{
		{"no source, website check answered", Service{Def: def, WebsiteCheck: status.Operational}, true},
		{"no source, website check has no fresh result", Service{Def: def}, true},
		{"an official page, no reading yet", Service{Def: def, HasO: true}, false},
		{"an API we call, with a result", Service{Def: def, HasM: true, Measured: status.Operational, Status: status.Operational}, true},
		{"an API we are set up to call that has never answered (a refused key)", Service{Def: def, HasM: true}, true},
		{"an official page with a reading", Service{Def: def, HasO: true, Status: status.Operational}, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.v.Present(); got != tc.want {
				t.Errorf("present = %v, want %v", got, tc.want)
			}
		})
	}

	// The public view keeps it.
	s := &Snapshot{Services: []*Service{{Def: def}, {Def: &catalog.Service{Slug: "later", Name: "Later"}, HasO: true}}}

	pub := s.Public()
	if len(pub.Services) != 1 || pub.Services[0].Def.Slug != "acme" {
		t.Errorf("the public view holds %d services, want the one with no source and not the one that waits for its first reading", len(pub.Services))
	}
}

// Whether a service is sourceless does not change with one missing result:
// a service we have measured keeps its history.
func TestSourcelessDoesNotFlicker(t *testing.T) {
	def := &catalog.Service{Slug: "acme", Name: "Acme"}

	tests := []struct {
		name string
		v    Service
		want bool
	}{
		{"never called", Service{Def: def}, true},
		{"called, never answered", Service{Def: def, HasM: true}, true},
		{"called, answering", Service{Def: def, HasM: true, Measured: status.Operational}, false},
		{"called, no fresh result, a day of history", withHistory(Service{Def: def, HasM: true}, true, false), false},
		{"called, no fresh result, older history", withHistory(Service{Def: def, HasM: true}, false, true), false},
		{"a status page of its own, nothing read yet", Service{Def: def, HasO: true}, false},
		{"a status page of its own and a refused key", Service{Def: def, HasO: true, HasM: true}, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.v.Sourceless(); got != tc.want {
				t.Errorf("sourceless = %v, want %v", got, tc.want)
			}
		})
	}

	var none *Service
	if none.Sourceless() {
		t.Error("no service at all is not a sourceless one")
	}
}

func withHistory(v Service, day, older bool) Service {
	v.HasUptime, v.Has90d = day, older

	return v
}
