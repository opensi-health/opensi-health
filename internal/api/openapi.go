package api

import (
	"github.com/opensi-health/opensi-health/internal/engine"
	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/sites"
	"github.com/opensi-health/opensi-health/internal/store"
)

type obj = map[string]any

// siteStates are the states of a submitted website, as the data API gives
// them.
func siteStates() []string {
	out := make([]string, len(sites.States))
	for i, s := range sites.States {
		out[i] = s.Slug()
	}

	return out
}

// outsideHistory describes the 403 of window.
const outsideHistory = "The range is older than the plan's history window"

func ref(name string) obj { return obj{"$ref": "#/components/schemas/" + name} }

func jsonBody(schema obj) obj {
	return obj{"content": obj{"application/json": obj{"schema": obj{
		"type": "object", "properties": obj{"data": schema},
	}}}}
}

func op(summary string, keyed bool, params []obj, ok obj) obj {
	o := obj{
		"summary": summary,
		"responses": obj{
			"200": mergeDesc(ok, "OK"),
			"400": obj{"description": "Bad request"}, "404": obj{"description": "Not found"},
			"429": obj{"description": "Rate limit or monthly quota exceeded"},
		},
	}

	// Left out when there are none: OpenAPI wants a list here, never null.
	if len(params) > 0 {
		o["parameters"] = params
	}

	if keyed {
		o["security"] = []obj{{"ApiKey": []string{}}}
		o["responses"].(obj)["401"] = obj{"description": "Missing or invalid API key"}
	}

	return o
}

// refuses adds a 403 to an operation that can answer one.
func refuses(o obj, desc string) obj {
	o["responses"].(obj)["403"] = obj{"description": desc}

	return o
}

func mergeDesc(o obj, desc string) obj {
	out := obj{"description": desc}
	for k, v := range o {
		out[k] = v
	}

	return out
}

func param(name, in, typ, desc string, required bool) obj {
	return obj{"name": name, "in": in, "required": required, "description": desc, "schema": obj{"type": typ}}
}

