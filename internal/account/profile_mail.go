package account

import "github.com/opensi-health/opensi-health/internal/notify/mailtpl"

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
