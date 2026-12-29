package sites

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// Two browsers of owners, and two visitors.
const (
	hers = "0123456789abcdef0123456789abcdef"
	his  = "ffffffffffffffffffffffffffffffff"
)

var other = Visitor{Addr: "198.51.100.77"}

// add sends a host in as a browser does, and returns the mark it keeps.
func (r *rig) add(host string, who Visitor) string {
	r.t.Helper()

	got := r.Submit(bg, host, who)
	r.wants(got, Checking)

	m := r.AddedMark(got)
	r.drain()

	return m
}

// has reports whether a host has a page.
func (r *rig) has(host string) bool {
	_, _, ok := r.Page(bg, host)

	return ok
}

// app200 is a home page whose text does not say what it is, with something in
// its head.
func app200(head string) http.HandlerFunc {
	return func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path != "/" {
			http.NotFound(w, q)

			return
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><html><head><title>Tulips</title>%s</head><body><p>Welcome</p></body></html>", head)
	}
}

func meta(value string) string { return `<meta name="opensi-verify" content="` + value + `">` }

// edits are a mark's near misses: each part changed, cut, swapped or left out.
func edits(m, elsewhere string) map[string]string {
	p := strings.Split(m, "|")
	at, _ := strconv.ParseInt(p[1], 10, 64)
	later := strconv.FormatInt(at+3600, 10)
	last := "0"

	if strings.HasSuffix(p[2], "0") {
		last = "1"
	}

	return map[string]string{
		"nothing":             "",
		"only bars":           "||",
		"another host":        elsewhere + "|" + p[1] + "|" + p[2],
		"a host above":        "ai|" + p[1] + "|" + p[2],
		"another time":        p[0] + "|" + later + "|" + p[2],
		"a time with a sign":  p[0] + "|+" + p[1] + "|" + p[2],
		"no time":             p[0] + "||" + p[2],
		"no sum":              p[0] + "|" + p[1] + "|",
		"no third part":       p[0] + "|" + p[1],
		"a fourth part":       m + "|",
		"a cut sum":           m[:len(m)-1],
		"half a sum":          m[:len(m)-32],
		"one letter changed":  m[:len(m)-1] + last,
		"a sum in capitals":   p[0] + "|" + p[1] + "|" + strings.ToUpper(p[2]),
		"a space after it":    m + " ",
		"zeros":               p[0] + "|" + p[1] + "|" + strings.Repeat("0", 64),
		"the parts turned":    p[1] + "|" + p[0] + "|" + p[2],
		"a bar in the host":   p[0] + "|" + p[1] + "|" + p[1] + "|" + p[2],
		"a line break inside": p[0] + "|" + p[1] + "\n|" + p[2],
	}
}

func TestWhoAddedAPageCanTakeItDown(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))

	mine := r.add("https://www.acmebot.ai/pricing", visitor)
	if !r.AddedHere([]string{mine}, "acmebot.ai") {
		t.Fatal("the browser that added it is not known")
	}

	if r.AddedHere(nil, "acmebot.ai") || r.TakeDown(bg, nil, "acmebot.ai") || !r.has("acmebot.ai") {
		t.Fatal("a browser without a mark took it down")
	}

	// It holds over a restart, and among other marks.
	r.restart()

	if !r.TakeDown(bg, []string{"", "junk", mine}, "acmebot.ai") {
		t.Fatal("it was not taken down")
	}

	if r.has("acmebot.ai") || len(r.repo.Sites) != 0 {
		t.Error("the page is still there")
	}

	if r.AddedHere([]string{mine}, "acmebot.ai") || r.TakeDown(bg, []string{mine}, "acmebot.ai") {
		t.Error("what is gone was taken down again")
	}
}

func TestAForgedMarkTakesNothingDown(t *testing.T) {
	r := newRig(t)
	for _, h := range []string{"acmebot.ai", "otherbot.ai"} {
		r.net.Site(h, page200("Acme AI"))
	}

	mine := r.add("acmebot.ai", visitor)
	r.add("otherbot.ai", other)

	forged := edits(mine, "otherbot.ai")
	forged["a mark of a proof"] = r.ProvedMark("acmebot.ai", hers)

	theirs := newRig(t)
	theirs.o.Secret = "the secret of another instance"
	forged["the mark of another instance"] = theirs.AddedMark(Result{Host: "acmebot.ai", At: r.now(), Sent: true})

	for name, m := range forged {
		for _, h := range []string{"acmebot.ai", "otherbot.ai"} {
			if r.AddedHere([]string{m}, h) || r.TakeDown(bg, []string{m}, h) || !r.has(h) {
				t.Errorf("%s: %q takes down %s", name, m, h)
			}
		}
	}

	// The real one is good for its own host and no other.
	if r.TakeDown(bg, []string{mine}, "otherbot.ai") || !r.has("otherbot.ai") {
		t.Error("a mark of one host took down another")
	}

	if !r.AddedHere([]string{mine}, "acmebot.ai") {
		t.Error("the real mark does not hold: the test says nothing")
	}
}

