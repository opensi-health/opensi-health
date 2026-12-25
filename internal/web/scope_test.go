package web

import (
	"encoding/xml"
	"regexp"
	"strings"
	"testing"
)

// A status page does not report every product its service is asked about:
// Google reports the Gemini app, not the Gemini API, and status.x.ai is read
// for the Grok API, not the Grok app. No name, product line or answer of the
// site claims the product the source leaves out.

func sitemapPaths(t *testing.T, w *Web) []string {
	t.Helper()

	var doc struct {
		URLs []struct {
			Loc string `xml:"loc"`
		} `xml:"url"`
	}

	if err := xml.Unmarshal([]byte(do(t, w.sitemap, in{}).body), &doc); err != nil {
		t.Fatal(err)
	}

	var out []string
	for _, u := range doc.URLs {
		out = append(out, strings.TrimPrefix(u.Loc, w.BaseURL))
	}

	return out
}

func TestNoPageClaimsAProductItsSourceExcludes(t *testing.T) {
	t.Parallel()

	for name, f := range map[string]fixture{
		"official page only": {unmeasured: []string{"gemini-api", "xai"}},
		"with our own calls": {},
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := seoSiteFrom(t, f)
			cat := w.Config.Get().Catalog

			paths := append(sitemapPaths(t, w), "/llms.txt")
			checked := 0

			for _, s := range cat.Services {
				if s.Official == nil || s.Official.Excludes == nil {
					continue
				}

				checked++
				ex := s.Official.Excludes

				for _, said := range []string{s.Name, s.ShortName(), s.Product} {
					if strings.Contains(strings.ToLower(said), strings.ToLower(ex.Name)) {
						t.Errorf("%s: %q names %q, which its official page does not report", s.Slug, said, ex.Name)
					}
				}

				if s.Official.Covers == "" {
					t.Errorf("%s: excludes %q and does not say what it covers", s.Slug, ex.Name)
				}

				slugs := append([]string{s.Slug}, s.Aliases...)
				for _, n := range s.Also {
					slugs = append(slugs, n.Slug)
				}

				for _, slug := range slugs {
					paths = append(paths, "/is-"+slug+"-down")
				}
			}

			if checked < 2 {
				t.Fatalf("only %d services exclude a product", checked)
			}

			for _, s := range cat.Services {
				if s.Official == nil || s.Official.Excludes == nil {
					continue
				}

				ex := s.Official.Excludes
				n := regexp.QuoteMeta(ex.Name)
				claim := regexp.MustCompile(`(?i)((no|yes|partly): (the )?` + n + `\b|(no|yes), (the )?` + n + `\b|\b` + n + ` (is working|is down|is degraded|has a partial))`)

				// With our own calls to the product, its answer is ours to give.
				ours := f.unmeasured == nil && ex.Called

				for _, path := range paths {
					body := fetch(t, w, path).body
					if m := claim.FindString(visible(body) + " " + body); m != "" && !ours {
						t.Errorf("%s claims %q", path, m)
					}

					for _, never := range []string{"Gemini API and the Gemini app", "Google Gemini is working", "Grok is xAI’s app. This is xAI’s status"} {
						if strings.Contains(visible(body), never) {
							t.Errorf("%s says %q", path, never)
						}
					}
				}
			}
		})
	}
}

// The API's "is it down" page does not answer from the app's status page. It
// says the API's status cannot be seen, and links the app's page.
func TestTheAPIPageDoesNotAnswerFromTheAppsPage(t *testing.T) {
	t.Parallel()

	w, _ := siteFrom(t, fixture{unmeasured: []string{"gemini-api", "xai"}})

	for path, tc := range map[string]struct{ heading, answer, other string }{
		"/is-gemini-api-down": {"Is the Gemini API down right now?", "We can’t see the Gemini API’s status yet", "/is-gemini-down"},
		"/is-grok-down":       {"Is Grok down right now?", "We can’t see the Grok app’s status yet", "/is-xai-down"},
	} {
		body := fetch(t, w, path).body
		text := squeeze(body)

		for _, want := range []string{tc.heading, tc.answer} {
			if !strings.Contains(text, want) {
				t.Errorf("%s does not say %q", path, want)
			}
		}

		if !strings.Contains(body, `href="`+tc.other+`"`) {
			t.Errorf("%s does not link %s", path, tc.other)
		}

		desc := meta(body, `<meta name="description" content="([^"]*)">`)
		if !strings.Contains(desc, "can’t see") {
			t.Errorf("%s: its description is %q", path, desc)
		}

		if !strings.Contains(body, `"text":"`+tc.answer) {
			t.Errorf("%s: its structured data does not give the same answer", path)
		}
	}

	// The app's own page answers from the app's status page.
	if text := squeeze(fetch(t, w, "/is-gemini-down").body); !strings.Contains(text, "Google Workspace’s status page reports no problem") {
		t.Errorf("/is-gemini-down gives no answer")
	}

	// An agent that asks about the API is told the same.
	v := w.Engine.Snapshot().Public().Service("gemini-api")
	r := ReadingOf(w.Config.Get().Catalog, v, "gemini-api", w.Now(), false)
	if !r.Unseen || r.Name != "Gemini API" || !strings.HasPrefix(r.Answer, "We can’t see the Gemini API") {
		t.Errorf("the reading of gemini-api is %+v", r)
	}

	if badge := badgeOf(t, w, "gemini-api"); strings.Contains(badge, "gemini-api") || !strings.Contains(badge, "gemini app") {
		t.Errorf("the badge is labelled as the API: %.300s", badge)
	}
}

// With a key set our own checks reach the Gemini API, and then, and only
// then, its page answers, from those checks.
func TestTheAPIPageAnswersFromOurOwnChecks(t *testing.T) {
	t.Parallel()

	w, _ := siteFrom(t, fixture{real: true})
	text := squeeze(fetch(t, w, "/is-gemini-api-down").body)

	if !strings.Contains(text, "No, the Gemini API is working") {
		t.Errorf("the page does not answer from our checks: %.400s", text)
	}

	for _, never := range []string{"Official status page", "can’t see"} {
		if strings.Contains(text, never) {
			t.Errorf("the page says %q", never)
		}
	}
}

func badgeOf(t *testing.T, w *Web, slug string) string {
	t.Helper()

	return do(t, w.badge, in{path: map[string]string{"slug": slug}}).body
}
