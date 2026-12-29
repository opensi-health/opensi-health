package web

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
)

// A title that the provider wrote in both languages is shown in its English
// words, beside the title as posted. One that is Chinese alone is shown as posted, with no words of ours in
// place of it.
func TestATitleInTwoLanguagesIsShownInEnglish(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)

	for title, want := range map[string]string{
		"DeepSeek 网页/API 性能下降（DeepSeek Web/API Degraded Performance）": "DeepSeek Web/API Degraded Performance",
		"API 不可用 (API is unavailable)":                                "API is unavailable",
		"DeepSeek 网页/API 性能下降":                                        "",
		"网页性能下降（API）":                                                 "", // a name alone says nothing
		"网页性能下降（部分 API users）":                                        "",
		"网页（web chat）性能下降":                                            "", // not the title's other half
		"Errors on the API (some users)":                              "",
		"网页性能下降（DeepSeek (Web/API) Degraded Performance）":             "DeepSeek (Web/API) Degraded Performance",
		"网页性能下降（DeepSeek (Web/API) Performance）":                      "",
		"API 性能异常（10:00 - 11:00）":                                     "",
		"API 性能异常（2026-12-29 10:00 UTC）":                              "",
		"API 性能异常（deepseek-chat, deepseek-reasoner）":                  "",
		"API 性能异常（All issues resolved）":                               "",
		"API 性能异常（API not down）":                                      "",
		"API 性能异常（Elevated error rates）":                              "Elevated error rates",
	} {
		if got := englishHalf(title); got != want {
			t.Errorf("%s: %q, want %q", title, got, want)
		}

		l := RowLine(&incident.Incident{StartedAt: now.Add(-time.Hour), Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: title}}, now)
		if want != "" && (l.Title != want || l.Posted != title || l.Lang != "zh") {
			t.Errorf("%s: the row says %q, posted %q", title, l.Title, l.Posted)
		}

		if want == "" && hasHan(title) && l.Posted == "" {
			t.Errorf("%s: the row hides what was posted", title)
		}
	}
}