func TestAMarkOfAddingEndsAfterThirtyDays(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	mine := []string{r.add("acmebot.ai", visitor)}

	r.pass(AddedFor - time.Second)

	if !r.AddedHere(mine, "acmebot.ai") {
		t.Error("it ends before its time")
	}

	r.pass(time.Second)

	if r.AddedHere(mine, "acmebot.ai") || r.TakeDown(bg, mine, "acmebot.ai") || !r.has("acmebot.ai") {
		t.Error("it holds longer than it says")
	}
}

// Who sends a host just after somebody else has added nothing.
func TestTheSecondToSendAHostCannotTakeItDown(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))

	got := r.Submit(bg, "acmebot.ai", visitor)
	r.wants(got, Checking)
	mine := []string{r.AddedMark(got)}

	// While it is being looked at: in the same second, and later.
	for range 2 {
		got = r.Submit(bg, "acmebot.ai", other)
		r.wants(got, Checking)

		if m := r.AddedMark(got); m != "" {
			t.Errorf("the second one got a mark too: %q", m)
		}

		if m := r.AddedMark(r.Look("acmebot.ai")); m != "" {
			t.Errorf("who only looks got a mark: %q", m)
		}

		r.pass(5 * time.Second)
	}

	r.drain()

	// And once it is there.
	r.pass(5 * time.Second)

	if late := []string{r.AddedMark(r.Submit(bg, "acmebot.ai", other))}; r.AddedHere(late, "acmebot.ai") || r.TakeDown(bg, late, "acmebot.ai") {
		t.Error("a mark made after the page took it down")
	}

	if !r.AddedHere(mine, "acmebot.ai") {
		t.Error("the first one can't")
	}
}

// A host sent in long before its page began was not what made the page.
func TestAnOldMarkDoesNotFitAPageThatCameLater(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Tulips"))
	early := []string{r.add("acmebot.ai", other)}
	r.wants(r.Look("acmebot.ai"), DoesntFit)

	r.pass(addedWithin)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.add("acmebot.ai", visitor)

	if r.AddedHere(early, "acmebot.ai") || r.TakeDown(bg, early, "acmebot.ai") {
		t.Error("it took down a page somebody else added")
	}
}

// Taken down once, a mark is used up: the next page of the host belongs to
// whoever adds it.
func TestAMarkIsGoodForOnePage(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))

	first := []string{r.add("acmebot.ai", other)}

	r.pass(20 * time.Second)

	if !r.TakeDown(bg, first, "acmebot.ai") {
		t.Fatal("not taken down")
	}

	r.pass(20 * time.Second)

	second := []string{r.add("acmebot.ai", visitor)}

	if r.TakeDown(bg, first, "acmebot.ai") || !r.has("acmebot.ai") {
		t.Error("the first mark took down the page of the next visitor")
	}

	if !r.TakeDown(bg, second, "acmebot.ai") {
		t.Error("the second one can't take down their own")
	}

	// What is remembered of it ends with the time a mark could count.
	r.net.Site("otherbot.ai", page200("Other AI"))
	r.pass(addedWithin + time.Minute)
	r.TakeDown(bg, []string{r.add("otherbot.ai", visitor)}, "otherbot.ai")

	if len(r.down) != 1 {
		t.Errorf("%d are remembered", len(r.down))
	}
}

func TestAConfirmedOrReviewedPageStays(t *testing.T) {
	r := newRig(t)

	for host, settle := range map[string]func(string){
		"ownedbot.ai": func(h string) { r.Confirm(bg, h) },
		"seenbot.ai":  func(h string) { r.Keep(bg, h, "") },
	} {
		r.net.Site(host, page200("Acme AI"))
		mine := []string{r.add(host, visitor)}

		if !r.AddedHere(mine, host) {
			t.Fatalf("%s: not even before", host)
		}

		settle(host)

		if r.AddedHere(mine, host) || r.TakeDown(bg, mine, host) || !r.has(host) {
			t.Errorf("%s was taken down", host)
		}
	}
}

