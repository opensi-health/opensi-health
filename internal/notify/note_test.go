package notify

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/opensi-health/opensi-health/internal/account"
)

// AG10: a note about an account goes to its places that are on, signed like
// an alert, never by email, and leaves no record that would look like use.
func TestAG10ANoteGoesToThePlacesAlone(t *testing.T) {
	r := newRig(t)
	hook, off := newReceiver(t), newReceiver(t)

	r.team(1, "free")
	r.team(2, "free")
	id := r.channel(t, 1, account.ChannelWebhook, hook.URL, "webhook-signing-secret")
	r.channel(t, 2, account.ChannelWebhook, off.URL, "webhook-signing-secret")
	mail := r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	r.d.Note(context.Background(), 1, "These alerts stop on 3 March 2027", "Nobody has used them for a while.")

	if hook.hits() != 1 || off.hits() != 0 {
		t.Fatalf("%d and %d calls, want 1 and 0", hook.hits(), off.hits())
	}

	body, head := hook.bodies[0], hook.heads[0]
	if head.Get("X-OpenSI-Signature") != Sign("webhook-signing-secret", head.Get("X-OpenSI-Timestamp"), body) {
		t.Error("the note is not signed like an alert")
	}

	var p noticePayload
	if err := json.Unmarshal(body, &p); err != nil || p.Event != EventNotice || p.Subject != "These alerts stop on 3 March 2027" || p.Text == "" {
		t.Errorf("payload = %s, %v", body, err)
	}

	if len(r.mail.sent) != 0 {
		t.Error("a note went by email")
	}

	if r.repo.lastOf(id) != nil || r.repo.lastOf(mail) != nil {
		t.Error("a note is recorded as an alert")
	}
}
