package account

import (
	"net/url"
	"strings"
	"testing"

	dom "golang.org/x/net/html"

	"github.com/opensi-health/opensi-health/internal/store"
)

// Every page of My services works for a keyboard and a screen reader as far
// as its HTML goes: no id twice, a name for every field, an id for whatever a
// label, a description or a link of the page points at, and each form that
// changes something posts with the session's token.
func TestMyServicesPagesAreWellFormed(t *testing.T) {
	r := newServicesRig(t)
	cookie, s := r.teamOn("ada@example.com", "pro")
	r.alerts.channels = []store.AlertChannel{{ID: 71, TeamID: s.TeamID, Kind: ChannelEmail, Target: "ada@example.com", Enabled: true}}

	pages := map[string]string{"empty": r.pages(cookie, "/app/services")}

	var id uint64
	for _, n := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"} {
		id = r.add(cookie, "Service "+n, "https://"+n+".example.com/")
	}

	r.sites.down["https://k.example.com/"] = true
	for range 6 {
		r.check()
	}

	pages["list"] = r.pages(cookie, "/app/services")
	pages["one"], _ = r.show(cookie, id)

	for name, form := range map[string]url.Values{
		"refused":  serviceValues("x", "http://x.example.com/"),
		"remove":   {"action": {"remove"}, "scope": {"all"}},
		"channels": {"action": {"channels"}, "id": {idText(id)}},
	} {
		h := r.h.ServiceBulk
		if name == "refused" {
			h = r.h.ServiceAdd
		}

		out, _ := r.post(h, cookie, "/app/services", form, "")
		pages[name] = html(t, out)
	}

	for name, page := range pages {
		doc, err := dom.Parse(strings.NewReader(page))
		if err != nil {
			t.Fatal(err)
		}

		ids, labelled := map[string]bool{}, map[string]bool{}

		var points []string

		walk(doc, func(n *dom.Node, at map[string]string) {
			if v := at["id"]; v != "" {
				if ids[v] {
					t.Errorf("%s: the id %q is there twice", name, v)
				}

				ids[v] = true
			}

			if v := at["for"]; v != "" {
				labelled[v] = true
				points = append(points, v)
			}

			for _, k := range []string{"aria-describedby", "aria-labelledby", "form"} {
				if at[k] != "" {
					points = append(points, at[k])
				}
			}

			if h := at["href"]; strings.HasPrefix(h, "#") && len(h) > 1 {
				points = append(points, h[1:])
			}
		})

		for _, p := range points {
			if !ids[p] {
				t.Errorf("%s: something points at the id %q, which is not there", name, p)
			}
		}

		walk(doc, func(n *dom.Node, at map[string]string) {
			switch n.Data {
			case "input", "select", "textarea":
				inLabel := false
				for p := n.Parent; p != nil; p = p.Parent {
					inLabel = inLabel || p.Data == "label"
				}

				if at["type"] != "hidden" && !inLabel && !labelled[at["id"]] && at["aria-label"] == "" {
					t.Errorf("%s: the field %q has no name", name, at["name"])
				}
			case "form":
				token := false

				walk(n, func(_ *dom.Node, in map[string]string) { token = token || in["name"] == "csrf" && in["value"] != "" })

				if at["method"] == "post" && !token {
					t.Errorf("%s: the form of %s has no token", name, at["action"])
				}
			}
		})
	}
}

func walk(n *dom.Node, f func(n *dom.Node, at map[string]string)) {
	if n.Type == dom.ElementNode {
		at := map[string]string{}
		for _, a := range n.Attr {
			at[a.Key] = a.Val
		}

		f(n, at)
	}

	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walk(c, f)
	}
}
