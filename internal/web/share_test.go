package web

import (
	"image/color"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/wording"
)

// shares is every share image the site can draw: its own, with and without a
// reading, each service's and each incident's.
func shares(t *testing.T, w *Web, now time.Time) map[string]Share {
	t.Helper()

	s := w.Engine.Snapshot().Public()
	out := map[string]Share{"site, no data": w.shareOfSite(&engine.Snapshot{}, now)}
	names := []string{"site", "chatgpt"}

	for _, v := range s.Services {
		names = append(names, v.Def.Slug)
	}

	for _, i := range s.Incidents {
		names = append(names, "incident-"+idOf(i))
	}

	for _, n := range names {
		one, err := w.shareOf(s, n, now)
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}

		out[n] = one
	}

	return out
}

// The share image is text a person reads in a feed. All of it follows the
// wording rule, and all of it is drawn inside the margins: a long name is set
// smaller and a long title is broken into lines, never cut off by the edge.
func TestShareImagesFitAndSayTheRightWords(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	names := append(thirdParty(w), heroHeadline)
	ground := hexColor(shareGround)

	all := shares(t, w, now)
	if len(all) < 60 {
		t.Fatalf("only %d images were checked", len(all))
	}

	if got := all["chatgpt"]; got.Name != "ChatGPT" || got.Logo != "openai" {
		t.Errorf("ChatGPT's image is about %q with the logo of %q", got.Name, got.Logo)
	}

	long := strings.Repeat("Elevated error rates for some requests in several regions ", 6)
	all["long incident"] = Share{Name: strings.Repeat("Cloudflare AI Gateway ", 4), Logo: "cloudflare", Title: long, State: "Degraded performance", Status: status.Degraded, Line: long, At: now}
	all["long service"] = Share{Name: strings.Repeat("Cloudflare AI Gateway ", 4), State: "Major outage", Status: status.Major, Line: long, At: now}
	all["one long word"] = Share{Name: "X", Title: strings.Repeat("abcdefghij", 20), State: "Resolved", Status: status.Operational, At: now}

	for name, s := range all {
		if s.State == "" || s.Name+s.Title == "" {
			t.Errorf("%s: the image has no answer, or no subject: %+v", name, s)
		}

		if !strings.HasPrefix(name, "long") && !strings.HasPrefix(name, "one") && !strings.HasPrefix(name, "incident-") {
			for _, text := range []string{s.Name, s.Title, s.State, s.Line} {
				for _, slip := range wording.Slips(text, names...) {
					t.Errorf("%s says %q", name, slip)
				}
			}
		}

		img := w.drawShare(s)
		if b := img.Bounds(); b.Dx() != 1200 || b.Dy() != 630 {
			t.Fatalf("%s is %v, want 1200x630", name, b)
		}

		blank := func(x0, y0, x1, y1 int) bool {
			for y := y0; y < y1; y++ {
				for x := x0; x < x1; x++ {
					if img.RGBAAt(x, y) != ground {
						return false
					}
				}
			}

			return true
		}

		// A letter's own curve may stand a few points over the line.
		if !blank(shareRight+6, 0, shareWidth, shareHeight) || !blank(0, 0, shareLeft-6, shareHeight) || !blank(0, 595, shareWidth, shareHeight) || !blank(0, 0, shareWidth, 50) {
			t.Errorf("%s: something is drawn outside the margins", name)
		}
	}
}

// The site's image says how many services have a problem, and shows those
// first, each with the shape of its status. One that is switched off is not
// shown.
func TestTheSitesShareImageShowsWhatIsDownFirst(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := *w.Engine.Snapshot().Public()

	v := s.Service("openrouter")
	was := *v
	was.Status = status.Major

	for i, one := range s.Services {
		if one == v {
			s.Services = append(append(append([]*engine.Service{}, s.Services[:i]...), &was), s.Services[i+1:]...)
		}
	}

	got := w.shareOfSite(&s, now)
	if len(got.Logos) != shareRow {
		t.Fatalf("%d logos, want %d", len(got.Logos), shareRow)
	}

	if got.Logos[0] != (ShareLogo{"openrouter", status.Major}) {
		t.Errorf("the first logo is %+v, want the service that is down", got.Logos[0])
	}

	seen := map[string]bool{}
	for _, l := range got.Logos {
		if seen[l.Name] {
			t.Errorf("%s is shown twice", l.Name)
		}

		seen[l.Name] = true
	}

	w.logos["openrouter"], w.logos["openai"] = false, false
	for _, l := range w.shareOfSite(&s, now).Logos {
		if l.Name == "openrouter" || l.Name == "openai" {
			t.Errorf("the logo of %s is switched off and shown", l.Name)
		}
	}

	if w.readLogo("openai") != nil {
		t.Error("a logo that is switched off is read")
	}
}

