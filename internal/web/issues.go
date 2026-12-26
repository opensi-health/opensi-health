package web

import (
	"context"
	"crypto/sha256"
	"net/mail"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The one place to tell us anything: a wrong status, a missing website, a
// fault of this site, a question about billing. It is one box and one button,
// with the page the visitor came from filled in, and needs no account. What
// is sent is read by the operators (/admin/issues), is shown on no public
// page and changes no status.

// issuePath is the form's address.
const issuePath = "/report-an-issue"

// talkPath is "Talk to us": the same form, with a choice of what it is about.
// A person answers what is sent there by email.
const talkPath = "/contact"

// IssueRepo stores the reports. *store.Store implements it.
type IssueRepo interface {
	SaveIssue(ctx context.Context, i store.Issue) error
	Issues(ctx context.Context, f store.IssueFilter, limit, offset int) ([]store.Issue, store.IssueCount, error)
	OpenIssues(ctx context.Context) (store.IssuesOpen, error)
	SwitchIssues(ctx context.Context, ids []uint64, closed bool, now time.Time) (int, error)
	SwitchMatching(ctx context.Context, f store.IssueFilter, closed bool, now time.Time) (int, error)
	AnswerIssues(ctx context.Context, f store.IssueFilter, now time.Time) (int, error)
	RemoveIssues(ctx context.Context, ids []uint64) (int, error)
	AnswersTo(ctx context.Context, issues []uint64) (map[uint64]store.WrittenTo, error)
}

var _ IssueRepo = (*store.Store)(nil)

// The subjects. Nobody is asked to pick one: a link names it, or the page the
// report is about does (issueSubject). The keys are stored: never change one
// that has shipped.
const (
	aboutStatus   = "status"
	aboutWebsite  = "website"
	aboutBilling  = "billing"
	aboutSecurity = "security"
	aboutOther    = "other"
	aboutQuestion = "question"
	aboutCustom   = "custom"
	aboutPartner  = "partner"
)

// talkWrong is the choice "Something is wrong". What it is about follows from
// the page, as in the other form.
const talkWrong = "wrong"

// talkTopic is one choice of "Talk to us". Hint says what helps us answer.
type talkTopic struct{ Key, Label, Hint string }

var talkTopics = []talkTopic{
	{aboutQuestion, "A question", ""},
	{talkWrong, "Something is wrong", "Say what you did, and what happened."},
	{aboutCustom, "A custom setup", "For example your own services, many people, your own alerts or an invoice. Say what you need, in your own words."},
	{aboutPartner, "A partnership", "Say who you are, and what you have in mind."},
}

// issueKind is one subject: what the operators' list calls it, and the words
// of its form.
type issueKind struct {
	Key, Name string
	// Title and Lead head the form; Ask is the label of its box, and Help
	// the line under that.
	Title, Lead, Ask, Help string
	// Private marks a report that is not to be copied to a public issue.
	Private bool
}

// IssueKind is what the operators' list calls a subject.
func IssueKind(about string) string {
	if k, ok := issueKindOf(about); ok {
		return k.Name
	}

	return about
}

// talk is the subject of a message sent through "Talk to us", in the words of
// that page. A choice it does not know is a question.
func talk(topic, page string) (string, issueKind) {
	k, ok := issueKindOf(topic)

	switch {
	case topic == talkWrong:
		k = issueSubject("", page)
	case !ok || !slices.ContainsFunc(talkTopics, func(t talkTopic) bool { return t.Key == topic }):
		topic = aboutQuestion
		k, _ = issueKindOf(topic)
	}

	k.Title, k.Lead, k.Ask, k.Help = "Talk to us", "A person reads every message and answers by email.", "Your message", ""

	return topic, k
}

// Website reports whether the box takes a website and nothing else.
func (k issueKind) Website() bool { return k.Key == aboutWebsite }

const (
	issueTitle = "Report an issue"
	issueLead  = "Something wrong, missing or unclear? Tell us."
	issueAsk   = "What should we know?"
)

var issueKinds = []issueKind{
	{Key: aboutStatus, Name: "Status or incident", Title: issueTitle, Lead: issueLead, Ask: issueAsk},
	{
		Key: aboutWebsite, Name: "Missing service", Title: "Suggest a service",
		Lead: "Tell us which one is missing. We keep a list of what people ask for.", Ask: "Name or web address",
	},
	{Key: aboutBilling, Name: "Billing or account", Title: issueTitle, Lead: issueLead, Ask: issueAsk, Private: true},
	{
		Key: aboutSecurity, Name: "Security", Title: "Report a security problem", Lead: "Only our operators see this.",
		Ask: "What did you find?", Help: "Say how to see it, and what someone could do with it. Leave out other people’s data.", Private: true,
	},
	{Key: aboutOther, Name: "Anything else", Title: issueTitle, Lead: issueLead, Ask: issueAsk},
	{Key: aboutQuestion, Name: "Question"},
	{Key: aboutCustom, Name: "Custom setup", Private: true},
	{Key: aboutPartner, Name: "Partnership", Private: true},
}

func issueKindOf(key string) (issueKind, bool) {
	for _, k := range issueKinds {
		if k.Key == key {
			return k, true
		}
	}

	return issueKind{}, false
}

// issueSubject is the subject of a report: the one a link named, where it has
// a form of its own, or else what the page it is about says.
func issueSubject(named, page string) issueKind {
	key := aboutOther

	switch first, _, _ := strings.Cut(strings.TrimPrefix(page, "/"), "/"); {
	case named == aboutWebsite || named == aboutSecurity || named == aboutBilling:
		key = named
	case first == "app" || first == "pricing" || first == "signin" || first == "refund":
		key = aboutBilling
	case first == "status" || first == "incidents" || downPath.MatchString(page):
		key = aboutStatus
	}

	k, _ := issueKindOf(key)

	return k
}

// downPath is the page that answers "Is X down?".
var downPath = regexp.MustCompile(`^/is-([a-z0-9-]+)-down$`)

// Lengths, in characters. The columns are as wide or wider.
const (
	issueNameMax = 120
	issuePageMax = 200
	issueMailMax = 254
)

// issueTrap is a field no visitor sees. A program that fills in every field
// it finds fills in this one.
const issueTrap = "leave_empty"

// issueForm is what a visitor typed, given back to them when it is refused.
type issueForm struct {
	Name, Link, Page, Text, Email string
	// Topic is the choice made on "Talk to us", and empty in the other form.
	Topic string
}

// path is the address of the form that f belongs to.
func (f issueForm) path() string {
	if f.Topic != "" {
		return talkPath
	}

	return issuePath
}

// issuePage renders the form, with why it was not sent if it was refused.
func (w *Web) issuePage(ctx *gofr.Context, kind issueKind, f issueForm, problem string) *Page {
	httpx.From(ctx).SetHeader("Referrer-Policy", "strict-origin")

	desc := "Tell OpenSI Health that something is wrong, missing or unclear. No account needed."
	if f.Topic != "" {
		desc = "Ask a question, tell us that something is wrong, or ask for a setup of your own. A person at OpenSI Health answers by email."
	}

	p := w.page(titled(kind.Title), desc, f.path())
	noStats(p)

	if f.Topic != "" {
		p.Nav = "contact"
	}

	if w.Viewer != nil {
		p.Viewer = w.Viewer(ctx)
	}

	service, about := w.pageAbout(p, f.Page)
	if kind.Website() || kind.Key == aboutSecurity {
		service, about, f.Page = "", "", ""
	}

	d := map[string]any{"Kind": kind, "F": f, "Problem": problem, "Trap": issueTrap, "About": about, "Topics": talkTopics, "Path": f.path()}

	// One click on the service's own count is quicker than a letter.
	if service != "" && w.Config.Get().Cost.Flags.Crowd {
		d["Down"], d["DownURL"] = service, "/report?q="+url.QueryEscape(service)
	}

	// Signed in, the address to answer at is a tick, not a field.
	// One they typed themselves stays theirs.
	if p.Viewer.SignedIn && (f.Email == "" || strings.EqualFold(f.Email, p.Viewer.Email)) {
		d["Account"] = p.Viewer.Email
	}

	p.D = d

	return p
}

// issuePages is what a visitor calls the pages they are likely to come from.
var issuePages = map[string]string{
	"/": "Home page", "/tools": "Services", "/incidents": "Incidents", "/map": "Map", "/drift": "Drift", "/pricing": "Pricing", "/docs/api": "API",
	"/fastest-llm-api": "Fastest API", "/problem-days": "Problem days", "/down-or-me": "Is it down, a limit, or you?", "/guides": "Guides", "/about": "About", "/methodology": "Methodology",
	"/contribute": "Contribute", "/privacy": "Privacy", "/terms": "Terms", "/report": "Report a problem", "/signin": "Sign in", talkPath: "Talk to us",
	"/add": "Add your app", "/bot": "Our website checker", "/ai": "Connect your AI", "/watch": "Watch your website or API", "/app/services": "My services",
	"/app": "Overview", "/app/alerts": "Alerts", "/app/channels": "Channels", "/app/history": "Sent alerts", "/app/checks": "Your own calls", "/app/keys": "API keys",
	"/app/billing": "Billing", "/app/settings": "Settings",
}

// pageAbout names a page of ours as a visitor knows it, and the service it
// is about if it is about one.
func (w *Web) pageAbout(p *Page, path string) (service, about string) {
	slug, isStatus := strings.CutPrefix(path, "/status/")
	if m := downPath.FindStringSubmatch(path); m != nil {
		slug, isStatus = m[1], true
	}

	if isStatus && p.S != nil {
		if v := p.S.Service(slug); v != nil {
			return v.Def.Name, v.Def.Name + " status"
		}
	}

	if id, ok := strings.CutPrefix(path, "/incidents/"); ok && id != "" {
		return "", "Incident " + id
	}

	if name := issuePages[path]; name != "" {
		return "", name
	}

	return "", path
}

// noStats takes the visit statistics off a page that shows, or names in its
// address, what somebody wrote to us.
func noStats(p *Page) {
	p.PostHogKey, p.AhrefsKey, p.GoogleTagID, p.Consent, p.Ads = "", "", "", false, false
}

// missingURL is the form for a website that a search did not find.
func missingURL(name string) string {
	return issuePath + "?" + url.Values{"about": {aboutWebsite}, "name": {name}}.Encode()
}

// issue is GET /report-an-issue: the form, about the page the visitor was on.
func (w *Web) issue(ctx *gofr.Context) (any, error) {
	if w.Issues == nil {
		return w.notFound(ctx)
	}

	q := httpx.From(ctx).Query
	f := issueForm{Page: w.cameFrom(ctx), Name: oneLine(q.Get("name"), issueNameMax)}
	p := w.issuePage(ctx, issueSubject(q.Get("about"), f.Page), f, "")

	// An answer goes to the account's address, unless they write another.
	if p.Viewer.SignedIn {
		d := p.D.(map[string]any)
		f, _ = d["F"].(issueForm)
		f.Email = p.Viewer.Email
		d["F"] = f
	}

	return w.private(ctx, "report_issue", p)
}

// talk is GET /contact. A link to it can name the choice: "signin" is somebody
// who can't get in, which is something wrong with the sign-in page.
func (w *Web) talk(ctx *gofr.Context) (any, error) {
	if w.Issues == nil {
		return w.notFound(ctx)
	}

	f := issueForm{Page: w.cameFrom(ctx)}

	about := httpx.From(ctx).Query.Get("about")
	if about == "signin" {
		about, f.Page = talkWrong, "/signin"
	}

	var k issueKind

	f.Topic, k = talk(about, f.Page)

	if w.Viewer != nil {
		if v := w.Viewer(ctx); v.SignedIn {
			f.Email = v.Email
		}
	}

	return w.private(ctx, "report_issue", w.issuePage(ctx, k, f, ""))
}

// pagePath is a path of this site that is safe to show and to link.
var pagePath = regexp.MustCompile(`^/([A-Za-z0-9._~-][A-Za-z0-9._~/-]*)?$`)

// cameFrom is the page the visitor was on, as their browser says, when it is
// one of ours. Only its path is kept: a query can hold a secret, such as a
// sign-in link's. A bare "/" names no page: a browser sends it for any page that
// hides its name (Referrer-Policy "origin"), so it can't be told from the home page.
func (w *Web) cameFrom(ctx *gofr.Context) string {
	ex := httpx.From(ctx)
	u, err := url.Parse(ex.Header.Get("Referer"))
	if err != nil || u.Host == "" || len(u.Path) > issuePageMax || !pagePath.MatchString(u.Path) || u.Path == issuePath || u.Path == talkPath || u.Path == "/" && u.RawQuery == "" {
		return ""
	}

	own, err := url.Parse(w.BaseURL)
	if !strings.EqualFold(u.Host, ex.Host) && (err != nil || !strings.EqualFold(u.Host, own.Host)) {
		return ""
	}

	return u.Path
}

// issueSend is POST /report-an-issue, and talkSend POST /contact.
func (w *Web) issueSend(ctx *gofr.Context) (any, error) { return w.takeIssue(ctx, false) }

func (w *Web) talkSend(ctx *gofr.Context) (any, error) { return w.takeIssue(ctx, true) }

func (w *Web) takeIssue(ctx *gofr.Context, talking bool) (any, error) {
	if w.Issues == nil {
		return w.fail(ctx, httpx.NotFound("There is no page at this address."))
	}

	ex := httpx.From(ctx)

	if !ex.SameOrigin(w.BaseURL) {
		return w.fail(ctx, httpx.Forbidden("cross-site request refused"))
	}

	f := issueForm{
		Name: oneLine(ex.Form.Get("name"), 0), Page: oneLine(ex.Form.Get("page"), 0),
		Text: cleanText(ex.Form.Get("text")), Email: oneLine(ex.Form.Get("email"), 0),
	}

	// The page is one of ours or it is nothing: the form only offers it.
	if len(f.Page) > issuePageMax || !pagePath.MatchString(f.Page) {
		f.Page = ""
	}

	k := issueSubject(ex.Form.Get("about"), f.Page)
	if talking {
		f.Topic, k = talk(ex.Form.Get("about"), f.Page)
	}

	// Only what the subject's form asks for is read.
	switch {
	case k.Website():
		f.Text, f.Email, f.Page = "", "", ""
	case k.Key == aboutSecurity:
		f.Name, f.Page = "", ""
	default:
		f.Name = ""
	}

	if ex.Form.Get(issueTrap) != "" {
		return w.refuse(ctx, k, f, httpx.BadRequest("Nothing was sent: a field that is hidden from people was filled in, as programs do. If you did not do that, send it again."))
	}

	// Length first: nothing else reads a text that is too long.
	if msg := f.tooLong(); msg != "" {
		return w.refuse(ctx, k, f, httpx.BadRequest(msg))
	}

	if clean, took := withoutSecrets(f); took {
		return w.refuse(ctx, k, clean, httpx.BadRequest("Nothing was sent: part of it looked like a key or a card number, so we took it out. Check the text and send it again."))
	}

	if msg := f.problem(k); msg != "" {
		return w.refuse(ctx, k, f, httpx.BadRequest(msg))
	}

	row := store.Issue{
		At: w.Now().UTC(), About: k.Key, Name: f.Name, Page: f.Page, Text: f.Text, Email: f.Email,
		// For a person to answer, or to know of soon.
		Direct: talking || k.Private,
	}

	// One box takes a name or an address.
	if k.Website() && webAddress(f.Name) {
		row.Link = f.Name
	}

	if f.Email != "" && w.Viewer != nil {
		v := w.Viewer(ctx)
		row.Known = v.SignedIn && strings.EqualFold(v.Email, f.Email)
	}

	event := "issue_reported"
	if talking {
		event = eventTalk
	}

	if err := w.saveIssue(ctx, row, event); err != nil {
		if he, ok := err.(httpx.Error); ok { //nolint:errorlint // httpx.Error is returned unwrapped
			return w.refuse(ctx, k, f, he)
		}

		ctx.Logger.Errorf("save report: %v", err)

		return w.refuse(ctx, k, f, httpx.Error{Code: 500, Message: "We could not save this, so it was not sent. That is our fault. Please try again in a few minutes."})
	}

	return w.issueThanks(ctx, k, f)
}

// issueThanks is the answer to a report that is stored, and only to that: it
// has no address of its own, so nobody is thanked for what was not sent.
// Loading it again sends the same report, which is stored once.
func (w *Web) issueThanks(ctx *gofr.Context, k issueKind, f issueForm) (any, error) {
	p := noIndex(w.issuePage(ctx, k, issueForm{Topic: f.Topic}, ""))
	p.D.(map[string]any)["Sent"], p.D.(map[string]any)["Answer"] = true, f.Email

	if f.Page != "" {
		_, about := w.pageAbout(p, f.Page)
		p.D.(map[string]any)["Back"], p.D.(map[string]any)["BackTo"] = f.Page, about
	}

	return w.private(ctx, "report_issue", p)
}

// eventTalk is what a message through "Talk to us" is counted as.
const eventTalk = "message_sent"

// saveIssue stores a report within the limits. The same report sent twice by
// one visitor, as a second press of the button does, is stored, and counted
// as an event, once.
func (w *Web) saveIssue(ctx *gofr.Context, row store.Issue, event string) error {
	ex := httpx.From(ctx)
	from := limitKey(ex.IP)

	// Reports about an account, a payment or security have a share of the
	// site's limit that the others cannot use up, and "Talk to us" has one.
	share := "open"
	if k, ok := issueKindOf(row.About); ok && k.Private {
		share = "private"
	}

	if event == eventTalk {
		share = "talk"
	}

	return w.sentIssues.once(strings.Join([]string{from, row.About, row.Name, row.Link, row.Page, row.Text, row.Email}, "\x00"), func() error {
		if !w.issueLimit.Allow(from) {
			return httpx.TooMany("This was not sent: that is a lot of reports from one address. Please try again in an hour.")
		}

		if !w.issueLimitAll.Allow(share) {
			w.issueLimit.Refund(from)

			return httpx.TooMany("This was not sent: we are getting more reports than we can take right now. Please try again in an hour.")
		}

		// A second press of the button drops the first request. What it has
		// begun to store is stored all the same, and known.
		save, cancel := context.WithTimeout(context.WithoutCancel(ctx), issueSaveTimeout)
		defer cancel()

		if err := w.Issues.SaveIssue(save, row); err != nil {
			// Our failure costs the visitor nothing.
			w.issueLimit.Refund(from)
			w.issueLimitAll.Refund(share)

			return err
		}

		// Anonymous on purpose: what it was about, never who.
		w.track(ex, "", event, map[string]any{"about": row.About})

		return nil
	})
}

// issueSaveTimeout is how long storing one report may take.
const issueSaveTimeout = 10 * time.Second

// limitKey is what a visitor is counted by: the address, or for IPv6 the
// network of one connection, which has more addresses than any limit.
func limitKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || !a.Is6() || a.Is4In6() {
		return ip
	}

	p, err := a.WithZone("").Prefix(64)
	if err != nil {
		return ip
	}

	return p.String()
}

