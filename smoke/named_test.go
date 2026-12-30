package smoke

import (
	"regexp"
	"strings"
	"testing"
)

// callFailed finds a share of answered calls that is under 100%.
var callFailed = regexp.MustCompile(`succeeded \d?\d\.\d+% of the time in the last 24 hours`)

// TestNamedAliasPage: "is ChatGPT down" is a page of its own under the app's
// name, on a desk and on a phone. It shows the provider's one status, says
// whose it is, and a report from it comes back to it. The provider's status
// page answers under the app's address too.
func TestNamedAliasPage(t *testing.T) {
	discover(t)

	const path, name = "/is-chatgpt-down", "ChatGPT"

	for where, p := range map[string]*tab{"1280": open(t), "390": open(t, phone())} {
		at := path + " at " + where

		p.see(at, p.goTo(path), 200, "Is "+name+" down right now?")
		p.page("named alias " + where)

		if got := p.str(`document.querySelector('link[rel="canonical"]').getAttribute("href")`); got != baseURL+path {
			failf(t, "%s: the canonical address is %q, want the page itself", at, got)
		}

		// "Working" is said only when every call of ours in the last 24 hours
		// was answered. With a failed one among them, as the sample data can
		// have, the answer is the word of the page, in these words alone.
		answer, failed := p.text("p.answer"), callFailed.MatchString(p.text("main"))
		if failed && answer != "OpenAI’s status page reports no problem" {
			failf(t, "%s: a call failed, and the answer %q is not the word of the page", at, answer)
		} else if !failed && (!strings.Contains(answer, name) || strings.Contains(answer, "OpenAI")) {
			failf(t, "%s: the answer %q is not said of %s", at, answer, name)
		}

		from := p.text("#named-from")
		if !strings.Contains(from, name+" is OpenAI’s app.") || !strings.Contains(from, "This is OpenAI’s status") {
			failf(t, "%s: the page says %q, want whose status this is", at, from)
		}

		if over := p.overflow(); over > 0 {
			bug(t, "%s: the page scrolls sideways by %vpx", at, over)
		}

		p.clean(at)
	}

	// The app is no service: its status page is the provider's.
	p := open(t)

	p.see("/status/chatgpt", p.goTo("/status/chatgpt"), 200, "OpenAI")

	if got := p.str(`document.querySelector('link[rel="canonical"]').getAttribute("href")`); got != baseURL+"/status/openai" {
		failf(t, "/status/chatgpt: the canonical address is %q, want the provider's page", got)
	}

	// The provider's page leads to the page of the app's name.
	p.see("/status/openai: Is ChatGPT down", p.clickThrough("/status/openai: Is ChatGPT down", `main a[href="`+path+`"]`), 200, "Is "+name+" down right now?")
	p.clean("/status/chatgpt")

	// The directory has one tile for the provider, named with its app. The
	// home page lists twelve of the providers that are not down, by their own
	// names: the provider is there once when it is among them, and not
	// otherwise. The app has a tile of its own on neither.
	for _, at := range []struct {
		path, in string
		always   bool
	}{{"/tools", "#live", true}, {"/", "#watched li:not([aria-hidden])", false}} {
		p.see(at.path, p.goTo(at.path), 200, "")

		if n := p.num(`document.querySelectorAll('` + at.in + ` a[data-service="chatgpt"], ` + at.in + ` a[href="/status/chatgpt"]').length`); n != 0 {
			failf(t, "%s: %v tiles of chatgpt, want none", at.path, n)
		}

		tile := at.in + ` a[data-service="openai"]`

		n := p.num(`document.querySelectorAll(` + q(tile) + `).length`)
		if n > 1 || (at.always && n != 1) {
			fatalf(t, "%s: %v tiles of openai, want 1", at.path, n)
		}

		if !at.always {
			if all := p.num(`document.querySelectorAll('#watched li:not([aria-hidden]) a[data-service]').length`); all != 12 {
				fatalf(t, "/: the list has %v services, want the twelve most watched", all)
			}

			// The copies that close the moving rows are for the eye alone.
			if n := p.num(`[...document.querySelectorAll('#watched [aria-hidden] a')].filter(a => a.tabIndex !== -1).length`); n != 0 {
				failf(t, "/: %v copies of the moving rows are in the tab order", n)
			}

			t.Logf("/: openai is %v times on the list", n)
		}

		if n == 0 {
			continue
		}

		called := "OpenAI · ChatGPT"
		if !at.always {
			called = "OpenAI"
		}

		if text := p.text(tile); !strings.Contains(text, called) {
			failf(t, "%s: the provider's tile reads %q, want it to say %q", at.path, text, called)
		}

		// The home page's list has no tooltip.
		if !at.always {
			continue
		}

		// The tooltip is one line for one check: it lists no status of a part.
		tip := p.str(`document.querySelector(` + q(tile) + `).getAttribute("data-tip")`)
		if !strings.HasPrefix(tip, "OpenAI · ChatGPT · ") || strings.Contains(tip, ": ") || strings.Contains(tip, "Operational") {
			failf(t, "%s: the tooltip of the provider's tile is %q, want one line with no status in it", at.path, tip)
		}
	}
}
