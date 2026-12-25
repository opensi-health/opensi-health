package api

import (
	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// A team's own services (My services). They are private: the answer holds
// the services of the key's team and of nobody else, and no cache keeps it.

// RegisterMine adds the endpoint, on an instance where My services is on.
func (a *API) RegisterMine(app *gofr.App) {
	if a.Mine != nil {
		app.GET("/api/v1/my/services", a.mine)
	}
}

func (a *API) mine(ctx *gofr.Context) (any, error) {
	acc, err := a.auth(ctx)
	if err != nil {
		return nil, err
	}

	httpx.From(ctx).SetHeader("Cache-Control", "private, no-store")

	list, err := a.Mine(ctx, acc)
	if err != nil {
		return nil, err
	}

	return map[string]any{"services": list}, nil
}

// mineSpec adds the endpoint to the OpenAPI document.
func (a *API) mineSpec(doc obj) obj {
	if a.Mine == nil {
		return doc
	}

	when := func(desc string) obj { return obj{"type": "string", "format": "date-time", "description": desc} }

	doc["components"].(obj)["schemas"].(obj)["OwnService"] = obj{"type": "object", "properties": obj{
		"id": obj{"type": "integer"}, "name": obj{"type": "string"}, "address": obj{"type": "string"},
		"state": obj{
			"type":        "string",
			"enum":        []string{"waiting", "answering", "not_answering", "no_reading", "paused", "not_in_plan", "owner_refused"},
			"description": "What our checks saw. waiting: not checked yet. no_reading: it answers, and turns our checks away. not_in_plan: beyond the services your plan includes. owner_refused: the owner asked us not to check it.",
		},
		"since": when("When the state began."), "reason": obj{"type": "string", "description": "Why the last check failed."},
		"every_seconds": obj{"type": "integer"}, "last_checked_at": when("When it was last checked."),
		"checks_24h":   obj{"type": "integer", "description": "Our checks of the last 24 hours."},
		"answered_24h": obj{"type": "integer", "description": "How many of them were answered. A count of checks, not a share of time."},
	}}
	doc["paths"].(obj)["/my/services"] = obj{"get": op("Your team's own services, and nobody else's", true, nil, jsonBody(obj{
		"type": "object", "properties": obj{"services": obj{"type": "array", "items": ref("OwnService")}},
	}))}

	return doc
}
