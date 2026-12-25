package account

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// The visit statistics count that a service was added, and hold nothing of
// it: no name, no address, no number.
func TestStatisticsHoldNothingOfAService(t *testing.T) {
	r := newServicesRig(t)
	cookie, _ := r.teamOn("ada@example.com", "free")

	var events []string

	r.h.d.Track = func(id, event string, props map[string]any) {
		events = append(events, fmt.Sprint(id, " ", event, " ", props))
	}

	add := r.h.tracked("private_service_added", r.h.ServiceAdd)

	if _, err := r.post(add, cookie, "/app/services", serviceValues("Marked name", "https://marked-host.example.com/x"), ""); err != nil {
		t.Fatal(err)
	}

	if _, err := r.post(add, cookie, "/app/services", serviceValues("Marked name", "http://marked-host.example.com/x"), ""); statusOf(err) != http.StatusBadRequest {
		t.Fatal(err)
	}

	if len(events) == 0 || !strings.Contains(events[0], "private_service_added") {
		t.Fatalf("events %q", events)
	}

	for _, e := range events {
		if strings.Contains(strings.ToLower(e), "marked") {
			t.Errorf("an event holds the service: %s", e)
		}
	}
}
