package ask

import (
	"fmt"
	"strconv"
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

	// How many questions somebody has: a visitor before the sign-in, and an
	// account a day.
	EnvGuest = "AI_CHAT_GUEST_QUESTIONS"
	EnvFree  = "AI_CHAT_FREE_QUESTIONS"
	EnvPro   = "AI_CHAT_PRO_QUESTIONS"
)

// Each is what we decided, and what counts where the setting is empty.
const (
	DefaultGuest = 1
	DefaultFree  = 10
	DefaultPro   = 100
)

// Settings is what they say.
type Settings struct {
	On       bool
	Key      string
	URL      string
	Model    string
	DailyUSD float64
	// Guest is the questions a browser has before the sign-in, Free and Pro those
	// of an account on a UTC day.
	Guest, Free, Pro int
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

	for _, n := range []struct {
		env            string
		to             *int
		otherwise, low int
	}{{EnvGuest, &s.Guest, DefaultGuest, 0}, {EnvFree, &s.Free, DefaultFree, 1}, {EnvPro, &s.Pro, DefaultPro, 1}} {
		if *n.to, problem = count(get(n.env), n.env, n.otherwise, n.low); problem != "" {
			return s, problem
		}
	}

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

// count reads a number of questions, "" being the one we decided on.
func count(raw, env string, otherwise, low int) (int, string) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return otherwise, ""
	}

	n, err := strconv.Atoi(raw)
	if err != nil || n < low || n > 10000 {
		return 0, fmt.Sprintf("%s is not a number from %d to 10000", env, low)
	}

	return n, ""
}

// PriceOf is the price of a model in cost.yaml. ok is false where it has none:
// what a call costs is then not known, and none is made.
func PriceOf(c *config.Cost, model string) (config.Price, bool) {
	p, ok := c.Prices[bareModel(model)]

	return p, ok && bareModel(model) != "default" && p.In > 0 && p.Out > 0
}
