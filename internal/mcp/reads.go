package mcp

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// What the visitor chat (package ask) reads: the texts of the tools
// themselves, so that the chat never knows a status in other words than an
// AI app is told.

// StatusRead is what get_status says of one service.
type StatusRead struct {
	Slug, Name string
	Status     status.Status
	// Answer is the sentence that answers "is it down", and From where it
	// comes from.
	Answer, From string
	ReadAt       time.Time
	Text         string // all of it
	Bad          bool
}

// ReadStatus is get_status for a name. ok is false for a service that is not
// watched, and for one that we hold no reading of yet; Text then says which.
func (s *Server) ReadStatus(name string) (r StatusRead, ok bool) {
	raw, _ := json.Marshal(map[string]string{"service": name})

	res := s.getStatus(raw)
	o, is := res.Structured.(ServiceOut)
	if res.IsError || !is {
		return StatusRead{Text: readText(toolResult{Content: res.Content})}, false
	}

	r = StatusRead{Slug: o.Slug, Name: o.Name, Status: status.Parse(o.Status), Answer: o.Answer, From: o.CheckedBy, Text: res.Content[0].Text}
	r.Bad = r.Status.Bad()

	for _, sig := range []*Signal{o.Official, o.Ours} {
		if sig != nil && sig.CheckedAt != nil && sig.CheckedAt.After(r.ReadAt) {
			r.ReadAt = *sig.CheckedAt
		}
	}

	return r, true
}

// ReadIncidents is get_incidents for a name: the newest n since a time.
func (s *Server) ReadIncidents(name string, since time.Time, n int) string {
	raw, _ := json.Marshal(map[string]any{"service": name, "since": since.UTC().Format(time.RFC3339), "limit": n})

	return readText(s.getIncidents(raw))
}

// ReadProblems is list_services with problems_only: what has trouble now.
func (s *Server) ReadProblems() string {
	return readText(s.listServices(json.RawMessage(`{"problems_only":true}`)))
}

func readText(res toolResult) string {
	if res.IsError || len(res.Content) == 0 {
		return ""
	}

	return strings.TrimSpace(res.Content[0].Text)
}

// Snapshot is what the tools read from at this moment.
func (s *Server) Snapshot() *engine.Snapshot { return s.snapshot() }
