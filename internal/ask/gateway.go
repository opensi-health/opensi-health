package ask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr/ai"
	"gofr.dev/pkg/gofr/ai/llm"
	"gofr.dev/pkg/gofr/datasource"
)

// The gateway: ZopDev's AI gateway, called through GoFr's own AI client
// (gofr.dev/pkg/gofr/ai/llm) at the path in OpenAI's format. cmd/opensi
// registers it with app.AddLLM, and a call is ctx.LLM().Chat, so GoFr counts,
// times and traces it. One question is one answer: GoFr tries again only where
// nothing was taken (a 429, or no connection), and neither is paid for.

const (
	// DefaultURL and DefaultModel are used where the settings name none.
	DefaultURL   = "https://api.zop.dev/ai-gateway"
	DefaultModel = "claude-haiku-5-5"

	// LLMName is the name the model is registered under.
	LLMName = "chat"

	// maxTokens is the most a reply can have, the model's own thinking
	// included. The reply is a few numbers, and we can't ask it to think little.
	maxTokens = 600
	// lookTokens is the same for a look at whether the gateway answers.
	lookTokens = 256
	// callTime is how long one call may take.
	callTime = 25 * time.Second
)

// Turn is one message of a conversation.
type Turn struct{ Role, Content string }

// Reply is what the model said and what it used.
type Reply struct {
	Text      string
	Stop      string // "max_tokens" for an answer that was cut off
	Model     string // the model that answered, as the gateway names it
	In, Out   int
	HasTokens bool
}

// refusal is a call with no answer.
type refusal struct {
	// Say is for Admin and the log: a status and the name of an error. It
	// never holds what was sent or what came back.
	Say string
	// Hard is a refusal that does not pass by itself in a minute: the key,
	// the credit, the budget, the request.
	Hard bool
	// Ours is a request the gateway says it can't take: one question may be
	// the cause, so the next look comes soon.
	Ours bool
	// Once is one call that got lost. The next may well arrive, so it takes
	// two in a row for the chat to go away.
	Once bool
	// Charged says that the call may have been paid for all the same.
	Charged bool
}

func (r *refusal) Error() string { return r.Say }

// Model is GoFr's client of the gateway, with what it leaves open: where the key
// comes from, what a refusal means here, and what the health page says.
type Model struct {
	*llm.Client
	key  string
	open func() bool
}

// newModel checks the address: https, or this machine for a test.
func newModel(raw, key, model string) (*Model, error) {
	if raw = strings.TrimRight(strings.TrimSpace(raw), "/"); raw == "" {
		raw = DefaultURL
	}

	if model = strings.TrimSpace(model); model == "" {
		model = DefaultModel
	}

	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" {
		return nil, errors.New("AI_GATEWAY_URL is not a plain address")
	}

	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && (u.Scheme != "http" || ip == nil || !ip.IsLoopback()) {
		return nil, errors.New("AI_GATEWAY_URL has to start with https://")
	}

	// One more than the questions at once: a look at the gateway needs a place too.
	return &Model{Client: &llm.Client{Provider: "zopdev", Model: model, BaseURL: raw, MaxConcurrentRequests: atOnce + 1}, key: strings.TrimSpace(key)}, nil
}

// onlyKey is a configuration with nothing in it but the key.
type onlyKey string

func (k onlyKey) Get(name string) string { return k.GetOrDefault(name, "") }

func (k onlyKey) GetOrDefault(name, otherwise string) string {
	if name == "LLM_API_KEY" {
		return string(k)
	}

	return otherwise
}

// UseConfig gives GoFr's client the key of AI_GATEWAY_KEY. By itself it reads
// LLM_API_KEY or a provider's own, which may be meant for something else.
func (m *Model) UseConfig(any) { m.Client.UseConfig(onlyKey(m.key)) }

// HealthCheck asks nobody. GoFr's own calls the gateway each time somebody opens
// the health page, and a gateway that is away would make the whole site look
// unwell, though only the chat is missing then. Tick asks it.
func (m *Model) HealthCheck(context.Context) datasource.Health {
	says := "away"
	if m.open != nil && m.open() {
		says = "answers"
	}

	return datasource.Health{Status: datasource.StatusUp, Details: map[string]any{"model": m.ModelName(), "chat": says}}
}

// Chat makes the call. An error leaves here as a refusal: GoFr's own text holds
// what the gateway wrote, which may repeat the question, and GoFr writes an
// error into the trace.
func (m *Model) Chat(ctx context.Context, messages []ai.Message, opts ...ai.Option) (*ai.Response, error) {
	r, err := m.Client.Chat(ctx, messages, opts...)
	if err != nil {
		return r, refusalOf(err)
	}

	return r, nil
}

