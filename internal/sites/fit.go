package sites

import (
	"bytes"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
)

// Whether a website is a Super Intelligence product is judged by rule: the
// catalog's domains, then the lists of domains that fit, then the terms
// below in what the page says of itself. No model is asked.

// How a site was found to fit.
const (
	FitList   = "list"
	FitTerms  = "terms"
	FitReview = "review"
)

// head is what a home page says of itself.
type head struct {
	Title string
	Rest  []string // description, og:title, og:description, first h1
	// Names and Password are more of what was read, which takenFor uses.
	Names    []string
	Password bool
}

// Terms that count only in capitals: "ai" and "rag" are words of other
// languages, and of this one.
var capitals = regexp.MustCompile(`(?:^|[^\p{L}\p{N}])(AI|LLMs?|GPT|RAG)(?:$|[^\p{L}\p{N}])`)

// terms count in any case, as whole words.
var terms = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(` + strings.Join([]string{
	`artificial intelligence`, `super intelligence`, `general intelligence`, `machine learning`, `deep learning`,
	`(?:large )?language models?`, `foundation models?`, `generative`, `agentic`, `multi-agent`, `chatbots?`,
	`text[- ]to[- ]speech`, `text[- ]to[- ]image`, `text[- ]to[- ]video`, `speech[- ]to[- ]text`,
	`vector (?:database|search)s?`, `embeddings`,
	`inteligencia artificial`, `intelligence artificielle`, `künstliche intelligenz`, `inteligência artificial`,
}, "|") + `)(?:$|[^\p{L}\p{N}])`)

// scripts are terms of writing that puts no space between words.
var scripts = []string{"कृत्रिम बुद्धिमत्ता", "人工智能", "人工知能", "인공지능"}

// found returns the terms in a text, each once, in the order they are met.
func found(text string) []string {
	var out []string

	add := func(t string) {
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}

	// A match takes the sign after it with it, so the next term may start
	// where this one ended: look again from there.
	each := func(re *regexp.Regexp, form func(string) string) {
		for rest := text; ; {
			at := re.FindStringSubmatchIndex(rest)
			if at == nil {
				return
			}

			add(form(rest[at[2]:at[3]]))
			rest = rest[at[3]:]
		}
	}

	each(capitals, func(s string) string { return s })
	each(terms, strings.ToLower)

	for _, s := range scripts {
		if strings.Contains(text, s) {
			add(s)
		}
	}

	return out
}

// judge applies the rule to a page's head: one term in the title, or two in
// the rest. A text the page gives twice (many repeat the description for
// sharing) counts once. The terms that decided are returned, never the text.
func judge(h head) (bool, []string) {
	if t := found(h.Title); len(t) > 0 {
		return true, t
	}

	var (
		read []string
		all  []string
		n    int
	)

	for _, text := range h.Rest {
		text = squeeze(text)
		if text == "" || slices.Contains(read, text) {
			continue
		}

		read = append(read, text)

		for _, t := range found(text) {
			n++

			if !slices.Contains(all, t) {
				all = append(all, t)
			}
		}
	}

	return n >= 2, all
}

func squeeze(s string) string { return strings.Join(strings.FieldsFunc(s, unicode.IsSpace), " ") }

// maxText bounds one text of a head: a page may put a book in its title.
const maxText = 2000

// readHead takes a page's head out of its HTML. kind is the answer's media
// type, which may name the encoding.
func readHead(body []byte, kind string) head {
	var h head

	r, err := charset.NewReader(bytes.NewReader(body), kind)
	if err != nil {
		r = bytes.NewReader(body)
	}

	var (
		z            = html.NewTokenizer(io.LimitReader(r, 1<<20))
		into         atom.Atom
		text         strings.Builder
		title, first bool
	)

	for {
		switch tt := z.Next(); tt {
		case html.ErrorToken:
			return h
		case html.StartTagToken, html.SelfClosingTagToken:
			t := z.Token()

			switch {
			case t.DataAtom == atom.Meta:
				if s := metaText(t); s != "" {
					h.Rest = append(h.Rest, cut(s))
				}

				if s := metaName(t); s != "" {
					h.Names = append(h.Names, cut(s))
				}
			case t.DataAtom == atom.Input:
				h.Password = h.Password || asksPassword(t)
			case tt == html.StartTagToken && (t.DataAtom == atom.Title && !title || t.DataAtom == atom.H1 && !first):
				into = t.DataAtom
				text.Reset()
			}
		case html.TextToken:
			if into != 0 && text.Len() < maxText {
				text.Write(z.Text())
				text.WriteByte(' ')
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			if into == 0 || atom.Lookup(name) != into {
				continue
			}

			s := cut(html.UnescapeString(squeeze(text.String())))
			if into == atom.Title {
				h.Title, title = s, true
			} else {
				h.Rest, first = append(h.Rest, s), true
			}

			if s != "" {
				h.Names = append(h.Names, s)
			}

			into = 0
		}
	}
}

// metaText is the content of a meta tag the rule reads, or "".
func metaText(t html.Token) string {
	var name, content string

	for _, a := range t.Attr {
		switch strings.ToLower(a.Key) {
		case "name", "property":
			name = strings.ToLower(strings.TrimSpace(a.Val))
		case "content":
			content = a.Val
		}
	}

	switch name {
	case "description", "og:title", "og:description":
		return content
	}

	return ""
}

// metaName is what a meta tag says the site is called, or "".
func metaName(t html.Token) string {
	var name, content string

	for _, a := range t.Attr {
		switch strings.ToLower(a.Key) {
		case "name", "property":
			name = strings.ToLower(strings.TrimSpace(a.Val))
		case "content":
			content = a.Val
		}
	}

	switch name {
	case "og:title", "og:site_name", "application-name", "twitter:title":
		return content
	}

	return ""
}

func asksPassword(t html.Token) bool {
	return slices.ContainsFunc(t.Attr, func(a html.Attribute) bool {
		return strings.EqualFold(a.Key, "type") && strings.EqualFold(strings.TrimSpace(a.Val), "password")
	})
}

// enoughTexts is a number of texts that judgeWhole uses.
const enoughTexts = 3

// enoughOwn is another number of texts that judgeWhole uses.
const enoughOwn = 2

// judgeWhole applies the rule to the text of a home page, where somebody told
// us that the site fits. unsure says that a person has to say whether it does.
func judgeWhole(body []byte, kind string) (ok, unsure bool, terms []string) {
	r, err := charset.NewReader(bytes.NewReader(body), kind)
	if err != nil {
		r = bytes.NewReader(body)
	}

	var (
		z     = html.NewTokenizer(io.LimitReader(r, 1<<20))
		skip  atom.Atom
		read  = map[string]bool{}
		all   []string
		own   int
		other = map[atom.Atom]int{}
		deep  int
	)

	for {
		switch z.Next() {
		case html.ErrorToken:
			enough := len(read) >= enoughTexts

			return enough && own >= enoughOwn, enough && own < enoughOwn, all
		case html.StartTagToken:
			name, _ := z.TagName()

			switch a := atom.Lookup(name); a {
			case atom.A, atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6, atom.Article, atom.Nav, atom.Aside:
				other[a]++
				deep++
			case atom.Script, atom.Style, atom.Noscript, atom.Template, atom.Iframe:
				if skip == 0 {
					skip = a
				}
			}
		case html.EndTagToken:
			name, _ := z.TagName()

			a := atom.Lookup(name)
			if a == skip {
				skip = 0
			}

			if other[a] > 0 {
				other[a]--
				deep--
			}
		case html.TextToken:
			if skip != 0 {
				continue
			}

			text := cut(squeeze(string(z.Text())))

			got := found(text)
			if len(got) == 0 || read[text] {
				continue
			}

			read[text] = true

			if deep == 0 {
				own++
			}

			for _, t := range got {
				if !slices.Contains(all, t) {
					all = append(all, t)
				}
			}
		}
	}
}

func cut(s string) string {
	if r := []rune(s); len(r) > maxText {
		return string(r[:maxText])
	}

	return s
}
