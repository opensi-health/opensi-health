package account

import (
	"strings"
	"testing"
	"time"
)

func TestTheWeeklyEmailSaysHowLongWeReadNothing(t *testing.T) {
	to := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	f := DigestFacts{From: to.AddDate(0, 0, -7), To: to, Unread: 7*time.Hour + 48*time.Minute,
		UnreadSince: time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)}
	want := "We had no readings of any service for 7 h 48 min in these seven days. Our record of missed readings starts on 22 Dec."

	_, text := DigestText(f, "https://opensi.health")
	if !strings.Contains(text, want) || !strings.Contains(DigestHTML(f, "https://opensi.health", "https://opensi.health/u"), want) {
		t.Errorf("the email does not say %q:\n%s", want, text)
	}

	f.Unread = 0
	if _, text = DigestText(f, "https://opensi.health"); strings.Contains(text, "readings") {
		t.Errorf("no gap, but the email says:\n%s", text)
	}
}
