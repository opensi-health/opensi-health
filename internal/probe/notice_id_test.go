package probe

import (
	"testing"
	"time"
)

var testDay = time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)

func TestSameID(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"ps_1", "ps_1", true},
		{"https://status.x.ai/ios-app/ps_1", "ps_1", true},
		{"ps_1", "https://status.x.ai/ios-app/ps_1", true},
		{"https://status.x.ai/ios-app/ps_11", "ps_1", false},
		{"https://status.x.ai/ios-app/ps_1", "https://status.x.ai/grok-com/ps_1", false},
		{"https://status.x.ai/ios-app/", "", false},
		{"ps_1", "ps_2", false},
		{NoticeKey("Errors", testDay), "https://a.example/" + NoticeKey("Errors", testDay), false},
	} {
		if got := SameID(c.a, c.b); got != c.want {
			t.Errorf("SameID(%q, %q) = %v", c.a, c.b, got)
		}
	}
}
