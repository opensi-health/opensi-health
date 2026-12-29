package smoke

import "testing"

// The answer and the place in a ranking are as wide as their words. Rules of
// other parts of the site once set the first in a column one word wide, and
// the second in a tall box.
func TestAnswersAndPlacesKeepTheirShape(t *testing.T) {
	p := open(t)

	for _, w := range []int64{1440, 390} {
		p.wide(w)
		p.goTo("/is-chatgpt-down")

		if got, room := p.num(`document.querySelector(".verdict .answer").getBoundingClientRect().height`), p.num(`parseFloat(getComputedStyle(document.querySelector(".verdict .answer")).lineHeight)`); got > 3.2*room {
			failf(t, "at %dpx the answer is %v px high, more than three lines of %v px", w, got, room)
		}

		p.goTo("/fastest-llm-api")

		if got := p.num(`document.querySelector(".ranked .rank-no").getBoundingClientRect().height`); got > 30 {
			failf(t, "at %dpx the place in the ranking is a box %v px high", w, got)
		}
	}
}

// "More" holds what the menu does not, on a desktop and on a tablet, and each
// of its links opens the page it names.
func TestMoreHoldsTheRest(t *testing.T) {
	s := discover(t)
	p := open(t)

	rest := "Who uses whom=/map|Monthly report=/reports/" + s.month + "|Fastest API=/fastest-llm-api|Model changes=/drift|Connect your AI=/ai|API=/docs/api|Guides=/guides"
	talk := "|Talk to us=/contact"

	for _, c := range []struct {
		wide int64
		want string
	}{{1440, rest + talk}, {1024, rest + talk}, {900, rest + talk}, {899, "Pricing=/pricing|" + rest + "|Source on GitHub=https://github.com/opensi-health/opensi-health" + talk}, {768, "Pricing=/pricing|" + rest + "|Source on GitHub=https://github.com/opensi-health/opensi-health" + talk}} {
		p.wide(c.wide)
		p.goTo("/about")
		p.click("More", `header .more > summary`)

		if got := p.str(`[...document.querySelectorAll("header .menu a")].filter(a => a.offsetParent !== null).map(a => a.textContent.trim() + "=" + a.getAttribute("href")).join("|")`); got != c.want {
			failf(t, "at %dpx More holds %q, want %q", c.wide, got, c.want)
		}

		if over := p.num(`document.documentElement.scrollWidth - innerWidth`); over > 0 {
			failf(t, "at %dpx the open menu makes the page scroll sideways by %v px", c.wide, over)
		}
	}

	for href, heading := range map[string]string{"/map": "Who uses whom", "/drift": "Did your model quietly change?", "/ai": "Which AI do you use?", "/guides": "Guides"} {
		p.wide(1440)
		p.goTo("/about")
		p.click("More", `header .more > summary`)
		p.see("More: "+href, p.clickThrough("More: "+href, `header .menu a[href="`+href+`"]`), 200, heading)

		if !p.is(`document.querySelector('header .menu a[aria-current="page"]').getAttribute("href") === "` + href + `"`) {
			failf(t, "%s is not marked as the current page", href)
		}
	}

	p.clean("More")
}
