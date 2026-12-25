package web

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/problemdays"
	"github.com/opensi-health/opensi-health/internal/wording"
)

func TestI120EveryMarkedDayLinksToTheCompanysNotice(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	body := with(t, w, capsNone, w.problemDays, nil)

	y, err := problemdays.Load()
	if err != nil {
		t.Fatal(err)
	}

	c := y.Count()
	for _, want := range []string{
		fmt.Sprintf("had a problem notice open on <span class=\"nb\">%d of %d days in %d</span>", c.Any, c.Days, y.Year),
		"isn’t a ranking", "isn’t downtime", "What counts as a problem day",
		`src="/static/problem-days.js`, `href="/static/problem-days.css`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}

	for _, d := range y.Days {
		id := "d" + d.Date.Format("0102")
		cell := `href="#` + id + `" class="pd-` + string(d.Mark()) + `"`

		if !d.Read {
			if strings.Contains(body, `"#`+id+`"`) {
				t.Errorf("%s was not read and is drawn as read", id)
			}

			continue
		}

		_, day, ok := strings.Cut(body, `<div id="`+id+`">`)
		if !strings.Contains(body, cell) || !ok {
			t.Errorf("%s: no %s cell, or no list", id, d.Mark())

			continue
		}

		day, _, _ = strings.Cut(day, "</div>")
		for _, n := range d.Notices {
			if !strings.Contains(day, `href="`+n.URL()+`"`) {
				t.Errorf("%s does not link to %s", id, n.URL())
			}
		}
	}

	if regexp.MustCompile(`<script[^>]*>[^<]|\son[a-z]+="`).MatchString(regexp.MustCompile(`(?s)<script type="application/ld\+json">.*?</script>`).ReplaceAllString(body, "")) {
		t.Error("an inline script or handler")
	}

	if s := wording.Slips(visible(wording.WithoutQuotes(body))); len(s) > 0 {
		t.Errorf("wording: %q", s)
	}
}
