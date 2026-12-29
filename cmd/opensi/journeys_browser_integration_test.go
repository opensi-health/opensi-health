//go:build integration

package main

// The browser of the journeys: it keeps cookies, follows redirects on the
// site, and sends a form only as the page wrote it. A form that is not on the
// page, a field the form does not have, or a token the page left out fails the
// test, as it would fail a person.

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

type browser struct {
	t    *testing.T
	base string
	http *http.Client

	// The page on the screen.
	url  *url.URL
	code int
	head http.Header
	body string
	doc  *node
}

// browser opens a new browser: nobody is signed in in it.
func (j *journey) browser() *browser {
	jar, err := cookiejar.New(nil)
	if err != nil {
		j.t.Fatal(err)
	}

	b := &browser{t: j.t, base: j.base}
	b.http = &http.Client{
		Jar: jar, Timeout: 20 * time.Second,
		// The browser never leaves the site: a redirect to somewhere else
		// (a checkout) is where the walk ends, and b.url says where that is.
		CheckRedirect: func(r *http.Request, _ []*http.Request) error {
			if r.URL.Scheme+"://"+r.URL.Host != j.base {
				return http.ErrUseLastResponse
			}

			return nil
		},
	}

	return b
}

// open goes to a path of the site, or to a whole address on it.
func (b *browser) open(address string) *browser {
	b.t.Helper()

	req, err := http.NewRequest(http.MethodGet, b.abs(address), nil)
	if err != nil {
		b.t.Fatal(err)
	}

	return b.send(req)
}

func (b *browser) abs(address string) string {
	b.t.Helper()

	from, err := url.Parse(b.base + "/")
	if err != nil {
		b.t.Fatal(err)
	}

	if b.url != nil && b.url.Scheme+"://"+b.url.Host == b.base {
		from = b.url
	}

	to, err := from.Parse(address)
	if err != nil {
		b.t.Fatalf("address %q: %v", address, err)
	}

	if to.Scheme+"://"+to.Host != b.base {
		b.t.Fatalf("%s is not on the site", to)
	}

	return to.String()
}

func (b *browser) send(req *http.Request) *browser {
	b.t.Helper()

	resp, err := b.http.Do(req)
	if err != nil {
		b.t.Fatalf("%s %s: %v", req.Method, req.URL, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatalf("%s %s: %v", req.Method, req.URL, err)
	}

	b.url, b.code, b.head, b.body = resp.Request.URL, resp.StatusCode, resp.Header, string(raw)

	// A redirect that leaves the site was not followed.
	if to := resp.Header.Get("Location"); to != "" {
		if b.url, err = b.url.Parse(to); err != nil {
			b.t.Fatalf("redirect to %q: %v", to, err)
		}
	}

	if b.doc, err = html.Parse(strings.NewReader(b.body)); err != nil {
		b.t.Fatal(err)
	}

	for _, s := range []string{"goroutine ", "runtime error", "<no value>", "template:"} {
		if strings.Contains(b.body, s) {
			b.t.Errorf("%s shows %q", b.url.Path, s)
		}
	}

	return b
}

// at checks where the browser is: the path, and the query when want has one.
func (b *browser) at(want string) *browser {
	b.t.Helper()

	got := b.url.Path
	if strings.Contains(want, "?") {
		got = b.url.RequestURI()
	}

	if got != want {
		b.t.Fatalf("the browser is at %s (%d), want %s; the page says: %.300s", b.url, b.code, want, b.text())
	}

	return b
}

// answered checks the status code of the page.
func (b *browser) answered(code int) *browser {
	b.t.Helper()

	if b.code != code {
		b.t.Fatalf("%s answered %d, want %d; the page says: %.300s", b.url, b.code, code, b.text())
	}

	return b
}

// sees checks that a person reads each of these on the page.
func (b *browser) sees(want ...string) *browser {
	b.t.Helper()

	text := b.text()
	for _, w := range want {
		if !strings.Contains(text, w) {
			b.t.Errorf("%s does not say %q; it says: %s", b.url.RequestURI(), w, text)
		}
	}

	return b
}

// lacks checks that the page says none of these.
func (b *browser) lacks(words ...string) *browser {
	b.t.Helper()

	text := b.text()
	for _, w := range words {
		if strings.Contains(text, w) {
			b.t.Errorf("%s says %q", b.url.RequestURI(), w)
		}
	}

	return b
}

// text is what a person reads in the page's main part, with single spaces.
func (b *browser) text() string {
	root := b.doc
	if m := first(b.doc, func(n *node) bool { return n.Data == "main" }); m != nil {
		root = m
	}

	return textOf(root)
}

// part is what a person reads inside the first element with an ID.
func (b *browser) part(id string) string {
	b.t.Helper()

	n := first(b.doc, func(n *node) bool { return attr(n, "id") == id })
	if n == nil {
		b.t.Fatalf("%s has no #%s", b.url.Path, id)
	}

	return textOf(n)
}

// row is what a person reads in the first table row that names all of words.
func (b *browser) row(words ...string) string {
	b.t.Helper()

	if n := b.rowNode(words...); n != nil {
		return textOf(n)
	}

	b.t.Fatalf("%s has no row with %q; it says: %s", b.url.Path, words, b.text())

	return ""
}

func (b *browser) rowNode(words ...string) *node {
	return first(b.doc, func(n *node) bool {
		return n.Data == "tr" && !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(textOf(n), w) })
	})
}

