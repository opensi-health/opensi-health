package account

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
)

// The emails this package sends. Each has a plain-text part and an HTML part
// that say the same thing; the HTML part is laid out by mailtpl.

// clockOf writes a time in a sentence: "26 December, 09:14 UTC". An email about
// something that just happened needs no year.
func clockOf(t time.Time) string { return t.UTC().Format("2 January, 15:04 UTC") }

// signInMail is the magic-link email.
func signInMail(to, link, code string) Message {
	const once = "Either one works once, for 15 minutes. Never share them. If you did not ask to sign in, ignore this email."

	return Message{
		To:      to,
		Subject: "Your OpenSI Health sign-in link",
		Text: "Open this link to sign in as " + to + ":\n\n" + link +
			"\n\nOr type this code on the page where you asked for it: " + code +
			"\n\n" + once + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: "It works once, for 15 minutes.",
			Heading:   "Sign in to OpenSI Health",
			Lead:      []string{"This signs you in as " + to + "."},
			Button:    mailtpl.Link{Label: "Sign in", URL: link},
			WriteLink: true,
			Code:      mailtpl.Fact{Key: "Or type this code on the page where you asked for it", Value: code},
			Note:      once,
			Why:       "Someone asked to sign in to OpenSI Health with this address.",
		}),
	}
}

// changed is what an email about a change to an account says. Most readers made
// the change themselves: it says first that they have nothing to do.
type changed struct {
	subject, heading, what string
	notMe                  string // what to do if it was somebody else
	link                   string // and where
	why                    string
}

const wasYou = "If this was you, there is nothing to do."

func (c changed) mail(to string) Message {
	notMe := "If it was not you, " + c.notMe

	return Message{
		To: to, Subject: c.subject,
		Text: c.what + "\n\n" + wasYou + "\n\n" + notMe + "\n" + c.link + "\n\n" + c.why + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: wasYou,
			Heading:   c.heading,
			Lead:      []string{c.what, wasYou},
			Button:    mailtpl.Link{Label: "It was not me", URL: c.link},
			Calm:      true,
			Note:      notMe,
			Why:       c.why,
		}),
	}
}

// passwordMail tells somebody that their password was set or changed.
// github says that GitHub can sign in here, or is linked to the account.
func passwordMail(to, forgot string, github bool, at time.Time) Message {
	check := "your connected apps and API keys, your passkeys, and where your alerts go."
	if github {
		check = "your connected apps and API keys, your passkeys, Continue with GitHub, and where your alerts go."
	}

	return changed{
		subject: "Your OpenSI Health password was set",
		heading: "Your new password is set",
		what:    "It was set on " + clockOf(at) + ". Every other browser that was signed in as you was signed out.",
		notMe:   "set a new password at once. Then check " + check,
		link:    forgot,
		why:     "You got this email because the password of your OpenSI Health account was set.",
	}.mail(to)
}

// passkeyMail tells somebody that a passkey was added to their account.
func passkeyMail(to, name, remove string, at time.Time) Message {
	return changed{
		subject: "A new passkey for your OpenSI Health account",
		heading: "A passkey was added",
		what:    "“" + name + "” was added on " + clockOf(at) + ". It signs in to your account without a password.",
		notMe:   "sign in, remove it and choose a new password.",
		link:    remove,
		why:     "You got this email because a passkey was added to your OpenSI Health account.",
	}.mail(to)
}

// githubMail tells somebody that a GitHub account now signs in to theirs.
func githubMail(to, settings string, at time.Time) Message {
	return changed{
		subject: "GitHub now signs in to your OpenSI Health account",
		heading: "GitHub was added",
		what:    "A GitHub account was added to your account on " + clockOf(at) + ". It can sign in from now on.",
		notMe:   "remove GitHub and choose a new password.",
		link:    settings,
		why:     "You got this email because a GitHub account was added to your OpenSI Health account.",
	}.mail(to)
}

// githubRemovedMail says that a GitHub account signs in no longer.
func githubRemovedMail(to, manage string, at time.Time) Message {
	return changed{
		subject: "GitHub was removed from your OpenSI Health account",
		heading: "GitHub was removed",
		what:    "It was removed on " + clockOf(at) + " and no longer signs you in. Your other browsers were signed out.",
		notMe:   "sign in, check what signs in to your account and choose a new password.",
		link:    manage,
		why:     "You got this email because a GitHub account was removed from your OpenSI Health account.",
	}.mail(to)
}

// inviteMail tells someone an owner added them to a team. how is the one
// sentence on what to do next. They may never have heard of us.
func inviteMail(to, inviter, team, how, signin string) Message {
	const (
		about = "It tells you when a service you depend on has a problem."
		why   = "You got this email because a team owner added this address. If it was a mistake, ask them to remove you."
	)

	who := inviter + " added you to the team “" + team + "” on OpenSI Health."

	return Message{
		To:      to,
		Subject: "You were added to " + team + " on OpenSI Health",
		Text:    who + " " + about + "\n\n" + how + "\n" + signin + "\n\n" + why + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: inviter + " added you. Sign in to see the team.",
			Heading:   "You’re on the team",
			Lead:      []string{who, about + " " + strings.TrimSuffix(how, ":") + "."},
			Button:    mailtpl.Link{Label: "Sign in to see the team", URL: signin},
			Why:       why,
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
	text := f.Ready + "\n\n" + waitlistAction(f.Path) + ":\n" + link + "\n\n" + why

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
			Chip:      mailtpl.Chip{Label: "Ready", Slug: "operational"},
			Heading:   f.Heading,
			Lead:      []string{f.Ready},
			Button:    mailtpl.Link{Label: waitlistAction(f.Path), URL: link},
			Why:       why,
			Manage:    mailtpl.Link{Label: leaveLabel, URL: leave},
		}),
	}
}