// The page can be under another name than was sent in: who sent it added that
// one, unless it was there before.
func TestAMarkIsPassedOnToTheNameOfThePage(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", func(w http.ResponseWriter, q *http.Request) {
		http.Redirect(w, q, "https://app.acmebot.ai/", http.StatusFound)
	})
	r.net.Site("app.acmebot.ai", page200("Acme AI"))
	r.net.Site("otherbot.ai", page200("Other AI"))
	r.add("otherbot.ai", other)

	mine := r.add("acmebot.ai", visitor)
	got := r.Look("acmebot.ai")
	r.wants(got, Started)

	if got.Site != "app.acmebot.ai" || r.AddedHere([]string{mine}, got.Site) {
		t.Fatalf("%+v", got)
	}

	for name, m := range edits(mine, "otherbot.ai") {
		if r.Passed([]string{m}, "acmebot.ai", "app.acmebot.ai") != "" {
			t.Errorf("%s: a forged mark was passed on", name)
		}
	}

	if r.Passed([]string{mine}, "acmebot.ai", "acmebot.ai") != "" || r.Passed([]string{mine}, "acmebot.ai", "otherbot.ai") != "" ||
		r.Passed([]string{mine}, "otherbot.ai", "app.acmebot.ai") != "" {
		t.Error("it was passed on to a page that did not come of it")
	}

	next := r.Passed([]string{mine}, "acmebot.ai", "app.acmebot.ai")
	if !r.TakeDown(bg, []string{next}, "app.acmebot.ai") {
		t.Error("who added it can't take it down")
	}

	// Now somebody else adds the page, while the first name waits its turn.
	r.pass(time.Minute)
	r.wants(r.Submit(bg, "app.acmebot.ai", other), Checking)
	got = r.Submit(bg, "acmebot.ai", visitor)
	r.wants(got, Checking)
	mine = r.AddedMark(got)
	r.drain()
	r.wants(r.Look("acmebot.ai"), Already)

	if m := r.Passed([]string{mine}, "acmebot.ai", "app.acmebot.ai"); m != "" {
		t.Error("a page that was there already was given away")
	}
}

func TestWithoutASecretNoMarkCounts(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.o.Secret = ""

	if m := r.add("acmebot.ai", visitor); m != "" {
		t.Errorf("a mark was made: %q", m)
	}

	// One that anybody could work out.
	at := strconv.FormatInt(r.now().Unix(), 10)
	if m := "acmebot.ai|" + at + "|" + r.mark("site-added", "acmebot.ai", at); r.AddedHere([]string{m}, "acmebot.ai") {
		t.Error("a mark without a secret counts")
	}

	if r.Proved(r.ProvedMark("acmebot.ai", hers), "acmebot.ai", hers) {
		t.Error("a proof without a secret counts")
	}
}

func TestAProofCountsForOneBrowserOneHostAndOneHour(t *testing.T) {
	r := newRig(t)
	m := r.ProvedMark("acmebot.ai", hers)

	if !r.Proved(m, "acmebot.ai", hers) {
		t.Fatal("it does not count at all")
	}

	for name, got := range map[string]bool{
		"another host":         r.Proved(m, "otherbot.ai", hers),
		"a host under it":      r.Proved(m, "app.acmebot.ai", hers),
		"another browser":      r.Proved(m, "acmebot.ai", his),
		"no browser":           r.Proved(m, "acmebot.ai", ""),
		"made for no browser":  r.Proved(r.ProvedMark("acmebot.ai", ""), "acmebot.ai", ""),
		"a cut random":         r.Proved(m, "acmebot.ai", hers[:31]),
		"a longer random":      r.Proved(m, "acmebot.ai", hers+"0"),
		"a mark of adding":     r.Proved(r.AddedMark(Result{Host: "acmebot.ai", At: r.now(), Sent: true}), "acmebot.ai", hers),
		"the owner's value":    r.Proved(r.OwnerValue("acmebot.ai", hers), "acmebot.ai", hers),
		"another host's proof": r.Proved(r.ProvedMark("otherbot.ai", hers), "acmebot.ai", hers),
	} {
		if got {
			t.Errorf("%s counts", name)
		}
	}

	for name, forged := range edits(m, "otherbot.ai") {
		if r.Proved(forged, "acmebot.ai", hers) || r.Proved(forged, "otherbot.ai", hers) {
			t.Errorf("%s: %q counts", name, forged)
		}
	}

	r.pass(ProvedFor - time.Second)

	if !r.Proved(m, "acmebot.ai", hers) {
		t.Error("it ends before the hour does")
	}

	r.pass(time.Second)

	if r.Proved(m, "acmebot.ai", hers) {
		t.Error("it counts after the hour")
	}
}

