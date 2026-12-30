package ask

import (
	"net/http"
	"strings"

	"github.com/opensi-health/opensi-health/internal/config"
)

// The settings. The chat is off unless AI_CHAT is "on" and there is a key.
const (
	EnvOn    = "AI_CHAT"
	EnvKey   = "AI_GATEWAY_KEY" // a secret: an inference key of the gateway
	EnvURL   = "AI_GATEWAY_URL"
	EnvModel = "AI_CHAT_MODEL"
	EnvDaily = "AI_CHAT_DAILY_USD"
)

// Settings is what they say.
type Settings struct {
	On       bool
	Key      string
	URL      string
	Model    string
	DailyUSD float64
	Client   *http.Client // nil is a plain one
}

// Read takes them from the environment. problem says why the chat stays off
// although AI_CHAT is on; it never holds a value of theirs.
func Read(get func(string) string) (s Settings, problem string) {
	s = Settings{On: strings.EqualFold(strings.TrimSpace(get(EnvOn)), "on"), Key: strings.TrimSpace(get(EnvKey)), URL: get(EnvURL), Model: strings.TrimSpace(get(EnvModel))}
	if s.Model == "" {
		s.Model = DefaultModel
	}

	if !s.On {
		return s, ""
	}

	usd, err := ParseUSD(get(EnvDaily))

	switch {
	case err != nil:
		return s, err.Error()
	case usd == 0:
		return s, EnvDaily + " is 0: the chat may cost nothing, so it answers nothing"
	case s.Key == "":
		return s, EnvKey + " is not set"
	case strings.ContainsAny(s.Key, " \r\n\t"):
		return s, EnvKey + " is not one word"
	}

	s.DailyUSD = usd

	return s, ""
}

// PriceOf is the price of a model in cost.yaml. ok is false where it has none:
// what a call costs is then not known, and none is made.
func PriceOf(c *config.Cost, model string) (config.Price, bool) {
	p, ok := c.Prices[bareModel(model)]

	return p, ok && bareModel(model) != "default" && p.In > 0 && p.Out > 0
}