// follow opens the first link whose words or aria-label hold text.
func (b *browser) follow(text string) *browser {
	b.t.Helper()

	n := first(b.doc, func(n *node) bool {
		return n.Data == "a" && (strings.Contains(textOf(n), text) || strings.Contains(attr(n, "aria-label"), text))
	})
	if n == nil {
		b.t.Fatalf("%s has no link %q", b.url.Path, text)
	}

	return b.open(attr(n, "href"))
}

// ---- forms ----

type form struct {
	b    *browser
	node *node
	set  url.Values // what the person filled in, by field
}

// form finds the form that posts to action (its path; a query is ignored).
// has narrows it to a form with that text or aria-label in it.
func (b *browser) form(action string, has ...string) *form {
	b.t.Helper()

	return b.formIn(b.doc, action, has...)
}

func (b *browser) formIn(root *node, action string, has ...string) *form {
	b.t.Helper()

	n := first(root, func(n *node) bool {
		if n.Data != "form" {
			return false
		}

		path, _, _ := strings.Cut(attr(n, "action"), "?")
		if path != action {
			return false
		}

		for _, w := range has {
			if first(n, func(c *node) bool {
				return strings.Contains(attr(c, "aria-label"), w) || strings.Contains(attr(c, "value"), w)
			}) == nil &&
				!strings.Contains(textOf(n), w) {
				return false
			}
		}

		return true
	})
	if n == nil {
		b.t.Fatalf("%s (%d) has no form that posts to %s %q; it says: %.400s", b.url, b.code, action, has, b.text())
	}

	return &form{b: b, node: n, set: url.Values{}}
}

// formOfRow is the form in the table row that names row, posting to a path
// that ends in suffix: "/delete", "/test".
func (b *browser) formOfRow(row, suffix string) *form {
	b.t.Helper()

	tr := b.rowNode(row)
	if tr == nil {
		b.t.Fatalf("%s has no row with %q; it says: %s", b.url.Path, row, b.text())
	}

	n := first(tr, func(n *node) bool {
		path, _, _ := strings.Cut(attr(n, "action"), "?")

		return n.Data == "form" && strings.HasSuffix(path, suffix)
	})
	if n == nil {
		b.t.Fatalf("the row %q has no form that posts to …%s", row, suffix)
	}

	return &form{b: b, node: n, set: url.Values{}}
}