// Only the head counts: what visitors write on a page stands in its body.
func TestTheTagCountsOnlyInTheHead(t *testing.T) {
	const want = "opensi-verify=0a1b2c"

	tag := meta(want)

	for name, tc := range map[string]struct {
		page string
		want bool
	}{
		"in the head":                 {"<!doctype html><html><head><title>x</title>" + tag + "</head><body></body></html>", true},
		"first of all in the head":    {"<html><head>" + tag, true},
		"after scripts and styles":    {"<head><script>let a = '<p>'</script><style>p{}</style><link rel=icon><base href=/><noscript><img></noscript>" + tag + "</head>", true},
		"with the parts turned":       {`<head><meta content='` + want + `' name=opensi-verify /></head>`, true},
		"in capitals":                 {`<HEAD><META NAME="opensi-verify" CONTENT="` + want + `"></HEAD>`, true},
		"beside an older one":         {"<head>" + meta("opensi-verify=old") + tag + "</head>", true},
		"after a mark of the editor":  {"\ufeff<!doctype html>\n<html>\n<head>\n" + tag + "</head>", true},
		"after a comment":             {"<!-- made by hand --><head><!-- us -->" + tag + "</head>", true},
		"with no head tags":           {"<!doctype html><title>x</title>" + tag + "<p>Hello", true},
		"in the body":                 {"<html><head></head><body>" + tag + "</body></html>", false},
		"in a body with no head":      {"<html><body>" + tag + "</body></html>", false},
		"after the head":              {"<html><head></head>" + tag + "<body></body></html>", false},
		"in a comment":                {"<head><!-- " + tag + " --></head>", false},
		"in a script":                 {"<head><script>document.write('" + tag + "')</script></head>", false},
		"in a style":                  {"<head><style>" + tag + "</style></head>", false},
		"in the title":                {"<head><title>" + tag + "</title></head>", false},
		"in a noscript":               {"<head><noscript>" + tag + "</noscript></head>", false},
		"in another tag's words":      {`<head><meta name="description" content='` + tag + `'></head>`, false},
		"after words, with no head":   {"Ann wrote: " + tag, false},
		"after words in the head":     {"<html><head>Ann wrote: " + tag + "</head>", false},
		"after a tag, with no head":   {"<!doctype html><p>Ann wrote:</p>" + tag, false},
		"after a table":               {"<html><table>" + tag, false},
		"after a script and words":    {"<script>1</script>Ann wrote: " + tag, false},
		"after an unknown tag":        {"<head><x-note></x-note>" + tag + "</head>", false},
		"after a second head":         {"<head></head><head>" + tag + "</head>", false},
		"escaped":                     {"<head>&lt;meta name=opensi-verify content=" + want + "&gt;</head>", false},
		"a value with more":           {"<head>" + meta(want+"0") + "</head>", false},
		"a cut value":                 {"<head>" + meta(want[:len(want)-1]) + "</head>", false},
		"the value without its start": {"<head>" + meta(strings.TrimPrefix(want, "opensi-verify=")) + "</head>", false},
		"no value":                    {"<head>" + meta("") + "</head>", false},
		"another name":                {`<head><meta name="opensi-verify2" content="` + want + `"></head>`, false},
		"as a property":               {`<head><meta property="opensi-verify" content="` + want + `"></head>`, false},
		"never closed":                {`<head><meta name="opensi-verify" content="` + want, false},
		"no page":                     {"", false},
		"only the value":              {want, false},
	} {
		if got := headHolds([]byte(tc.page), want); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestAnOwnerProvesItWithATagOnTheirHomePage(t *testing.T) {
	r := newRig(t)
	value := r.OwnerValue("acmebot.ai", hers)

	proves := func(name string, want bool, h http.HandlerFunc) {
		t.Helper()
		r.net.Site("acmebot.ai", h)

		if got := r.OwnedBy(bg, "acmebot.ai", hers); got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}

		if r.OwnedBy(bg, "acmebot.ai", his) {
			t.Errorf("%s: it helps another browser", name)
		}
	}

	proves("the tag", true, app200(meta(value)))
	proves("no tag", false, app200(""))
	proves("another visitor's value", false, app200(meta("opensi-verify="+strings.Repeat("0", 64))))
	proves("the value of another host", false, app200(meta(r.OwnerValue("otherbot.ai", hers))))
	proves("the value of a host under it", false, app200(meta(r.OwnerValue("app.acmebot.ai", hers))))
	proves("a page that is an error", false, func(w http.ResponseWriter, q *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		app200(meta(value))(w, q)
	})
	proves("only at another path", false, func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path == "/" {
			http.Redirect(w, q, "/ann", http.StatusFound)

			return
		}

		fmt.Fprint(w, "<head>"+meta(value)+"</head>")
	})

	// A redirect may lead to a page that anyone can write.
	r.net.Site("pages.acmebot.ai", app200(meta(value)))
	proves("on a page it redirects to", false, func(w http.ResponseWriter, q *http.Request) {
		http.Redirect(w, q, "https://pages.acmebot.ai/", http.StatusMovedPermanently)
	})

	for _, a := range r.net.Asked() {
		if strings.HasPrefix(a, "pages.") {
			t.Error("the redirect was followed")
		}
	}

	// Under "www.", which is the same site.
	r.net.Site("www.acmebot.ai", app200(meta(value)))
	proves("under www", true, app200(""))
}

