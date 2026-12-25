package account

import (
	"context"
	"crypto/subtle"
	stdhtml "html"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// An alert email to an address confirmed as "another address for alerts" can
// be read by someone who has no account here, so it carries a link that stops
// the alerts to that address without signing in. As with the weekly email,
// opening the link changes nothing: the page has one button.
const alertStopPath = "/alert-email/stop"

// methodStopLink is how the audit log says a change was made with that link.
const methodStopLink = "stop link"

// stopToken proves that a link was made by us for one person's alert address.
// It names the person, not the address, and stops working when they change the
// address or confirm one again.
func (p *Profiles) stopToken(userID uint64, email string, confirmed time.Time) string {
	return idText(userID) + "." + hmacHex(p.secret, "alert-stop|"+idText(userID)+"|"+email+"|"+
		strconv.FormatInt(confirmed.UnixMilli(), 10))
}

// stopURL is the link for an email to an address. ok is false when the
// address is not one confirmed for alerts, or no link can be built. It names
// whoever confirmed the address last.
func (p *Profiles) stopURL(ctx context.Context, email string) (link string, ok bool) {
	if p.secret == "" {
		return "", false
	}

	var v store.Profile

	ids, err := p.repo.AlertEmailUsers(ctx, email)
	if err == nil && len(ids) > 0 {
		v, ok, err = p.repo.Profile(ctx, ids[len(ids)-1], p.now())
	}

	if err != nil {
		p.log.Errorf("account: the link that stops alerts to an address was left out of an email: %v", err)

		return "", false
	}

	if !ok {
		return "", false
	}

	return p.baseURL + alertStopPath + "?token=" + url.QueryEscape(p.stopToken(v.UserID, email, v.AlertEmailAt)), true
}

// stopTarget is the person a token names, with the address it stops alerts to.
func (p *Profiles) stopTarget(ctx context.Context, token string) (named store.Profile, ok bool, err error) {
	id, _, cut := strings.Cut(token, ".")
	userID, perr := strconv.ParseUint(id, 10, 64)

	if p.secret == "" || !cut || perr != nil {
		return named, false, nil
	}

	v, found, err := p.repo.Profile(ctx, userID, p.now())
	if err != nil || !found || v.AlertEmail == "" {
		return named, false, err
	}

	if subtle.ConstantTimeCompare([]byte(token), []byte(p.stopToken(userID, v.AlertEmail, v.AlertEmailAt))) != 1 {
		return named, false, nil
	}

	return v, true, nil
}

// StopAlertEmail stops the alerts to the address of a link: everyone who had
// confirmed it for alerts gets theirs at their sign-in address from now on,
// and is told so there.
func (p *Profiles) StopAlertEmail(ctx context.Context, token string) (bool, error) {
	named, ok, err := p.stopTarget(ctx, token)
	if err != nil || !ok {
		return false, err
	}

	ids, err := p.repo.AlertEmailUsers(ctx, named.AlertEmail)
	if err != nil {
		return false, err
	}

	// The person the token names goes last: until then the link still works,
	// so a stop that failed half way can be pressed again.
	ids = append(slices.DeleteFunc(ids, func(id uint64) bool { return id == named.UserID }), named.UserID)

	for _, id := range ids {
		if id != named.UserID {
			v, found, err := p.repo.Profile(ctx, id, p.now())
			if err != nil {
				return false, err
			}

			// A confirmation newer than the link is not undone by it.
			if !found || v.AlertEmailAt.After(named.AlertEmailAt) {
				continue
			}
		}

		if err := p.stopFor(ctx, id, named.AlertEmail); err != nil {
			return false, err
		}
	}

	return true, nil
}

// stopFor moves one person's alerts back to their sign-in address because a
// link said so. The audit log names no actor, since the person did not do it,
// and they are emailed.
func (p *Profiles) stopFor(ctx context.Context, userID uint64, from string) error {
	c, err := p.repo.ResetAlertEmail(ctx, userID, p.now())
	if err != nil {
		return err
	}

	for _, team := range c.Teams {
		p.audit.Record(ctx, Entry{
			TeamID: team, Action: ActAlertEmail, TargetType: targetUser, TargetID: idText(userID),
			Detail: Detail{Method: methodStopLink, From: MaskEmail(from), To: MaskEmail(c.To)},
		})
	}

	p.tellStopped(ctx, c.To, from)

	return nil
}

// tellStopped emails a sign-in address that its alerts were moved back there.
// The move stands whatever becomes of the email.
func (p *Profiles) tellStopped(ctx context.Context, to, from string) {
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()

	giveBack, ok := take(mctx, p.takeNotice)
	if !ok {
		p.log.Errorf("account: no email is left today to say that alerts to an address were stopped")

		return
	}

	if err := p.mail.Send(mctx, alertsStoppedMail(to, MaskEmail(from), p.baseURL)); err != nil {
		giveBack()
		// A mail service's answer can quote the address, so it is left out.
		p.log.Errorf("account: the email that says alerts to an address were stopped was not sent")
	}
}

// alertMailer adds the stop link to the emails that need it.
type alertMailer struct {
	next     Mailer
	profiles *Profiles
}

// Send implements Mailer.
func (a alertMailer) Send(ctx context.Context, m Message) error {
	if link, ok := a.profiles.stopURL(ctx, m.To); ok {
		m.Unsubscribe = link
		m.Text = strings.TrimRight(m.Text, "\n") + "\n\nStop the alerts sent to this address: " + link + "\n"

		if i := strings.LastIndex(m.HTML, "</body>"); i >= 0 {
			m.HTML = m.HTML[:i] + `<p style="margin:12px 28px 24px;font:12px/1.6 Helvetica,Arial,sans-serif;text-align:center;">` +
				`<a href="` + stdhtml.EscapeString(link) + `" style="color:#4D5F5C;text-decoration:underline;">` +
				`Stop the alerts sent to this address</a></p>` + "\n" + m.HTML[i:]
		}
	}

	return a.next.Send(ctx, m)
}

// AlertMailer is what alerts are sent through.
func (h *Handlers) AlertMailer() Mailer { return alertMailer{next: h.Mailer, profiles: h.Profiles} }

func (h *Handlers) stopPage(ctx *gofr.Context, data map[string]any, failure error) (any, error) {
	ex := httpx.From(ctx)
	// The page's address holds the link's token.
	ex.SetHeader("Referrer-Policy", "strict-origin")
	ex.SetHeader("Cache-Control", "no-store")

	data["Stop"] = true

	return h.page(ctx, pageAlertEmail, nil, data, failure)
}

var errStopLink = httpx.NotFound("This link no longer works: the alerts to that address were stopped already, " +
	"or the address was changed since.")

// AlertStopPage is GET /alert-email/stop?token=: one button.
func (h *Handlers) AlertStopPage(ctx *gofr.Context) (any, error) {
	token := newsletterToken(ctx)

	named, ok, err := h.Profiles.stopTarget(ctx, token)
	if err == nil && !ok {
		err = errStopLink
	}

	if err != nil {
		return h.stopPage(ctx, map[string]any{}, err)
	}

	return h.stopPage(ctx, map[string]any{"Ask": named.AlertEmail, "Token": token}, nil)
}

// AlertStop is POST /alert-email/stop. As for the weekly email, the link's
// token alone proves the request: a mail program's own "unsubscribe" button
// posts here from nowhere in particular.
func (h *Handlers) AlertStop(ctx *gofr.Context) (any, error) {
	ok, err := h.Profiles.StopAlertEmail(ctx, newsletterToken(ctx))
	if err == nil && !ok {
		err = errStopLink
	}

	if err != nil {
		return h.stopPage(ctx, map[string]any{}, err)
	}

	return h.stopPage(ctx, map[string]any{"Stopped": true}, nil)
}
