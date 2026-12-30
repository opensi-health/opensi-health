package ask

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/mcp"
	"github.com/opensi-health/opensi-health/internal/status"
)

// What goes in is cleaned here, and what comes out is held against the facts.

// secrets are what looks like a key: the marks big providers put on theirs,
// a value that is named as one, and a long run of letters and digits mixed.
var secrets = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`),
	regexp.MustCompile(`\b(?:sk|pk|rk|whsec|zop|osk|opensi|xox[abeprs]|glpat|hf|r8|pplx|gsk|xai|nvapi|dop_v1|shpat|npm|pypi|key|token|secret)[-_][\w-]{10,}`),
	regexp.MustCompile(`\bAIza[\w-]{20,}|\b(?:AKIA|ASIA)[A-Z0-9]{12,}|\bgh[pousr]_\w{16,}|\bgithub_pat_\w{16,}|\bya29\.[\w.-]{16,}`),
	regexp.MustCompile(`\beyJ[\w-]{8,}\.[\w-]{8,}(?:\.[\w-]*)?`),
	regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[\w.~+/-]{12,}=*`),
	regexp.MustCompile(`https?://[^\s/@:]+:[^\s/@]+@`),
	regexp.MustCompile(`https?://hooks\.slack\.com/\S+|https?://(?:\w+\.)?discord(?:app)?\.com/api/webhooks/\S+`),
}

var (
	namedSecret = regexp.MustCompile(`(?i)\b((?:api[ _-]?key|x-api-key|secret|token|password|passwd|pwd|authorization)["']?\s*(?:[:=]|\bis\b)\s*["']?)([^\s"',;]{6,})`)
	longRun     = regexp.MustCompile(`[A-Za-z0-9_\-+/]{28,}={0,2}`)
	anEmail     = regexp.MustCompile(`[\w.+-]+@[\w-]+(?:\.[\w-]+)+`)
	cardLike    = regexp.MustCompile(`\b(?:\d[ -]?){13,19}\b`)
)

const (
	keyGone   = "[key removed]"
	emailGone = "[email removed]"
	digitGone = "[number removed]"
)

// wash takes out of a question what nobody else should get.
func wash(q string) string {
	q = strings.Map(func(r rune) rune {
		switch {
		case r == '\n', r == '\t':
			return r
		case r == utf8.RuneError, unicode.IsControl(r), unicode.Is(unicode.Cf, r), unicode.Is(unicode.Co, r):
			return -1
		}

		return r
	}, strings.ToValidUTF8(q, ""))

	for _, re := range secrets {
		q = re.ReplaceAllString(q, keyGone)
	}

	q = namedSecret.ReplaceAllStringFunc(q, func(m string) string {
		p := namedSecret.FindStringSubmatch(m)
		// "invalid api key: required" holds no key.
		if !strings.ContainsAny(p[2], "0123456789") || strings.HasPrefix(p[2], "[key") {
			return m
		}

		return p[1] + keyGone
	})

	q = longRun.ReplaceAllStringFunc(q, func(m string) string {
		if mixed(m) {
			return keyGone
		}

		return m
	})

	q = anEmail.ReplaceAllString(q, emailGone)
	q = cardLike.ReplaceAllString(q, digitGone)

	return strings.TrimSpace(q)
}

// mixed: letters and digits through each other, as a key has them and a path or
// a name has not.
func mixed(s string) bool {
	turns, digits := 0, 0
	was := false

	for i, r := range s {
		is := unicode.IsDigit(r)
		if is {
			digits++
		}

		if i > 0 && is != was {
			turns++
		}

		was = is
	}

	return digits >= 4 && turns >= 5
}

// ---- the answer ----

// Answer is what the visitor gets.
type Answer struct {
	Text  string
	Links []Link
	// Now is the reading of each service the answer is about, from our data
	// and never from the model.
	Now []Reading
}

// Link leads to a page of ours. The model names a fact by its number; the
// address is never its own.
type Link struct {
	Href string `json:"href"`
	Text string `json:"text"`
}

// Reading is a status as the pages show it.
type Reading struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Slug  string `json:"slug"` // of the status, for its colour
	Href  string `json:"href"`
	Read  string `json:"read"`
}