// call asks model once, through GoFr's l.
func call(ctx context.Context, l ai.LLM, system string, turns []Turn, most int) (Reply, *refusal) {
	ctx, cancel := context.WithTimeout(ctx, callTime)
	defer cancel()

	messages := make([]ai.Message, 0, len(turns)+1)
	if system != "" {
		messages = append(messages, ai.Message{Role: ai.RoleSystem, Content: system})
	}

	for _, t := range turns {
		messages = append(messages, ai.Message{Role: t.Role, Content: t.Content})
	}

	res, err := l.Chat(ctx, messages, ai.WithMaxTokens(most))

	var ref *refusal

	switch {
	case errors.As(err, &ref):
		return Reply{}, ref
	case err != nil:
		return Reply{}, &refusal{Say: "it is not set up", Hard: true}
	case res == nil || res.Content == "" && res.Usage == (ai.Usage{}):
		return Reply{}, &refusal{Say: "200 with no answer in it", Hard: true}
	}

	u := res.Usage
	r := Reply{Text: strings.TrimSpace(res.Content), Model: res.Model, In: u.PromptTokens, Out: max(u.CompletionTokens, u.TotalTokens-u.PromptTokens)}
	r.HasTokens = r.In >= 0 && r.Out >= 0 && r.In+r.Out > 0

	// GoFr does not pass on why an answer ended. One as long as it may be was
	// cut off.
	if r.Out >= most {
		r.Stop = "max_tokens"
	}

	return r, nil
}

// gofrStatus finds the status in the text of GoFr's error, the one place it is
// in. TestAC4EveryRefusalHidesTheChat fails should a later GoFr word it anew.
var gofrStatus = regexp.MustCompile(`(?s)unexpected status code: status (\d{3}): ?(.*)`)

func refusalOf(err error) *refusal {
	var (
		op   *net.OpError
		wait net.Error
	)

	if m := gofrStatus.FindStringSubmatch(err.Error()); m != nil {
		code, _ := strconv.Atoi(m[1])

		return refused(code, []byte(m[2]))
	}

	switch says := err.Error(); {
	case errors.As(err, &op) && op.Op == "dial": // nothing was sent, and nothing is paid
		return &refusal{Say: "it could not be reached"}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled), errors.As(err, &wait) && wait.Timeout():
		return &refusal{Say: "it did not answer in time", Charged: true, Once: true}
	case strings.Contains(says, "failed to decode response"):
		return &refusal{Say: "200 with something that is no answer", Hard: true, Charged: true}
	case strings.Contains(says, "provider returned an error"): // some gateways say no with a 200
		return &refusal{Say: "200 with an error in it", Hard: true, Charged: true}
	case strings.Contains(says, "client not connected"):
		return &refusal{Say: "it is not set up", Hard: true}
	}

	return &refusal{Say: "the connection failed", Charged: true, Once: true}
}

// refused says what a status means here. The gateway's documentation gives no
// status for a budget that is used up or a credit that is gone, so every one
// is safe: the chat goes away, and a later look says whether it is back.
func refused(code int, data []byte) *refusal {
	r := &refusal{Say: strings.TrimSpace(strconv.Itoa(code) + " " + errorName(data))}

	switch {
	case code == http.StatusBadRequest || code == http.StatusRequestEntityTooLarge || code == http.StatusUnprocessableEntity:
		r.Ours = true
	case code == http.StatusRequestTimeout || code == http.StatusConflict || code == http.StatusTooEarly || code == http.StatusTooManyRequests:
	case code == http.StatusServiceUnavailable || code == 529:
	case code >= 500:
		r.Charged = true
	default:
		r.Hard = true
	}

	return r
}

var plainName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{1,40}$`)

// errorName is the name an error has in an answer, never its message: that is
// free text, and may repeat what was asked.
func errorName(data []byte) string {
	var e struct {
		Type  string          `json:"type"`
		Code  json.RawMessage `json:"code"`
		Error json.RawMessage `json:"error"`
	}

	if json.Unmarshal(data, &e) != nil {
		return ""
	}

	var in struct {
		Type string          `json:"type"`
		Code json.RawMessage `json:"code"`
	}

	_ = json.Unmarshal(e.Error, &in)

	word := func(raw json.RawMessage) string {
		s := ""
		_ = json.Unmarshal(raw, &s)

		return s
	}

	for _, s := range []string{in.Type, word(in.Code), word(e.Error), word(e.Code), e.Type} {
		if s != "error" && plainName.MatchString(s) {
			return s
		}
	}

	return ""
}

// ParseUSD reads AI_CHAT_DAILY_USD: "" is one dollar.
func ParseUSD(raw string) (float64, error) {
	if raw = strings.TrimPrefix(strings.TrimSpace(raw), "$"); raw == "" {
		return 1, nil
	}

	usd, err := strconv.ParseFloat(raw, 64)
	if err != nil || !(usd >= 0 && usd <= 1000) {
		return 0, fmt.Errorf("AI_CHAT_DAILY_USD is not a number of dollars from 0 to 1000")
	}

	return usd, nil
}
