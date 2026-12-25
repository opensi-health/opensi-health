package web

import (
	"io/fs"
	"strings"
	"testing"

	opensi "github.com/opensi-health/opensi-health"
)

// The box that shows an operator an email before it is sent keeps its whole
// height in a drawer: shrunk, it cuts the email off.
func TestTheEmailPreviewIsNotShrunk(t *testing.T) {
	css, err := fs.ReadFile(opensi.WebFS, "web/static/dash.css")
	if err != nil {
		t.Fatal(err)
	}

	_, rule, _ := strings.Cut(string(css), ".app .fp-mail {")
	rule, _, _ = strings.Cut(rule, "}")

	if !strings.Contains(rule, "flex: none;") {
		t.Errorf(".app .fp-mail {%s}", rule)
	}
}