// An incident's image goes by the provider's own title, and says whether the
// incident is over. A title in letters our font doesn't have is not drawn as
// empty boxes.
func TestAnIncidentsShareImage(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := w.Engine.Snapshot().Public()
	v := s.Service("openai")

	open := &incident.Incident{ID: 1, ServiceID: v.Def.ID, Service: "openai", ServiceName: v.Def.Name, StartedAt: now.Add(-time.Hour), Severity: status.Major, Current: status.Partial}
	open.Detail.Source, open.Detail.OfficialTitle = incident.SourceOfficial, "Elevated errors in ChatGPT"

	got := w.shareOfIncident(s, open, now)
	if got.Title != "Elevated errors in ChatGPT" || got.State != "Partial outage" || got.Status != status.Partial || !strings.HasPrefix(got.Line, "Since ") || got.Logo != "openai" {
		t.Errorf("an open incident says %+v", got)
	}

	over := *open
	over.ResolvedAt = now.Add(-30 * time.Minute)

	if got := w.shareOfIncident(s, &over, now); got.State != "Resolved" || got.Status != status.Operational || !strings.Contains(got.Line, "lasted 30 min") {
		t.Errorf("one that is over says %+v", got)
	}

	over.Detail.OfficialTitle = "服务异常"
	if got := w.shareOfIncident(s, &over, now); strings.Contains(got.Title, "服") || got.Title == "" {
		t.Errorf("a title in another script is drawn as %q", got.Title)
	}
}

// Every page names one image for all sites, with its size and its words, and
// the image answers. Its address changes with the status and the hour, so that
// a site that kept the last picture asks for the new one.
func TestPagesSayWhatTheirShareImageIs(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	paths := map[string]string{"/": "site", "/pricing": "site", "/status/openai": "openai", "/is-chatgpt-down": "chatgpt"}

	if inc := w.Engine.Snapshot().Public().Incidents; len(inc) > 0 {
		paths["/incidents/"+idOf(inc[0])] = "incident-" + idOf(inc[0])
	}

	for path, name := range paths {
		body := page(t, w, path)

		og := meta(body, `<meta property="og:image" content="([^"]*)"`)
		if u, err := url.Parse(og); err != nil || u.Path != "/og/"+name+".png" || !strings.HasPrefix(u.Query().Get("v"), now.UTC().Format("2006010215")+"-") {
			t.Errorf("%s: og:image is %q, want /og/%s.png of this hour", path, og, name)
		}

		mustHave(t, path, body, `<meta property="og:image:width" content="1200">`, `<meta property="og:image:height" content="630">`, `<meta name="twitter:card" content="summary_large_image">`)

		alt := meta(body, `<meta property="og:image:alt" content="([^"]*)"`)
		if alt == "" || alt != meta(body, `<meta name="twitter:image:alt" content="([^"]*)"`) {
			t.Errorf("%s: the image's words are %q", path, alt)
		}

		if title := meta(body, `<meta property="og:title" content="([^"]*)"`); title == "" || strings.Contains(title, "OpenSI") {
			t.Errorf("%s: the title of a shared link is %q: the site's name stands beside it already", path, title)
		}

		if r := do(t, w.og, in{path: map[string]string{"slug": name}}); r.code != 200 || !strings.HasPrefix(r.body, "\x89PNG") {
			t.Errorf("/og/%s.png answers %d", name, r.code)
		}
	}

	if hexColor("#dd6424") != (color.RGBA{221, 100, 36, 255}) {
		t.Error("a colour is read wrong")
	}
}

func idOf(i *incident.Incident) string { return strings.TrimPrefix(incidentPath(i), "/incidents/") }
