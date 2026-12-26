package sponsor

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/image/draw"

	"github.com/opensi-health/opensi-health/internal/netguard"
)

// fakeWeb answers by address. The filter knows harmful names.
type fakeWeb struct {
	pages   map[string]netguard.Answer
	harmful string
}

func (w fakeWeb) Get(_ context.Context, address string, _ netguard.Ask) netguard.Answer {
	u, _ := url.Parse(address)

	if u.Hostname() == "family.cloudflare-dns.com" {
		if u.Query().Get("name") == w.harmful {
			return netguard.Answer{Code: 200, Body: []byte(`{"Status":0,"Answer":[{"data":"0.0.0.0"}]}`)}
		}

		return netguard.Answer{Code: 200, Body: []byte(`{"Status":0}`)}
	}

	a, ok := w.pages[address]
	if !ok {
		return netguard.Answer{Reason: netguard.NoName}
	}

	if a.Host == "" {
		a.Host = u.Hostname()
	}

	return a
}

func checker(w fakeWeb) *Checker {
	return NewChecker(Checker{
		Ask: w,
		Tracked: func(host string) (string, bool, bool) {
			return "OpenAI", host == "openai.com", strings.Contains(host, "openai")
		},
		Named: func(name, _ string) (string, bool) { return "OpenAI", letters(name) == "openai" },
		Logos: func() map[string][]Mark { return nil },
	})
}

func page(head, body string) netguard.Answer {
	return netguard.Answer{Code: 200, Type: "text/html; charset=utf-8", Body: []byte("<html><head>" + head + "</head><body>" + body + "</body></html>")}
}

const honest = "<title>Acme: tools for teams</title>"

func TestWhichWebsitesPass(t *testing.T) {
	w := fakeWeb{harmful: "bad.com", pages: map[string]netguard.Answer{
		"https://acme.com":          page(honest, "<p>We make tools.</p>"),
		"https://acme.com/en":       page(honest, "<p>We make tools.</p>"),
		"https://bad.com":           page(honest, "<p>We make tools.</p>"),
		"https://moved.com":         {Code: 301, Next: "https://acme.com/en?utm=1"},
		"https://hop.com":           page(`<meta http-equiv="refresh" content="0; url='https://acme.com'">`, ""),
		"https://sly.com":           {Code: 302, Next: "https://openai.com/x"},
		"https://chatty.com":        {Code: 302, Next: "https://discord.gg/abc"},
		"https://loop.com":          {Code: 302, Next: "https://pool.com"},
		"https://pool.com":          {Code: 302, Next: "https://loop.com"},
		"https://plain.com":         {Code: 302},
		"https://wall.com":          {Code: 403, Challenged: true},
		"https://gone.com":          {Code: 404},
		"https://empty.com":         page("", `<div id="root"></div><script>var words = "a lot of words in a script";</script>`),
		"https://slow.com":          {Reason: netguard.Stopped},
		"https://spin.com":          page("<title>Spin Casino</title>", "<p>Play for money now.</p>"),
		"https://spin.com/about":    page("<title>About Spin</title>", "<p>We are a team of forty.</p>"),
		"https://long.com":          {Code: 301, Next: "https://acme.com/" + strings.Repeat("a", 300)},
		"https://app.acme.com":      {Code: 200, Host: "www.acme.com", At: "https://www.acme.com/?from=app"},
		"https://www.acme.com":      page(honest, "<p>We make tools.</p>"),
		"https://openaicredits.com": page(honest, "<p>We make tools.</p>"),
	}}

	for address, c := range map[string]struct {
		url   string
		fault Fault
		says  string
	}{
		"https://acme.com":          {url: "https://acme.com"},
		"https://moved.com":         {url: "https://acme.com/en"},
		"https://hop.com":           {url: "https://acme.com"},
		"https://bad.com":           {fault: Refused, says: "harmful"},
		"https://sly.com":           {fault: Refused, says: "We track OpenAI"},
		"https://chatty.com":        {fault: Refused, says: "a chat"},
		"https://loop.com":          {fault: Closed, says: "from one website to the next"},
		"https://plain.com":         {fault: Closed, says: "isn’t a public website"},
		"https://wall.com":          {fault: Closed, says: "turned our check away"},
		"https://gone.com":          {fault: Closed, says: "(404)"},
		"https://empty.com":         {fault: Closed, says: "no words"},
		"https://none.com":          {fault: Closed, says: "We can’t open none.com"},
		"https://slow.com":          {fault: Closed, says: "too long"},
		"https://spin.com/about":    {fault: Refused, says: "gambling"},
		"https://long.com":          {fault: Refused, says: "over 300"},
		"https://app.acme.com":      {url: "https://www.acme.com"},
		"https://spin.com":          {fault: Refused, says: "gambling"},
		"https://openaicredits.com": {fault: Refused, says: "has the name of OpenAI"},
	} {
		site, p := checker(w).Look(context.Background(), address)

		switch {
		case p == nil && (c.fault != 0 || site.URL != c.url):
			t.Errorf("%s passed as %s", address, site.URL)
		case p != nil && (p.Fault != c.fault || !strings.Contains(p.Text, c.says)):
			t.Errorf("%s: %d %s", address, p.Fault, p.Text)
		}
	}
}

