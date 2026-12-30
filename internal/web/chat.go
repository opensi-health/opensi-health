package web

import (
	"regexp"
	"strings"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/engine"
)

// What the visitor chat (package ask) takes from the pages. It answers from
// their own words and has none of its own about how the site works or what an
// error code means.

// ChatFact is one thing the chat may say, and the page it stands on.
type ChatFact struct{ Title, Text, Href string }

// ChatHandbook is how to use the site: the questions the pages answer and the
// guides, as this instance shows them. What is not live here is in neither.
func (w *Web) ChatHandbook() []ChatFact {
	p := w.page("", "", "/")
	out := []ChatFact{{"What OpenSI Health is", "Independent, live status of Super Intelligence (AI) services and of the biggest other services. " + w.whatWeDo(p.S) + " OpenSI stands for Open Super Intelligence. It is not affiliated with any provider.", "/about"}}

	plans := w.withChat(plansNow(p.S, w.Plans))
	for _, q := range pricingQuestions(p, plans) {
		out = append(out, ChatFact{q.Q, q.A, "/pricing"})
	}

	for page, qs := range commonQuestions(p.S, w.Config.Get().Cost, todayLine(p.S, w.Config.Get().Cost)) {
		for _, q := range qs {
			out = append(out, ChatFact{q.Q, q.A, "/" + page})
		}
	}

	for _, k := range []howtoKind{guideKind, useCaseKind} {
		for _, h := range k.usable(w, p) {
			var b strings.Builder

			b.WriteString(h.Problem)

			for _, s := range h.Steps {
				b.WriteString(" " + s.Title + ": " + strings.Join(s.Text, " "))
			}

			out = append(out, ChatFact{h.Name, b.String(), k.Path + "/" + h.Slug})
		}
	}

	out = append(out, ChatFact{"What an error message means: is it down, a limit or me", "The Error help page takes an error message from Claude or OpenAI and says what it likely means.", downOrMePath})

	if p.MyServices {
		out = append(out, ChatFact{"Watch your own website or API", "On the page Watch you enter an address and get one check at once, with no account. With a free account we check it again on a schedule and send an alert when it stops answering.", "/watch"})
	}

	if p.MakerName != "" {
		out = append(out, ChatFact{"Who makes OpenSI Health", "OpenSI Health is made by " + p.MakerName + ". The code is on GitHub.", "/about"})
	}

	if p.Issues {
		out = append(out, ChatFact{"Report a wrong status, a missing service or a bug, or talk to a person at OpenSI", "Use the form at Talk to us, or Report an issue.", "/contact"})
	}

	if p.Track {
		out = append(out, ChatFact{"Add your app or website to the public list", "Enter its address on the page Add your app.", "/add"})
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

		if out = append(out, ChatFact{"Error " + c.Code + " " + c.Name, strings.TrimSpace(who + ": " + c.Means + " " + c.Do), href}); len(out) == 6 {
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