func TestWhichNamesAnOwnerMayGive(t *testing.T) {
	r := newRig(t)

	for name, want := range map[string]NameProblem{
		"OpenAI": NameTaken, "openai": NameTaken, "0penAI": NameTaken, "Open AI": NameTaken, "Open-AI": NameTaken, "OpenA1": NameTaken,
		"OpenAl": NameTaken, "Opena": NameTaken, "O p e n A I": NameTaken, "My OpenAI App": NameTaken, "TheOpenAIHelper": NameTaken,
		"ChatGPT Support": NameTaken, "Chat GPT": NameTaken, "ChatGTP": NameTaken, "GPT": NameTaken, "GPT 5": NameTaken, "GPT5": NameTaken,
		"Cl4ude": NameTaken, "Claude Login": NameTaken, "C1aude": NameTaken, "Grok": NameTaken, "Gr0k": NameTaken, "Grok4": NameTaken,
		"GrokAI": NameTaken, "Notion": NameTaken, "Notion AI": NameTaken, "Cohere API": NameTaken, "PayPal": NameTaken, "Paypa1 Help": NameTaken,
		"OpenSI Health": NameTaken,
		// Accents, and letters that only look plain.
		"ÖpenÄI": NameTaken, "Öpeń ÄÎ": NameTaken, "Çłäudé": NameTaken, "Øpenaı": NameTaken, "O\u0338p\u0338enAI": NameTaken, "ºpenªi": NameTaken,
		"Pay\u0301Pa\u0301l": NameTaken, "Open\u0301\u0301\u0301AI": NameTaken,

		// Letters of other writings that pass for Latin ones, and Latin ones
		// drawn otherwise.
		"Op\u0435nai": NameSigns, "\u041epenAI": NameSigns, "\u039fpenAI": NameSigns, "\u0555penAI": NameSigns, "\uff2f\uff50\uff45\uff4e\uff21\uff29": NameSigns,
		"Ope\uff2eAI": NameSigns, "\U0001d40epenAI": NameSigns, "\u1d3cpenAI": NameSigns, "\u2102hatGPT": NameSigns, "C\u2113aude": NameSigns,
		"\u0251cme": NameSigns, "\u01c0cme": NameSigns, "\u13a2nbox": NameSigns,

		// What is not a name.
		"paypal.com": NameSigns, "www.paypal.com": NameSigns, "https://acme.com": NameSigns, "acme.com/login": NameSigns, "acmebot.ai.example.com": NameSigns,
		"Acme 🚀": NameSigns, "🚀": NameSigns, "Acme™": NameSigns, "<b>Acme</b>": NameSigns, "Acme\"": NameSigns, "{{.}}": NameSigns, "Acme (new)": NameSigns,
		"a@b": NameSigns, "Call 1-800": NameFine, "12345": NameSigns, "...": NameSigns, "&": NameSigns, "Acme\x00": NameSigns, "Acme\x1b[31m": NameSigns,
		"Acme\u202egnp": NameSigns, "\u2066Acme\u2069": NameSigns, "\u200fAcme": NameSigns, "Ac\u200bme": NameSigns, "Ac\u200dme": NameSigns,
		"Acme\ufeff": NameSigns, "Ac\u00adme": NameSigns, "Acme\ue000": NameSigns, "Acme ٣": NameSigns, "Acme\u2024com": NameSigns, "Acme。com": NameSigns,
		// Letters that nobody sees, and signs piled up on one.
		"\u3164": NameSigns, "\uffa0\uffa0": NameSigns, "\u115f": NameSigns, "Acme\u034f": NameSigns, "A" + strings.Repeat("\u0301", 4) + "cme": NameSigns,

		strings.Repeat("a", MaxName+1): NameLength, strings.Repeat("मे", 21): NameLength, "Acme\xff": NameLength, strings.Repeat("Acme ", 5000): NameLength,

		"": NameFine, "   \t\n": NameFine, "\u2003": NameFine,
		"MealMate": NameFine, "Café Bot": NameFine, "Cafe\u0301 Bot": NameFine, "मेरा ऐप": NameFine, "myapp.com": NameFine, "MyApp.com": NameFine,
		"Trợ lý Việt": NameFine, "Çiçek Rehberi": NameFine, "Łódź Guide": NameFine, "東京ガイド": NameFine, "コーヒー": NameFine, "커피 친구": NameFine,
		"رفيق السفر": NameFine, "חבר לדרך": NameFine, "ผู้ช่วยครัว": NameFine, "O'Brien & Co": NameFine, "O’Brien": NameFine, "Tulip-2+": NameFine,
		"Mia": NameFine, "Kai": NameFine, "Quiz 4 You!": NameFine, "Tulip AI": NameFine, strings.Repeat("a", MaxName): NameFine,
	} {
		got, problem := r.Name("myapp.com", name)
		if problem != want {
			t.Errorf("%+q: problem %d, want %d", name, problem, want)
		}

		if problem != NameFine && got != "" {
			t.Errorf("%+q was refused and given back as %q", name, got)
		}

		if problem == NameFine && got != squeeze(name) {
			t.Errorf("%+q became %q", name, got)
		}
	}
}

