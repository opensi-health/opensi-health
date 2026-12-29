package web

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/errorwords"
	"github.com/opensi-health/opensi-health/internal/wording"
)

func TestI121ThePageKeepsThePastedMessageToItself(t *testing.T) {
	t.Parallel()

	b, err := os.ReadFile("../../web/static/down-or-me.js")
	if err != nil {
		t.Fatal(err)
	}

	// Nothing in the script can carry a message off the page or keep it.
	if m := regexp.MustCompile(`fetch|XMLHttp|sendBeacon|WebSocket|EventSource|Storage|cookie|posthog|gtag|location|history|\.src\b|innerHTML|new Image`).FindString(string(b)); m != "" {
		t.Errorf("the script uses %s", m)
	}

	w, _ := seoSite(t)
	body := with(t, w, capsNone, w.downOrMe, nil)

	_, box, _ := strings.Cut(body, `id="dm-box"`)
	box, rest, ok := strings.Cut(box, `id="dm-list"`)

	if !ok || strings.Contains(box, "<form") || strings.Contains(box, " name=") || strings.Contains(box, "hx-") {
		t.Error("the box can be sent somewhere")
	}

	if !strings.Contains(body, `class="dm-box ph-no-capture"`) || !strings.Contains(box, `spellcheck="false"`) || !strings.Contains(box, `autocomplete="off"`) {
		t.Error("the box is not marked for analytics, the spelling service and the form memory to leave alone")
	}

	if !strings.Contains(box, "Take out keys") {
		t.Error("the page does not say to take out keys first")
	}

	if !strings.Contains(box, "data-notyet=") || !strings.Contains(string(b), "We don’t cover Gemini yet") ||
		!strings.Contains(string(b), `"/errors/gemini-api"`) || !strings.Contains(body, `href="/errors/gemini-api">what its error codes mean<`) {
		t.Error("the page does not send a Gemini error to its page")
	}

	for _, r := range errorwords.Rules {
		_, item, ok := strings.Cut(rest, `id="m-`+r.ID+`"`)
		item, _, _ = strings.Cut(item, "</li>")

		if !ok || !strings.Contains(item, r.Who.Says()) || r.Source != "" && !strings.Contains(item, `href="`+r.Source+`"`) {
			t.Errorf("%s: the list lacks it, its answer or its source", r.ID)
		}

		if (r.Quote != "") != strings.Contains(item, `<q class="vendor-quote">`) {
			t.Errorf("%s: quoted words that are not a quote, or a quote left out", r.ID)
		}
	}

	if s := wording.Slips(visible(wording.WithoutQuotes(body))); len(s) > 0 {
		t.Errorf("wording: %q", s)
	}
}
