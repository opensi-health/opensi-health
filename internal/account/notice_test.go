package account

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// noticeRig is a waitlist service over the fake repository, with the
// capability set of a configuration.
type noticeRig struct {
	repo *fakeRepo
	mail *flakyMailer
	log  *logLines
	clk  *clock
	caps Capabilities
}

func newNoticeRig(d Deps) *noticeRig {
	return &noticeRig{repo: newFakeRepo(), mail: &flakyMailer{}, log: &logLines{}, clk: newClock(), caps: d.Capabilities()}
}

// service builds a Waitlist the way NewHandlers does. Each call is a new
// process as far as the job can tell: nothing is remembered but the rows.
func (r *noticeRig) service() *Waitlist {
	news := NewNewsletter(r.repo, r.mail, "https://health.example", "s3cret", r.clk.now)
	w := NewWaitlist(r.repo, r.mail, news, r.caps, "https://health.example", r.clk.now, r.log)
	w.sleep = func(time.Duration) {}

	return w
}

func (r *noticeRig) add(t *testing.T, feature string, emails ...string) {
	t.Helper()

	for _, e := range emails {
		if err := r.repo.InsertWaitlist(context.Background(), e, feature, "/", "", true, r.clk.now()); err != nil {
			t.Fatal(err)
		}
	}
}

func (r *noticeRig) notified() int {
	n := 0

	for _, row := range r.repo.waitlist() {
		if !row.NotifiedAt.IsZero() {
			n++
		}
	}

	return n
}

func (r *noticeRig) claimed() int {
	n := 0

	for _, row := range r.repo.waitlist() {
		if !row.ClaimedAt.IsZero() && row.NotifiedAt.IsZero() {
			n++
		}
	}

	return n
}

var (
	mailOn  = Deps{ResendAPIKey: "re_1", SessionSecret: "s3cret"}
	fullyOn = Deps{
		ResendAPIKey: "re_1", SessionSecret: "s3cret",
		Billing: BillingConfig{StripeSecretKey: "sk", StripePricePro: "price_pro", StripePriceTeam: "price_team"},
		// Pro is sold only where the buyer's key can be kept.
		Cipher: func() *Cipher { c, _ := NewCipher(testKeyHex); return c }(),
	}
)

// With the capability absent nothing is sent and nothing is marked or
// claimed, whatever is on the list. Dev mode counts as absent: the log is not
// a mailbox.
func TestNoticeSendsNothingWhileTheCapabilityIsAbsent(t *testing.T) {
	for name, d := range map[string]Deps{
		"nothing configured": {},
		"dev mode":           {Dev: true, SessionSecret: "s3cret"},
		"dev mode, Resend":   {Dev: true, ResendAPIKey: "re_1", SessionSecret: "s3cret"},
		"Google and Stripe":  {GoogleClientID: "id", GoogleClientSecret: "x", Billing: fullyOn.Billing},
	} {
		r := newNoticeRig(d)
		r.add(t, FeatureSignin, "a@example.com", "b@example.com")
		r.add(t, FeaturePlanPro, "a@example.com")
		r.add(t, FeatureWeeklyEmail, "c@example.com")

		sent, err := r.service().Notify(context.Background(), nil)
		if err != nil || sent != 0 || len(r.mail.all()) != 0 || r.notified() != 0 || r.claimed() != 0 || len(r.repo.news) != 0 {
			t.Errorf("%s: sent %d (%v), %d mails, %d marked, %d claimed", name, sent, err, len(r.mail.all()), r.notified(), r.claimed())
		}
	}
}