// A name with a dot is an address, and only the site's own may stand there.
func TestANameThatIsAnAddressIsTheSitesOwn(t *testing.T) {
	r := newRig(t)

	for _, tc := range []struct {
		host, name string
		want       NameProblem
	}{
		{"app.acmebot.ai", "app.acmebot.ai", NameFine},
		{"app.acmebot.ai", "acmebot.ai", NameFine},
		{"acmebot.ai", "app.acmebot.ai", NameSigns},
		{"acmebot.ai", "mebot.ai", NameSigns},
		{"acme.co.uk", "co.uk", NameSigns},
		{"acme.vercel.app", "acme.vercel.app", NameFine},
		{"acme.vercel.app", "vercel.app", NameSigns},
		{"acme.github.io", "github.io", NameSigns},
		{"acmebot.ai", "Acme v1.2", NameSigns},
	} {
		if _, got := r.Name(tc.host, tc.name); got != tc.want {
			t.Errorf("%q at %s: %d, want %d", tc.name, tc.host, got, tc.want)
		}
	}
}

// A reviewer looked at one name: that one stays, and no other comes with it.
func TestAReviewedNameStaysAndLetsNoOtherIn(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.add("acmebot.ai", visitor)
	r.Confirm(bg, "acmebot.ai")
	r.Keep(bg, "acmebot.ai", "Claude Monet Guide")

	if _, got := r.Name("acmebot.ai", "Claude Monet Guide"); got != NameFine {
		t.Errorf("the name a reviewer gave is refused: %d", got)
	}

	if _, got := r.Name("acmebot.ai", "ChatGPT"); got != NameTaken {
		t.Errorf("after a review any name is taken: %d", got)
	}
}

func TestWhatAnOwnerSaysOfTheirSite(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.add("acmebot.ai", visitor)

	slugs := []string{}
	for _, v := range r.cat.Services[:MaxUses+3] {
		slugs = append(slugs, v.Slug)
	}

	for name, tc := range map[string]struct{ picked, want []string }{
		"none":              {nil, nil},
		"one":               {slugs[:1], slugs[:1]},
		"twice":             {[]string{slugs[1], slugs[0], slugs[1], slugs[1]}, []string{slugs[1], slugs[0]}},
		"unknown ones":      {[]string{"", "nobody", "<script>", slugs[0] + " " + slugs[1], strings.ToUpper(slugs[0]), slugs[2], "../x"}, slugs[2:3]},
		"too many":          {slugs, slugs[:MaxUses]},
		"too many, doubled": {append(slices.Repeat(slugs[:1], 500), slugs...), slugs[:MaxUses]},
	} {
		if problem, ok := r.Say(bg, "acmebot.ai", " Meal  Mate ", tc.picked); problem != NameFine || !ok {
			t.Fatalf("%s: %d, %v", name, problem, ok)
		}

		p, _, _ := r.Page(bg, "acmebot.ai")
		if !slices.Equal(p.Uses, tc.want) || p.Name != "Meal Mate" {
			t.Errorf("%s: %q, %v, want %v", name, p.Name, p.Uses, tc.want)
		}

		if kept := r.repo.Sites[r.one("acmebot.ai").ID]; !slices.Equal(kept.Uses, tc.want) || kept.Name != "Meal Mate" {
			t.Errorf("%s: stored as %q, %v", name, kept.Name, kept.Uses)
		}
	}

	// A name that is refused changes nothing.
	r.Say(bg, "acmebot.ai", "Meal Mate", slugs)

	if problem, ok := r.Say(bg, "acmebot.ai", "ChatGPT", nil); problem != NameTaken || ok {
		t.Errorf("%d, %v", problem, ok)
	}

	if p, _, _ := r.Page(bg, "acmebot.ai"); p.Name != "Meal Mate" || len(p.Uses) != MaxUses {
		t.Errorf("a refused name changed the page: %+v", p)
	}

	if problem, ok := r.Say(bg, "acmebot.ai", "", nil); problem != NameFine || !ok {
		t.Errorf("%d, %v", problem, ok)
	}

	if p, _, _ := r.Page(bg, "acmebot.ai"); p.Name != "" || len(p.Uses) != 0 {
		t.Errorf("a name cannot be taken back: %+v", p)
	}

	if _, ok := r.Say(bg, "nobody-here.ai", "Mine", nil); ok || len(r.repo.Sites) != 1 {
		t.Error("a site without a page was given a name")
	}

	// The longest list there can be fits its column.
	longest := 0
	for _, v := range r.cat.Services {
		longest = max(longest, len(v.Slug)+1)
	}

	if longest*MaxUses > 500 {
		t.Errorf("%d services of the longest names do not fit in 500 bytes", MaxUses)
	}
}

