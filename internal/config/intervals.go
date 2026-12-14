package config

import (
	"fmt"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

// minInterval is the shortest interval PROBE_INTERVALS accepts. The setting
// exists to make paid calls rarer; a typing mistake must not make them faster
// than the fastest profile.
const minInterval = 30 * time.Second

// applyIntervals applies the operator's PROBE_INTERVALS to a parsed catalog:
//
//	anthropic.inference=24h,anthropic.flagship=off
//
// Each entry is <service>.<check>=<every>. The check is liveness, inference
// (the cheap models), flagship, official or http. The value is a duration, or
// "off" for a check that never runs. The catalog and the cost profile say how
// often a check runs for everyone; this says it for one instance, so what an
// operator is willing to spend is not written into the shared catalog.
func applyIntervals(cat *catalog.Catalog, set string) error {
	for _, entry := range strings.Split(set, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}

		name, value, ok := strings.Cut(entry, "=")
		slug, check, dotted := strings.Cut(strings.TrimSpace(name), ".")

		if !ok || !dotted || slug == "" || check == "" {
			return fmt.Errorf("%q is not <service>.<check>=<every>", entry)
		}

		svc := cat.Service(slug)
		if svc == nil {
			return fmt.Errorf("%q: there is no service %q", entry, slug)
		}

		every := catalog.Off

		if value = strings.TrimSpace(value); value != "off" {
			d, err := time.ParseDuration(value)
			if err != nil {
				return fmt.Errorf("%q: %q is not a duration or \"off\"", entry, value)
			}

			if d < minInterval {
				return fmt.Errorf("%q: %s is under the shortest interval, %s", entry, value, minInterval)
			}

			every = d
		}

		match, err := checkOf(check)
		if err != nil {
			return fmt.Errorf("%q: %w", entry, err)
		}

		for _, m := range svc.Monitors {
			if match(m) {
				m.Every = every
			}
		}
	}

	return nil
}

// checkOf returns what picks the monitors of one kind of check.
func checkOf(check string) (func(*catalog.Monitor) bool, error) {
	switch check {
	case "liveness":
		return func(m *catalog.Monitor) bool { return m.Mode == catalog.ModeLiveness }, nil
	case "inference":
		return func(m *catalog.Monitor) bool {
			return m.Mode == catalog.ModeInference && m.Tier != catalog.TierFlagship
		}, nil
	case "flagship":
		return func(m *catalog.Monitor) bool {
			return m.Mode == catalog.ModeInference && m.Tier == catalog.TierFlagship
		}, nil
	case "official":
		return func(m *catalog.Monitor) bool { return m.Mode == catalog.ModeOfficial }, nil
	case "http":
		return func(m *catalog.Monitor) bool { return m.Mode == catalog.ModeHTTP }, nil
	}

	return nil, fmt.Errorf("there is no check %q (liveness, inference, flagship, official, http)", check)
}
