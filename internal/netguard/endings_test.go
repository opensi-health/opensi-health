package netguard_test

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/netguard/guardtest"
)

// Where strangers are handed names under one domain, each name is a website of
// its own.
func TestNamesHandedOutAreWebsitesOfTheirOwn(t *testing.T) {
	for host, want := range map[string][2]string{
		"acme.manus.space":                 {"acme.manus.space", "manus.space"},
		"app.acme.manus.space":             {"acme.manus.space", "manus.space"},
		"acme.surge.sh":                    {"acme.surge.sh", "surge.sh"},
		"acme.canva.site":                  {"acme.canva.site", "canva.site"},
		"acme.substack.com":                {"acme.substack.com", "substack.com"},
		"acme.wordpress.com":               {"acme.wordpress.com", "wordpress.com"},
		"acme.mintlify.app":                {"acme.mintlify.app", "mintlify.app"},
		"acme.glide.page":                  {"acme.glide.page", "glide.page"},
		"acme.modal.run":                   {"acme.modal.run", "modal.run"},
		"acme-1.us-central1.run.app":       {"acme-1.us-central1.run.app", "us-central1.run.app"},
		"acme-uc.a.run.app":                {"acme-uc.a.run.app", "a.run.app"},
		"acme.vercel.app":                  {"acme.vercel.app", "vercel.app"},
		"1.preview.emergentagent.com":      {"1.preview.emergentagent.com", "preview.emergentagent.com"},
		"docs.acmebot.ai":                  {"acmebot.ai", ""},
		"notsurge.sh":                      {"notsurge.sh", ""},
		"wordpress.com":                    {"wordpress.com", ""},
		"acme.wordpress.com.example.co.uk": {"example.co.uk", ""},
	} {
		if d, shared := netguard.Domain(host); d != want[0] || shared != want[1] {
			t.Errorf("%s: %q under %q, want %q", host, d, shared, want)
		}
	}
}

func TestWhereWWWIsTheSameWebsite(t *testing.T) {
	for host, want := range map[string]string{
		"acmebot.ai": "www.acmebot.ai", "app.acmebot.ai": "www.app.acmebot.ai", "acme.vercel.app": "www.acme.vercel.app", "www.ai": "www.www.ai",
		"surge.sh": "", "modal.run": "", "vercel.app": "", "co.uk": "", "ai": "",
	} {
		if got := netguard.WWW(host); got != want {
			t.Errorf("%s: %q, want %q", host, got, want)
		}
	}

	for _, host := range []string{"www.surge.sh", "www.vercel.app", "www.ai"} {
		if got := netguard.Key(host); got != host {
			t.Errorf("%s is kept as %s", host, got)
		}
	}
}

// A no covers its own domain, under "www." too, and nothing beside it.
func TestS10ANoCoversItsOwnDomainAlone(t *testing.T) {
	outs := netguard.NewOptOuts([]string{"www.ai", "www.co.uk", "www.surge.sh", "www.vercel.app", "www.acmebot.ai"})

	for host, want := range map[string]bool{
		"otherbot.ai": false, "shop.co.uk": false, "shop.surge.sh": false, "shop.vercel.app": false,
		"www.ai": true, "app.www.ai": true, "www.surge.sh": true, "acmebot.ai": true, "app.acmebot.ai": true, "www.acmebot.ai": true,
	} {
		if got := outs.Covers(host); got != want {
			t.Errorf("%s: %v, want %v", host, got, want)
		}
	}
}

func TestS1ALongAddressIsRefusedByItsLength(t *testing.T) {
	for _, raw := range []string{strings.Repeat("ä", 1<<20) + ".ai", "https://x.ai/" + strings.Repeat("a", 600), strings.Repeat(" ", 600) + "x.ai"} {
		if got, err := netguard.Host(raw); !errors.Is(err, netguard.ErrLongAddress) {
			t.Errorf("%d bytes: %q, %v", len(raw), got, err)
		}
	}

	long := "www." + strings.Repeat("ä", 1<<20) + ".ai"
	if netguard.Key(long) != long || netguard.WWW(long) != "" {
		t.Error("a long name was read")
	}

	// So is one that a website leads to.
	n := guardtest.New(t)
	n.Site("acmebot.ai", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://"+strings.Repeat("a", 2000)+".acmebot.ai/")
		w.WriteHeader(http.StatusFound)
	})

	if a := n.Client().Get(t.Context(), "https://acmebot.ai/", netguard.Ask{Follow: 3}); a.Code != http.StatusFound {
		t.Errorf("%+v", a)
	}

	if asked := n.Asked(); !slices.Equal(asked, []string{"acmebot.ai/"}) {
		t.Errorf("asked %v", asked)
	}
}

// We say what we saw: the certificate could not be checked from here.
func TestTheWordsOfACertificate(t *testing.T) {
	if got := netguard.BadCert.Text(); got != "We couldn't verify its security certificate." {
		t.Errorf("%q", got)
	}
}