const (
	sayNothing = "I don’t have an answer to that. I can help with whether a service is down, what an error message means, and how to use OpenSI."
	sayRefused = "I can’t help with that one. I can help with whether a service is down, what an error message means, and how to use OpenSI."
	sayUnknown = "I found no service of that name among those we watch, so I can’t say how it is doing."
	sayNoRead  = "I have no reading that answers that."
)

var (
	cites       = regexp.MustCompile(`\s*\[(\d{1,2}(?:\s*,\s*\d{1,2})*)\]`)
	aLink       = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	aBare       = regexp.MustCompile(`(?i)\b(?:https?://|www\.)\S+`)
	aDomain     = regexp.MustCompile(`(?i)\b(?:[a-z0-9-]+\.)+(?:com|ai|dev|io|net|org|health|app|co|cloud|xyz|info|me|sh|ru|cn|link|site)/\S*`)
	aTag        = regexp.MustCompile(`</?[A-Za-z][^>]*>`)
	markdown    = strings.NewReplacer("**", "", "__", "", "`", "")
	sentenceEnd = regexp.MustCompile(`[.!?]+[”"’)\]]*(?:\s*\[[\d, ]+\])*(?:\s+|$)|\n+`)

	saysIf     = regexp.MustCompile(`(?i)\b(if|whether|when|unless|once|would|could|might|may|can't|cannot|can’t|don't|don’t|no reading|not known|likely|means|was|were|had)\b`)
	saysWorks  = regexp.MustCompile(`(?i)\b(is|are|looks|seems|appears|it's|it’s)\s+(?:(?:now|currently|fully|all|still|back|also|both|right)\s+)*(?:to be\s+)?(up|working|operational|fine|ok|okay|online|healthy|available|running|good|normal)\b|\bup and running\b|\b(not|isn't|isn’t|aren't|aren’t)\s+(?:currently\s+|now\s+)?(?:down|having)\b`)
	saysQuiet  = regexp.MustCompile(`(?i)\b(no|not any|without|zero)\s+(?:(?:known|current|ongoing|open|active|reported|major)\s+)*(problems?|outages?|issues?|incidents?|disruptions?)\b`)
	saysBroken = regexp.MustCompile(`(?i)\b(is|are|it's|it’s)\s+(?:(?:now|currently|partly|still|also|both|completely|experiencing|having|facing|in)\s+)*(?:an?\s+|some\s+)?(down|offline|degraded|unavailable|broken|(?:major |partial )?outages?|problems|issues|trouble)\b`)
)

// check makes an answer of what the model wrote. A sentence that says of a
// service what our reading does not say is taken out, and the reading's own
// sentence stands in its place.
func check(r Reply, f Facts) Answer {
	lead := func() Answer {
		out := Answer{Text: strings.Join(f.Lead, " ")}
		f.point(&out, nil, nil)

		return out
	}

	switch {
	case len(f.Lead) > 0 && (r.Stop == "refusal" || r.Text == ""):
		return lead()
	case r.Stop == "refusal":
		return Answer{Text: sayRefused}
	case r.Text == "":
		return Answer{Text: sayNothing}
	}

	text := markdown.Replace(aTag.ReplaceAllString(r.Text, ""))
	text = aLink.ReplaceAllString(text, "$1")
	text = aDomain.ReplaceAllString(aBare.ReplaceAllString(text, ""), "")

	if r.Stop == "max_tokens" {
		// Cut off: only its whole sentences.
		if cut := strings.LastIndexAny(text, ".!?"); cut > 0 {
			text = text[:cut+1]
		} else if len(f.Lead) > 0 {
			return lead()
		} else {
			return Answer{Text: sayNothing}
		}
	}

	var (
		kept   []string
		put    = map[string]bool{} // services whose own sentence was put in
		wrong  bool
		used   []int
		noteOf = func(s mcp.StatusRead) {
			if !put[s.Slug] {
				put[s.Slug] = true
				kept = append(kept, strings.TrimRight(s.Answer, ".")+".")
			}
		}
	)

	if len(f.Lead) > 0 {
		kept = append(kept, f.Lead...)

		for _, s := range f.Services {
			put[s.Slug] = true
		}
	}

	for _, part := range sentences(text) {
		if strings.TrimSpace(part) == "" {
			continue
		}

		nums := numbers(part, len(f.List))
		bare := strings.TrimSpace(strings.TrimLeft(cites.ReplaceAllString(part, ""), "-•*# "))

		if bare == "" || len(f.Lead) > 0 && (bare == nothingMore || strings.Contains(bare, "no reading")) {
			continue
		}

		if !f.figures(bare) || (len(f.Lead) > 0 || f.Unknown) && f.claims(bare) {
			wrong = true
			used = append(used, nums...)

			continue
		}

		about, ok := f.holds(bare)
		if !ok {
			wrong = true

			for _, s := range about {
				noteOf(s)
			}

			continue
		}

		used = append(used, nums...)
		kept = append(kept, bare)
	}

	if wrong && len(kept) == 0 {
		kept = []string{sayNoRead}
		if f.Unknown {
			kept = []string{sayUnknown}
		}
	}

	out := Answer{Text: clip(strings.Join(kept, " "), 1400)}
	if out.Text == "" {
		out.Text = sayNothing
	}

	f.point(&out, used, put)

	return out
}

