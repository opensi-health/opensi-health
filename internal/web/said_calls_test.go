package web

import (
	"html"
	"strings"
	"testing"
)

// I32: how often a model is called is said one way, from the interval the
// scheduler runs: no page says "a day" where another says "every 5 min", or
// "a few calls" where one call runs.
func TestI32EveryPageSaysTheSameIntervalOfTheModelCall(t *testing.T) {
	t.Parallel()

	w, now := seoSiteFrom(t, fixture{shipped: true})
	v := w.Engine.Snapshot().Public().Service("anthropic")
	measured, _, _ := signalText(v, now)
	r := ReadingOf(w.Config.Get().Catalog, v, "claude", now, false)
	slug := map[string]string{"slug": "anthropic"}

	for name, text := range map[string]string{
		"status page":    do(t, w.status, in{path: slug}).body,
		"is it down":     do(t, w.isDown, in{path: slug}).body,
		"is claude down": do(t, w.isDown, in{path: map[string]string{"slug": "claude"}}).body,
		"signal":         measured,
		"source":         sourceLine(v),
		"checked by":     checkedBy(v),
		"whose":          r.Whose,
		"llms.txt":       do(t, w.llms, in{}).body,
	} {
		text = squeeze(html.UnescapeString(text))

		for _, never := range []string{"calls a day", "call a day"} {
			if strings.Contains(text, never) {
				t.Errorf("the %s says %q", name, never)
			}
		}

		if name != "llms.txt" && !strings.Contains(text, "call to Claude Haiku 5.5 every 5 min") {
			t.Errorf("the %s does not say how often the model is called: %.200s", name, text)
		}
	}
}
