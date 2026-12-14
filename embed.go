// Package opensi holds the files compiled into the binary: the service
// catalog, the cost profiles, the page templates and the static assets.
// Every one of them can be overridden at run time from CONFIG_DIR (catalog
// and cost) so that adding a service never needs a rebuild.
package opensi

import "embed"

//go:embed catalog/*.yaml configs/cost.yaml
var ConfigFS embed.FS

//go:embed web/templates/*.html web/static
var WebFS embed.FS