// sentences are the parts of a text. A point inside “5.5” ends none.
func sentences(text string) []string {
	var out []string

	from := 0

	for _, at := range sentenceEnd.FindAllStringIndex(text, -1) {
		out = append(out, text[from:at[1]])
		from = at[1]
	}

	return append(out, text[from:])
}

func numbers(part string, most int) []int {
	var out []int

	for _, m := range cites.FindAllStringSubmatch(part, -1) {
		for _, n := range strings.Split(m[1], ",") {
			if i, _ := strconv.Atoi(strings.TrimSpace(n)); i >= 1 && i <= most {
				out = append(out, i-1)
			}
		}
	}

	return out
}

var (
	saysVerb   = regexp.MustCompile(`(?i)\b(is|are|isn['’]t|aren['’]t|has|have|hasn['’]t|haven['’]t|doesn['’]t|don['’]t|seems?|appears?|looks?|reports?|shows?|remains?|went|goes|came|experienc\w+|suffer\w+|fac(?:es|ing)|works?|recovered|back)\b|['’]s\b`)
	saysState  = regexp.MustCompile(`(?i)\b(down|up|working|works?|operational|online|offline|fine|healthy|outages?|issues?|problems?|trouble|disruptions?|degraded|recovered|resolved|broken|unavailable|available|normal(?:ly)?|slow|okay|ok|well|back)\b`)
	saysYes    = regexp.MustCompile(`(?i)^(yes|no|nope|yep|partly|not (?:right )?now|not at the moment|currently)\b[^a-z]*(?:(?:it|they|that)\b.{0,24})?$`)
	aboutIt    = regexp.MustCompile(`(?i)^(?:(?:yes|no|partly|right now|currently|at the moment|so)\b[,:. ]*)?(it|it['’]s|they|everything|everyone|nothing|all|there|there['’]s|this|the (?:service|api|company|site|app|status))\b`)
	aboutYours = regexp.MustCompile(`(?i)\byour (?:key|limit|quota|plan|request|code|account|side|end|network|credit|balance|usage|project|organi[sz]ation|browser|connection)`)
	aFigure    = regexp.MustCompile(`\d+(?:[.,:]\d+)*`)
)

// claims reports whether a sentence says how a service is doing, true or not.
func (f Facts) claims(s string) bool {
	if saysYes.MatchString(s) {
		return true
	}

	if saysIf.MatchString(s) || !saysVerb.MatchString(s) || !saysState.MatchString(s) {
		return false
	}

	return f.Names != nil && len(f.Names.In(s)) > 0 || aboutIt.MatchString(s) && !aboutYours.MatchString(s)
}

// figures reports whether every number of a sentence stands in the facts or in
// the question: a time, a price or a share the model made up stands in neither.
func (f Facts) figures(s string) bool {
	all := ""

	for _, n := range aFigure.FindAllString(s, -1) {
		if len(n) == 1 {
			continue
		}

		if all == "" {
			all = f.Asked + "\n" + f.text() + "\n" + strings.Join(f.Lead, "\n")
		}

		if !strings.Contains(all, n) {
			return false
		}
	}

	return true
}

