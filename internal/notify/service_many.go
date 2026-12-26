package notify

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
	"github.com/opensi-health/opensi-health/internal/store"
)

// manyNamed is how many services one message names; the rest are counted.
const manyNamed = 25

// HandleServices tells a team of changes of its own services that came
// together, as when a host that many of them share fails, in one message. A
// webhook gets each on its own, since a program reads it. Each change is
// recorded by itself, and no channel hears of one twice. Of several about one
// service only the last is told. An error says that the channels could not be
// read, or names the alerts a channel is still to get (myservices.Untold): the
// caller tells those again.
func (d *Dispatcher) HandleServices(ctx context.Context, alerts []myservices.Alert) error {
	if alerts = newest(alerts); len(alerts) == 0 {
		return nil
	}

	team, plan := alerts[0].TeamID, account.ParsePlan(alerts[0].Plan)

	channels, err := d.repo.EnabledChannels(ctx, team)
	if err != nil {
		return fmt.Errorf("notify: channels of team %d: %w", team, err)
	}

	if len(alerts) == 1 {
		return d.HandleService(ctx, alerts[0])
	}

	var (
		picks  = map[uint64][]uint64{}
		silent = map[myservices.Alert]bool{} // nothing new by email
	)

	var (
		untold  []myservices.Alert
		stopped error
	)

	// A failure is never told after its end, nor before the end of the one
	// before it has landed.
	alerts = slices.DeleteFunc(slices.Clone(alerts), func(a myservices.Alert) bool {
		if a.Event != myservices.Failing {
			return false
		}

		if d.hasEnded(ctx, a) {
			return true
		}

		same, err := d.again(ctx, a)
		if err != nil {
			untold, stopped = append(untold, a), err

			return true
		}

		silent[a] = same

		return false
	})

	for _, a := range alerts {
		// The message is one email whatever it names, so an end does not
		// wait here for the service to fail again.
		switch {
		case a.Event == myservices.Failing: // asked above
		case a.Event == myservices.Recovered && d.ends.holds(a):
			silent[a] = true
		default:
			d.ends.forget(a.ServiceID)
		}

		if _, ok := picks[a.ServiceID]; ok {
			continue
		}

		// Picks that cannot be read reach every channel, as in HandleService.
		if picks[a.ServiceID], err = d.repo.ServicePicks(ctx, a.ServiceID); err != nil {
			d.o.Logger.Errorf("notify: channels picked for service %d: %v", a.ServiceID, err)
		}
	}

	channels = slices.DeleteFunc(channels, func(c store.AlertChannel) bool { return account.CanUseChannel(plan, c.Kind) != nil })

	var (
		wg     sync.WaitGroup
		done   = make([]map[myservices.Alert]fate, len(channels))
		failed = make([]error, len(channels))
		others []string
	)

	for _, c := range channels {
		if n := account.ChannelLabel(c.Kind, c.Target); c.Kind != account.ChannelEmail && !slices.Contains(others, n) {
			others = append(others, n)
		}
	}

	for i, c := range channels {
		var mine []myservices.Alert

		for _, a := range alerts {
			if c.Kind == account.ChannelEmail && silent[a] {
				continue
			}

			if p := picks[a.ServiceID]; len(p) == 0 || slices.Contains(p, c.ID) {
				mine = append(mine, a)
			}
		}

		wg.Add(1)

		go func() {
			defer wg.Done()

			done[i], failed[i] = d.deliverServices(ctx, c, plan, mine, joinAnd(others))
		}()
	}

	wg.Wait()

	for _, a := range alerts {
		var waiting, unmailed bool

		for i, c := range channels {
			if f, ok := done[i][a]; ok && f == owed {
				waiting = true
				unmailed = unmailed || c.Kind == account.ChannelEmail
			}
		}

		if a.Event == myservices.Recovered && !silent[a] && !unmailed {
			d.told(ctx, a)
		}

		if waiting {
			untold = append(untold, a)
		}
	}

	if len(untold) == 0 {
		return nil
	}

	return &myservices.Untold{Alerts: untold, Err: cmp.Or(stopped, cmp.Or(failed...), errUntold)}
}

// newest keeps the last alert about each service.
func newest(alerts []myservices.Alert) []myservices.Alert {
	var out []myservices.Alert

	for i, a := range alerts {
		if !slices.ContainsFunc(alerts[i+1:], func(b myservices.Alert) bool { return b.ServiceID == a.ServiceID }) {
			out = append(out, a)
		}
	}

	return out
}

