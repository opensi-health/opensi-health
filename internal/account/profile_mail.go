package account

import (
	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The two emails about a person's own account.

// alertEmailMail asks an address to confirm that alerts may go to it. It may
// reach a stranger, so it says who asked only as a masked address and holds
// nothing anyone typed.
func alertEmailMail(to, account, link string) Message {
	const (
		what   = "Until then no alert is sent here."
		expiry = "The link works once and expires in 24 hours. If you did not ask for it, ignore this email and nothing will be sent."
	)

	lead := "The OpenSI Health account " + account + " asked to get its alert email at this address."

	return Message{
		To:      to,
		Subject: "Confirm this address for OpenSI Health alerts",
		Text:    lead + " To confirm it, open this link:\n\n" + link + "\n\n" + what + " " + expiry + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: "Confirm that alerts may go to this address.",
			Heading:   "Confirm your alert address",
			Lead:      []string{lead, what},
			Button:    mailtpl.Link{Label: "Confirm this address", URL: link},
			Note:      expiry,
			Why:       "You got this email because this address was entered as an alert address on OpenSI Health.",
		}),
	}
}

// accountDeletedMail is the last email to an address: its account is gone.
func accountDeletedMail(to, baseURL string) Message {
	const (
		done  = "Your OpenSI Health account was deleted, as you asked. No alert will be sent to you any more."
		again = "If you sign in with this address again, a new and empty account is made."
	)

	return Message{
		To:      to,
		Subject: "Your OpenSI Health account was deleted",
		Text:    done + "\n\n" + again + "\n\n" + baseURL + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: done,
			Heading:   "Your account was deleted",
			Lead:      []string{done, again},
			Button:    mailtpl.Link{Label: "Open OpenSI Health", URL: baseURL},
			Why:       "You got this email because the account of this address was deleted. It is the last one about that account.",
		}),
	}
}

// alertsStoppedMail tells a person, at their sign-in address, that the link in
// an alert email moved their alerts back to it. from is the masked address.
func alertsStoppedMail(to, from, baseURL string) Message {
	said := "Alerts to " + from + " were stopped from a link in an alert email. They come to this address now."
	settings := baseURL + "/app/settings"

	return Message{
		To:      to,
		Subject: "Your OpenSI Health alerts come to this address now",
		Text:    said + "\n\nTo change where they go: " + settings + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: said,
			Heading:   "Your alerts come to this address now",
			Lead:      []string{said},
			Button:    mailtpl.Link{Label: "Open your settings", URL: settings},
			Why:       "You got this email because your alerts now come to this address.",
		}),
	}
}

// alertsMovedMail tells the sign-in address that alerts go somewhere else
// now, after the new address was confirmed. Both are shown masked.
func alertsMovedMail(c store.AlertEmailChange, baseURL string) Message {
	said := "Your alerts went to " + MaskEmail(c.From) + ". They go to " + MaskEmail(c.To) + " now."
	settings := baseURL + "/app/settings#alert-email"
	undo := "To undo this, open your settings and, under Alert email, press “Go back to my sign-in address”."

	forgot := "If it was not you, also set a new password: " + baseURL + forgotPath

	return Message{
		To:      c.SignIn,
		Subject: "Where your OpenSI Health alerts go has changed",
		Text:    said + "\n\n" + undo + "\n\n" + settings + "\n\n" + forgot + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: said,
			Heading:   "Your alerts go to another address",
			Lead:      []string{said, undo},
			Button:    mailtpl.Link{Label: "Open your settings", URL: settings},
			Note:      forgot,
			Why:       "You got this email because you sign in to OpenSI Health with this address.",
		}),
	}
}
