package human

import (
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
)

const (
	place = "Superhealth Koramangala"
	notUs = "OpenSI Health is not Superhealth. You book on their website; we hold no time for you."
)

// openingsMail is the one email about openings. The subject can show on a locked
// phone, so it names no doctor. last says that it is the free one: whoever finds
// the time taken must not wait for another email.
func openingsMail(to, base string, docs map[string]doctor, open []slot, last bool) account.Message {
	manage := base + "/human#alerts"
	e := mailtpl.Email{
		Note:   "Times go quickly. If it is taken when you open it, look for another on the same website.\n\n" + notUs,
		Why:    "You follow a doctor or a specialty at " + place + " on OpenSI Health.",
		Manage: mailtpl.Link{Label: "Change or stop these emails", URL: manage},
	}
	if last {
		e.Note = "This time wasn’t listed yet when you followed, so your one free email went to it. We won’t write again. If the time is taken when you open it, look for another on the same website.\n\n" + notUs
		e.Why = "You asked for an email about a doctor or a specialty at " + place + " on OpenSI Health."
		e.Manage.Label = "What you follow, and what we keep"
	}
	m := account.Message{To: to}
	var text strings.Builder
	if len(open) == 1 {
		d, when := docs[open[0].Doctor], open[0].Long()
		m.Subject, m.Preheader = "An appointment you follow is open", "See who and when, and book it on their website."
		e.Heading = "An appointment is open"
		e.Facts = []mailtpl.Fact{{Key: "Doctor", Value: d.Name}, {Key: "Specialty", Value: d.Specialty}, {Key: "When", Value: when}}
		e.Button = mailtpl.Link{Label: "Book on Superhealth", URL: open[0].URL()}
		fmt.Fprintf(&text, "%s (%s) has an open appointment at %s:\n%s\n\nBook on Superhealth:\n%s\n", d.Name, d.Specialty, place, when, open[0].URL())
	} else {
		m.Subject, m.Preheader = fmt.Sprintf("%d appointments you follow are open", len(open)), "See who and when, and book one on their website."
		e.Heading = fmt.Sprintf("%d appointments are open", len(open))
		e.Lead = []string{"Press one to book it on Superhealth."}
		fmt.Fprintf(&text, "%d appointments are open at %s. Open a link to book on Superhealth.\n", len(open), place)
		for _, s := range open {
			d := docs[s.Doctor]
			e.Items = append(e.Items, mailtpl.Item{When: s.Long(), Title: d.Name + ", " + d.Specialty, URL: s.URL()})
			fmt.Fprintf(&text, "\n%s, %s\n%s\n%s\n", d.Name, d.Specialty, s.Long(), s.URL())
		}
	}
	e.Preheader = m.Preheader
	fmt.Fprintf(&text, "\n%s\n\n%s\n%s: %s\n", e.Note, e.Why, e.Manage.Label, manage)
	m.Text, m.HTML = text.String(), mailtpl.Part(e)
	// The same email handed over twice arrives once.
	m.Key = fmt.Sprintf("human-%x", sha256.Sum256([]byte(to+"\n"+m.Text)))
	return m
}