// Many people can have a page at one host. Only its home page says whose it is.
func TestAPageOfSomebodyIsNotTheWebsite(t *testing.T) {
	tag := OwnerTag("opensi-verify=abc")
	w := fakeWeb{pages: map[string]netguard.Answer{
		"https://university.edu/~ann": page(honest+tag, "<p>The University has a page of mine.</p>"),
		"https://university.edu":      page("<title>University</title>", "<p>Study with us, on the hill.</p>"),
	}}

	site, p := checker(w).Look(context.Background(), "https://university.edu/~ann")
	if p != nil || site.Holds("opensi-verify=abc") {
		t.Errorf("a page of somebody's speaks for the website, or not even passes: %v", p)
	}

	w.pages["https://university.edu"] = page("<title>University</title>"+tag, "<p>Study with us, on the hill.</p>")

	if site, p = checker(w).Look(context.Background(), "https://university.edu/~ann"); p != nil || !site.Holds("opensi-verify=abc") || site.URL != "https://university.edu/~ann" {
		t.Errorf("the tag on the home page: %+v, %v", site.URL, p)
	}

	// A home page of another host shows nothing of this one.
	w.pages["https://university.edu"] = netguard.Answer{Code: 302, Next: "https://other.edu"}
	w.pages["https://other.edu"] = page("<title>Other</title>"+tag, "<p>Study with us, on the hill.</p>")

	if site, p = checker(w).Look(context.Background(), "https://university.edu/~ann"); p != nil || site.Holds("opensi-verify=abc") || checker(w).NameProblem(site, "Other") == nil {
		t.Errorf("the home page of another host counts: %v", p)
	}
}

func TestWhatAPageCallsItself(t *testing.T) {
	for head, want := range map[string]string{
		`<meta property="og:site_name" content="Acme Tools">` + honest: "Acme Tools",
		`<title>Build faster | Acme</title>`:                           "Acme",
		`<title>Acme – the tool</title>`:                               "Acme",
		`<title>The best tool there is for teams</title>`:              "Acme",
	} {
		site, p := checker(fakeWeb{pages: map[string]netguard.Answer{"https://www.acme.com": page(head, "<p>We make tools for teams.</p>")}}).Look(context.Background(), "https://www.acme.com")
		if p != nil || site.Name != want {
			t.Errorf("%s: %q, %v", head, site.Name, p)
		}
	}
}

func TestANameHasToStandOnThePage(t *testing.T) {
	c := checker(fakeWeb{pages: map[string]netguard.Answer{"https://acme.com": page("<title>Zoë &amp; Söhne 株式会社</title>", "<p>Made by Acme, for teams.</p>")}})

	site, p := c.Look(context.Background(), "https://acme.com")
	if p != nil {
		t.Fatal(p)
	}

	for name, ok := range map[string]bool{"Acme": true, "ACME": true, "Zoë & Söhne": true, "株式会社": true, "Globex": false, "Open AI": false, "!!": false} {
		if p := c.NameProblem(site, name); (p == nil) != ok {
			t.Errorf("%q: %v", name, p)
		}
	}
}

func drawn(side int, on color.Color) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, side, side))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(side/4, side/3, side*3/4, side*2/3), image.NewUniform(on), image.Point{}, draw.Src)

	var b bytes.Buffer
	_ = png.Encode(&b, img)

	return b.Bytes()
}

// ico puts pictures into a favicon.ico.
func ico(files ...[]byte) []byte {
	out := []byte{0, 0, 1, 0, byte(len(files)), 0}
	at := 6 + 16*len(files)

	for _, f := range files {
		e := make([]byte, 16)
		binary.LittleEndian.PutUint32(e[8:], uint32(len(f)))
		binary.LittleEndian.PutUint32(e[12:], uint32(at))
		out = append(out, e...)
		at += len(f)
	}

	return append(out, bytes.Join(files, nil)...)
}

