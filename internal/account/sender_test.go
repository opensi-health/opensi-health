package account

import (
	"strings"
	"testing"
)

// TestSenderDefaultsToTheSitesDomain pins that, with RESEND_API_KEY set and
// EMAIL_FROM unset, mail goes from alerts@ the site's own domain, and that a
// sender no mail service can have verified turns mail off and says so,
// instead of every sign-in link failing at the mail service.
func TestSenderDefaultsToTheSitesDomain(t *testing.T) {
	d := ConfigFrom(mapGetter{"BASE_URL": "https://www.opensi.health", "RESEND_API_KEY": "re_1"}, nil)
	if d.EmailFrom != "OpenSI Health <alerts@opensi.health>" || d.ResendAPIKey == "" || !d.Capabilities().Mail {
		t.Fatalf("from %q, key kept %v, mail %v", d.EmailFrom, d.ResendAPIKey != "", d.Capabilities().Mail)
	}

	set := ConfigFrom(mapGetter{"BASE_URL": "https://opensi.health", "RESEND_API_KEY": "re_1", "EMAIL_FROM": "OpenSI <alerts@opensi.health>"}, nil)
	if set.EmailFrom != "OpenSI <alerts@opensi.health>" || !set.Capabilities().Mail {
		t.Fatalf("EMAIL_FROM was not used: %q", set.EmailFrom)
	}

	for _, c := range []mapGetter{
		{"RESEND_API_KEY": "re_1"}, // no BASE_URL: alerts@localhost
		{"BASE_URL": "http://127.0.0.1:8000", "RESEND_API_KEY": "re_1"},
		{"BASE_URL": "https://opensi.health", "RESEND_API_KEY": "re_1", "EMAIL_FROM": "alerts@opensi.local"},
		{"BASE_URL": "https://opensi.health", "RESEND_API_KEY": "re_1", "EMAIL_FROM": "not an address"},
	} {
		log := &captureLog{}

		d := ConfigFrom(c, log)
		if d.Capabilities().Mail || d.ResendAPIKey != "" {
			t.Errorf("%v: mail is on with sender %q", c, d.EmailFrom)
		}

		if !strings.Contains(log.text(), "EMAIL_FROM") || strings.Contains(log.text(), "re_1") {
			t.Errorf("%v: the log should name EMAIL_FROM and never the key: %q", c, log.text())
		}
	}

	// Without a key nothing is refused: the log takes the mail, as before.
	if log := (&captureLog{}); ConfigFrom(mapGetter{}, log).EmailFrom != "OpenSI Health <alerts@localhost>" || log.text() != "" {
		t.Errorf("an instance without mail logged %q", log.text())
	}
}
