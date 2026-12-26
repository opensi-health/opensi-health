package account

import (
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
)

// The emails this package sends. Each has a plain-text part and an HTML part
// that say the same thing; the HTML part is laid out by mailtpl.

// signInMail is the magic-link email.
func signInMail(to, link, code string) Message {
	return Message{
		To:      to,
		Subject: "Your OpenSI Health sign-in link",
		Text: "To sign in to OpenSI Health, open this link:\n\n" + link +
			"\n\nOr type this code on the page where you asked for it: " + code +
			"\n\nUse one of the two: it works once and expires in 15 minutes. Never tell anyone the code. If you did not ask for this, ignore this email.\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: "Your sign-in link works once and expires in 15 minutes.",
			Heading:   "Sign in to OpenSI Health",
			Lead:      []string{"Press the button to sign in as " + to + "."},
			Button:    mailtpl.Link{Label: "Sign in", URL: link},
			Code:      mailtpl.Fact{Key: "Or type this code on the page where you asked", Value: code},
			Note:      "Use one of the two: it works once and expires in 15 minutes. Never tell anyone the code. If you did not ask for this, ignore this email.",
			Why:       "You got this email because someone asked to sign in to OpenSI Health with this address.",
		}),
	}
}

// passwordMail tells somebody that their password was set or changed.
// github says that GitHub can sign in here, or is linked to the account.
func passwordMail(to, forgot string, github bool, at time.Time) Message {
	when := at.UTC().Format("2 Jan 2006 15:04") + " UTC"
	what := "Your OpenSI Health password was set on " + when + "."
	others := "Every other browser that was signed in as you was signed out."
	check := "your connected apps and API keys, your passkeys, and where your alerts go."

	if github {
		check = "your connected apps and API keys, your passkeys, Continue with GitHub, and where your alerts go."
	}

	return Message{
		To:      to,
		Subject: "Your OpenSI Health password was set",
		Text: what + " " + others + "\n\nIf this was you, there is nothing to do. If it was not, set a new one here:\n\n" + forgot +
			"\n\nIf it was not you, also check " + check + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: "If this was you, there is nothing to do.",
			Heading:   "Your password was set",
			Lead:      []string{what, others},
			Button:    mailtpl.Link{Label: "It was not me", URL: forgot},
			Note:      "If this was you, there is nothing to do. If it was not, press the button and set a new one, and also check " + check,
			Why:       "You got this email because the password of the OpenSI Health account with this address was set.",
		}),
	}
}

// passkeyMail tells somebody that a passkey was added to their account.
func passkeyMail(to, name, remove string, at time.Time) Message {
	what := "A passkey (" + name + ") was added to your OpenSI Health account on " + at.UTC().Format("2 Jan 2006 15:04") + " UTC. It signs in without a password."

	return Message{
		To:      to,
		Subject: "A passkey was added to your OpenSI Health account",
		Text:    what + "\n\nIf this was you, there is nothing to do. If it was not, sign in, remove it here and choose a new password:\n\n" + remove + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: "If this was you, there is nothing to do.",
			Heading:   "A passkey was added",
			Lead:      []string{what},
			Button:    mailtpl.Link{Label: "It was not me", URL: remove},
			Note:      "If this was you, there is nothing to do. If it was not, press the button, sign in, remove it and choose a new password.",
			Why:       "You got this email because a passkey was added to the OpenSI Health account with this address.",
		}),
	}
}

// githubMail tells somebody that a GitHub account now signs in to theirs.
func githubMail(to, settings string, at time.Time) Message {
	what := "A GitHub account was linked to your OpenSI Health account on " + at.UTC().Format("2 Jan 2006 15:04") + " UTC. It can sign in from now on."

	return Message{
		To:      to,
		Subject: "GitHub now signs in to your OpenSI Health account",
		Text:    what + "\n\nIf this was you, there is nothing to do. If it was not, remove it here and choose a new password:\n\n" + settings + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: "If this was you, there is nothing to do.",
			Heading:   "GitHub was added",
			Lead:      []string{what},
			Button:    mailtpl.Link{Label: "It was not me", URL: settings},
			Note:      "If this was you, there is nothing to do. If it was not, press the button, remove GitHub and choose a new password.",
			Why:       "You got this email because a GitHub account was added to the OpenSI Health account with this address.",
		}),
	}
}

