package web

import (
	"cmp"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/engine"
)

// What the visitor chat (package ask) takes from the pages. It shows their own
// words and has none of its own about how the site works or what an error code
// means.

// ChatFact is one thing the chat may say, and the page it stands on. A page of
// the handbook has Parts too: the passages of it that can be shown, each true
// and clear on its own.
type ChatFact struct {
	Title, Text, Href string
	Parts             []string
}

var sentenceEnd = regexp.MustCompile(`[.!?][”"’)]*\s+`)

// passages cuts a text into runs of at most three whole sentences, each under
// its label. A sentence that only leads into something else is left out, and
// so is one that leave says points at what is not shown.
func passages(label, text string, leave *regexp.Regexp) []string {
	var all []string

	from := 0
	take := func(to int) {
		s := strings.TrimSpace(text[from:to])
		from = to

		if s != "" && !strings.HasSuffix(s, ":") && (leave == nil || !leave.MatchString(s)) {
			all = append(all, s)
		}
	}

	for _, at := range sentenceEnd.FindAllStringIndex(text, -1) {
		// A small letter next: the point ended an abbreviation. A question
		// stays with what answers it.
		if r, _ := utf8.DecodeRuneInString(text[at[1]:]); !unicode.IsLower(r) && text[at[0]] != '?' {
			take(at[1])
		}
	}

	take(len(text))

	var out []string

	for i := 0; i < len(all); i += 3 {
		out = append(out, label+strings.Join(all[i:min(i+3, len(all))], " "))
	}

	return out
}

// atTheCode is a sentence about code that only the page shows.
var atTheCode = regexp.MustCompile(`\b(?:below|like this|address here|values are made up)\b|^(?:This (?:asks|gives)|The answer is JSON)\b`)

// ChatHandbook is how to use the site: the questions the pages answer and the
// guides, as this instance shows them. What is not live here is in neither.
func (w *Web) ChatHandbook() []ChatFact {
	var out []ChatFact

	add := func(title, href string, parts []string) {
		if len(parts) > 0 {
			out = append(out, ChatFact{title, strings.Join(parts, " "), href, parts})
		}
	}
	say := func(title, href, text string) { add(title, href, passages("", text, nil)) }
	// An answer that starts with yes or no says nothing without its question.
	answer := func(q QA, href string) {
		parts := passages("", q.A, nil)
		if len(parts) > 0 && (strings.HasPrefix(q.A, "Yes") || strings.HasPrefix(q.A, "No.") || strings.HasPrefix(q.A, "Do,")) {
			parts[0] = q.Q + " " + parts[0]
		}

		add(q.Q, href, parts)
	}

	p := w.page("", "", "/")
	say("What OpenSI Health is", "/about", "Independent, live status of Super Intelligence (AI) services and of the biggest other services. "+w.whatWeDo(p.S)+" OpenSI stands for Open Super Intelligence. It is not affiliated with any provider.")

	plans := w.withChat(plansNow(p.S, w.Plans))
	// The price is on the card of a plan and in no sentence of the page. A plan
	// that can't be bought shows none.
	for _, pl := range plans {
		if pl.Name == account.Name(account.Pro) && pl.Price != "" {
			price := "Pro is " + pl.Price + " a month"
			if pl.YearPrice != "" {
				price += " or " + pl.YearPrice + " a year"
			}

			say("What Pro costs", "/pricing", price+", in US dollars before tax.")
		}
	}

	for _, q := range pricingQuestions(p, plans) {
		answer(q, "/pricing")
	}

	for page, qs := range commonQuestions(p.S, w.Config.Get().Cost, todayLine(p.S, w.Config.Get().Cost)) {
		for _, q := range qs {
			answer(q, "/"+page)
		}
	}

	for _, k := range []howtoKind{guideKind, useCaseKind} {
		for _, h := range k.usable(w, p) {
			page := cmp.Or(h.Short, h.Name)
			parts := passages(page+": ", h.Problem, nil)

			for _, s := range h.Steps {
				label := page + ", " + s.Title + ": "
				if strings.HasSuffix(s.Title, "?") {
					label = page + ", " + s.Title + " "
				}

				for _, t := range s.Text {
					parts = append(parts, passages(label, t, atTheCode)...)
				}
			}

			add(h.Name, k.Path+"/"+h.Slug, parts)
		}
	}

	say("What an error message means: is it down, a limit or me", downOrMePath, "The Error help page takes an error message from Claude or OpenAI and says what it likely means.")

	if p.MyServices {
		say("Watch your own website or API", "/watch", "On the page Watch you enter an address and get one check at once, with no account. With a free account we check it again on a schedule and send an alert when it stops answering.")
	}

	if p.MakerName != "" {
		say("Who makes OpenSI Health", "/about", "OpenSI Health is made by "+p.MakerName+". The code is on GitHub.")
	}

	if p.Issues {
		say("Report a wrong status, a missing service or a bug, or talk to a person at OpenSI", "/contact", "To report a wrong status, a missing service or a bug, use the form at Talk to us, or Report an issue.")
	}

	if p.Track {
		say("Add your app or website to the public list", "/add", "To add your app or website to the public list, enter its address on the page Add your app.")
	}

	return out
}

