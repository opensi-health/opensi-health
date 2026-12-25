package notify

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
	"github.com/opensi-health/opensi-health/internal/store"
)

// manyNamed is how many services one message names; the rest are counted.
const manyNamed = 25

// HandleServices tells a team of changes of its own services that came
// together, as when a host that many of them share fails, in one message. A
// webhook gets each on its own, since a program reads it. Each change is
// recorded by itself, and no channel hears of one twice. An error says that
// the channels could not be read, a delivery not claimed, or that no channel
// got an alert and another try may: the caller tells it again.
func (d *Dispatcher) HandleServices(ctx context.Context, alerts []myservices.Alert) error {
	if len(alerts) == 0 {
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

	for _, a := range alerts {
		// The message is one email whatever it names, so an end does not
		// wait here for the service to fail again.
		switch {
		case a.Event == myservices.Failing:
			silent[a] = d.again(ctx, a)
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

	err = cmp.Or(failed...)

	for _, a := range alerts {
		var (
			all    outcome
			mailed = !silent[a]
		)

		for i, c := range channels {
			f, ok := done[i][a]
			if !ok {
				continue
			}

			all.add(f)
			mailed = mailed && (c.Kind != account.ChannelEmail || f != owed)
		}

		if a.Event == myservices.Recovered && mailed {
			d.told(ctx, a)
		}

		if err == nil && all.untold() {
			err = errUntold
		}
	}

	return err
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

		id, f, err := d.claimOwn(ctx, j, a.ServiceID, event, key)
		if failed = cmp.Or(failed, err); f != ours {
			done[a] = f

			continue
		}

		if c.Kind != account.ChannelWebhook {
			list = append(list, claim{a, j, id, event, key})

			continue
		}

		msg, err := serviceMessage(a, serviceExtra{times: 1}, d.o.BaseURL, d.o.Now())
		if err == nil {
			err = d.attempt(ctx, c, msg)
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

				one, err := serviceMessage(x.a, serviceExtra{times: 1}, d.o.BaseURL, d.o.Now())
				if err == nil {
					err = d.repo.HoldForDigest(rec, x.id, digestLine(one, d.o.Now()))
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

	err := d.attempt(ctx, c, servicesMessage(left, last, d.o.BaseURL))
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
			}

			continue
		}

		done[x.a] = d.ended(sent, x.j, x.id, x.event, x.key, err)
	}

	return done, failed
}

// servicesMessage is one message about several services. It names them, and
// leaves their addresses out as serviceMessage does.
func servicesMessage(alerts []myservices.Alert, last, baseURL string) Message {
	n := map[myservices.Event]int{}
	for _, a := range alerts {
		n[a.Event]++
	}

	var parts []string

	if k := n[myservices.Failing]; k > 0 {
		parts = append(parts, count(k, "is not answering", "are not answering"))
	}

	if k := n[myservices.Recovered]; k > 0 {
		parts = append(parts, count(k, "is answering again", "are answering again"))
	}

	if k := n[myservices.GaveUp]; k > 0 {
		parts = append(parts, count(k, "is paused", "are paused"))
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

		name, what := oneLine(a.Name), manyLine(a)
		lines = append(lines, `"`+name+`": `+what)
		facts = append(facts, mailtpl.Fact{Key: name, Value: what})
	}

	body := "Several of your services changed at about the same time.\n\n" + strings.Join(lines, "\n") + "\n"
	note := ""

	if n[myservices.Failing] > 0 {
		note = "When many fail at once, look first at what they share, such as their host. " + oneServer
		body += "\n" + note + "\n"
	}

	if last != "" {
		body += "\n" + last + "\n"
		note = strings.TrimSpace(note + " " + last)
	}

	chip := mailtpl.Chip{Label: "Not answering", Slug: "major-outage"}
	if n[myservices.Failing] == 0 && n[myservices.GaveUp] == 0 {
		chip = mailtpl.Chip{Label: "Recovered", Slug: "operational"}
	}

	return Message{
		Subject: subject,
		Text:    body + "\nYou get this because your team added these services. Your services and where their alerts go: " + page + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Heading: subject, Chip: chip, Preheader: "Several of your services changed at about the same time.",
			Lead: []string{"Several of your services changed at about the same time."}, Facts: facts, Note: note,
			Button: mailtpl.Link{Label: "Open your services", URL: page},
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

func manyLine(a myservices.Alert) string {
	switch a.Event {
	case myservices.Recovered:
		return "answering again after " + Span(a.At.Sub(a.Since))
	case myservices.GaveUp:
		return "not answering since " + a.Since.UTC().Format(stamp) + ", so we stopped checking it"
	}

	return "not answering since " + a.Since.UTC().Format(stamp) + ". " + oneLine(a.Why)
}
