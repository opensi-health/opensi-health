package account

import (
	"strconv"
	"strings"

	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
)

// The emails this package sends. Each has a plain-text part and an HTML part
// that say the same thing; the HTML part is laid out by mailtpl.

// signInMail is the magic-link email.
func signInMail(to, link string) Message {
	return Message{
		To:      to,
		Subject: "Your OpenSI Health sign-in link",
		Text: "To sign in to OpenSI Health, open this link:\n\n" + link +
			"\n\nIt works once and expires in 15 minutes. If you did not ask for it, ignore this email.\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: "Your sign-in link works once and expires in 15 minutes.",
			Heading:   "Sign in to OpenSI Health",
			Lead:      []string{"Use the button below to sign in as " + to + "."},
			Button:    mailtpl.Link{Label: "Sign in", URL: link},
			Note:      "The link works once and expires in 15 minutes. If you did not ask for it, ignore this email.",
			Why:       "You got this email because someone asked to sign in to OpenSI Health with this address.",
		}),
	}
}

// inviteMail tells someone an owner added them to a team. how is the one
// sentence on what to do next.
func inviteMail(to, inviter, team, how, signin string) Message {
	return Message{
		To:      to,
		Subject: "You were added to " + team + " on OpenSI Health",
		Text: inviter + " added you to the team \"" + team + "\" on OpenSI Health.\n\n" +
			how + "\n\n" + signin + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: inviter + " added you to " + team + ".",
			Heading:   "You were added to " + team,
			Lead:      []string{inviter + " added you to the team \u201c" + team + "\u201d on OpenSI Health.", strings.TrimSuffix(how, ":") + "."},
			Button:    mailtpl.Link{Label: "Sign in to OpenSI Health", URL: signin},
			Why:       "You got this email because a team owner added this address to their team. Ask them to remove you if it was a mistake.",
		}),
	}
}

// waitlistAction is the button of a go-live notice, by where it leads.
func waitlistAction(path string) string {
	switch {
	case strings.HasPrefix(path, "/signin"):
		return "Sign in"
	case strings.HasPrefix(path, "/pricing"):
		return "See the plans"
	case strings.HasPrefix(path, "/docs"):
		return "Read the API docs"
	default:
		return "Open OpenSI Health"
	}
}

// waitlistMail is the one email a waitlist row gets when its feature is live.
func waitlistMail(to string, f Feature, link string) Message {
	why := "You asked us to tell you when this was ready. This is the only email the waitlist sends."

	return Message{
		To:      to,
		Subject: f.Subject,
		Text:    f.Ready + "\n\n" + link + "\n\n" + why + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: f.Ready,
			Chip:      mailtpl.Chip{Label: "Now live", Slug: "operational"},
			Heading:   f.Subject,
			Lead:      []string{f.Ready},
			Button:    mailtpl.Link{Label: waitlistAction(f.Path), URL: link},
			Why:       why,
		}),
	}
}

// newsletterConfirmMail asks an address to confirm the weekly email.
func newsletterConfirmMail(to, link string) Message {
	return Message{
		To:      to,
		Subject: "Confirm your OpenSI Health weekly digest",
		Text: "Confirm that you want the weekly digest of Super Intelligence service reliability:\n\n" + link +
			"\n\n" + weeklyLive + " Every one has an unsubscribe link." +
			"\n\nIf you did not ask for it, ignore this email and you will hear nothing more.\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: "One click to start the weekly digest of Super Intelligence service reliability.",
			Heading:   "Confirm your weekly digest",
			Lead: []string{
				"Confirm that you want the weekly digest of Super Intelligence service reliability.",
				weeklyLive + " Every one has an unsubscribe link.",
			},
			Button: mailtpl.Link{Label: "Confirm my address", URL: link},
			Note:   "If you did not ask for it, ignore this email and you will hear nothing more.",
			Why:    "You got this email because this address was entered for the weekly digest on OpenSI Health.",
		}),
	}
}

// DigestHTML is the HTML part of one week's email, with the recipient's
// unsubscribe link. It says what DigestText says.
func DigestHTML(f DigestFacts, baseURL, unsubscribe string) string {
	base := strings.TrimRight(baseURL, "/")
	subject, _ := DigestText(f, baseURL)

	e := mailtpl.Email{
		Preheader:   strings.TrimPrefix(subject, "OpenSI Health weekly: "),
		Heading:     "Your weekly reliability digest",
		Lead:        []string{f.From.UTC().Format(digestStamp) + " to " + f.To.UTC().Format(digestStamp) + " UTC"},
		Button:      mailtpl.Link{Label: "See live status", URL: base + "/"},
		Why:         digestWhy,
		Unsubscribe: unsubscribe,
	}

	measured := f.Services > 0 || len(f.Fastest) > 0 || len(f.Drift) > 0

	switch {
	case len(f.Incidents) == 0 && !measured:
		e.Lead = append(e.Lead, "Nothing to report this week: we recorded no incident as starting in these days and have no measurement to compare.")
	case len(f.Incidents) == 0:
		e.Sections = append(e.Sections, mailtpl.Section{Title: "Incidents", Lines: []string{"None recorded as starting in these days."}})
	default:
		s := mailtpl.Section{Title: "Incidents (" + strconv.Itoa(len(f.Incidents)) + ")"}
		for _, inc := range f.Incidents {
			s.Lines = append(s.Lines, strings.TrimPrefix(incidentLine(inc), "- "))
		}

		e.Sections = append(e.Sections, s)
	}

	if f.Services > 0 {
		s := mailtpl.Section{Title: "Uptime over the week", Lines: []string{plural(f.Services, "service", "services") +
			" measured by our own model calls. Each figure is the mean of the days we have data for."}}

		if f.Lowest != nil && f.Highest != nil {
			s.Lines = append(s.Lines,
				"Lowest: "+f.Lowest.Service+", "+f.Lowest.Text+" ("+f.Lowest.covers(f.Days)+")",
				"Highest: "+f.Highest.Service+", "+f.Highest.Text+" ("+f.Highest.covers(f.Days)+")")
		}

		e.Sections = append(e.Sections, s)
	}

	if len(f.Fastest) > 0 {
		s := mailtpl.Section{Title: "Fastest APIs when this was written (p95 time to first token)"}
		for i, x := range f.Fastest {
			s.Lines = append(s.Lines, strconv.Itoa(i+1)+". "+x.Service+", "+x.Model+": "+x.Text)
		}

		e.Sections = append(e.Sections, s)
	}

	if len(f.Drift) > 0 {
		s := mailtpl.Section{Title: "Quality drift"}

		for _, d := range f.Drift {
			side, by := "above", d.Delta
			if d.Delta < 0 {
				side, by = "below", -d.Delta
			}

			s.Lines = append(s.Lines, d.Model+" ("+d.Service+"): score "+number(d.Score)+", "+number(by)+
				" points "+side+" its 14-day average")
		}

		e.Sections = append(e.Sections, s)
	}

	return mailtpl.Part(e)
}