// refuse gives the form back with what was typed and why it was not sent.
func (w *Web) refuse(ctx *gofr.Context, k issueKind, f issueForm, why httpx.Error) (any, error) {
	body, err := w.html("report_issue", noIndex(w.issuePage(ctx, k, f, why.Message)))
	if err != nil {
		return w.fail(ctx, why)
	}

	httpx.From(ctx).SetHeader("Cache-Control", "no-store")

	return httpx.HTML(body), why
}

func noIndex(p *Page) *Page {
	p.NoIndex = true

	return p
}

// tooLong says which field is longer than is kept, or "".
func (f issueForm) tooLong() string {
	over := func(s string, limit int) bool { return utf8.RuneCountInString(s) > limit }

	switch {
	case over(f.Name, issueNameMax):
		return "Keep it to " + strconv.Itoa(issueNameMax) + " characters."
	case over(f.Text, store.IssueText):
		return "Keep it to " + Num(store.IssueText) + " characters. This is " + Num(utf8.RuneCountInString(f.Text)) + "."
	case over(f.Email, issueMailMax):
		return "That email address is too long."
	}

	return ""
}

// problem says what is missing or wrong, or "".
func (f issueForm) problem(k issueKind) string {
	switch {
	case k.Website() && !showsText(f.Name):
		return "Give the name of the website or service."
	case !k.Website() && !showsText(f.Text):
		return "Write a few words first."
	case f.Email != "" && !plainAddress(f.Email):
		return "That email address doesn’t look right. Correct it, or leave it empty."
	}

	return ""
}