// chatCode is a status code in a question.
var chatCode = regexp.MustCompile(`(?:^|[^\d.:$-])([45]\d{2})(?:[^\d.]|\.?$)`)

// ChatErrors is what the codes and error names in a question mean, for the
// service it is about (nil: none is named).
func (w *Web) ChatErrors(v *engine.Service, question string) []ChatFact {
	var (
		out   []ChatFact
		codes = httpCodes
		who   = "In the HTTP standard"
		href  = ""
		low   = strings.ToLower(question)
		asked = map[string]bool{}
	)

	for _, m := range chatCode.FindAllStringSubmatch(question, 4) {
		asked[m[1]] = true
	}

	if v != nil && errorsOf(v) {
		href = "/errors/" + v.Def.Slug

		if own, ok := ownErrors[v.Def.Slug]; ok {
			codes, who = own.Codes, "In the documentation of "+theName(v.Def.CallsName())+", read "+own.Read
			if own.Rest {
				codes = append(append([]ErrorCode{}, codes...), errorCodes(v)...)
			}
		} else {
			codes = errorCodes(v)
		}
	}

	for _, c := range codes {
		// A name of one plain word ("Conflict") says nothing by itself.
		named := (strings.ContainsAny(c.Name, "_ ")) && strings.Contains(low, strings.ToLower(c.Name))
		if !asked[c.Code] && !named || c.Means == "" && c.Do == "" {
			continue
		}

		if out = append(out, ChatFact{Title: "Error " + c.Code + " " + c.Name, Text: strings.TrimSpace(who + ": " + c.Means + " " + c.Do), Href: href}); len(out) == 6 {
			break
		}
	}

	return out
}

// ChatRules are the numbers of the chat that a page states.
type ChatRules struct {
	Cookie     string
	CookieDays int
	Hours      int // how long the browser keeps a conversation
	// Free and Pro are the questions an account has on a day, and Offered
	// whether there is a chat to ask them now.
	Free, Pro int
	Offered   func() bool
}

// withChat adds to the plans how many questions each has a day, while there is
// a chat.
func (w *Web) withChat(plans []Plan) []Plan {
	r := w.ChatRules
	if r == nil || r.Offered == nil || !r.Offered() {
		return plans
	}

	for i, n := range map[string]int{account.Name(account.Free): r.Free, account.Name(account.Pro): r.Pro} {
		for k := range plans {
			if plans[k].Name == i && len(plans[k].Features) > 0 {
				plans[k].Features = append(plans[k].Features[:len(plans[k].Features):len(plans[k].Features)], "Ask our AI "+Count(n, "question", "questions")+" a day")
			}
		}
	}

	return plans
}

// askPages are the pages with the box of the chat.
var askPages = map[string]bool{"home": true, "down_or_me": true}

// ChatOpen reports whether pages show the chat now.
func (w *Web) ChatOpen() bool { return w.Chat != nil && w.Chat() }
