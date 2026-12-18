package web

import (
	"strings"
	"testing"
)

// The privacy page names who hosts the instance and who delivers its email,
// each only when it is set, and the terms and the privacy page say when
// they last changed.
func TestPrivacyNamesHostAndMailAndLegalPagesAreDated(t *testing.T) {
	w, _ := site(t)

	plain := squeeze(do(t, w.static_("privacy"), in{}).body)
	if strings.Contains(plain, "Who else handles it") {
		t.Errorf("/privacy names processors that are not set")
	}

	d := w.Deps
	d.HostedBy, d.MailVia = "ZopCloud", "Resend"

	named, err := New(d)
	if err != nil {
		t.Fatal(err)
	}

	privacy := squeeze(do(t, named.static_("privacy"), in{}).body)
	for _, want := range []string{"Who else handles it", "run on ZopCloud", "through Resend", "Last updated " + legalUpdated} {
		if !strings.Contains(privacy, want) {
			t.Errorf("/privacy does not say %q", want)
		}
	}

	if terms := squeeze(do(t, named.static_("terms"), in{}).body); !strings.Contains(terms, "Last updated "+legalUpdated) {
		t.Errorf("/terms has no last-updated date")
	}
}