// confirm presses the button of the question a removal asks first.
func (b *browser) confirm() *browser {
	b.t.Helper()

	for _, id := range []string{"ask", "confirm-remove"} {
		if q := first(b.doc, func(n *node) bool { return attr(n, "id") == id }); q != nil {
			n := first(q, func(n *node) bool { return n.Data == "form" })
			if n == nil {
				b.t.Fatalf("the question on %s has no form", b.url.Path)
			}

			return (&form{b: b, node: n, set: url.Values{}}).press("")
		}
	}

	b.t.Fatalf("%s asks nothing; it says: %.400s", b.url.Path, b.text())

	return b
}

// fields are the controls of the form, those outside it that name it with a
// form attribute included.
func (f *form) fields() []*node {
	var out []*node

	id := attr(f.node, "id")

	walk(f.b.doc, func(n *node) {
		if n.Data != "input" && n.Data != "select" && n.Data != "textarea" && n.Data != "button" {
			return
		}

		if owner := attr(n, "form"); owner != "" {
			if owner == id {
				out = append(out, n)
			}

			return
		}

		for p := n.Parent; p != nil; p = p.Parent {
			if p == f.node {
				out = append(out, n)

				return
			}
		}
	})

	return out
}

// fill types value into a field, picks it in a select or a radio group, or
// ticks the checkbox that has it. The field and the choice have to be there.
func (f *form) fill(name string, values ...string) *form {
	f.b.t.Helper()

	for _, v := range values {
		ok := false

		for _, n := range f.fields() {
			if attr(n, "name") != name || has(n, "disabled") {
				continue
			}

			switch typ := attr(n, "type"); {
			case n.Data == "select":
				ok = ok || slices.Contains(options(n), v)
			case typ == "radio" || typ == "checkbox":
				ok = ok || attr(n, "value") == v
			case typ != "hidden" && n.Data != "button":
				ok = true
			}
		}

		if !ok {
			f.b.t.Fatalf("the form %s has no field %q that takes %q", attr(f.node, "action"), name, v)
		}
	}

	f.set[name] = values

	return f
}

// offers reports whether the form has a choice to pick.
func (f *form) offers(name, value string) bool {
	return slices.ContainsFunc(f.fields(), func(n *node) bool {
		return attr(n, "name") == name && (attr(n, "value") == value || n.Data == "select" && slices.Contains(options(n), value))
	})
}

// ticked are the values of a checkbox field the page already has ticked.
func (f *form) ticked(name string) []string {
	var out []string

	for _, n := range f.fields() {
		if attr(n, "name") == name && attr(n, "type") == "checkbox" && has(n, "checked") {
			out = append(out, attr(n, "value"))
		}
	}

	return out
}

// values are what a browser would send for the form as it stands.
func (f *form) values() url.Values {
	out := url.Values{}

	for _, n := range f.fields() {
		name := attr(n, "name")
		if name == "" || has(n, "disabled") || n.Data == "button" {
			continue
		}

		set, filled := f.set[name]
		typ := attr(n, "type")

		switch {
		case typ == "radio" || typ == "checkbox":
			v := attr(n, "value")
			if filled && slices.Contains(set, v) || !filled && has(n, "checked") {
				out.Add(name, v)
			}
		case filled && typ != "hidden":
			out[name] = set
		case n.Data == "select":
			if o := options(n); len(o) > 0 {
				out.Add(name, o[0])
			}
		case n.Data == "textarea":
			out.Add(name, textOf(n))
		default:
			out.Add(name, attr(n, "value"))
		}
	}

	return out
}

