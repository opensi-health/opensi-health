package mcp

import (
	"slices"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/web"
)

// I60: the guides name the server's own tools, and their curl command asks a
// question the server answers.
func TestI60TheGuidesNameTheServersOwnTools(t *testing.T) {
	if len(web.MCPTools) != len(tools) {
		t.Fatalf("the guides name %d tools, the server has %d", len(web.MCPTools), len(tools))
	}

	for i, tl := range tools {
		if web.MCPTools[i].Name != tl.Name {
			t.Errorf("tool %d is %q in the guides, %q in the server", i, web.MCPTools[i].Name, tl.Name)
		}
	}

	own := slices.Concat(mine, alerting)
	if len(web.MCPOwnTools) != len(own) {
		t.Fatalf("the guides name %d tools of one's own, the server has %d", len(web.MCPOwnTools), len(own))
	}

	for i, tl := range own {
		if web.MCPOwnTools[i].Name != tl.Name {
			t.Errorf("own tool %d is %q in the guides, %q in the server", i, web.MCPOwnTools[i].Name, tl.Name)
		}
	}
}

func TestI60TheGuidesCurlCommandIsARequestTheServerTakes(t *testing.T) {
	f := newFixture(t)

	code, body, _ := f.post(t, web.MCPCurlBody, map[string]string{"Content-Type": "application/json", "Accept": "application/json, text/event-stream"})
	if code != 200 || !strings.Contains(string(body), `"result"`) {
		t.Fatalf("%d %s", code, body)
	}
}