// showsText reports whether a text shows anything. The letters left out are
// Hangul fillers, which are drawn as nothing.
func showsText(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsGraphic(r) && !unicode.IsSpace(r) && !strings.ContainsRune("\u115F\u1160\u3164\uFFA0", r)
	})
}

// webAddress reports whether s is a website as people write it: a name with
// a dot, with or without https:// in front.
func webAddress(s string) bool {
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}

	u, err := url.Parse(s)

	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.User == nil &&
		strings.Contains(strings.Trim(u.Hostname(), "."), ".") && !strings.ContainsAny(s, " \"<>")
}

// plainAddress reports whether s is one email address and nothing more.
func plainAddress(s string) bool {
	a, err := mail.ParseAddress(s)

	return err == nil && a.Address == s && len(s) <= issueMailMax && strings.Contains(s[strings.LastIndex(s, "@")+1:], ".")
}

// cleanText is typed text as it is stored: valid, with plain line ends, and
// without the characters that show as nothing or turn the text around.
func cleanText(s string) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\r\n", "\n")

	return strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == 0x200C || r == 0x200D: // the joiners that Indic scripts and emoji need
			return r
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		}

		return r
	}, s))
}

// oneLine is cleanText on one line, cut to limit characters unless that is 0.
func oneLine(s string, limit int) string {
	s = strings.Join(strings.Fields(cleanText(s)), " ")
	if r := []rune(s); limit > 0 && len(r) > limit {
		s = string(r[:limit])
	}

	return s
}