// press sends the form with its button. The label is needed only where the
// form has several buttons; "" is the first one.
func (f *form) press(label string) *browser {
	f.b.t.Helper()

	b, form := f.b, f.values()

	var button *node

	for _, n := range f.fields() {
		if n.Data == "button" && attr(n, "type") != "button" && !has(n, "hidden") &&
			(strings.Contains(textOf(n), label) || strings.Contains(attr(n, "aria-label"), label)) {
			button = n

			break
		}
	}

	if button == nil {
		b.t.Fatalf("the form %s has no button %q", attr(f.node, "action"), label)
	}

	if name := attr(button, "name"); name != "" {
		form.Set(name, attr(button, "value"))
	}

	if m := attr(f.node, "method"); !strings.EqualFold(m, "post") {
		return b.open(attr(f.node, "action") + "?" + form.Encode())
	}

	req, err := http.NewRequest(http.MethodPost, b.abs(attr(f.node, "action")), strings.NewReader(form.Encode()))
	if err != nil {
		b.t.Fatal(err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", b.base)

	page, policy := b.url.Path, b.head.Get("Content-Security-Policy")

	// A real browser stays where it is, and says nothing, when a form is led to
	// a site that the page's policy does not name.
	if b.send(req); b.url.Scheme+"://"+b.url.Host != b.base && !formMayLeadTo(policy, b.url) {
		b.t.Errorf("the form %s on %s leads to %s, and the page's policy stops it: %s", attr(f.node, "action"), page, b.url.Host, policy)
	}

	return b
}

// formMayLeadTo reads form-action as a browser does, for the forms of it that
// our pages use: a whole host, or any name under one.
func formMayLeadTo(policy string, to *url.URL) bool {
	for _, d := range strings.Split(policy, ";") {
		words := strings.Fields(d)
		if len(words) == 0 || words[0] != "form-action" {
			continue
		}

		return slices.ContainsFunc(words[1:], func(w string) bool {
			under, wild := strings.CutPrefix(w, to.Scheme+"://*")

			return w == to.Scheme+"://"+to.Host || wild && strings.HasSuffix(to.Host, under)
		})
	}

	return true
}

// forge posts values to a path the page offers no form for, with the token of
// the person's own session: what someone who edits the page can send.
func (b *browser) forge(path string, values url.Values) *browser {
	b.t.Helper()

	b.open("/app/settings")

	form := url.Values{"csrf": {b.form("/signout").values().Get("csrf")}}
	for k, v := range values {
		form[k] = v
	}

	req, err := http.NewRequest(http.MethodPost, b.abs(path), strings.NewReader(form.Encode()))
	if err != nil {
		b.t.Fatal(err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", b.base)

	return b.send(req)
}

// ---- the page as a tree ----

type node = html.Node

func walk(n *node, f func(*node)) {
	if n.Type == html.ElementNode {
		f(n)
	}

	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walk(c, f)
	}
}

func first(n *node, ok func(*node) bool) *node {
	if n.Type == html.ElementNode && ok(n) {
		return n
	}

	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := first(c, ok); found != nil {
			return found
		}
	}

	return nil
}

func has(n *node, key string) bool {
	return slices.ContainsFunc(n.Attr, func(a html.Attribute) bool { return a.Key == key })
}

func attr(n *node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}

	return ""
}

// options are the values of a select, the selected one first.
func options(n *node) []string {
	var out []string

	walk(n, func(o *node) {
		if o.Data != "option" {
			return
		}

		v := attr(o, "value")
		if !has(o, "value") {
			v = textOf(o)
		}

		if has(o, "selected") {
			out = append([]string{v}, out...)
		} else {
			out = append(out, v)
		}
	})

	return out
}

func textOf(n *node) string {
	var sb strings.Builder

	var read func(*node)

	read = func(n *node) {
		if n.Type == html.TextNode {
			sb.WriteString(n.Data)

			return
		}

		if n.Type == html.ElementNode {
			switch n.Data {
			case "script", "style", "svg", "head":
				return
			}
		}

		for c := n.FirstChild; c != nil; c = c.NextSibling {
			read(c)
		}

		// Words of two blocks or cells are not one word.
		switch n.Data {
		case "p", "div", "td", "th", "tr", "li", "dt", "dd", "h1", "h2", "h3", "label", "option", "section", "button", "a", "small", "span":
			sb.WriteByte(' ')
		}
	}

	read(n)

	// The site ties words with no-break spaces; a person reads a space.
	return strings.Join(strings.Fields(strings.ReplaceAll(sb.String(), "\u00a0", " ")), " ")
}
