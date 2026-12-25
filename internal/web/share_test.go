package web

import (
	"bytes"
	"image/png"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/wording"
)

// The share image is text a person reads in a feed. Every string handed to
// the drawing helper follows the wording rule, for the site's image (with
// and without a live total) and for every service's, and every one of them
// ends inside the card: a longer headline is drawn smaller, never cut off.
func TestShareImageNamesTheSubjectInFullAndFitsItsCard(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	names := thirdParty(w)
	s := w.Engine.Snapshot().Public()

	type image struct {
		name string
		strs []drawn
	}

	var images []image

	for _, slug := range append([]string{"site"}, slugs(s)...) {
		title, line, label, st, err := w.shareText(s, slug)
		if err != nil {
			t.Fatalf("%s: %v", slug, err)
		}

		images = append(images, image{slug, shareStrings(title, line, label, st)})
	}

	// The site's image before the first probe has run.
	title, line, label, st, err := w.shareText(&engine.Snapshot{}, "site")
	if err != nil {
		t.Fatal(err)
	}

	empty := shareStrings(title, line, label, st)
	images = append(images, image{"site, no data", empty})

	for _, img := range images {
		for _, d := range img.strs {
			if strings.TrimSpace(d.Text) == "" {
				t.Errorf("%s: an empty string is drawn", img.name)
			}

			for _, slip := range wording.Slips(d.Text, names...) {
				t.Errorf("%s draws %q", img.name, slip)
			}

			if end := d.X + d.width(); end > shareRight {
				t.Errorf("%s: %q at %.0fpx ends at %dpx, past the card's text edge (%dpx)", img.name, d.Text, d.Size, end, shareRight)
			}
		}
	}

	var all []string
	for _, d := range empty {
		all = append(all, d.Text)
	}

	for _, want := range []string{
		"OpenSI Health", "See which AI services are down", "Every status in one place.", "Live Super Intelligence status",
		"Independent Super Intelligence status. Not affiliated with any provider.",
	} {
		if !strings.Contains(strings.Join(all, "\n"), want) {
			t.Errorf("the site's image does not say %q: %q", want, all)
		}
	}

	// The site's image with live totals names the count in full.
	for _, d := range images[0].strs {
		if strings.Contains(d.Text, "no problem right now") && !strings.Contains(d.Text, "Super Intelligence services with no problem right now") {
			t.Errorf("the total reads %q", d.Text)
		}
	}

	// What is drawn is what was measured: the bytes are a 1200x630 PNG.
	b, err := ShareImage(title, line, label, status.Operational)
	if err != nil {
		t.Fatal(err)
	}

	if cfg, err := png.DecodeConfig(bytes.NewReader(b)); err != nil || cfg.Width != 1200 || cfg.Height != 630 {
		t.Fatalf("the share image is %dx%d (%v)", cfg.Width, cfg.Height, err)
	}

	if len(images) < 30 {
		t.Fatalf("only %d images were checked", len(images))
	}
}

func slugs(s *engine.Snapshot) []string {
	var out []string
	for _, v := range s.Services {
		out = append(out, v.Def.Slug)
	}

	return out
}
