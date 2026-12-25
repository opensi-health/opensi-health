package catalog

import "testing"

func TestOwnerDomain(t *testing.T) {
	for page, want := range map[string]string{
		"https://status.acme.com":             "acme.com",
		"https://www.acme.com/status/":        "acme.com",
		"https://acme-status.com":             "acme-status.com",
		"https://status.eu.acme.co.uk/x?y=1":  "acme.co.uk",
		"https://STATUS.Acme.Com.":            "acme.com",
		"https://acme.statuspage.io":          "",
		"https://statuspage.incident.io/acme": "",
		"https://acme.instatus.com":           "",
		"https://acme.betteruptime.com":       "",
		"https://acme.github.io/status":       "", // a customer of GitHub, not GitHub
		"https://acme.vercel.app":             "",
		"https://localhost/status":            "",
		"":                                    "",
		"https://co.uk":                       "",
		"not an address":                      "",
	} {
		s := &Service{Official: &OfficialSpec{URL: page}}
		if got := s.OwnerDomain(); got != want {
			t.Errorf("%q: %q, want %q", page, got, want)
		}

		if s.Official.Owner = "Somebody else"; s.OwnerDomain() != "" {
			t.Errorf("%q: the domain of another company's page can claim the service", page)
		}
	}

	if got := (&Service{}).OwnerDomain(); got != "" {
		t.Errorf("no official page: %q", got)
	}
}