// Spec is the OpenAPI 3.0 document of the data API.
func (a *API) Spec() obj {
	status := obj{"type": "string", "enum": []string{"operational", "degraded", "partial-outage", "major-outage", "no-data"}}
	signal := obj{"type": "object", "properties": obj{
		"status": status, "detail": obj{"type": "string"}, "checked_at": obj{"type": "string", "format": "date-time"},
	}}

	when := func(desc string) obj { return obj{"type": "string", "format": "date-time", "description": desc} }
	count := func(desc string) obj { return obj{"type": "integer", "description": desc} }
	score := func(desc string) obj { return obj{"type": "number", "description": desc} }

	// The answers of the three operations that have no schema of their own.
	metrics := obj{"type": "object", "properties": obj{
		"monitor_id": obj{"type": "integer"}, "service": obj{"type": "string"}, "model": obj{"type": "string"}, "mode": obj{"type": "string"},
		"grain": obj{"type": "string"}, "from": when("The start used"), "to": when("The end used"),
		"points": obj{"type": "array", "items": obj{"type": "object", "properties": obj{
			"bucket": when("Start of the minute, hour or day"), "n": count("Calls"), "ok": count("Calls that succeeded"),
			"ttft_p50_ms": count("Median time to first token. Left out when there is none."), "ttft_p95_ms": count("95th percentile of the time to first token. Left out when there is none."),
			"total_p50_ms": count("Median time of a whole call"), "total_p95_ms": count("95th percentile of the time of a whole call"),
			"total_p99_ms": count("99th percentile of the time of a whole call"),
		}}},
	}}
	drift := obj{"type": "object", "properties": obj{
		"monitor_id": obj{"type": "integer"}, "model": obj{"type": "string"}, "score": score("The newest score, 0 to 100"),
		"average_14d": score("The average of 14 days"), "delta": score("score minus average_14d"),
		"trend":       obj{"type": "array", "items": obj{"type": "number"}, "description": "Daily scores, oldest first"},
		"last_run_at": when("When the newest score was made"),
	}}

	spec := obj{
		"openapi": "3.0.3",
		"info": obj{
			"title": "OpenSI Health data API", "version": "1.0.0",
			"description": "Independent status of Super Intelligence services: measured, official and crowd signals. Times are RFC 3339 in UTC.",
		},
		"servers": []obj{{"url": a.BaseURL + "/api/v1"}},
		"components": obj{
			"securitySchemes": obj{"ApiKey": obj{"type": "apiKey", "in": "header", "name": "X-API-Key"}},
			"schemas": obj{
				"Status": status, "Signal": signal,
				"Service": obj{"type": "object", "properties": obj{
					"slug": obj{"type": "string"}, "name": obj{"type": "string"},
					"category": obj{"type": "string", "enum": categories()}, "status": ref("Status"),
					"source": obj{"type": "string", "enum": []string{"measured", "official", "none"},
						"description": "What sets the status. measured: a check of ours, model calls or an API endpoint check. official: the official status page. none: nothing does, as for a service that is still coming soon."},
					"covers":   obj{"type": "string", "description": "What the official status page reports on, when that is not exactly the service."},
					"measured": ref("Signal"), "official": ref("Signal"),
					"user_reports":          obj{"type": "object", "properties": obj{"last_hour": obj{"type": "integer"}, "spike": obj{"type": "boolean"}}},
					"uptime_24h":            obj{"type": "number", "description": "Share of our checks that succeeded. Left out when fewer than 100 checks ran in the window. With uptime_basis endpoint_answered it is not uptime; read endpoint_answered_24h, as this field will stop carrying it in a later release."},
					"uptime_90d":            obj{"type": "number", "description": "As uptime_24h, over the days we have checks for, up to 90: uptime_90d_days says how many."},
					"uptime_90d_days":       obj{"type": "integer", "description": "Days uptime_90d and endpoint_answered_90d cover. Below 90 while our history is younger."},
					"uptime_basis":          obj{"type": "string", "enum": []string{"model_calls", "endpoint_answered"}, "description": "What the uptime figures were measured with. endpoint_answered: only that the API server answers; no model ran."},
					"endpoint_answered_24h": obj{"type": "number", "description": "Share of checks in which the API server answered. No model ran."},
					"endpoint_answered_90d": obj{"type": "number"},
					"p95_ttft_ms":           obj{"type": "integer"}, "open_incident_id": obj{"type": "integer"},
					"sample_data": obj{"type": "boolean"}, "url": obj{"type": "string"},
					"models":             obj{"type": "array", "items": ref("Model")},
					"recent_incidents":   obj{"type": "array", "items": ref("Incident")},
					"long_running_event": ref("Incident"),
					"long_running_events": obj{"type": "array", "items": ref("Incident"),
						"description": "The open long-running regional events we follow (at most 20 at once), when there is more than one; long_running_event is then the one that began first."},
					"uses":    obj{"type": "array", "items": ref("Use"), "description": "What the service uses or can use, on /services/{slug}."},
					"used_by": obj{"type": "array", "items": ref("Use"), "description": "The services that use it or can use it, on /services/{slug}."},
				}},
				"Use": obj{"type": "object", "properties": obj{"slug": obj{"type": "string"}, "claim": ref("Claim"), "can_use_only": canUseOnly()}},
				"Claim": obj{"type": "string", "enum": []string{string(engine.ClaimNamed), string(engine.ClaimUses)},
					"description": "vendor_named_it: the service's status page names the provider as the cause. uses: it uses the provider; nothing is said of its own status or incidents."},
				"Impact": obj{"type": "object", "properties": obj{
					"slug": obj{"type": "string"}, "name": obj{"type": "string"}, "status": ref("Status"), "status_known": obj{"type": "boolean"},
					"links": obj{"type": "array", "items": ref("Link")},
				}},
				"Link": obj{"type": "object", "properties": obj{
					"service": obj{"type": "string"}, "claim": ref("Claim"), "strength": obj{"type": "string", "enum": []string{"whole", "part", "one-of-several"}},
					"part": obj{"type": "string"}, "region": obj{"type": "string"}, "seen_in": obj{"type": "string"},
					"source": obj{"type": "string"}, "quote": obj{"type": "string", "description": "The words of the source."},
					"can_use_only": canUseOnly(), "note": obj{"type": "string", "description": "Our own sentence beside the quote."},
					"said_by": obj{"type": "string", "enum": []string{"service", "upstream", "partner"}}, "checked": obj{"type": "string", "format": "date"},
					"incident_id":                  obj{"type": "integer", "description": "Only on a vendor_named_it link."},
					"incident_started_at":          obj{"type": "string", "format": "date-time", "description": "Only on a vendor_named_it link."},
					"upstream_incident_started_at": obj{"type": "string", "format": "date-time", "description": "Only on a vendor_named_it link."},
					"same_incident":                obj{"type": "boolean", "description": "Both read one status page and give one incident on it the same title."},
					"vendor_statement": obj{"type": "object", "description": "The sentence of the service's status page that names the provider as the cause.", "properties": obj{
						"text": obj{"type": "string"}, "url": obj{"type": "string"}, "at": obj{"type": "string", "format": "date-time"}, "names_cause": obj{"type": "boolean"},
					}},
				}},
				"Model": obj{"type": "object", "properties": obj{
					"monitor_id": obj{"type": "integer"}, "name": obj{"type": "string"}, "model": obj{"type": "string"},
					"tier": obj{"type": "string"}, "via": obj{"type": "string"},
					"status": obj{"type": "string", "enum": []string{"operational", "degraded", "partial-outage", "major-outage", "no-data", "not-monitored"},
						"description": "not-monitored: we hold no key to call it with."},
					"every_seconds": obj{"type": "integer"}, "uptime_24h": obj{"type": "number", "description": "Left out when fewer than 100 calls ran in the last 24 hours."},
					"p95_ttft_ms": obj{"type": "integer"}, "drift_score": obj{"type": "number"},
				}},
				"Incident": obj{"type": "object", "properties": obj{
					"id": obj{"type": "integer"}, "service": obj{"type": "string"}, "severity": ref("Status"),
					"severity_now":        obj{"type": "string", "enum": []string{"degraded", "partial-outage", "major-outage"}, "description": "How bad an open incident is now; severity is the worst it got. Left out for one that is over, that had no problem at our last reading, or whose level now is not known."},
					"started_at":          obj{"type": "string", "format": "date-time", "description": "When it began, as the pages give it: when the provider says people were first affected, where it states that plainly, else the start or first post its page gives, else first_seen_at. For one already_open or long_running, the provider's own start time when it gives one, else first_seen_at."},
					"first_seen_at":       obj{"type": "string", "format": "date-time", "description": "Our own first reading of it."},
					"already_open":        obj{"type": "boolean", "description": "The provider's page already reported it when we started watching the service. Do not count a duration from first_seen_at."},
					"long_running":        obj{"type": "boolean", "description": "A long-running regional event: listed, and never counted against the service."},
					"long_regions":        obj{"type": "string"},
					"resolved_at":         obj{"type": "string", "format": "date-time", "description": "When it ended, as the pages give it: the end of the stated period, else when the provider posted that it was over, else our own reading."},
					"official_started_at": obj{"type": "string", "format": "date-time"},
					"lead_seconds":        obj{"type": "integer", "description": "How long before the official status page we detected it"},
					"summary":             obj{"type": "string"}, "min_success": obj{"type": "number"},
					"sample_data":           obj{"type": "boolean"},
					"peak_reports_per_hour": obj{"type": "integer"}, "url": obj{"type": "string"},
					"other_product": obj{"type": "boolean", "description": "An incident of another product on the provider's status page; it does not count against the service"},
					"vendor_minor":  obj{"type": "boolean", "description": "An incident the provider itself marks minor"},
				}},
			},
		},
		"paths": obj{
			"/status": obj{"get": op("Status of every service we track, those still coming soon too: their source is none (public, rate-limited)", false, nil, jsonBody(obj{
				"type": "object", "properties": obj{
					"generated_at": obj{"type": "string", "format": "date-time"}, "monitoring_degraded": obj{"type": "boolean"},
					"sample_data": obj{"type": "boolean"}, "services": obj{"type": "array", "items": ref("Service")},
				}}))},
			"/impact": obj{"get": op("Who uses whom (public, rate-limited)", false, nil, jsonBody(obj{
				"type": "object", "properties": obj{
					"generated_at": obj{"type": "string", "format": "date-time"}, "monitoring_degraded": obj{"type": "boolean"},
					"sample_data": obj{"type": "boolean"}, "providers": obj{"type": "array", "items": ref("Impact")},
				}}))},
			"/impact/{slug}": obj{"get": op("One provider and the services that use it (public, rate-limited)", false,
				[]obj{param("slug", "path", "string", "Provider slug or alias", true)}, jsonBody(ref("Impact")))},
			"/services/{slug}": obj{"get": op("One service with its models and recent incidents", true,
				[]obj{param("slug", "path", "string", "Service slug or alias", true)}, jsonBody(ref("Service")))},
			"/monitors/{id}/metrics": obj{"get": refuses(op("Calls, successes and response times of one model; the history window is limited by plan", true,
				[]obj{
					param("id", "path", "integer", "The monitor_id of a model, from /services/{slug}", true),
					param("from", "query", "string", "Start, RFC 3339 or YYYY-MM-DD. Default: 6 hours ago for 1m, 7 days for 1h, 90 days for 1d", false),
					param("to", "query", "string", "End, RFC 3339 or YYYY-MM-DD. Default: now", false),
					obj{"name": "grain", "in": "query", "schema": obj{"type": "string", "enum": []string{"1m", "1h", "1d"}, "default": "1h"}},
				}, jsonBody(metrics)), outsideHistory)},
			"/incidents": obj{"get": refuses(op("Incidents, newest first, at most 500", true,
				[]obj{
					param("service", "query", "string", "Service slug", false),
					param("from", "query", "string", "Start, RFC 3339 or YYYY-MM-DD. Default: 30 days ago", false),
					param("to", "query", "string", "End, RFC 3339 or YYYY-MM-DD. Default: now", false),
				}, jsonBody(obj{"type": "object", "properties": obj{
					"from": when("The start used"), "to": when("The end used"), "incidents": obj{"type": "array", "items": ref("Incident")}}})), outsideHistory)},
			"/drift/{monitor_id}": obj{"get": op("Drift score and trend of one model", true,
				[]obj{param("monitor_id", "path", "integer", "The monitor_id of a model, from /services/{slug}", true)}, jsonBody(drift))},
			"/report/{slug}": obj{"post": refuses(op("Count one user problem report (public, per-IP limit)", false,
				[]obj{param("slug", "path", "string", "Service slug", true)}, jsonBody(obj{"type": "object", "properties": obj{"counted": obj{"type": "boolean"}}})),
				"Cross-site request refused")},
		},
	}

	if a.Site != nil {
		spec["paths"].(obj)["/sites/{host}"] = obj{"get": op("One website that a visitor submitted (public, rate-limited)", false,
			[]obj{param("host", "path", "string", "Host name, such as example.com", true)}, jsonBody(ref("Site")))}
		spec["components"].(obj)["schemas"].(obj)["Site"] = obj{"type": "object",
			"description": "What our website check, or the website's own status page, says. A website that responds is not a product that works: there is no status and no uptime here.",
			"properties": obj{
				"host": obj{"type": "string"}, "source": obj{"type": "string", "enum": []string{store.SiteOwn, store.SiteOfficial}},
				"state": obj{"type": "string", "enum": siteStates()}, "since": obj{"type": "string", "format": "date-time"},
				"checks_24h":   obj{"type": "integer", "description": "Our checks of the last 24 hours that gave a reading. Absent when the source is official."},
				"answered_24h": obj{"type": "integer", "description": "Those the website answered."},
			}}
	}

	return a.mineSpec(spec)
}

func (a *API) openapi(ctx *gofr.Context) (any, error) {
	httpx.From(ctx).SetHeader("Cache-Control", "public, max-age=3600")

	// Raw: an OpenAPI document must not be wrapped in GoFr's {"data": ...}.
	return response.Raw{Data: a.Spec()}, nil
}

func canUseOnly() obj {
	return obj{"type": "boolean", "description": "Present and true when the source shows only that the service can use it."}
}
