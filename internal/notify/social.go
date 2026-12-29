package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// PostLimit is the longest post we write. X allows 280 characters and
// Bluesky 300; one text serves both.
const PostLimit = 280

// SocialConfig is read once from the environment. A network whose
// credentials are missing is skipped without a word.
type SocialConfig struct {
	XToken          string // X_API_TOKEN: an OAuth 2.0 user-context token with tweet.write
	BlueskyHandle   string // BLUESKY_HANDLE
	BlueskyPassword string // BLUESKY_APP_PASSWORD
}

// Social posts major outages and their resolution to X and Bluesky.
type Social struct {
	repo    Repo
	enabled func() bool
	cfg     SocialConfig
	o       Options

	// API roots; tests replace them.
	XAPI       string
	BlueskyAPI string
}

// NewSocial builds the poster. enabled is flags.social_posting, read on
// every event so the flag can change without a restart. Options.HTTP is used
// as given; the default is a plain client with the send timeout, since these
// are fixed vendor endpoints rather than customer URLs.
func NewSocial(repo Repo, enabled func() bool, cfg SocialConfig, o Options) *Social {
	o.BaseURL = strings.TrimRight(o.BaseURL, "/")

	if o.Now == nil {
		o.Now = time.Now
	}

	if o.Logger == nil {
		o.Logger = nopLogger{}
	}

	if o.HTTP == nil {
		o.HTTP = &http.Client{Timeout: SendTimeout}
	}

	if o.IncidentURL == nil {
		base := o.BaseURL
		o.IncidentURL = func(inc *incident.Incident) string { return fmt.Sprintf("%s/incidents/%d", base, inc.ID) }
	}

	return &Social{
		repo: repo, enabled: enabled, cfg: cfg, o: o,
		XAPI: "https://api.x.com", BlueskyAPI: "https://bsky.social",
	}
}

// Social post moments.
const (
	momentOpen     = "open"
	momentResolved = "resolved"
)

// SocialText is the post for an event, and whether the event is one we post
// about: an incident reaching Major outage, and the end of one that did.
func SocialText(ev incident.Event, link string, now time.Time) (text, moment string, ok bool) {
	inc := &ev.Incident
	if inc.Severity != status.Major {
		return "", "", false
	}

	name := inc.ServiceName
	if name == "" {
		name = inc.Service
	}

	var head string

	switch {
	case ev.Kind == incident.Resolved:
		moment = momentResolved
		head = fmt.Sprintf("Resolved: %s is back after a major outage.", name)
		if d := lastedText(inc, now); d != "" {
			head = fmt.Sprintf("Resolved: %s is back after a major outage that lasted %s.", name, d)
			if !inc.OneLevel() {
				head = fmt.Sprintf("Resolved: %s is back after an incident of %s, a major outage at its worst.", name, d)
			}
		}

		if lead, ok := inc.Lead(); ok {
			head += fmt.Sprintf(" We saw it %s before the provider's status page.", Span(lead))
		}
	case inc.Open() && inc.Current == status.Major:
		moment = momentOpen
		head = fmt.Sprintf("Major outage: %s. Detected %s.", name, inc.StartedAt.UTC().Format("15:04 UTC"))
		if inc.Detail.AlreadyOpen {
			head = fmt.Sprintf("Major outage: %s. Already open when we started watching.", name)
		}
	default:
		return "", "", false
	}

	// An incident read from the provider's page is posted as what that page
	// does, not in our words as if they were the provider's (I108). One that only our
	// checks of the API server found is posted as that.
	if inc.FromOfficial() || inc.ServerCheck() {
		v := view{Name: name, StillBad: inc.Detail.StillBad}
		v.say(inc, ev.Reopened)

		switch moment {
		case momentResolved:
			head = v.Gone
		default:
			head = v.Head + "."
		}
	}

	// The link always fits; the sentence gives way to it.
	room := PostLimit - utf8.RuneCountInString(link) - 1
	if room < 2 {
		// A link that fills the post leaves no room for a sentence.
		return link, moment, true
	}

	if r := []rune(head); len(r) > room {
		head = strings.TrimSpace(string(r[:room-1])) + "…"
	}

	return head + " " + link, moment, true
}