func TestAConfirmedSiteIsStoredOnce(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.add("acmebot.ai", visitor)

	if p, _, _ := r.Page(bg, "acmebot.ai"); p.Owned {
		t.Error("a visitor's page is said to be its owner's")
	}

	r.Confirm(bg, "acmebot.ai")
	first := r.now()
	r.pass(time.Hour)
	r.Confirm(bg, "acmebot.ai")
	r.Confirm(bg, "nobody-here.ai")
	r.restart()

	if p, _, _ := r.Page(bg, "acmebot.ai"); !p.Owned || !r.one("acmebot.ai").OwnerAt.Equal(first) {
		t.Errorf("confirmed at %v, want %v", r.one("acmebot.ai").OwnerAt, first)
	}
}

// uses2 are two services of the catalog.
var uses2 = []string{"openai", "pinecone"}

// owner sends a site in as its owner, who has shown that it is theirs.
func (r *rig) owner(host, name string, uses []string, who Visitor) Result {
	r.t.Helper()

	got := r.OwnerAdds(bg, host, name, uses, who)
	if got.Outcome != Checking {
		return got
	}

	r.drain()

	return r.Look(host)
}

// Its owner's word settles what the home page's text does not say.
func TestAnOwnerAddsASiteWhoseTextSaysNothing(t *testing.T) {
	r := newRig(t)
	r.net.Site("mealmate.com", app200(""))
	r.wants(r.submit("mealmate.com"), DoesntFit)

	// With no service of the catalog they say nothing.
	for _, none := range [][]string{nil, {""}, {"nobody", "<b>"}} {
		r.wants(r.owner("mealmate.com", "MealMate", none, visitor), DoesntFit)
	}

	r.wants(r.owner("mealmate.com", "MealMate", uses2, visitor), Started)

	st := r.one("mealmate.com")
	if st.Fit != FitOwner || !st.owned() || st.Name != "MealMate" || !slices.Equal(st.Uses, uses2) || !st.busy {
		t.Errorf("%+v", st.Site)
	}

	r.restart()

	if p, _, _ := r.Page(bg, "mealmate.com"); !p.Owned || p.Name != "MealMate" || !slices.Equal(p.Uses, uses2) || p.Reviewed || p.Indexable {
		t.Errorf("after a restart: %+v", p)
	}
}

// Somebody asked a person in the version before: the owner's word is the answer.
func TestAnOwnersWordAnswersAnOpenQuestion(t *testing.T) {
	r := newRig(t)
	r.net.Site("mealmate.com", app200(""))
	r.wants(r.submit("mealmate.com"), DoesntFit)
	_ = r.repo.AskSiteReview(bg, "mealmate.com", store.ReviewFit, "is", r.now())
	r.restart()
	r.wants(r.Look("mealmate.com"), Checking)
	r.wants(r.owner("mealmate.com", "", uses2, visitor), Started)

	if len(r.repo.Reviews) != 0 {
		t.Errorf("the question is still on the list: %v", r.repo.Reviews)
	}
}

// What a person decided, or has to look at, an owner's word does not settle.
func TestAnOwnersWordHasItsLimits(t *testing.T) {
	r := newRig(t)
	for _, h := range []string{"mealmate.com", "tulipshop.com", "chatgtp.com", "nobot.ai", "app.nobot.ai", "harmbot.ai", "robotbot.ai"} {
		r.net.Site(h, page200("AI"))
	}

	// A name that looks like a known one waits, and nothing of it is shown.
	got := r.owner("chatgtp.com", "ChatGTP", uses2, visitor)
	r.wants(got, Held)

	if got.Why != waitOwner || !got.Until.IsZero() || r.has("chatgtp.com") {
		t.Errorf("%+v", got)
	}

	r.wants(r.owner("chatgtp.com", "", uses2, visitor), Held)
	r.Remove(bg, "chatgtp.com")
	r.wants(r.owner("chatgtp.com", "", uses2, visitor), SaidNo)

	// A review that ended with no.
	r.net.Site("tulipshop.com", app200(""))
	_ = r.repo.AskSiteReview(bg, "tulipshop.com", store.ReviewFit, "is", r.now())
	r.restart()
	r.Remove(bg, "tulipshop.com")
	r.wants(r.owner("tulipshop.com", "", uses2, visitor), DoesntFit)
	r.restart()
	r.wants(r.owner("tulipshop.com", "", uses2, visitor), DoesntFit)

	// An owner who said no takes that back first, for it and what is under it.
	r.OwnerStops(bg, "nobot.ai")
	r.wants(r.owner("nobot.ai", "", uses2, visitor), OwnerNo)
	r.wants(r.owner("app.nobot.ai", "", uses2, visitor), OwnerNo)

	// The safety filter, and a robots.txt that names us, come first here too.
	r.listed["harmbot.ai"] = true
	r.wants(r.owner("harmbot.ai", "", uses2, visitor), Refused)
	r.net.Site("robotbot.ai", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "User-agent: opensi-health\nDisallow: /\n")
	})
	r.wants(r.owner("robotbot.ai", "", uses2, other), OwnerNo)

	if len(r.repo.Sites) != 0 {
		t.Errorf("something started: %+v", r.repo.Sites)
	}

	// A site of the catalog, and one that has a page.
	r.wants(r.owner("docs.pinecone.io", "", uses2, other), AlreadyCatalog)
	r.wants(r.submit("mealmate.com", other), Started)
	r.wants(r.owner("mealmate.com", "Mine", uses2, other), Already)

	if st := r.one("mealmate.com"); st.owned() || st.Name != "" {
		t.Errorf("a page that was there was changed: %+v", st.Site)
	}
}