// The capability arrives: every waiting row of a feature that is now live
// gets one mail, with a link, and is marked. Rows of a feature that is still
// coming soon wait. A second run sends nothing.
func TestNoticeOneMailPerRowWhenTheFeatureTurnsLive(t *testing.T) {
	// Mail is connected, payments are not.
	r := newNoticeRig(mailOn)
	r.add(t, FeatureSignin, "a@example.com", "b@example.com")
	r.add(t, FeatureAlerts, "a@example.com")
	r.add(t, FeaturePlanPro, "a@example.com", "d@example.com")
	r.add(t, FeatureAPI, "e@example.com")

	sent, err := r.service().Notify(context.Background(), nil)
	if err != nil || sent != 3 {
		t.Fatalf("sent %d, %v; want 3", sent, err)
	}

	got := map[string]string{}
	for _, m := range r.mail.all() {
		got[m.To+" "+m.Subject] = m.Text
	}

	for key, link := range map[string]string{
		"a@example.com You can now sign in to OpenSI Health": "https://health.example/signin",
		"b@example.com You can now sign in to OpenSI Health": "https://health.example/signin",
		"a@example.com Alerts are ready on OpenSI Health":    "https://health.example/signin",
	} {
		text, ok := got[key]
		if !ok || !strings.Contains(text, link) || !strings.Contains(text, "only email the waitlist sends") {
			t.Errorf("mail %q: present %v, text %q", key, ok, text)
		}
	}

	if r.notified() != 3 || r.claimed() != 0 {
		t.Fatalf("%d marked, %d still claimed; want 3 and 0", r.notified(), r.claimed())
	}

	for _, row := range r.repo.waitlist() {
		paid := row.Feature == FeaturePlanPro || row.Feature == FeatureAPI
		if paid != row.NotifiedAt.IsZero() {
			t.Errorf("row %s/%s: notified %v", row.Email, row.Feature, !row.NotifiedAt.IsZero())
		}
	}

	// Again, and again as a new process: nothing more.
	for i := 0; i < 2; i++ {
		if sent, _ := r.service().Notify(context.Background(), nil); sent != 0 || len(r.mail.all()) != 3 {
			t.Fatalf("run %d sent %d more; %d mails in all", i+2, sent, len(r.mail.all()))
		}
	}

	// Payments arrive too: the paid rows get theirs, the others nothing new.
	r.caps = fullyOn.Capabilities()

	if sent, _ := r.service().Notify(context.Background(), nil); sent != 3 || len(r.mail.all()) != 6 || r.notified() != 6 {
		t.Fatalf("after payments: sent %d, %d mails, %d marked", sent, len(r.mail.all()), r.notified())
	}

	var subjects []string
	for _, m := range r.mail.all()[3:] {
		subjects = append(subjects, m.Subject)
	}

	sort.Strings(subjects)

	if want := []string{"API keys are ready on OpenSI Health", "The Pro plan is ready on OpenSI Health", "The Pro plan is ready on OpenSI Health"}; !slices.Equal(subjects, want) {
		t.Fatalf("subjects = %v", subjects)
	}
}

// A send that fails marks nothing and keeps no claim: the next run sends it.
// In the end every address has exactly one mail.
func TestNoticeFailedSendIsRetriedAndNeverMarked(t *testing.T) {
	r := newNoticeRig(mailOn)
	r.add(t, FeatureSignin, "a@example.com", "b@example.com", "c@example.com")

	r.mail.failing(func(m Message) error {
		if m.To == "b@example.com" {
			return errors.New("transport said no to b@example.com")
		}

		return nil
	})

	w := r.service()

	sent, err := w.Notify(context.Background(), nil)
	if err != nil || sent != 2 || r.notified() != 2 || r.claimed() != 0 {
		t.Fatalf("first run: sent %d (%v), %d marked, %d claimed; want 2, 2, 0", sent, err, r.notified(), r.claimed())
	}

	// The failure is logged with the address masked.
	if log := r.log.text(); !strings.Contains(log, "b***@example.com") || strings.Count(log, "b@example.com") != 1 {
		// The one full address is inside the transport's own error text.
		t.Errorf("log = %q", log)
	}

	// Still failing: still unmarked, still unclaimed.
	if sent, _ := w.Notify(context.Background(), nil); sent != 0 || r.notified() != 2 || r.claimed() != 0 {
		t.Fatalf("second run: sent %d, %d marked, %d claimed", sent, r.notified(), r.claimed())
	}

	r.mail.failing(nil)

	// The run after the end of the list starts from the top again.
	total := 0
	for i := 0; i < 3 && total == 0; i++ {
		n, _ := w.Notify(context.Background(), nil)
		total += n
	}

	if total != 1 || r.notified() != 3 {
		t.Fatalf("after the transport recovered: sent %d, %d marked", total, r.notified())
	}

	to := r.mail.to()
	sort.Strings(to)

	if want := []string{"a@example.com", "b@example.com", "c@example.com"}; !slices.Equal(to, want) {
		t.Fatalf("mails went to %v, want one each to %v", to, want)
	}
}

