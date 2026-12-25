package web

import (
	"strings"
	"testing"
)

// The privacy page names who hosts the instance and who delivers its email,
// each only when it is set, and the terms and the privacy page each say when
// they last changed.
func TestPrivacyNamesHostAndMailAndLegalPagesAreDated(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	// With no account and no plan there is nobody to name.
	plain := squeeze(with(t, w, capsNone, w.static_("privacy"), nil))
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
	for _, want := range []string{"Who else handles it", "run on ZopCloud", "through Resend", "Last updated " + privacyUpdated} {
		if !strings.Contains(privacy, want) {
			t.Errorf("/privacy does not say %q", want)
		}
	}

	// Plans that are sold without the merchant of record are paid through one of two.
	if body := squeeze(with(t, w, capsPaid, w.static_("privacy"), nil)); !strings.Contains(body, "Payments: Stripe or Razorpay") {
		t.Error("/privacy leaves the payment provider out of who else handles it")
	}

	// Everybody else the page names as receiving something is in that list too.
	named.PostHogKey, named.AhrefsKey, named.GoogleTagID = phKey, ahrefsTestID, "G-MADEUP1"
	forget(named)

	defer selling(named)()

	_, list, _ := strings.Cut(squeeze(do(t, named.static_("privacy"), in{}).body), "Who else handles it")
	list, _, _ = strings.Cut(list, "</ul>")

	for _, want := range []string{"ZopCloud", "Resend", "Dodo Payments", "PostHog", "Ahrefs", "Google"} {
		if !strings.Contains(list, want) {
			t.Errorf("/privacy leaves %s out of who else handles it", want)
		}
	}

	if terms := squeeze(do(t, named.static_("terms"), in{}).body); !strings.Contains(terms, "Last updated "+legalUpdated) {
		t.Errorf("/terms has no last-updated date")
	}
}

// The privacy page has a date of its own: a change to it does not say that
// the terms changed.
func TestThePrivacyPageAndTheTermsAreDatedApart(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	for name, want := range map[string]string{"privacy": "26 December 2026", "terms": "26 December 2026"} {
		if body := squeeze(do(t, w.static_(name), in{}).body); !strings.Contains(body, "Last updated "+want) {
			t.Errorf("/%s does not say it was last updated on %s", name, want)
		}
	}
}

// The sentence about the weekly email names what the email carries.
func TestThePageOfTheWeeklyEmailSaysWhatItCarries(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	want := "The incidents we recorded and how long they lasted, with uptime, speed and quality drift figures where we have them. We send one email a week."
	if body := squeeze(with(t, w, capsMail, w.weekly, nil)); !strings.Contains(body, want) {
		t.Error("/weekly does not say what the weekly email carries")
	}
}
