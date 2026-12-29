package web

import (
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"
)

// signUp puts one sponsor's sign up, for operators and everybody else alike.
func signUp(w *Web, name string) {
	w.Sponsors = func(bool) SponsorSpot {
		return SponsorSpot{Open: true, Signs: []SponsorSign{NewSponsorSign(name, "https://acme.com", "/sponsor/logo/aa.png", time.Unix(1800000000, 0), 2)}}
	}
}

// somebody is a person on the free plan: every page is made for
// them, and none comes out of the cache that visitors share.
var somebody = map[string]string{"Cookie": "opensi_session=x"}

// sponsored is a site whose pages are made anew each time for somebody.
func sponsored(t *testing.T) *Web {
	w, _ := site(t)
	w.SessionCookie = "opensi_session"
	w.Viewer = func(*gofr.Context) Viewer { return Viewer{SignedIn: true} }

	return w
}

// The sign is on the home page and nowhere else: as data for the city, as one
// plain line for whoever has no picture, with a link that says it is paid for,
// and with the way to ask for one.
func TestTheSponsorIsOnTheHomePageAlone(t *testing.T) {
	w := sponsored(t)
	plain := do(t, w.home, in{header: somebody}).body

	signUp(w, `Acme </script><b>"Co"`)

	home := do(t, w.home, in{header: somebody}).body

	for _, want := range []string{
		`id="city-sponsor">[{"n":"Acme \u003c/script\u003e\u003cb\u003e\"Co\"","u":"https://acme.com","i":"/sponsor/logo/aa.png","t":1800000000,"k":2}]</script>`,
		`Sponsor: <a href="https://acme.com" target="_blank" rel="sponsored noopener">Acme &lt;/script&gt;&lt;b&gt;&#34;Co&#34;</a>`,
		`href="/sponsor"`,
	} {
		if !strings.Contains(home, want) {
			t.Errorf("the home page lacks %s", want)
		}
	}

	// It takes nothing off the page and moves nothing on it.
	for _, line := range strings.Split(plain, "\n") {
		if !strings.Contains(home, strings.TrimSpace(line)) {
			t.Errorf("with a sponsor the home page has lost: %.200s", line)
		}
	}

	for name, body := range map[string]string{
		"tools": do(t, w.tools, in{header: somebody}).body, "fastest": do(t, w.fastest, in{header: somebody}).body, "about": do(t, w.static_("about"), in{header: somebody}).body,
		"sign in": do(t, func(ctx *gofr.Context) (any, error) {
			return w.Page(ctx, "app_signin", map[string]any{"Title": "Sign in"})
		}, in{header: somebody}).body,
	} {
		if strings.Contains(body, "acme.com") || strings.Contains(body, "city-sponsor") {
			t.Errorf("%s shows the sponsor", name)
		}
	}
}

// Three signs are three links in one line.
func TestThreeSponsorsAreNamed(t *testing.T) {
	w := sponsored(t)
	w.Sponsors = func(bool) SponsorSpot {
		until := time.Unix(1800000000, 0)

		return SponsorSpot{Signs: []SponsorSign{NewSponsorSign("Acme", "https://acme.com", "/a.png", until, 0), NewSponsorSign("Beta", "https://beta.dev", "/b.png", until, 1), NewSponsorSign("Gamma", "https://gamma.io", "/c.png", until, 2)}}
	}

	mustHave(t, "/", do(t, w.home, in{header: somebody}).body, `Sponsors: <a href="https://acme.com" target="_blank" rel="sponsored noopener">Acme</a>, <a href="https://beta.dev" target="_blank" rel="sponsored noopener">Beta</a>, <a href="https://gamma.io" target="_blank" rel="sponsored noopener">Gamma</a></p>`)
}

// Without the feature, and to a viewer without ads, the home page is what it
// was: no sign, no button, no word of it.
func TestWhoSeesNoSponsor(t *testing.T) {
	w := sponsored(t)
	plain := do(t, w.home, in{header: somebody}).body

	w.Sponsors = func(bool) SponsorSpot { return SponsorSpot{} }
	if do(t, w.home, in{header: somebody}).body != plain {
		t.Error("with nothing to sell and nobody up the home page is another one")
	}

	signUp(w, "Acme")

	for _, v := range []struct {
		who  Viewer
		sees bool
	}{
		{Viewer{SignedIn: true}, true},
		{Viewer{SignedIn: true, NoAds: true}, false},
		{Viewer{SignedIn: true, NoAds: true, Admin: true}, true},
	} {
		w.Viewer = func(*gofr.Context) Viewer { return v.who }

		body := do(t, w.home, in{header: somebody}).body
		if got := strings.Contains(body, "city-sponsor") || strings.Contains(body, `href="/sponsor"`); got != v.sees {
			t.Errorf("%+v sees the sponsor: %v, want %v", v.who, got, v.sees)
		}
	}
}

// The terms, the refund policy, the privacy page and the sitemap speak of the
// sign only while it can be bought.
func TestThePagesOfLawSpeakOfTheSignWhileItIsSold(t *testing.T) {
	w := sponsored(t)
	w.MakerName, w.ContactEmail, w.Seller = "Ada Example", "ada@example.org", "Ada Example, an individual in India"

	for _, sold := range []bool{false, true} {
		w.Sponsors = func(bool) SponsorSpot { return SponsorSpot{Open: sold} }

		for name, body := range map[string]string{
			"terms": do(t, w.static_("terms"), in{header: somebody}).body, "refund": do(t, w.static_("refund"), in{header: somebody}).body, "privacy": do(t, w.static_("privacy"), in{header: somebody}).body,
		} {
			if got := strings.Contains(body, `id="sponsor"`); got != sold {
				t.Errorf("sold %v: %s speaks of the sign: %v", sold, name, got)
			}
		}

		if got := strings.Contains(do(t, w.sitemap, in{url: "/sitemap.xml", header: somebody}).body, "/sponsor<"); got != sold {
			t.Errorf("sold %v: the sitemap has /sponsor: %v", sold, got)
		}
	}
}

// The pages of law say what becomes of a sign that stays dark, and when we look
// at a website.
func TestThePagesOfLawAgreeAboutADarkSign(t *testing.T) {
	w := sponsored(t)
	w.MakerName, w.ContactEmail, w.Seller = "Ada Example", "ada@example.org", "Ada Example, an individual in India"
	w.Sponsors = func(bool) SponsorSpot { return SponsorSpot{Open: true} }

	for name, want := range map[string]string{
		"refund":  "When we could not check it, the dark days are paid back too.",
		"terms":   "After three dark days it is over, and the unused days are paid back, with the dark days too when we could not check it.",
		"privacy": "every hour while it fails our check or we could not check it, and once more before it goes up.",
	} {
		if body := do(t, w.static_(name), in{header: somebody}).body; !strings.Contains(body, want) {
			t.Errorf("%s lacks %q", name, want)
		}
	}
}