// holds reports whether a sentence says no more of a service than our reading
// does. about is the services whose reading it goes against.
func (f Facts) holds(s string) (about []mcp.StatusRead, ok bool) {
	works, quiet, broken := saysWorks.MatchString(s), saysQuiet.MatchString(s), saysBroken.MatchString(s)
	if saysIf.MatchString(s) {
		return nil, true
	}

	// Said in words that we can't hold against the reading: the reading then.
	loose := !works && !quiet && !broken && f.Names != nil && len(f.Names.In(s)) > 0 && f.claims(s)
	if !works && !quiet && !broken && !loose {
		return nil, true
	}

	named := []string{}
	if f.Names != nil {
		named = f.Names.Services(s)
	}

	var of []mcp.StatusRead

	for _, r := range f.Services {
		if len(named) == 0 || slices.Contains(named, r.Slug) {
			of = append(of, r)
		}
	}

	switch {
	case len(of) == 0 && f.Overview:
		// Said from the list of what has trouble: only what stands in it.
		for _, n := range named {
			if !f.listed(n) {
				return nil, false
			}
		}

		return nil, !works && (broken || quiet)
	case len(of) == 0, len(named) > len(of):
		return of, false
	}

	if loose {
		return of, false
	}

	for _, r := range of {
		// Of two services in one sentence we can't tell which half is whose.
		if len(of) > 1 && (works || quiet) && broken {
			return of, false
		}

		// Our pages say "is working" on our own calls only, and else whose page
		// reports no problem. So does the chat.
		bad := r.Status.Bad()
		own := strings.Contains(r.Answer, "is working")

		switch {
		case (works || quiet) && (bad || r.Status == status.NoData),
			works && !own && !strings.Contains(strings.ToLower(s), "status page"),
			broken && !bad:
			return of, false
		}
	}

	return nil, true
}

func (f Facts) listed(slug string) bool {
	for _, x := range f.List {
		if x.Href != "/" {
			continue
		}

		if slices.Contains(f.Names.Services(x.Text), slug) {
			return true
		}
	}

	return false
}

// point adds the links and the readings.
func (f Facts) point(out *Answer, used []int, put map[string]bool) {
	seen := map[string]bool{}

	reading := func(r mcp.StatusRead) {
		href := "/status/" + r.Slug
		if seen[href] {
			return
		}

		seen[href] = true
		at := ""

		if !r.ReadAt.IsZero() {
			at = r.ReadAt.UTC().Format("2 Jan 15:04 UTC")
		}

		out.Now = append(out.Now, Reading{Name: r.Name, Label: r.Status.Label(), Slug: r.Status.Slug(), Href: href, Read: at})
	}

	for _, r := range f.Services {
		if put[r.Slug] || len(f.Lead) > 0 {
			reading(r)
		}
	}

	for _, i := range used {
		x := f.List[i]

		at := slices.IndexFunc(f.Services, func(r mcp.StatusRead) bool { return "/status/"+r.Slug == x.Href })
		if at >= 0 {
			reading(f.Services[at])

			continue
		}

		if x.Href == "" || seen[x.Href] || len(out.Links) == 3 {
			continue
		}

		seen[x.Href] = true
		out.Links = append(out.Links, Link{x.Href, linkText(x)})
	}

	// An answer that names no fact still shows the reading it was asked about.
	if len(out.Now) == 0 && len(out.Links) == 0 && len(f.Services) == 1 && out.Text != sayRefused {
		reading(f.Services[0])
	}
}

// linkText is what a link of ours says.
func linkText(x Fact) string {
	switch {
	case x.Href == "/":
		return "All services now"
	case x.Href == "/pricing":
		return "Pricing"
	case x.Href == "/down-or-me":
		return "Error help"
	case x.Href == "/contact":
		return "Talk to us"
	case strings.HasPrefix(x.Href, "/errors/"):
		return "What each error code means"
	}

	return x.Title
}