// clip is the beginning of a line, cut between words, with an ellipsis if
// something is left out.
func clip(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}

	s = string(r[:limit])
	if i := strings.LastIndexByte(s, ' '); i > len(s)/2 {
		s = s[:i]
	}

	return s + "…"
}

var (
	// webhookURL is an address that is itself the secret.
	webhookURL = regexp.MustCompile(`https?://(?:hooks\.slack\.com/services|(?:\w+\.)?discord(?:app)?\.com/api/webhooks)/\S+`)
	// secretParam is a value in an address that signs somebody in: its name
	// ends with a word such as token or api_key, or is code alone.
	secretParam = regexp.MustCompile(`(?i)([?&#](?:code|(?:[a-z0-9]+[_-])*(?:(?:access|refresh|id|auth|api)?(?:token|key)|secret|password|signature|auth))=)([^&#\s]{8,})`)
	// keyStart is a known key prefix and what follows it.
	keyStart = regexp.MustCompile(`(?i)\b(?:sk|pk|rk|phc|gh[oprsu]|github_pat|glpat|gsk|xai|hf|r8|osk|opensi|whsec|xox[a-z])[-_][A-Za-z0-9_-]{16,}|\bAIza[A-Za-z0-9_-]{16,}|\bA[KS]IA[A-Z0-9]{16}\b`)
	// keyRun is one unbroken run of 40 or more key characters.
	keyRun = regexp.MustCompile(`(?:sha256:)?[A-Za-z0-9_-]{40,}`)
	// notAKey is a run that developers write and that is no secret: a commit,
	// an image's digest and a trace.
	notAKey = regexp.MustCompile(`^(?:sha256:[0-9a-f]{64}|[0-9a-f]{40}|[0-9a-f]{2}-[0-9a-f]{32}-[0-9a-f]{16}-[0-9a-f]{2})$`)
	// cardRun is a card number as people write it, in its usual groups or in
	// none. What stands after it, a date or a code, is not part of it.
	cardRun = regexp.MustCompile(`\b(?:[2-6][0-9]{3}(?:[ .\x{00A0}-]{0,2}[0-9]{4}){3}|3[47][0-9]{2}[ .\x{00A0}-]{0,2}[0-9]{6}[ .\x{00A0}-]{0,2}[0-9]{5})\b`)
	// addressPath is a web address up to its query. The long name of a
	// document or an incident in it is no key.
	addressPath = regexp.MustCompile(`https?://[^\s?#]*`)
)