func TestTheLogoAWebsiteDeclares(t *testing.T) {
	small, large, red := drawn(48, color.Black), drawn(256, color.Black), drawn(300, color.NRGBA{200, 0, 0, 255})
	is := func(file []byte) string {
		b, err := Logo(file)
		if err != nil {
			t.Fatal(err)
		}

		return string(b)
	}

	for name, c := range map[string]struct {
		head  string
		files map[string][]byte
		want  string
	}{
		"the larger icon":    {`<link rel="icon" sizes="48x48" href="/s.png"><link rel="shortcut icon" sizes="256x256" href="/l.png">`, map[string][]byte{"/s.png": small, "/l.png": large}, is(large)},
		"an apple icon":      {`<link rel="apple-touch-icon" href="/a.png">`, map[string][]byte{"/a.png": large}, is(large)},
		"none declared":      {``, map[string][]byte{"/apple-touch-icon.png": large}, is(large)},
		"inside favicon.ico": {``, map[string][]byte{"/favicon.ico": ico(small, large)}, is(large)},
		"for search engines": {`<script type="application/ld+json">{"@graph":[{"@type":"Organization","logo":{"url":"/o.png"}}]}</script>`, map[string][]byte{"/o.png": red}, is(red)},
		"too small":          {`<link rel="icon" sizes="256x256" href="/s.png">`, map[string][]byte{"/s.png": small}, ""},
		"an SVG alone":       {`<link rel="icon" type="image/svg+xml" href="/l.svg">`, map[string][]byte{"/l.svg": []byte("<svg/>")}, ""},
		"a broken case":      {``, map[string][]byte{"/favicon.ico": {0, 0, 1, 0, 9, 0, 1}}, ""},
	} {
		w := fakeWeb{pages: map[string]netguard.Answer{"https://acme.com": page(honest+c.head, "<p>We make tools.</p>")}}
		for path, b := range c.files {
			w.pages["https://acme.com"+path] = netguard.Answer{Code: 200, Body: b}
		}

		k := checker(w)

		site, p := k.Look(context.Background(), "https://acme.com")
		if p != nil {
			t.Fatal(p)
		}

		if got := k.FindLogo(context.Background(), site); string(got) != c.want {
			t.Errorf("%s: %d bytes, want %d", name, len(got), len(c.want))
		}
	}
}

func TestWhoseMailProvesAWebsite(t *testing.T) {
	for _, c := range []struct {
		email, host string
		want        bool
	}{
		{"admin@acme.com", "acme.com", true}, {"administrator@acme.com", "acme.com", true}, {"webmaster@acme.com", "acme.com", true}, {"hostmaster@acme.com", "acme.com", true}, {"postmaster@acme.com", "acme.com", true},
		{"ann@acme.com", "acme.com", false}, {"info@acme.com", "acme.com", false}, {"admin+x@acme.com", "acme.com", false}, {"admin@acme.com", "www.acme.com", true}, {"Admin@ACME.com", "app.eu.acme.com", true}, {"admin@eu.acme.com", "app.eu.acme.com", true},
		{"admin@acme.co.uk", "shop.acme.co.uk", true}, {"admin@mail.acme.com", "acme.com", false}, {"admin@eu.acme.com", "acme.com", false}, {"admin@acme.com", "acme.com.evil.net", false},
		{"admin@evilacme.com", "acme.com", false}, {"admin@co.uk", "acme.co.uk", false}, {"admin@gmail.com", "gmail.com", false}, {"admin@vercel.app", "acme.vercel.app", false},
		{"admin@acme.vercel.app", "acme.vercel.app", false}, {"admin@medium.com", "acme.medium.com", false}, {"nobody", "acme.com", false}, {"", "acme.com", false},
	} {
		if got := MailProves(c.email, c.host); got != c.want {
			t.Errorf("%s for %s: %v", c.email, c.host, got)
		}
	}
}

func TestBannedKinds(t *testing.T) {
	for _, c := range []struct{ title, about, text, want string }{
		{"Spin Casino", "", "", "gambling"},
		{"Poker rooms", "", "", "gambling"},
		{"Big wins", "", "Free bets, slots and roulette", "gambling"},
		{"A card game", "Build a deck in this poker game", "No bets", ""},
		{"Acme Wallet", "Keep your bitcoin safe", "", "crypto"},
		{"Payments", "Payments for the internet", "Cards, wallets and crypto. Stablecoins too.", ""},
		{"Yield", "", "Staking, DeFi and airdrops", "crypto"},
		{"The Green Party", "", "", "politics"},
		{"Ann for all", "", "Not authorized by any candidate or committee", "politics"},
		{"Voting software", "Run elections online", "Ballots for clubs. Candidates sign up.", ""},
		{"Free porn", "", "", "adult content"},
		{"A cryptography library", "Encrypt your data", "Betterment for alphabets", ""},
	} {
		if got := Banned(c.title, c.about, c.text); got != c.want {
			t.Errorf("%q: %q, want %q", c.title, got, c.want)
		}
	}
}