// The process dies between the claim and the mark. The row keeps its claim,
// and no later run, in this process or a new one, sends it a second time.
func TestNoticeRestartMidBatchSendsNoDuplicate(t *testing.T) {
	r := newNoticeRig(mailOn)

	emails := make([]string, 0, 30)
	for i := 0; i < 30; i++ {
		emails = append(emails, fmt.Sprintf("p%02d@example.com", i))
	}

	r.add(t, FeatureSignin, emails...)

	// The tenth send goes out, and then the process is gone: stop is closed
	// and the context cancelled before the row could be marked.
	ctx, cancel := context.WithCancel(context.Background())
	stop := make(chan struct{})

	r.mail.mu.Lock()
	r.mail.before = func(m Message) {
		if m.To == "p09@example.com" {
			close(stop)
			cancel()
		}
	}
	r.mail.mu.Unlock()

	first := r.service()

	sent, _ := first.Notify(ctx, stop)
	if sent != 10 {
		t.Fatalf("the interrupted run sent %d, want 10", sent)
	}

	r.mail.mu.Lock()
	r.mail.before = nil
	r.mail.mu.Unlock()

	// A new process finishes the list.
	for i := 0; i < 3; i++ {
		if _, err := r.service().Notify(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
	}

	to := r.mail.to()
	sort.Strings(to)

	if !slices.Equal(to, emails) {
		t.Fatalf("%d mails for 30 rows: %v", len(to), to)
	}

	// A claim whose process died before the send is not taken over: that row
	// is not mailed twice, and not mailed at all until an operator looks.
	r2 := newNoticeRig(mailOn)
	r2.add(t, FeatureSignin, "a@example.com", "b@example.com")

	if won, _ := r2.repo.ClaimWaitlist(context.Background(), 1, r2.clk.now()); !won {
		t.Fatal("setup: the claim was not taken")
	}

	r2.clk.add(48 * time.Hour)

	if sent, _ := r2.service().Notify(context.Background(), nil); sent != 1 || !slices.Equal(r2.mail.to(), []string{"b@example.com"}) {
		t.Fatalf("with one stale claim: sent %d to %v, want only b@example.com", sent, r2.mail.to())
	}

	counts, _ := r2.service().Counts(context.Background())
	if counts[0].Feature != FeatureSignin || counts[0].Stuck != 1 || counts[0].Waiting != 1 {
		t.Fatalf("the stale claim is not reported: %+v", counts[0])
	}
}

// Two runs at the same time, as two processes would: every row is mailed by
// exactly one of them.
func TestNoticeTwoOverlappingRunsSendOnce(t *testing.T) {
	r := newNoticeRig(mailOn)

	emails := make([]string, 0, 60)
	for i := 0; i < 60; i++ {
		emails = append(emails, fmt.Sprintf("p%02d@example.com", i))
	}

	r.add(t, FeatureSignin, emails...)

	var wg sync.WaitGroup

	for i := 0; i < 4; i++ {
		w := r.service()

		wg.Add(1)

		go func() {
			defer wg.Done()

			if _, err := w.Notify(context.Background(), nil); err != nil {
				t.Error(err)
			}
		}()
	}

	wg.Wait()

	to := r.mail.to()
	sort.Strings(to)

	if !slices.Equal(to, emails) || r.notified() != 60 {
		t.Fatalf("%d mails and %d marked rows for 60 rows", len(to), r.notified())
	}

	// One process never runs two at once: the second call returns at once.
	w := r.service()
	r.add(t, FeatureAlerts, "late@example.com")

	started, release := make(chan struct{}), make(chan struct{})

	r.mail.mu.Lock()
	r.mail.before = func(Message) { close(started); <-release }
	r.mail.mu.Unlock()

	done := make(chan int)

	go func() {
		n, _ := w.Notify(context.Background(), nil)
		done <- n
	}()

	<-started

	if n, _ := w.Notify(context.Background(), nil); n != 0 {
		t.Fatalf("a second run of the same process sent %d", n)
	}

	close(release)

	if n := <-done; n != 1 {
		t.Fatalf("the first run sent %d, want 1", n)
	}
}

// A run sends at most noticeCap mails; the next one takes the rest. A run
// that is told to stop sends nothing more.
func TestNoticeCapAndStop(t *testing.T) {
	r := newNoticeRig(mailOn)

	for i := 0; i < noticeCap+50; i++ {
		r.add(t, FeatureSignin, fmt.Sprintf("p%03d@example.com", i))
	}

	var pauses int

	w := r.service()
	w.sleep = func(d time.Duration) {
		if d != mailGap {
			t.Errorf("pause of %s between mails, want %s", d, mailGap)
		}

		pauses++
	}

	if sent, _ := w.Notify(context.Background(), nil); sent != noticeCap || pauses != noticeCap {
		t.Fatalf("first run sent %d with %d pauses, want %d", sent, pauses, noticeCap)
	}

	stop := make(chan struct{})
	close(stop)

	if sent, _ := w.Notify(context.Background(), stop); sent != 0 || r.claimed() != 0 {
		t.Fatalf("a stopped run sent %d and left %d claims", sent, r.claimed())
	}

	if sent, _ := w.Notify(context.Background(), nil); sent != 50 || r.notified() != noticeCap+50 {
		t.Fatalf("second run sent %d; %d marked in all", sent, r.notified())
	}
}

// Someone waiting for the weekly email is not subscribed by the notice: they
// get the normal confirmation link, and are a subscriber only after opening
// it. Someone who confirmed in the meantime gets nothing.
func TestNoticeForTheWeeklyEmailIsTheDoubleOptIn(t *testing.T) {
	r := newNoticeRig(mailOn)
	r.add(t, FeatureWeeklyEmail, "new@example.com", "already@example.com")
	r.repo.subscribe("already@example.com")

	if sent, err := r.service().Notify(context.Background(), nil); err != nil || sent != 2 {
		t.Fatalf("sent %d, %v", sent, err)
	}

	mails := r.mail.all()
	if len(mails) != 1 || mails[0].To != "new@example.com" || !strings.Contains(mails[0].Text, "/newsletter/confirm?token=") {
		t.Fatalf("mails = %+v; want one confirmation link to new@example.com", mails)
	}

	if n := r.repo.news["new@example.com"]; n == nil || n.confirmed {
		t.Fatalf("new@example.com: %+v; want a subscriber row that is not confirmed", n)
	}

	// Not a recipient of the weekly email until the link is opened.
	if rs, _ := r.repo.NewsletterRecipients(context.Background()); !slices.Equal(rs, []string{"already@example.com"}) {
		t.Fatalf("recipients = %v", rs)
	}

	news := NewNewsletter(r.repo, r.mail, "https://health.example", "s3cret", r.clk.now)
	token := strings.TrimSpace(strings.SplitN(strings.SplitN(mails[0].Text, "token=", 2)[1], "\n", 2)[0])

	if ok, _ := news.Confirm(context.Background(), token); !ok {
		t.Fatal("the link of the notice does not confirm")
	}

	if rs, _ := r.repo.NewsletterRecipients(context.Background()); len(rs) != 2 {
		t.Fatalf("recipients after confirming = %v", rs)
	}

	if r.notified() != 2 {
		t.Fatalf("%d rows marked, want 2", r.notified())
	}
}

// No row and no log line of the notice job holds a visitor address (there is
// none to hold) or, outside dev, a full email address.
func TestNoticeLogsMaskAddresses(t *testing.T) {
	r := newNoticeRig(mailOn)
	r.add(t, FeatureSignin, "carol@example.com")
	r.mail.failing(func(Message) error { return errors.New("status 500") })

	if _, err := r.service().Notify(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	log := r.log.text()
	if !strings.Contains(log, "c***@example.com") || strings.Contains(log, "carol@example.com") {
		t.Fatalf("log = %q", log)
	}
}
