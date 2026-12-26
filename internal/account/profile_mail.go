package account

import (
	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The emails about where a person's alerts go, and the last one.

// alertEmailMail asks an address to confirm that alerts may go to it. It may
// reach a stranger, so it says who asked only as a masked address and holds
// nothing anyone typed.
func alertEmailMail(to, account, link string) Message {
	const (
		wait   = "Nothing is sent here until you say yes."
		expiry = "The link works once, for 24 hours. If you did not ask for this, ignore this email and nothing will be sent."
	)

	lead := "The OpenSI Health account " + account + " asked to get its alerts at this address. " + wait

	return Message{
		To:      to,
		Subject: "Confirm this address for OpenSI Health alerts",
		Text:    lead + "\n\nTo say yes, open this link:\n" + link + "\n\n" + expiry + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: wait,
			Heading:   "Send alerts here?",
			Lead:      []string{lead},
			Button:    mailtpl.Link{Label: "Yes, send alerts here", URL: link},
			WriteLink: true,
			Note:      expiry,
			Why:       "You got this email because this address was entered as an alert address on OpenSI Health.",
		}),
	}
}

// accountDeletedMail is the last email to an address: its account is gone.
// It asks for nothing, so it has no button.
func accountDeletedMail(to, baseURL string) Message {
	const (
		done  = "We deleted your account as you asked, and you get no more alerts from us."
		again = "If you ever sign in with this address again, you start with a new, empty account."
		why   = "This is the last email about that account."
	)

	return Message{
		To:      to,
		Subject: "Your OpenSI Health account was deleted",
		Text:    done + "\n\n" + again + "\n" + baseURL + "\n\n" + why + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: "Nothing more to do. This is the last email about it.",
			Heading:   "Goodbye, and thank you",
			Lead:      []string{done, again},
			Why:       why,
		}),
	}
}

// alertsStoppedMail tells a person, at their sign-in address, that the link in
// an alert email moved their alerts back to it. from is the masked address.
func alertsStoppedMail(to, from, baseURL string) Message {
	said := "Somebody pressed the link that stops alerts in an email to " + from + ". So your alerts come to this address, the one you sign in with."
	settings := baseURL + "/app/settings#alert-email"

	return Message{
		To:      to,
		Subject: "Your OpenSI Health alerts come here now",
		Text:    said + "\n\nTo send them somewhere else:\n" + settings + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: "Alerts to " + from + " were stopped.",
			Heading:   "Back to your sign-in address",
			Lead:      []string{said},
			Button:    mailtpl.Link{Label: "Send them somewhere else", URL: settings},
			Calm:      true,
			Why:       "You got this email because your alerts now come to this address.",
		}),
	}
}

// alertsMovedMail tells the sign-in address that alerts go somewhere else
// now, after the new address was confirmed. Both are shown masked.
func alertsMovedMail(c store.AlertEmailChange, baseURL string) Message {
	from, now := MaskEmail(c.From), MaskEmail(c.To)

	const undo = "press “Go back to my sign-in address” under Alert email"

	said := "They went to " + from + " before. They go to " + now + " from now on."
	settings, forgot := baseURL+"/app/settings#alert-email", baseURL+forgotPath
	why := "You got this email because you sign in to OpenSI Health with this address."

	return Message{
		To:      c.SignIn,
		Subject: "Your OpenSI Health alerts have a new address",
		Text: "Your alerts have a new address. " + said + "\n\n" + wasYou + "\n\nIf it was not you, " + undo + ":\n" + settings +
			"\n\nThen set a new password:\n" + forgot + "\n\n" + why + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: said,
			Heading:   "A new place for your alerts",
			Lead:      []string{said, wasYou},
			Button:    mailtpl.Link{Label: "It was not me", URL: settings},
			Calm:      true,
			Note:      "If it was not you, " + undo + ". Then set a new password.",
			Secondary: mailtpl.Link{Label: "Set a new password", URL: forgot},
			Why:       why,
		}),
	}
}