// A copy of a logo of this site is found in another size, on another ground and
// with its colors turned round. Two of different companies are not one.
func TestACopiedLogoIsFound(t *testing.T) {
	marks := map[string][]Mark{}

	for _, name := range []string{"openai", "mistral", "groq", "cohere", "github", "slack"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "web", "static", "logos", name+".webp"))
		if err != nil {
			continue
		}

		marks[name] = LogoMarks(b)

		src, _ := formatOf(b)

		img, err := src.decode(b)
		if err != nil {
			t.Fatal(err)
		}

		large := image.NewNRGBA(image.Rect(0, 0, 500, 500))
		draw.CatmullRom.Scale(large, large.Bounds(), img, img.Bounds(), draw.Src, nil)

		turned := image.NewNRGBA(large.Bounds())
		for i := range large.Pix {
			turned.Pix[i] = 255 - large.Pix[i]
			if i%4 == 3 {
				turned.Pix[i] = 255
			}
		}

		wide := image.NewNRGBA(image.Rect(0, 0, 900, 800))
		draw.Draw(wide, wide.Bounds(), image.White, image.Point{}, draw.Src)
		draw.Draw(wide, image.Rect(200, 100, 700, 600), large, image.Point{}, draw.Over)

		for how, img := range map[string]image.Image{"larger": large, "turned": turned, "on a wide ground": wide} {
			var f bytes.Buffer
			_ = png.Encode(&f, img)

			logo, err := Logo(f.Bytes())
			if err != nil {
				t.Fatal(err)
			}

			if !Copied(LogoMarks(logo), marks[name]) {
				t.Errorf("%s, %s, is not found", name, how)
			}
		}
	}

	if len(marks) < 4 {
		t.Fatalf("only %d logos are there", len(marks))
	}

	for a := range marks {
		for b := range marks {
			if a != b && Copied(marks[a], marks[b]) {
				t.Errorf("%s is taken for %s", a, b)
			}
		}
	}
}

// The website of an order stays at its domain. That is told when it leads away,
// before anything is asked about where it leads.
func TestAnOrdersWebsiteStaysAtItsDomain(t *testing.T) {
	for how, moved := range map[string]netguard.Answer{
		"a redirect": {Code: 301, Next: "https://other.com"},
		"a refresh":  page(honest+`<meta http-equiv="refresh" content="0; url=https://other.com">`, ""),
	} {
		w := &askedWeb{fakeWeb: fakeWeb{pages: map[string]netguard.Answer{"https://acme.com": moved, "https://other.com": page(honest, "<p>We make tools.</p>")}}}
		c := checker(w.fakeWeb)
		c.Ask = w

		for name, look := range map[string]func(context.Context, string) (Site, *Problem){"Still": c.Still, "Again": c.Again} {
			w.asked = nil

			_, p := look(context.Background(), "https://acme.com")
			if p == nil || p.Fault != Refused || p.Text != "acme.com leads to another website now, other.com." {
				t.Errorf("%s, %s: %v", how, name, p)
			}

			if got := strings.Join(w.asked, " "); strings.Contains(got, "other.com") {
				t.Errorf("%s, %s: asked %s", how, name, got)
			}
		}

		// Who asks for the first time may type an address that leads elsewhere.
		if site, p := c.Look(context.Background(), "https://acme.com"); p != nil || site.Host != "other.com" {
			t.Errorf("%s: %v %v", how, site.Host, p)
		}
	}
}

type askedWeb struct {
	fakeWeb
	asked []string
}

func (w *askedWeb) Get(ctx context.Context, address string, a netguard.Ask) netguard.Answer {
	w.asked = append(w.asked, address)

	return w.fakeWeb.Get(ctx, address, a)
}

func TestAHostThatIsTooLongIsNotRead(t *testing.T) {
	c := checker(fakeWeb{})
	c.Tracked = func(string) (string, bool, bool) {
		t.Error("it was read")

		return "", false, false
	}

	for _, host := range []string{strings.Repeat("a.", 10) + "com", strings.Repeat(strings.Repeat("a", 60)+".", 4) + "abcdefghij.com"} {
		if _, p := c.Look(context.Background(), "https://"+host); p == nil || p.Fault != Refused || !strings.Contains(p.Text, "too long") {
			t.Errorf("%d: %v", len(host), p)
		}
	}
}