// secretGone stands where something that looked like a secret was.
const secretGone = "[removed]"

// withoutSecrets takes out what looks like a key, a sign-in link's secret or
// a card number, so that it is neither stored nor shown again.
func withoutSecrets(f issueForm) (issueForm, bool) {
	took := false

	// cut replaces the matches that are secrets.
	cut := func(s string, re *regexp.Regexp, secret func(string) bool) string {
		return re.ReplaceAllStringFunc(s, func(m string) string {
			if !secret(m) {
				return m
			}

			took = true

			return secretGone
		})
	}

	clean := func(s string) string {
		s = cut(s, webhookURL, func(string) bool { return true })

		// What was taken out before is left as it is, or a report given back
		// clean would be refused again.
		s = secretParam.ReplaceAllStringFunc(s, func(m string) string {
			name, value, _ := strings.Cut(m, "=")
			if value == secretGone {
				return m
			}

			took = true

			return name + "=" + secretGone
		})

		s = cut(s, keyStart, func(m string) bool { return random(m, 12) })

		var (
			out strings.Builder
			at  int
		)

		rest := func(s string) string {
			s = cut(s, cardRun, luhn)

			return cut(s, keyRun, func(m string) bool { return random(m, 20) && !notAKey.MatchString(m) })
		}

		for _, loc := range addressPath.FindAllStringIndex(s, -1) {
			out.WriteString(rest(s[at:loc[0]]))
			out.WriteString(s[loc[0]:loc[1]])

			at = loc[1]
		}

		out.WriteString(rest(s[at:]))

		return out.String()
	}

	f.Name, f.Link, f.Page, f.Text = clean(f.Name), clean(f.Link), clean(f.Page), clean(f.Text)

	return f, took
}