// deliverServices sends one channel what it has not heard of yet, and says
// what became of each alert. others are the team's other channels, by name.
func (d *Dispatcher) deliverServices(ctx context.Context, c store.AlertChannel, plan account.Plan, alerts []myservices.Alert,
	others string) (done map[myservices.Alert]fate, failed error) {
	type claim struct {
		a          myservices.Alert
		j          job
		id         uint64
		event, key string
	}

	var list []claim

	done = map[myservices.Alert]fate{}

	rec, cancel := recording(ctx)
	defer cancel()

	for _, a := range alerts {
		event := serviceEvents[a.Event]
		j := job{match: store.RuleMatch{TeamID: a.TeamID, Plan: a.Plan}, channel: c}
		key := serviceKey(c.ID, a, event)

		// The team's history names each change, and one that did not arrive
		// is sent again by itself.
		one, wrong := serviceMessage(a, serviceExtra{times: 1}, d.o.BaseURL, d.o.Now())
		if wrong == nil {
			j.msg = &one
		}

		id, f, err := d.claimOwn(ctx, j, a.ServiceID, event, key)
		if failed = cmp.Or(failed, err); f != ours {
			done[a] = f

			continue
		}

		if c.Left {
			d.skipLeft(rec, id)

			done[a] = lost

			continue
		}

		if c.Kind != account.ChannelWebhook {
			list = append(list, claim{a, j, id, event, key})

			continue
		}

		if err = wrong; err == nil {
			err = d.attemptOwn(ctx, c, one)
		}

		rec, cancel := recording(ctx)
		done[a] = d.ended(rec, j, id, event, key, err)
		cancel()
	}

	if len(list) == 0 {
		return done, failed
	}

	left := make([]myservices.Alert, len(list))
	for i, x := range list {
		left[i] = x.a
	}

	last, giveBack := "", func() {}

	if c.Kind == account.ChannelEmail {
		n, back, ok := d.takeOwn(ctx, list[0].a.TeamID, plan)

		if !ok {
			for _, x := range list {
				done[x.a] = had

				err := error(nil)
				if x.j.msg != nil {
					err = d.repo.HoldForDigest(rec, x.id, digestLine(*x.j.msg, d.o.Now()))
				}

				if err != nil {
					d.o.Logger.Errorf("notify: keeping delivery %d for the digest: %v", x.id, err)

					done[x.a], failed = owed, cmp.Or(failed, err)
				}
			}

			return done, failed
		}

		giveBack = back

		if limit := account.LimitsFor(plan).OwnEmails; n == limit {
			last = lastEmail(limit, others, d.o.BaseURL)
		}
	}

	msg := servicesMessage(left, last, d.o.BaseURL, d.o.Now())

	// One email of these alerts and no other has a key of its own.
	keys := make([]string, len(list))
	for i, x := range list {
		keys[i] = x.key
	}

	msg.Key = DedupeKey(0, c.ID, 0, "services", keys...)

	err := d.attemptOwn(ctx, c, msg)
	if later(err) {
		giveBack()
	}

	sent, stop := recording(ctx)
	defer stop()

	for i, x := range list {
		// The first stands for the email in the day's count; the others went
		// with it, as those of a digest do.
		if i > 0 && err == nil && c.Kind == account.ChannelEmail {
			done[x.a] = had

			if err := d.repo.FinishDelivery(sent, x.id, store.DeliveryDigested, "", d.o.Now()); err != nil {
				d.o.Logger.Errorf("notify: recording delivery %d: %v", x.id, err)
				d.tries.settle(x.key, had, d.o.Now())
			} else {
				d.arrived(sent, x.id, x.key)
			}

			continue
		}

		done[x.a] = d.ended(sent, x.j, x.id, x.event, x.key, err)
	}

	return done, failed
}