// newsletterConfirmMail asks an address to confirm the weekly email.
func newsletterConfirmMail(to, link string) Message {
	const (
		what   = "Once a week, one email tells you which Super Intelligence services had problems, how bad they were and how long they lasted."
		stop   = "Every one has a link to stop it."
		ignore = "If you did not ask for it, ignore this email and you will hear nothing more."
	)

	return Message{
		To:      to,
		Subject: "Confirm your OpenSI Health weekly email",
		Text:    what + " " + stop + "\n\nTo start it, open this link:\n" + link + "\n\n" + ignore + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: stop,
			Heading:   "Start your weekly email",
			Lead:      []string{what + " " + stop},
			Button:    mailtpl.Link{Label: "Yes, start it", URL: link},
			WriteLink: true,
			Note:      ignore,
			Why:       "You got this email because this address was entered for the weekly email on OpenSI Health.",
		}),
	}
}

// capital starts a sentence that the text part says after a colon.
func capital(s string) string {
	if s == "" {
		return ""
	}

	return strings.ToUpper(s[:1]) + s[1:]
}

// DigestHTML is the HTML part of one week's email, with the recipient's
// unsubscribe link. It says what DigestText says.
func DigestHTML(f DigestFacts, baseURL, unsubscribe string) string {
	return mailtpl.Part(digestMail(f, baseURL, unsubscribe))
}

func digestMail(f DigestFacts, baseURL, unsubscribe string) mailtpl.Email {
	base := strings.TrimRight(baseURL, "/")

	e := mailtpl.Email{
		Heading:     weeklyHeading,
		Lead:        []string{digestSpan(f)},
		Button:      mailtpl.Link{Label: "See live status", URL: base + "/"},
		Why:         digestWhy,
		Unsubscribe: unsubscribe,
	}

	busy := busyWeek(f)
	if busy != nil {
		e.Lead[0] += ". " + busy.intro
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
		e.Sections = append(e.Sections,
			mailtpl.Section{Title: busy.worstTitle, Rows: linked(busy.worst, base), Stack: true},
			mailtpl.Section{Title: busy.restTitle, Rows: busy.rest})
	case len(f.Incidents) == 0 && !measured:
		e.Lead = append(e.Lead, f.nothing())
	case len(f.Incidents) == 0:
		e.Sections = append(e.Sections, mailtpl.Section{Title: "Incidents", Lines: []string{capital(noneOpen)}})
	default:
		for _, sec := range incidents {
			s := mailtpl.Section{Title: sec.title + " (" + strconv.Itoa(len(sec.rows)) + ")", Rows: linked(sec.rows, base), Stack: true}

			if len(sec.rows) == 0 {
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
			s.Rows = []mailtpl.Row{
				{Lead: "Lowest, " + f.Lowest.Text, Text: f.Lowest.Service + " (" + f.Lowest.covers(f.Days) + ")"},
				{Lead: "Highest, " + f.Highest.Text, Text: f.Highest.Service + " (" + f.Highest.covers(f.Days) + ")"},
			}
		}

		e.Sections = append(e.Sections, s)
	}

	if len(f.Fastest) > 0 {
		s := mailtpl.Section{Title: fastestTitle, Lines: []string{fastestNote}}
		for _, x := range f.Fastest {
			s.Rows = append(s.Rows, mailtpl.Row{Lead: x.Text, Text: x.Service + ", " + x.Model})
		}

		e.Sections = append(e.Sections, s)
	}

	if len(f.Drift) > 0 {
		s := mailtpl.Section{Title: driftTitle, Stack: true}

		for _, d := range f.Drift {
			side, by := "above", d.Delta
			if d.Delta < 0 {
				side, by = "below", -d.Delta
			}

			s.Rows = append(s.Rows, mailtpl.Row{Lead: d.Model + " (" + d.Service + ")", Text: "Score " + number(d.Score) + ", " + number(by) +
				" points " + side + " its 14-day average"})
		}

		e.Sections = append(e.Sections, s)
	}

	// After the subject an inbox shows what comes first.
	e.Preheader = e.Lead[0]
	if len(e.Sections) > 0 && len(e.Sections[0].Rows) > 0 {
		r := e.Sections[0].Rows[0]
		e.Preheader = r.Lead + ": " + r.Text
	}

	return e
}

// linked gives each row the whole address of its page.
func linked(rows []mailtpl.Row, base string) []mailtpl.Row {
	out := slices.Clone(rows)

	for i := range out {
		if out[i].URL != "" {
			out[i].URL = base + out[i].URL
		}
	}

	return out
}