// githubRemovedMail says that a GitHub account signs in no longer.
func githubRemovedMail(to, manage string, at time.Time) Message {
	what := "A GitHub account was removed from your OpenSI Health account on " + at.UTC().Format("2 Jan 2006 15:04") + " UTC. It no longer signs in, and your other browsers were signed out."

	return Message{
		To:      to,
		Subject: "GitHub was removed from your OpenSI Health account",
		Text:    what + "\n\nIf this was you, there is nothing to do. If it was not, sign in, check this page and choose a new password:\n\n" + manage + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: "If this was you, there is nothing to do.",
			Heading:   "GitHub was removed",
			Lead:      []string{what},
			Button:    mailtpl.Link{Label: "It was not me", URL: manage},
			Note:      "If this was you, there is nothing to do. If it was not, press the button, sign in, check what signs in to your account and choose a new password.",
			Why:       "You got this email because a GitHub account was removed from the OpenSI Health account with this address.",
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

// onlyEmail is true where no link to leave with can be made: nothing else is
// ever sent to the list then.
const onlyEmail = " This is the only email the waitlist sends."

// waitlistMail is the email a waitlist row gets when its feature is live. leave
// is the link that takes the address off the list, or "".
func waitlistMail(to string, f Feature, link, leave string) Message {
	why := "You asked us to tell you when this was ready."
	text := f.Ready + "\n\n" + link + "\n\n" + why

	if leave != "" {
		text += "\n" + leaveLabel + ": " + leave + "\n"
	} else {
		why += onlyEmail
		text += onlyEmail + "\n"
	}

	return Message{
		To:          to,
		Subject:     f.Subject,
		Text:        text,
		Unsubscribe: leave,
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: f.Ready,
			Chip:      mailtpl.Chip{Label: "Now live", Slug: "operational"},
			Heading:   f.Subject,
			Lead:      []string{f.Ready},
			Button:    mailtpl.Link{Label: waitlistAction(f.Path), URL: link},
			Why:       why,
			Manage:    mailtpl.Link{Label: leaveLabel, URL: leave},
		}),
	}
}

// newsletterConfirmMail asks an address to confirm the weekly email.
func newsletterConfirmMail(to, link string) Message {
	return Message{
		To:      to,
		Subject: "Confirm your OpenSI Health weekly email",
		Text: "Confirm that you want the weekly email about Super Intelligence service reliability:\n\n" + link +
			"\n\n" + weeklyLive + " Every one has an unsubscribe link." +
			"\n\nIf you did not ask for it, ignore this email and you will hear nothing more.\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: "Confirm to start the weekly email about Super Intelligence service reliability.",
			Heading:   "Confirm your weekly email",
			Lead: []string{
				"Confirm that you want the weekly email about Super Intelligence service reliability.",
				weeklyLive + " Every one has an unsubscribe link.",
			},
			Button: mailtpl.Link{Label: "Confirm my address", URL: link},
			Note:   "If you did not ask for it, ignore this email and you will hear nothing more.",
			Why:    "You got this email because this address was entered for the weekly email on OpenSI Health.",
		}),
	}
}

// capital starts a sentence that the text part says after a colon.
func capital(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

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

	busy := busyWeek(f)
	if busy != nil {
		e.Lead = append(e.Lead, busy.intro)
		e.Button = mailtpl.Link{Label: "See every incident", URL: base + incidentList}
		e.Secondary = mailtpl.Link{Label: "Live status", URL: base + "/"}
	}

	if line := f.unreadLine(); line != "" {
		e.Lead = append(e.Lead, line)
	}

	measured := f.Services > 0 || len(f.Fastest) > 0 || len(f.Drift) > 0
	incidents, _ := digestIncidents(f)

	switch {
	case busy != nil:
		worst, rest := mailtpl.Section{Title: busy.worstTitle, Lines: []string{busy.how}}, mailtpl.Section{Title: busy.restTitle, Rows: busy.rest}

		for _, r := range busy.worst {
			r.URL = base + r.URL
			worst.Rows = append(worst.Rows, r)
		}

		e.Sections = append(e.Sections, worst, rest)
	case len(f.Incidents) == 0 && !measured:
		e.Lead = append(e.Lead, f.nothing())
	case len(f.Incidents) == 0:
		e.Sections = append(e.Sections, mailtpl.Section{Title: "Incidents", Lines: []string{capital(noneOpen)}})
	default:
		for _, sec := range incidents {
			s := mailtpl.Section{Title: sec.title + " (" + strconv.Itoa(len(sec.lines)) + ")"}
			for _, line := range sec.lines {
				s.Lines = append(s.Lines, strings.TrimPrefix(line, "- "))
			}

			if len(sec.lines) == 0 {
				s.Lines = []string{capital(noneStarted)}
			}

			e.Sections = append(e.Sections, s)
		}
	}

	switch {
	case f.Only != nil:
		e.Sections = append(e.Sections, mailtpl.Section{Title: "Uptime over the week", Lines: []string{f.Only.line(f.Days)}})
	case f.Services > 0:
		s := mailtpl.Section{Title: "Uptime over the week", Lines: []string{uptimeNote(f)}}

		if f.Lowest != nil && f.Highest != nil {
			s.Lines = append(s.Lines,
				"Lowest: "+f.Lowest.Service+", "+f.Lowest.Text+" ("+f.Lowest.covers(f.Days)+")",
				"Highest: "+f.Highest.Service+", "+f.Highest.Text+" ("+f.Highest.covers(f.Days)+")")
		}

		e.Sections = append(e.Sections, s)
	}

	if len(f.Fastest) > 0 {
		s := mailtpl.Section{Title: fastestTitle}
		for i, x := range f.Fastest {
			s.Lines = append(s.Lines, strconv.Itoa(i+1)+". "+x.Service+", "+x.Model+": "+x.Text)
		}

		e.Sections = append(e.Sections, s)
	}

	if len(f.Drift) > 0 {
		s := mailtpl.Section{Title: driftTitle}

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