// servicesMessage is one message about several services. It names them, and
// leaves their addresses out as serviceMessage does.
func servicesMessage(alerts []myservices.Alert, last, baseURL string, now time.Time) Message {
	n := map[myservices.Event]int{}

	// Of those that fail or are given up, how many report to us by ping: we
	// make no checks of them.
	var missed, pinging, pingGaveUp int

	for _, a := range alerts {
		n[a.Event]++

		switch {
		case !a.Ping:
		case a.Event == myservices.GaveUp:
			pingGaveUp++
		case a.Event == myservices.Failing:
			pinging++

			if netguard.Reason(a.Reason) == myservices.NoPing {
				missed++
			}
		}
	}

	var parts []string

	if k := n[myservices.Failing]; k > 0 {
		switch {
		case pinging == 0:
			parts = append(parts, count(k, "is failing our checks", "are failing our checks"))
		case missed == k:
			parts = append(parts, count(k, "sent no ping when one was due", "sent no ping when one was due"))
		default:
			parts = append(parts, count(k, "is failing", "are failing"))
		}
	}

	if k := n[myservices.Recovered]; k > 0 {
		parts = append(parts, count(k, "is back", "are back"))
	}

	if k := n[myservices.GaveUp]; k > 0 {
		word := "checked"
		if pingGaveUp == k {
			word = "watched"
		} else if pingGaveUp > 0 {
			word = "checked or watched"
		}

		parts = append(parts, count(k, "is no longer "+word, "are no longer "+word))
	}

	subject := strings.Join(parts, ", ")
	page := baseURL + "/app/services"

	var (
		lines []string
		facts []mailtpl.Fact
	)

	for i, a := range alerts {
		if i == manyNamed {
			lines = append(lines, "And "+strconv.Itoa(len(alerts)-manyNamed)+" more.")
			facts = append(facts, mailtpl.Fact{Key: "And", Value: strconv.Itoa(len(alerts)-manyNamed) + " more"})

			break
		}

		name, what := oneLine(a.Name), manyLine(a, now)
		lines = append(lines, name+": "+what)
		facts = append(facts, mailtpl.Fact{Key: name, Value: what})
	}

	body := together + "\n\n" + strings.Join(lines, "\n") + "\n"
	note := ""

	if n[myservices.Failing] > 0 {
		note = "When several fail at once, look first at what they share, such as their host."
		if pinging < n[myservices.Failing] {
			note += " " + oneServer
		}
		body += "\n" + note + "\n"
	}

	if last != "" {
		body += "\n" + last + "\n"
	}

	line, add := splitLink(last)
	note = strings.TrimSpace(note + "\n\n" + line)

	chip, heading := mailtpl.Chip{Label: "Failing", Slug: "major-outage"}, "Your services need a look"
	if n[myservices.Failing] == 0 && n[myservices.GaveUp] == 0 {
		chip, heading = mailtpl.Chip{Label: "Recovered", Slug: "operational"}, "Your services work again"
	}

	return Message{
		Subject: subject,
		Text:    body + "\nYou get this because your team added these services. Your services and where their alerts go: " + page + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Heading: heading, Chip: chip, Preheader: namesOf(alerts), Lead: []string{together}, Facts: facts, Note: note, Secondary: add,
			Button: mailtpl.Link{Label: "See all your services", URL: page},
			Why:    "You get this because your team added these services on OpenSI Health.",
			Manage: mailtpl.Link{Label: "Your services and where their alerts go", URL: page},
		}),
		Slack:   "*" + slackEscape(subject) + "*\n" + slackEscape(strings.TrimSpace(body)),
		Discord: discordText(subject, body),
		Chat:    chatText(subject, body),
		Link:    page,
	}
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 of your services " + one
	}

	return strconv.Itoa(n) + " of your services " + many
}

// together opens a message about several services.
const together = "It happened at about the same time."

// namesOf is what an inbox shows after the subject of such a message.
func namesOf(alerts []myservices.Alert) string {
	names := make([]string, 0, len(alerts))
	for _, a := range alerts[:min(len(alerts), manyNamed)] {
		names = append(names, oneLine(a.Name))
	}

	return strings.Join(names, ", ") + "."
}

func manyLine(a myservices.Alert, now time.Time) string {
	since := clock(a.Since, now)

	switch a.Event {
	case myservices.Recovered:
		if a.Ping {
			return "A ping says it is well again, after " + Span(a.At.Sub(a.Since)) + "."
		}

		return "Passes again after " + Span(a.At.Sub(a.Since)) + "."
	case myservices.GaveUp:
		if a.Ping {
			return "No ping has said it is well since " + since + ", so we stopped watching it."
		}

		return "Failing since " + since + ", so we stopped checking it."
	}

	return "Failing since " + since + ". " + capital(oneLine(a.Why))
}
