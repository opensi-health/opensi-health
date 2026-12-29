package mcp

import (
	"encoding/json"
	"strings"
	"testing"
)

// The data of an answer says an incident's level in words, and each full row of
// the list says when its reading was taken, as the text does.
func TestTheDataSaysTheLevelAndTheTimeOfReading(t *testing.T) {
	f := newFixture(t)

	var got struct {
		Incidents []IncidentOut `json:"incidents"`
	}

	if err := json.Unmarshal(f.call(t, "get_incidents", nil).Structured, &got); err != nil || len(got.Incidents) == 0 {
		t.Fatal(len(got.Incidents), err)
	}

	for _, i := range got.Incidents {
		if i.Level == "" {
			t.Errorf("%d has no level", i.ID)
		}
	}

	c := f.call(t, "list_services", nil)

	var list struct {
		Services []ServiceOut `json:"services"`
	}

	if err := json.Unmarshal(c.Structured, &list); err != nil {
		t.Fatal(err)
	}

	read := 0

	for _, s := range list.Services {
		if s.Read != "" {
			read++

			if !strings.Contains(c.text(), "("+s.Read+")") {
				t.Errorf("%s: %q is not in the text", s.Slug, s.Read)
			}
		}
	}

	if read == 0 {
		t.Error("no row says when it was read")
	}
}
