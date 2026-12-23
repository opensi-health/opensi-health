package mcp

import (
	"testing"

	"github.com/opensi-health/opensi-health/internal/web"
)

// The pages say where the server is, and cannot import this package.
func TestThePagesNameThisPath(t *testing.T) {
	if web.MCPPath != Path {
		t.Errorf("the pages say %s, the server is at %s", web.MCPPath, Path)
	}
}