func TestAnOwnerKeepsToTheLimitsOfTheDay(t *testing.T) {
	r := newRig(t)
	r.net.Site("mealmate.com", app200(""))

	for i := range VisitorDay {
		h := fmt.Sprintf("bot%d-shop.ai", i)
		r.net.Site(h, app200(""))
		r.wants(r.owner(h, "", uses2, visitor), Started)
	}

	r.wants(r.owner("mealmate.com", "", uses2, visitor), LimitDay)

	r.o.Max = VisitorDay
	r.wants(r.owner("mealmate.com", "", uses2, other), FullSite)

	r.o.Max++
	r.wants(r.owner("mealmate.com", "", uses2, other), Started)
}

// The proof is for the name sent in. A home page under another name of the
// domain is judged as anybody's.
func TestAProofDoesNotCarryOverARedirect(t *testing.T) {
	lead := func(w http.ResponseWriter, q *http.Request) {
		http.Redirect(w, q, "https://app.mealmate.com/", http.StatusFound)
	}

	r := newRig(t)
	r.net.Site("mealmate.com", lead)
	r.net.Site("app.mealmate.com", app200(""))
	r.wants(r.owner("mealmate.com", "MealMate", uses2, visitor), DoesntFit)

	if len(r.repo.Sites) != 0 {
		t.Fatalf("started: %+v", r.repo.Sites)
	}

	r = newRig(t)
	r.net.Site("mealmate.com", lead)
	r.net.Site("app.mealmate.com", page200("Meals by AI"))

	got := r.owner("mealmate.com", "MealMate", uses2, visitor)
	r.wants(got, Started)

	if st := r.one("app.mealmate.com"); got.Site != "app.mealmate.com" || st.owned() || st.Name != "" || len(st.Uses) != 0 || st.Fit != FitTerms {
		t.Errorf("the proof went along: %+v", st.Site)
	}

	// Nor does it make room where the domain has its share.
	r = newRig(t)
	for i := range DomainHosts {
		h := fmt.Sprintf("s%d.mealmate.com", i)
		r.net.Site(h, page200("AI"))
		r.wants(r.submit(h, other), Started)
	}

	r.net.Site("go.mealmate.com", lead)
	r.net.Site("app.mealmate.com", page200("Meals by AI"))
	r.wants(r.owner("go.mealmate.com", "", uses2, visitor), FullDomain)
	r.wants(r.owner("app.mealmate.com", "", uses2, visitor), Started)
}

// A name that could not stand on the page is not brought in by adding it.
func TestAnOwnerCannotBringInANameByAdding(t *testing.T) {
	r := newRig(t)

	for i, name := range []string{"ChatGPT", "<b>x</b>", strings.Repeat("a", 90)} {
		h := fmt.Sprintf("meal%d.com", i)
		r.net.Site(h, app200(""))
		r.wants(r.owner(h, name, uses2, visitor), Started)

		if st := r.one(h); st.Name != "" || !st.owned() {
			t.Errorf("%q: %+v", name, st.Site)
		}
	}
}

// What the review list shows of a page is what its owner said.
func TestAReviewerSeesWhatAnOwnerSaid(t *testing.T) {
	r := newRig(t)
	r.net.Site("mealmate.com", app200(""))
	r.wants(r.owner("mealmate.com", "MealMate", uses2, visitor), Started)

	if ok, _ := r.Report(bg, "mealmate.com", "name", other); !ok {
		t.Fatal("a wrong name cannot be reported")
	}

	o := r.Overview()
	if len(o.New) != 1 || o.New[0].Name != "MealMate" || !slices.Equal(o.New[0].Uses, uses2) || o.New[0].Fit != FitOwner {
		t.Errorf("new: %+v", o.New)
	}

	if len(o.Open) != 1 || o.Open[0].Said != "name" || o.Open[0].Why != store.ReviewReport {
		t.Errorf("open: %+v", o.Open)
	}

	// Taking it down says no, and its owner's word does not bring it back.
	r.Remove(bg, "mealmate.com")
	r.wants(r.owner("mealmate.com", "MealMate", uses2, visitor), DoesntFit)
}