// random reports whether a run has a part of at least n characters, between
// dashes and underscores, and a digit somewhere. Words joined by dashes, such
// as the name of a model, have no part that long.
func random(s string, n int) bool {
	return strings.ContainsAny(s, "0123456789") && slices.ContainsFunc(strings.FieldsFunc(s, func(r rune) bool { return r == '-' || r == '_' }),
		func(part string) bool { return len(part) >= n })
}

// luhn is the check every card number passes.
func luhn(s string) bool {
	sum, double := 0, false

	for i := len(s) - 1; i >= 0; i-- {
		if s[i] < '0' || s[i] > '9' {
			continue
		}

		d := int(s[i] - '0')
		if double {
			if d *= 2; d > 9 {
				d -= 9
			}
		}

		sum, double = sum+d, !double
	}

	return sum%10 == 0
}

// onceFor is how long a report sent again counts as the same one.
const onceFor = 10 * time.Minute

// onlyOnce runs a piece of work until it has succeeded once for a key. A
// call that arrives during another waits for it. It holds a hash of the key,
// in memory, for onceFor after the work is done, and nothing of a failed one.
type onlyOnce struct {
	mu sync.Mutex
	m  map[[sha256.Size]byte]*oneTry
}

type oneTry struct {
	mu   sync.Mutex
	done bool
	// calls is how many are at it or waiting; the map's lock guards it.
	calls int
}

func (o *onlyOnce) once(key string, work func() error) error {
	sum := sha256.Sum256([]byte(key))

	o.mu.Lock()

	if o.m == nil {
		o.m = map[[sha256.Size]byte]*oneTry{}
	}

	t := o.m[sum]
	if t == nil {
		t = &oneTry{}
		o.m[sum] = t
	}

	t.calls++
	o.mu.Unlock()

	t.mu.Lock()

	var err error

	if !t.done {
		if err = work(); err == nil {
			t.done = true

			time.AfterFunc(onceFor, func() {
				o.mu.Lock()
				defer o.mu.Unlock()

				delete(o.m, sum)
			})
		}
	}

	done := t.done
	t.mu.Unlock()

	o.mu.Lock()
	defer o.mu.Unlock()

	// The last to leave a key that never succeeded takes it away.
	if t.calls--; t.calls == 0 && !done {
		delete(o.m, sum)
	}

	return err
}
