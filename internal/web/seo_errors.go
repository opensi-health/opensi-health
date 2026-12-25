package web

import (
	"slices"
	"strings"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The errors family: /errors/{slug}. "{name} error" is the third largest
// question people ask a search engine about a provider, after "{name}
// status" and "{name} down" (Google Trends, 12 months, read 2026-10-08:
// status 37, down 23, error 16). A person with an error in hand has two
// questions: what does this code mean, and is it me or them. The page
// answers the first from the provider's own documentation where we quote it
// (ownErrors), else in our own words, from the HTTP standard, and the second from the live
// reading. It states nothing else about a provider.

// ErrorCode is one row of the table of codes.
type ErrorCode struct {
	Code, Name, Means, Do string
	// Theirs is true when the HTTP status says the fault is on the provider's
	// side. Only the standard codes set it.
	Theirs bool
}

// NameParts is the name in the pieces it may wrap between: a provider's
// snake_case name is one word to a browser, and wider than a small phone.
func (c ErrorCode) NameParts() []string { return strings.SplitAfter(c.Name, "_") }

// httpCodes is what each status code means in the HTTP standard (RFC 9110;
// 429 is RFC 6585), in the order a caller meets them.
var httpCodes = []ErrorCode{
	{"400", "Bad request", "The request is not one the service can read: a field is missing, has the wrong type, or is too large.", "Read the message in the body of the answer. Sending the same request again gives the same error.", false},
	{"401", "Unauthorized", "The key or the sign-in is missing, wrong or no longer valid.", "Check the key and how it is sent. Create a new one if it was revoked.", false},
	{"403", "Forbidden", "The key is valid but may not do this: the plan, the region or the permission does not allow it.", "Check what the key and the account may use.", false},
	{"404", "Not found", "The address, or the model named in the request, does not exist for this account.", "Check the address and the exact name of the model.", false},
	{"429", "Too many requests", "A limit was reached: requests or tokens in a minute or, with some APIs, the credit of the account.", "Wait as long as the Retry-After header says, then try again with a growing pause. If it does not pass, look at the limits of the account.", false},
	{"500", "Internal server error", "The service failed while it handled the request.", "Try again after a short pause. If it goes on, it is an incident on their side.", true},
	{"502", "Bad gateway", "A server in front of the service got no valid answer from the one behind it.", "Try again after a short pause.", true},
	{"503", "Service unavailable", "The service cannot take the request now: it is overloaded or under maintenance.", "Try again with a growing pause, and look at the status on this page.", true},
	{"504", "Gateway timeout", "A server in front of the service waited too long for the one behind it.", "Try again. A long request may need streaming or a smaller size.", true},
}

// platformCodes replaces, for a platform, the rows whose words are about a
// model API.
var platformCodes = map[string]ErrorCode{
	"404": {"404", "Not found", "The address, or the resource named in the request, does not exist or this account cannot see it.", "Check the address, the name of the resource, the region and what the account may see.", false},
	"429": {"429", "Too many requests", "A limit was reached: requests in a stretch of time, or a quota of the account or region.", "Wait as long as the Retry-After header says, then try again with a growing pause. If it does not pass, look at the quotas and limits of the account.", false},
	"504": {"504", "Gateway timeout", httpCodes[8].Means, "Try again. A long request may need to be split or made smaller.", true},
}

func errorCodes(v *engine.Service) []ErrorCode {
	out := append([]ErrorCode{}, httpCodes...)

	if platform(v) {
		for i, c := range out {
			if p, ok := platformCodes[c.Code]; ok {
				out[i] = p
			}
		}
	}

	return out
}

// errorsOf reports whether a service has an errors page: one with a status
// source. Of a service that is "coming soon" we cannot say whether it fails.
func errorsOf(v *engine.Service) bool {
	return present(v) && !noSource(v)
}

func (w *Web) errorPaths(s *engine.Snapshot) []string {
	var out []string

	for _, v := range s.Services {
		if errorsOf(v) {
			out = append(out, "/errors/"+v.Def.Slug)
		}
	}

	return out
}

func (w *Web) errorsPage(ctx *gofr.Context) (any, error) {
	slug := ctx.PathParam("slug")

	v, main := w.subject(slug)
	if v == nil || !errorsOf(v) {
		return w.fail(ctx, w.unknown(slug))
	}

	if main != slug {
		return w.moved(ctx, "/errors/"+main)
	}

	return w.public(ctx, "errors|"+slug, func() (string, *Page, error) {
		path := "/errors/" + main
		p := w.page("", "", path)

		v := p.S.Service(main)
		p.NoIndex = !errorPagesKept[main]
		// An error code is an API's: where the official page leaves the API
		// out, the answer beside the codes is not read from it.
		name, short := v.Def.CallsName(), v.Def.ShortName()
		if v.Def.Excludes() != nil && v.Def.Excludes().Called {
			short = name
		}

		asked := theName(name)
		live := v
		view, unseen := askedView(v, v.Def.Slug)
		v = view

		p.Title = titled(name+" errors: what each code means", name+" errors explained", name+" errors")
		p.Desc = name + " errors explained: 429, 500, 503 and more, with what we read about " + asked + " now, as a live Super Intelligence (AI) status."
		if unseen != nil {
			p.Desc = name + " errors explained: 429, 500, 503 and more. We can’t see " + asked + "’s live Super Intelligence (AI) status yet."
		}

		p.OG = w.BaseURL + "/og/" + v.Def.Slug + ".png"
		p.Nav, p.Live, p.LiveURL = "status", true, path
		p.Service = v.Def.Slug
		p.crumbs(Crumb{v.Def.Category.Plural(), "/tools/" + string(v.Def.Category)}, Crumb{name, "/status/" + live.Def.Slug}, Crumb{"Errors", ""})

		answer := Answer(v, p.S.MonitoringDegraded)
		detail := answerDetail(v, p.Now, p.S.MonitoringDegraded)
		if unseen != nil {
			answer, detail = unseenAnswer(unseen), unseenDetail(live.Def, unseen)
		}
		codes := errorCodes(v)
		own, named := ownErrors[v.Def.Slug]
		if named {
			codes = own.Codes

			if own.Title != "" {
				p.Title = titled(name+" "+own.Title, name+" errors explained", name+" errors")
			}

			what := " error names"
			if own.Messages {
				what = " error messages"
			}

			p.Desc = name + what + " and what they mean, from its own documentation, with what we read about it now, as a live Super Intelligence (AI) status."
			if unseen != nil {
				p.Desc = name + what + " and what they mean, from its own documentation. We can’t see " + asked + "’s live Super Intelligence (AI) status yet."
			}
		}

		faq := []QA{{"Is it " + asked + " or my request?", whose(codes, named, name, asked) + " " + nowSays(answer) + ". " + detail}}

		for _, q := range []struct {
			ask   string
			codes []string
		}{
			{"What does " + name + " error 429 mean?", []string{"429"}},
			{"What does " + name + " error 500 or 503 mean?", []string{"500", "503"}},
			{"Why do I get " + name + " error 401?", []string{"401"}},
			{"What does " + name + " error 529 mean?", []string{"529"}},
		} {
			// A provider's page may list only one of the two.
			ask, has := q.ask, codesHeld(codes, q.codes)
			if len(has) == 1 && len(q.codes) > 1 {
				ask = "What does " + name + " error " + has[0] + " mean?"
			}

			if a := codeAnswer(codes, named, own.Messages, name, q.codes); a != "" {
				faq = append(faq, QA{ask, a})
			}
		}

		p.JSONLD = append(p.JSONLD, JSONLD(faqLD(faq)))

		shown := *live
		if unseen != nil {
			shown.Status = status.NoData
		} else {
			shown.Status = v.Status
		}

		// Where the provider's page covers one code only, the others keep their
		// standard meaning, under it.
		var rest []ErrorCode

		if own.Rest {
			rest = slices.DeleteFunc(errorCodes(v), func(c ErrorCode) bool {
				return slices.ContainsFunc(codes, func(o ErrorCode) bool { return o.Code == c.Code })
			})
		}

		p.D = map[string]any{
			"Slug": v.Def.Slug, "Rest": rest,
			"V": &shown, "Own": named, "From": own, "Name": name, "Short": short, "Answer": answer, "Detail": detail, "Codes": codes, "DoUnder": doUnder(codes), "FAQ": faq,
			// Not where the sentence above it has given the share that answered.
			"Share": v.HasUptime && !strings.Contains(detail, "in the last 24 hours"),
			"Links": w.familyLinks(p.S, v, p.Now), "App": v.Def.Category.App() && !platform(v), "Platform": platform(v), "Unseen": unseen != nil,
		}

		return "errors", p, nil
	})
}

// doUnder reports whether the suggestions go under the meanings: with one for
// fewer than half of the rows, a column of their own is mostly empty.
func doUnder(codes []ErrorCode) bool {
	n := 0

	for _, c := range codes {
		if c.Do != "" {
			n++
		}
	}

	return 2*n < len(codes)
}

// whose answers "is it them or me". The standard codes say which side each
// points at. A provider's own errors do not follow that rule row by row, so
// its page sends the reader to the table.
func whose(codes []ErrorCode, named bool, name, asked string) string {
	if named {
		return "The table above gives the errors we quote from " + asked + "’s own page; that page may list others."
	}

	var theirs, yours []string

	for _, c := range codes {
		switch {
		case c.Theirs:
			theirs = append(theirs, c.Code)
		case c.Code != "429":
			yours = append(yours, c.Code)
		}
	}

	return "A code from " + list(yours) + " is about the request or the key, and the same request fails again until that changes. " +
		"A 429 means a limit was reached: a rate limit passes after waiting. " +
		"A code from " + list(theirs) + " is a fault on the side of " + asked + ", so trying again later can help."
}

// codeAnswer is what the table says of the codes asked about, "" when it has
// none of them. A provider's own words are given as its own.
func codeAnswer(codes []ErrorCode, named, messages bool, name string, asked []string) string {
	var out []string

	for _, want := range asked {
		var rows []ErrorCode

		for _, c := range codes {
			if c.Code == want {
				rows = append(rows, c)
			}
		}

		// Several errors under one status: their names, and the table has
		// the rest.
		if len(rows) > 1 {
			var names []string
			for _, c := range rows {
				names = append(names, "“"+c.Name+"”")
			}

			out = append(out, "Under "+want+", "+theName(name)+"’s page lists "+strings.Join(names, ", ")+". The table above gives what each one means.")

			continue
		}

		for _, c := range rows {
			// Two codes asked together: say which meaning is which.
			if !named && len(asked) > 1 {
				out = append(out, c.Code+":")
			}

			if named {
				said := capital(theName(name)) + " calls " + c.Code + " " + c.Name
				if messages {
					said = "Of the message “" + c.Name + "”, " + theName(name) + "’s own page says"
				}

				if c.Means != "" {
					said += ": " + quoted(c.Means)
				} else {
					said += "."
				}

				out = append(out, said)
			} else {
				out = append(out, c.Means)
			}

			if c.Do != "" && c.Code != "500" {
				if named {
					out = append(out, "It suggests: "+quoted(c.Do))
				} else {
					out = append(out, c.Do)
				}
			}
		}
	}

	return strings.Join(out, " ")
}

// quoted is a provider's sentence in quotation marks, ended when its page
// leaves the full stop out.
func quoted(s string) string {
	if strings.HasSuffix(s, ".") || strings.HasSuffix(s, "!") || strings.HasSuffix(s, "?") {
		return "“" + s + "”"
	}

	return "“" + s + "”."
}

// codesHeld is which of the codes asked about the table has.
func codesHeld(codes []ErrorCode, asked []string) []string {
	var out []string

	for _, want := range asked {
		if slices.ContainsFunc(codes, func(c ErrorCode) bool { return c.Code == want }) {
			out = append(out, want)
		}
	}

	return out
}

// list joins codes as a sentence does: "400, 401 or 403".
func list(s []string) string {
	if len(s) < 2 {
		return strings.Join(s, "")
	}

	return strings.Join(s[:len(s)-1], ", ") + " or " + s[len(s)-1]
}
