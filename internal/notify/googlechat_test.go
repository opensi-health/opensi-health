package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// chatLog keeps every line the dispatcher logs.
type chatLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *chatLog) Infof(f string, a ...any)  { l.add(f, a...) }
func (l *chatLog) Errorf(f string, a ...any) { l.add(f, a...) }

func (l *chatLog) add(f string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.lines = append(l.lines, fmt.Sprintf(f, a...))
}

func (l *chatLog) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return strings.Join(l.lines, "\n")
}

func TestIsGoogleChat(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://chat.googleapis.com/v1/spaces/AAA/messages?key=k&token=t": true,
		"https://CHAT.googleapis.com/v1/spaces/AAA/messages":               true,
		"http://chat.googleapis.com/v1/spaces/AAA/messages":                false,
		"https://chat.googleapis.com.evil.example/v1/spaces/AAA/messages":  false,
		"https://evil-chat.googleapis.com/v1/spaces/AAA/messages":          false,
		"https://chat.googleapis.com:8443/v1/spaces/AAA/messages":          false,
		"https://chat.googleapis.com/v2/spaces/AAA/messages":               false,
		"https://hooks.example.com/v1/spaces/AAA":                          false,
		"not a url\x7f": false,
	} {
		if got := account.IsGoogleChat(raw); got != want {
			t.Errorf("IsGoogleChat(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestChatTextNeutralisesMentions(t *testing.T) {
	text := chatText("Ping <users/all> now", "Body <users/12345> and <USERS/all and <b>bold</b>")

	if strings.Contains(strings.ToLower(text), "<users/") {
		t.Fatalf("a mention survives: %q", text)
	}

	if !strings.HasPrefix(text, "*Ping ‹users/all> now*\n") || !strings.Contains(text, "<b>bold</b>") {
		t.Fatalf("text = %q", text)
	}

	long := chatText("s", strings.Repeat("x", 3*chatMax))
	if n := len([]rune(long)); n != chatMax || !strings.HasSuffix(long, "…") {
		t.Fatalf("a long message is %d runes", n)
	}
}

// A Google Chat webhook is posted {"text": ...} and nothing else: no
// signature, no event JSON. Every kind of alert and the test go out that
// way. The URL never reaches a log line or what Last alert shows.
func TestGoogleChatGetsItsOwnText(t *testing.T) {
	m, repo := newManager(t)
	hook, client := publicHook(t)
	logs := &chatLog{}
	ctx := context.Background()

	const chatURL = "https://chat.googleapis.com/v1/spaces/SPACE42/messages?key=KEYPART&token=TOKENPART"

	m.Resolver = resolver{"chat.googleapis.com": "142.250.1.1"}
	// The test server's certificate is for example.com; the name asked
	// for is chat.googleapis.com.
	client.Transport.(*http.Transport).TLSClientConfig.ServerName = "example.com"
	d := NewDispatcher(repo, m.cipher, &fakeMailer{}, Options{
		BaseURL: "https://health.example", Now: func() time.Time { return t0 }, HTTP: client, Backoff: time.Millisecond, Logger: logs,
	})

	repo.plans[1] = "pro"

	secret, err := m.AddChannel(ctx, account.ChannelInput{TeamID: 1, Plan: account.Pro, Kind: account.ChannelWebhook, URL: chatURL})
	if err != nil || secret != "" {
		t.Fatalf("adding a Google Chat channel: secret %q, %v; want none made", secret, err)
	}

	list, _ := m.Channels(ctx, 1)
	if len(list) != 1 || account.ChannelLabel(list[0].Kind, list[0].Target) != "Google Chat" {
		t.Fatalf("channels = %+v", list)
	}

	if err := m.AddRule(ctx, rule(1, account.Pro, 7)); err != nil {
		t.Fatal(err)
	}

	if err := m.AddRule(ctx, account.RuleInput{TeamID: 1, UserID: 1, Plan: account.Pro, ServiceID: 7, Kind: store.RuleDrift}); err != nil {
		t.Fatal(err)
	}

	opened := event(incident.Opened, status.Major)
	opened.Incident.Summary = "Errors for <users/all> on chat"

	d.HandleIncident(ctx, opened)
	d.HandleIncident(ctx, event(incident.Resolved, status.Major))
	d.HandleDrift(ctx, DriftEvent{ID: 41, ServiceID: 7, Service: "openai", ServiceName: "OpenAI", Model: "gpt-x", At: t0, Score: 71, Baseline: 93})
	d.HandlePrivate(ctx, checkAlert(true))

	if err := d.SendTest(ctx, 1, list[0].ID, account.Pro); err != nil {
		t.Fatalf("SendTest = %v", err)
	}

	if hook.hits() != 5 {
		t.Fatalf("%d posts, want opened, resolved, drift, own check and test", hook.hits())
	}

	want := []string{"OpenAI", "OpenAI", "gpt-x", "", "Test alert from OpenSI Health"}

	for i, body := range hook.bodies {
		var got map[string]any
		if err := json.Unmarshal(body, &got); err != nil || len(got) != 1 {
			t.Fatalf("post %d is not {\"text\": ...}: %s", i, body)
		}

		text, _ := got["text"].(string)
		if text == "" || !strings.Contains(text, want[i]) || strings.Contains(strings.ToLower(text), "<users/") {
			t.Errorf("post %d text = %q", i, text)
		}

		if h := hook.heads[i]; h.Get("X-OpenSI-Signature") != "" || h.Get("X-OpenSI-Timestamp") != "" {
			t.Errorf("post %d is signed", i)
		}

		if path := hook.heads[i].Get("X-Test-Path"); path != "chat.googleapis.com/v1/spaces/SPACE42/messages" {
			t.Errorf("post %d went to %q", i, path)
		}
	}

	// A failure says why without the URL.
	hook.mu.Lock()
	hook.status = 400
	hook.mu.Unlock()

	err = d.SendTest(ctx, 1, list[0].ID, account.Pro)
	if err == nil {
		t.Fatal("a refused test reads as sent")
	}

	last := repo.lastOf(list[0].ID)
	for _, text := range []string{err.Error(), logs.all(), last.err, list[0].Target} {
		for _, part := range []string{"SPACE42", "KEYPART", "TOKENPART"} {
			if strings.Contains(text, part) {
				t.Errorf("%q shows a part of the URL", text)
			}
		}
	}
}

// A host that only looks like Google Chat is a webhook: signed event JSON.
func TestALookAlikeOfGoogleChatIsSigned(t *testing.T) {
	r := newRig(t)
	hook := newReceiver(t)

	r.team(1, "pro", 7)
	// The receiver is http on loopback, so its URL is never Google Chat;
	// the path makes it look like one.
	r.channel(t, 1, account.ChannelWebhook, hook.URL+"/v1/spaces/AAA/messages", "webhook-signing-secret")

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if hook.hits() != 1 {
		t.Fatalf("%d calls", hook.hits())
	}

	var p Payload
	if err := json.Unmarshal(hook.bodies[0], &p); err != nil || p.Event != "incident.opened" {
		t.Fatalf("body = %s", hook.bodies[0])
	}

	if hook.heads[0].Get("X-OpenSI-Signature") == "" {
		t.Fatal("the look-alike is not signed")
	}
}
