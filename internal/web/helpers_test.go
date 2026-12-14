package web

import "github.com/opensi-health/opensi-health/internal/status"

func statusOf(slug string) status.Status { return status.Parse(slug) }
