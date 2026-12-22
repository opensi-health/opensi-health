package smoke

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
)

// TestBulkAlerts walks the alerts table at both widths: add every service from
// the panel with "Select all", search, take "Select all N" and remove them
// after the one question. Without JavaScript the same form removes ticked rows.
func TestBulkAlerts(t *testing.T) {
	discover(t)

	for name, opts := range map[string][]tabOption{"1280": nil, "390": {phone()}} {
		t.Run(name, func(t *testing.T) {
			p := open(t, opts...)
			addr := email("bulk" + name)
			p.signIn(addr)
			promote(t, addr, "pro")

			p.goTo("/app/alerts#add-alert")
			p.click("Add alert: Select all", `#pick-all`)

			n := int(p.num(`document.querySelectorAll('#alert-form input[name=service]:checked').length`))
			if label := p.text("#pick-submit"); n < 30 || !strings.Contains(label, "alerts") {
				fatalf(t, "Select all picked %d and the button reads %q", n, label)
			}

			p.submit("/app/alerts Add alert: all", `#pick-submit`, 200)

			if got := p.rows("#alerts"); len(got) != 25 {
				fatalf(t, "the first page has %d rows, want 25", len(got))
			}

			if w := p.overflow(); w > 0 {
				failf(t, "/app/alerts is %v px wider than the screen", w)
			}

			// A search that leaves more than one page of them.
			p.goTo("/app/alerts?q=a")

			if !p.is(`document.querySelector("#bulk-all").offsetParent === null`) {
				failf(t, "Select all N is offered before the page is selected")
			}

			p.click("select the page", `#bulk-page`)
			p.shot("alerts, the page selected")
			p.click("select all that match", `#bulk-all`)

			said := p.text("#bulk-count")
			if !strings.HasPrefix(said, "All ") {
				fatalf(t, "after Select all the count reads %q", said)
			}

			p.clickThrough("Remove selected", `#bulk-form button[value="remove"]`)
			p.shot("remove alerts, the question")

			if !p.has("#confirm-remove") || !strings.Contains(p.text("#confirm-title"), strings.TrimSuffix(strings.TrimPrefix(said, "All "), " selected")) {
				fatalf(t, "the question reads %q after %q", p.text("#confirm-title"), said)
			}

			p.submit("confirm", `#confirm-remove button[type="submit"]`, 200)

			if p.landed() != "/app/alerts?q=a" || !strings.Contains(p.body(), "No alert matches.") || !strings.Contains(p.notice(), "removed") {
				failf(t, "after removing: at %s with notice %q", p.location(), p.notice())
			}

			p.clean("bulk alerts")
		})
	}

	t.Run("no script", func(t *testing.T) {
		p := open(t, noScript())
		addr := email("bulkplain")
		p.signIn(addr)

		p.goTo("/app/alerts#add-alert")

		for i := 1; i <= 3; i++ {
			p.click("pick a service", `#add-alert .plist label:nth-child(`+string(rune('0'+i))+`)`)
		}

		p.submit("add three", `#alert-form button[type="submit"]`, 200)
		if !p.is(`document.querySelector("#bulk-all").offsetParent === null`) {
			failf(t, "Select all N shows without JavaScript, where it does nothing")
		}

		p.click("tick a row", `#alerts tbody tr:nth-child(1) input[name=id]`)
		p.click("tick a row", `#alerts tbody tr:nth-child(2) input[name=id]`)
		p.clickThrough("Remove selected", `#bulk-form button[value="remove"]`)
		p.submit("confirm", `#confirm-remove button[type="submit"]`, 200)

		if got := p.rows("#alerts"); len(got) != 1 {
			failf(t, "%d alerts left, want 1", len(got))
		}
	})
}

// TestAlertPicker: what the picker offers and finds, what Free is told about
// email, and a refused add with and without JavaScript.
func TestAlertPicker(t *testing.T) {
	discover(t)

	const option = `#add-alert .popt input[value="%s"]`

	for name, opts := range map[string][]tabOption{"1280": nil, "390": {phone()}} {
		t.Run(name, func(t *testing.T) {
			p := open(t, opts...)
			p.signIn(email("pick" + name))

			p.goTo("/app/alerts#add-alert")

			if p.has(fmt.Sprintf(option, "midjourney")) || !strings.Contains(p.text("#alert-form"), "one digest a day") {
				failf(t, "the picker offers Midjourney, which has no status source, or does not say when Free email comes")
			}

			// A product's name finds the service it belongs to.
			for term, slug := range map[string]string{"ChatGPT": "openai", "Grok": "xai"} {
				p.fill("picker search", "#pick-search", term)
				p.run("tell the page", waitFor, script(`document.querySelector("#pick-search").dispatchEvent(new Event("input"))`))

				if !p.is(`document.querySelector(` + q(fmt.Sprintf(option, slug)) + `).closest("label").offsetParent !== null`) {
					failf(t, "searching the picker for %s does not show %s", term, slug)
				}
			}
		})
	}

	t.Run("refused without script", func(t *testing.T) {
		p := open(t, noScript())
		p.signIn(email("pickplain"))
		p.goTo("/app/alerts#add-alert")

		for i := 1; i <= 4; i++ {
			p.click("pick a service", fmt.Sprintf(`#add-alert .plist label:nth-child(%d)`, i))
		}

		p.submit("add four on Free", `#alert-form button[type="submit"]`, 403)
		p.shot("a refused add keeps the picks")

		ticked := p.num(`document.querySelectorAll("#add-alert input[name=service]:checked").length`)
		if said := p.text("#pick-error"); ticked != 4 || !strings.Contains(said, "You can add 3 more services.") {
			failf(t, "after a refused add: %v picks ticked, the drawer says %q", ticked, said)
		}

		p.clickThrough("close the drawer", `#add-alert .df a`)

		if p.has("#pick-error") {
			failf(t, "Cancel did not leave the refused form")
		}
	})

	t.Run("Enter on a row", func(t *testing.T) {
		p := open(t)
		p.signIn(email("pickenter"))
		p.goTo("/app/alerts#add-alert")
		p.click("pick a service", `#add-alert .plist label:nth-child(1)`)
		p.submit("add one", `#alert-form button[type="submit"]`, 200)

		p.click("tick the row", `#alerts tbody input[name=id]`)
		p.run("press Enter on the row's box", waitFor,
			chromedp.Focus(chromedp.CSS(`#alerts tbody input[name=id]`)),
			// One key-down that carries its text, as a keyboard sends it: a
			// character sent apart would get past the page's handler.
			command(input.DispatchKeyEvent, input.DispatchKeyEventParams{
				Type: "keyDown", Key: "Enter", Code: "Enter", Text: "\r", WindowsVirtualKeyCode: 13}))
		time.Sleep(time.Second)

		if got := p.rows("#alerts"); len(got) != 1 || !strings.Contains(got[0], "Degraded and worse") {
			failf(t, "Enter on a checkbox changed the alert: %v", got)
		}

		if !p.is(`document.querySelector("#alerts tbody input[name=id]").checked`) {
			failf(t, "Enter on a checkbox lost the tick")
		}
	})
}