// HandleIncident posts about the event when the flag is on. Each moment of
// an incident is posted once per network, across restarts and instances.
func (s *Social) HandleIncident(ctx context.Context, ev incident.Event) {
	if s == nil || s.enabled == nil || !s.enabled() {
		return
	}

	link := s.o.IncidentURL(&ev.Incident)

	text, moment, ok := SocialText(ev, link, s.o.Now())
	if !ok {
		return
	}

	if s.cfg.XToken != "" {
		s.once(ctx, ev.Incident.ID, "x", moment, func() error { return s.postX(ctx, text) })
	}

	if s.cfg.BlueskyHandle != "" && s.cfg.BlueskyPassword != "" {
		s.once(ctx, ev.Incident.ID, "bluesky", moment, func() error { return s.postBluesky(ctx, text, link) })
	}
}

// once claims the post in alert_deliveries (team, rule and channel zero)
// before sending, the same way alerts are deduplicated.
func (s *Social) once(ctx context.Context, incidentID uint64, network, moment string, send func() error) {
	event := "social-" + network + "-" + moment

	id, fresh, err := s.repo.InsertDelivery(ctx, store.Delivery{
		IncidentID: incidentID, Event: event, DedupeKey: DedupeKey(0, 0, incidentID, event),
	}, s.o.Now())
	if err != nil || !fresh {
		if err != nil {
			s.o.Logger.Errorf("notify: claiming social post: %v", err)
		}

		return
	}

	outcome, text := store.DeliverySent, ""
	if err := send(); err != nil {
		outcome, text = store.DeliveryFailed, safeError(err)
		s.o.Logger.Errorf("notify: %s post failed: %s", network, text)
	}

	rec, cancel := recording(ctx)
	defer cancel()

	if err := s.repo.FinishDelivery(rec, id, outcome, text, s.o.Now()); err != nil {
		s.o.Logger.Errorf("notify: recording social post: %v", err)
	}
}

func (s *Social) call(ctx context.Context, endpoint, bearer string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, SendTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", "application/json")

	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}

	resp, err := s.o.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}

	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s answered %d", req.URL.Host, resp.StatusCode)
	}

	if out == nil {
		return nil
	}

	return json.Unmarshal(raw, out)
}

func (s *Social) postX(ctx context.Context, text string) error {
	return s.call(ctx, s.XAPI+"/2/tweets", s.cfg.XToken, map[string]string{"text": text}, nil)
}

func (s *Social) postBluesky(ctx context.Context, text, link string) error {
	var session struct {
		AccessJwt string `json:"accessJwt"`
		DID       string `json:"did"`
	}

	if err := s.call(ctx, s.BlueskyAPI+"/xrpc/com.atproto.server.createSession", "",
		map[string]string{"identifier": s.cfg.BlueskyHandle, "password": s.cfg.BlueskyPassword}, &session); err != nil {
		return err
	}

	if session.AccessJwt == "" || session.DID == "" {
		return errors.New("bluesky session has no token")
	}

	record := map[string]any{
		"$type":     "app.bsky.feed.post",
		"text":      text,
		"createdAt": s.o.Now().UTC().Format(time.RFC3339),
	}

	// Bluesky does not link bare URLs; a facet marks the bytes that are one.
	if at := strings.LastIndex(text, link); at >= 0 && link != "" {
		record["facets"] = []map[string]any{{
			"index":    map[string]int{"byteStart": at, "byteEnd": at + len(link)},
			"features": []map[string]string{{"$type": "app.bsky.richtext.facet#link", "uri": link}},
		}}
	}

	return s.call(ctx, s.BlueskyAPI+"/xrpc/com.atproto.repo.createRecord", session.AccessJwt,
		map[string]any{"repo": session.DID, "collection": "app.bsky.feed.post", "record": record}, nil)
}

// SocialConfigFrom reads the social credentials from GoFr's config.
func SocialConfigFrom(cfg interface{ Get(string) string }) SocialConfig {
	return SocialConfig{
		XToken:          cfg.Get("X_API_TOKEN"),
		BlueskyHandle:   cfg.Get("BLUESKY_HANDLE"),
		BlueskyPassword: cfg.Get("BLUESKY_APP_PASSWORD"),
	}
}
