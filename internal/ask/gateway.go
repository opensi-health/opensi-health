package ask

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The gateway: ZopDev's AI gateway, which takes a request in the format of
// Anthropic's Messages API at /v1/messages and an inference key as a bearer
// token. One request, no tools, no retry: each try costs money, and the budget
// holds one.

const (
	// DefaultURL and DefaultModel are used where the settings name none.
	DefaultURL   = "https://api.zop.dev/ai-gateway"
	DefaultModel = "claude-haiku-5-5"

	// maxTokens is the most an answer can have, the model's own thinking
	// included. An answer takes about 150.
	maxTokens = 1200
	// lookTokens is the same for a look at whether the gateway answers.
	lookTokens = 256
	// callTime is how long one call may take.
	callTime = 25 * time.Second
	maxReply = 256 << 10
)

// Turn is one message of a conversation.
type Turn struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Reply is what the model said and what it used.
type Reply struct {
	Text      string
	Stop      string // stop_reason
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
	// Charged says that the call may have been paid for all the same.
	Charged bool
	After   time.Duration // Retry-After, 0 for none
}

func (r *refusal) Error() string { return r.Say }

type gateway struct {
	url, key, model string
	client          *http.Client
}

// newGateway checks the address: https, or this machine for a test.
func newGateway(raw, key, model string, client *http.Client) (*gateway, error) {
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

	if client == nil {
		client = &http.Client{}
	}

	// The key goes to this address and nowhere a redirect leads.
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	return &gateway{url: raw + "/v1/messages", key: strings.TrimSpace(key), model: model, client: &c}, nil
}

type wireRequest struct {
	Model     string `json:"model"`
	MaxTokens int    `json:"max_tokens"`
	System    string `json:"system,omitempty"`
	Messages  []Turn `json:"messages"`
	Output    struct {
		Effort string `json:"effort"`
	} `json:"output_config"`
}

type wireReply struct {
	Type    string `json:"type"`
	Model   string `json:"model"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Stop  string `json:"stop_reason"`
	Usage *struct {
		In         int `json:"input_tokens"`
		Out        int `json:"output_tokens"`
		CacheMade  int `json:"cache_creation_input_tokens"`
		CacheTaken int `json:"cache_read_input_tokens"`
	} `json:"usage"`
}

func (g *gateway) call(ctx context.Context, system string, turns []Turn, most int) (Reply, *refusal) {
	ctx, cancel := context.WithTimeout(ctx, callTime)
	defer cancel()

	in := wireRequest{Model: g.model, MaxTokens: most, System: system, Messages: turns}
	in.Output.Effort = "low"

	body, err := json.Marshal(in)
	if err != nil {
		return Reply{}, &refusal{Say: "the request could not be written", Ours: true}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.url, bytes.NewReader(body))
	if err != nil {
		return Reply{}, &refusal{Say: "the request could not be made", Hard: true}
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+g.key)
	req.Header.Set("anthropic-version", "2023-06-01")

	res, err := g.client.Do(req)
	if err != nil {
		var op *net.OpError
		// Not connected: nothing was sent and nothing is paid.
		if errors.As(err, &op) && op.Op == "dial" {
			return Reply{}, &refusal{Say: "it could not be reached"}
		}

		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return Reply{}, &refusal{Say: "it did not answer in time", Charged: true}
		}

		return Reply{}, &refusal{Say: "the connection failed", Charged: true}
	}
	defer res.Body.Close()

	data, err := io.ReadAll(io.LimitReader(res.Body, maxReply))
	if res.StatusCode != http.StatusOK {
		return Reply{}, refused(res, data)
	}

	if err != nil {
		return Reply{}, &refusal{Say: "its answer broke off", Charged: true}
	}

	return readReply(data)
}

func readReply(data []byte) (Reply, *refusal) {
	var w wireReply
	if err := json.Unmarshal(data, &w); err != nil {
		return Reply{}, &refusal{Say: "200 with something that is no answer", Hard: true, Charged: true}
	}

	// Some gateways say no with a 200.
	if w.Type == "error" || w.Content == nil && w.Usage == nil {
		return Reply{}, &refusal{Say: strings.TrimSpace("200 with " + orNoAnswer(errorName(data))), Hard: true}
	}

	r := Reply{Stop: w.Stop, Model: w.Model}

	if u := w.Usage; u != nil && u.In >= 0 && u.Out >= 0 && u.In+u.Out > 0 {
		r.HasTokens = true
		// What was written to a cache costs a quarter more than what was only read.
		r.In, r.Out = u.In+max(0, u.CacheTaken)+max(0, u.CacheMade)*5/4+btoi(u.CacheMade > 0), u.Out
	}

	var b strings.Builder

	// By type, not by place: an answer can begin with the model's thinking.
	for _, c := range w.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}

	r.Text = strings.TrimSpace(b.String())

	return r, nil
}

func btoi(b bool) int {
	if b {
		return 1
	}

	return 0
}

func orNoAnswer(name string) string {
	if name == "" {
		return "no answer in it"
	}

	return name
}

// refused says what a status means here. The gateway's documentation gives no
// status for a budget that is used up or a credit that is gone, so every one
// is safe: the chat goes away, and a later look says whether it is back.
func refused(res *http.Response, data []byte) *refusal {
	r := &refusal{Say: strings.TrimSpace(strconv.Itoa(res.StatusCode) + " " + errorName(data))}

	switch code := res.StatusCode; {
	case code == http.StatusBadRequest || code == http.StatusRequestEntityTooLarge || code == http.StatusUnprocessableEntity:
		r.Ours = true
	case code == http.StatusRequestTimeout || code == http.StatusConflict || code == http.StatusTooEarly || code == http.StatusTooManyRequests:
	case code == http.StatusServiceUnavailable || code == 529:
	case code >= 500:
		r.Charged = true
	default:
		r.Hard = true
	}

	if s, err := strconv.Atoi(strings.TrimSpace(res.Header.Get("Retry-After"))); err == nil && s > 0 {
		r.After = min(time.Duration(s)*time.Second, 6*time.Hour)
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
