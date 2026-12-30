package smoke

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// humanAddr is where the server under test looks for a made-up hospital
// (run.sh --human). Without it the page is off, as it is at release.
var humanAddr = os.Getenv("SMOKE_HUMAN_ADDR")

// humanAdmins says that the page is there for admins alone (--human-admins).
var humanAdmins = os.Getenv("SMOKE_HUMAN_FOR") == "admins"

// With HUMAN_APPOINTMENTS off there is no page, and nothing says there was one.
func TestHumanOff(t *testing.T) {
	need(t)

	if humanAddr != "" {
		t.Skip("the page is on in this run")
	}

	if r := get(t, "/human"); r.Status != http.StatusNotFound {
		failf(t, "/human: HTTP %d with the setting off, want 404", r.Status)
	}

	for _, path := range []string{"/", "/tools", "/sitemap.xml", "/llms.txt", "/privacy", "/docs/api"} {
		if r := get(t, path); r.Status != 200 || strings.Contains(r.Body, "/human") || strings.Contains(r.Body, "Superhealth") {
			failf(t, "%s: HTTP %d, or it speaks of the page that is off", path, r.Status)
		}
	}
}

// hospital stands in for the hospital's website: two doctors with times, and one
// with none until opened is called. Nothing outside this machine is asked.
type hospital struct {
	mu    sync.Mutex
	start time.Time // the next Saturday, at midnight in India
	open  bool
	asked []string // the User-Agent of every request
}

// askedBy is what asked so far.
func (h *hospital) askedBy() []string {
	h.mu.Lock()
	defer h.mu.Unlock()

	return slices.Clone(h.asked)
}

// opens puts up the made-up hospital for one test.
func opens(t *testing.T) *hospital {
	t.Helper()

	day := time.Now().In(time.FixedZone("IST", 19800)).AddDate(0, 0, 1)
	for day.Weekday() != time.Saturday {
		day = day.AddDate(0, 0, 1)
	}

	h := &hospital{start: day}

	ln, err := net.Listen("tcp", humanAddr)
	if err != nil {
		fatalf(t, "the made-up hospital can't listen: %v", err)
	}

	srv := &http.Server{Handler: h, ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })

	return h
}

// eventually opens the page again until it has what is asked: the server reads
// the hospital at a minute of the clock.
func (p *tab) eventually(what, js string) {
	p.t.Helper()

	for end := time.Now().Add(150 * time.Second); time.Now().Before(end); time.Sleep(3 * time.Second) {
		if p.goTo("/human"); p.is(js) {
			return
		}
	}

	fatalf(p.t, "/human: %s: not there after two and a half minutes", what)
}

func (h *hospital) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.asked = append(h.asked, r.UserAgent())

	if strings.HasSuffix(r.URL.Path, "/doctors") {
		list := `{"available_doctors":[{"doctor_id":"one","name":"Dr. Asha Rao","specialization":"Dermatology"},` +
			`{"doctor_id":"two","name":"Dr. Ravi Menon","specialization":"Orthopaedics"},` +
			`{"doctor_id":"three","name":"Dr. Meera Iyer","specialization":"Cardiology"}]}`
		chunk, _ := json.Marshal(list)
		_, _ = w.Write([]byte(`<html><script>self.__next_f.push([1,` + string(chunk) + `])</script></html>`))

		return
	}

	type slot map[string]string

	at := func(id string, days int, clock string) slot {
		return slot{"slot_id": id, "date": h.start.AddDate(0, 0, days).Format(time.DateOnly), "start_time": clock, "status": "AVAILABLE"}
	}
	results := []map[string]any{
		{"resource_id": "one", "slots": []slot{at("s1", 0, "11:00:00"), at("s2", 0, "11:15:00"), at("s3", 2, "09:15:00")}},
		{"resource_id": "two", "slots": []slot{at("s4", 3, "15:00:00")}},
	}
	count := 4

	if h.open {
		results, count = append(results, map[string]any{"resource_id": "three", "slots": []slot{at("s5", 4, "16:30:00")}}), 5
	}

	_ = json.NewEncoder(w).Encode(map[string]any{"count": count, "next": nil, "results": results})
}

// The page on: what a person on a phone finds, follows, is emailed and stops.
func TestHumanPage(t *testing.T) {
	need(t)

	if humanAddr == "" || humanAdmins {
		t.Skip("the page is not open to everybody; run `bash smoke/run.sh --human`")
	}

	h := opens(t)
	p := open(t, phone())
	p.see("/human before any times", p.goTo("/human"), 200, "Find an appointment")

	if !strings.Contains(p.body(), "We don’t have the times yet") {
		failf(t, "/human: no word that there are no times yet")
	}

	p.eventually("the doctors", `document.querySelectorAll("[data-doctor]").length === 3`)

	for _, want := range []string{"is not the hospital", "You book on the hospital’s own website", "Checked "} {
		if !strings.Contains(p.body(), want) {
			failf(t, "/human: a phone does not read %q", want)
		}
	}

	if over := p.overflow(); over > 0 {
		failf(t, "/human is %g px wider than a phone", over)
	}

	p.shot("human, signed out")

	// The filters, on their own and together.
	shown := `[...document.querySelectorAll("[data-doctor]")].filter(d => !d.hidden).map(d => d.dataset.doctor).join()`
	filter := func(what, sel, value, want string) {
		t.Helper()

		switch {
		case sel != "#find-name":
			p.pick(what, sel, value)
		case value == "": // typing nothing can't be typed
			p.run(what, waitFor, script(`var s = document.querySelector("#find-name"); s.value = ""; s.dispatchEvent(new Event("input", {bubbles: true}))`))
		default:
			p.fill(what, sel, value)
		}

		p.until(what, shown+` === `+q(want))
	}
	filter("earliest first", "#find-when", "", "one,two,three")
	filter("search a name", "#find-name", "ravi", "two")
	filter("search a specialty", "#find-name", "cardio", "three")
	filter("clear", "#find-name", "", "one,two,three")
	filter("one specialty", "#find-specialty", "Dermatology", "one")
	filter("all of them", "#find-specialty", "", "one,two,three")
	filter("Saturdays", "#find-when", "sat", "one")

	if n := p.num(`document.querySelectorAll("[data-at]:not([hidden])").length`); n != 2 {
		failf(t, "/human: %g times on Saturdays, want 2", n)
	}

	filter("nobody", "#find-specialty", "Cardiology", "")

	if !strings.Contains(p.text("#find-count"), "No matches") {
		failf(t, "/human: nothing says that no doctor matches")
	}

	if got := p.str(`document.querySelector("[data-at]").href`); !strings.HasPrefix(got, "https://www.superhealth.co.in/appointment/koramangala/slot/") {
		failf(t, "/human: a time leads to %s", got)
	}

	plain := open(t, noScript())
	plain.goTo("/human")

	if plain.has("#find-doctor:not([hidden])") || !plain.has("[data-at]") {
		failf(t, "/human without JavaScript: filters that do nothing, or no times")
	}

	// Signed in: follow, stop, follow again, and one email when a time opens.
	addr := email("human")
	p.signIn(addr)
	p.goTo("/human")
	p.pick("times that suit", "#find-when", "")
	p.click("Get alerts for Dr. Iyer", `[data-follow="three"]`)
	// The link jumps within the page. That is waited for, or clickThrough can
	// take its arrival for the answer to its own click.
	p.until("at the alerts", `location.hash === "#alerts"`)
	p.until("the form names her", `document.querySelector("#watch-doctor").value === "three" && document.querySelector("#watch-when").value === "any"`)

	const save, stop = `button[value="watch"]`, `button[value="stop"]`
	p.clickThrough("Save email alert", save)
	p.until("she is followed", `document.querySelector(`+q(stop)+`)`)
	p.clickThrough("Stop alerts", stop)
	p.until("nobody is followed", `!document.querySelector(`+q(stop)+`)`)
	p.pick("Dr. Iyer again", "#watch-doctor", "three")
	p.clickThrough("Save email alert again", save)
	// Dr. Rao has times now. None of them uses up the free email.
	p.pick("Dr. Rao too", "#watch-doctor", "one")
	p.clickThrough("Save that alert", save)
	p.shot("human, following a doctor")

	h.mu.Lock()
	h.open = true
	h.mu.Unlock()

	const slot = "https://www.superhealth.co.in/appointment/koramangala/slot/s5"
	for end := time.Now().Add(150 * time.Second); mailOnce(addr, slot) == ""; time.Sleep(time.Second) {
		if time.Now().After(end) {
			fatalf(t, "no email about the time that opened")
		}
	}

	p.eventually("the free email is used", `document.body.innerText.includes("You’ve used your free email")`)

	if p.has(save) || p.has("[data-follow]") {
		failf(t, "/human: an alert is offered that no email can follow")
	}

	p.shot("human, the free email used")

	for _, path := range []string{"/privacy", "/sitemap.xml", "/"} {
		if got := strings.Contains(get(t, path).Body, "Superhealth"); got != (path == "/privacy") {
			failf(t, "%s names the hospital: %v", path, got)
		}
	}

	if r := p.post("/app/settings/delete", map[string][]string{"ask": {"1"}, "csrf": {p.csrf()}}); !strings.Contains(r.Text, "What you follow for appointments: 2 doctors and specialties") {
		failf(t, "deleting the account does not name what it follows")
	}

	p.clean("/human")
}

// The page for admins alone. For anybody else, signed in or not, and whatever is
// sent there, its address answers as one with nothing at it does.
func TestHumanAdmins(t *testing.T) {
	need(t)

	if humanAddr == "" || !humanAdmins {
		t.Skip("run `bash smoke/run.sh --human-admins`")
	}

	h := opens(t)

	member := open(t)
	member.signIn(email("member"))
	member.goTo("/app/settings")
	form := map[string][]string{"csrf": {member.csrf()}, "action": {"watch"}, "target": {"one"}, "schedule": {"any"}}

	var session []string
	for name, value := range member.cookies() {
		session = append(session, name+"="+value)
	}

	// The framework answers OPTIONS itself, alike for every address.
	const nowhere = "/humaz" // as long, so that every length is the same
	for who, cookie := range map[string]string{"nobody": "", "a member": strings.Join(session, "; "), "a made-up session": strings.SplitN(session[0], "=", 2)[0] + "=x"} {
		for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "PROPFIND"} {
			for _, tail := range []string{"", "/", "?a=b"} {
				ask := func(path string) (int, string, string) {
					send := map[string]string{"Cookie": cookie, "Origin": baseURL}

					var body map[string][]string
					if method == "POST" {
						body = form
					}

					got, err := request(method, path+tail, body, send)
					if err != nil {
						fatalf(t, "%s %s: %v", method, path, err)
					}

					var head []string
					for k, v := range got.Header {
						if k != "Date" && k != "X-Correlation-Id" {
							head = append(head, k+": "+strings.Join(v, ", "))
						}
					}
					slices.Sort(head)

					return got.Status, strings.ReplaceAll(strings.Join(head, "\n"), path, nowhere), strings.ReplaceAll(got.Body, path, nowhere)
				}

				code, head, body := ask("/human")
				want, wantHead, wantBody := ask(nowhere)

				if code != want || head != wantHead || body != wantBody {
					failf(t, "%s, %s /human%s: HTTP %d and %d; headers\n%s\nwhere there is nothing\n%s\nthe same body: %v", who, method, tail, code, want, head, wantHead, body == wantBody)
				}

				if method == "GET" && code != http.StatusNotFound {
					failf(t, "%s, GET /human%s: HTTP %d", who, tail, code)
				}
			}
		}
	}

	// Nor can a member change how often the hospital is asked.
	if got := member.post("/human", map[string][]string{"csrf": {member.csrf()}, "action": {"pace"}, "minutes": {"60"}}); got.Status != http.StatusMethodNotAllowed {
		failf(t, "a member sets how often the times are read: HTTP %d", got.Status)
	}

	member.see("/human for a member", member.goTo("/human"), 404, "That page isn’t here")
	member.clean("/human for a member", "HTTP 404", "HTTP 405")

	for _, path := range []string{"/", "/tools", "/sitemap.xml", "/llms.txt", "/robots.txt", "/privacy", "/docs/api"} {
		if r := get(t, path); r.Status != 200 || strings.Contains(r.Body, "/human") || strings.Contains(r.Body, "Superhealth") {
			failf(t, "%s: HTTP %d, or it speaks of the page for admins", path, r.Status)
		}
	}

	if n := len(h.askedBy()); n != 0 {
		failf(t, "visitors who may not see the page had the hospital asked %d times", n)
	}

	p := open(t, phone(), stays(12*time.Minute))
	p.signIn(adminEmail)
	p.see("/human for an admin", p.goTo("/human"), 200, "Find an appointment")
	p.eventually("the doctors", `document.querySelectorAll("[data-doctor]").length === 3`)

	for _, want := range []string{"Only the admins of this site can see this page", "check every 1 minute while", "10 left today", "Last check: "} {
		if !strings.Contains(p.body(), want) {
			failf(t, "/human for an admin does not say %q", want)
		}
	}

	if p.has(`a[href*="/privacy#appointments"], button[value="buy"]`) || strings.Contains(p.body(), "free") {
		failf(t, "/human for an admin leads to a part of the privacy page that isn't there, sells, or speaks of a free email")
	}

	read := h.askedBy()
	if len(read) != 2 || !strings.Contains(read[0], "+https://opensi.health/contact") {
		failf(t, "the first reading: %q, want 2 requests that name the contact page", read)
	}

	// How often. Nothing but what is on the list is taken.
	for _, minutes := range []string{"3", "-1", "0.5", "61", "", "1000"} {
		if got := p.post("/human", map[string][]string{"csrf": {p.csrf()}, "action": {"pace"}, "minutes": {minutes}}); got.Status != http.StatusBadRequest {
			failf(t, "a reading every %q minutes: HTTP %d, want 400", minutes, got.Status)
		}
	}

	every := func(minutes, says string) {
		t.Helper()
		p.goTo("/human")
		p.pick("how often", "#pace-minutes", minutes)
		p.clickThrough("save how often", `button[value="pace"]`)

		if !strings.Contains(p.body(), says) || p.str(`document.querySelector("#pace-minutes").value`) != minutes {
			failf(t, "/human: %s minutes chosen, and the page does not say %q", minutes, says)
		}
	}
	// still waits past two minutes of the clock and wants no request in them.
	still := func(what string) {
		t.Helper()
		before := len(h.askedBy())
		time.Sleep(125 * time.Second)

		if n := len(h.askedBy()) - before; n != 0 {
			failf(t, "%s: the hospital was asked %d times in two minutes", what, n)
		}
	}
	every("60", "not more than every 60 minutes")
	every("5", "check every 5 minutes while")

	if over := p.overflow(); over > 0 {
		failf(t, "/human for an admin is %g px wider than a phone", over)
	}

	p.click("Get alerts for Dr. Iyer", `[data-follow="three"]`)
	p.until("at the alerts", `location.hash === "#alerts"`)
	p.clickThrough("Save email alert", `button[value="watch"]`)
	p.until("she is followed", `document.querySelector('button[value="stop"]')`)
	p.shot("human, an admin follows a doctor")
	still("every 5 minutes, with somebody following")

	// A doctor with times that are listed now: none of them is news.
	p.pick("Dr. Rao too", "#watch-doctor", "one")
	p.clickThrough("Save that alert", `button[value="watch"]`)

	every("0", "Checking is off.")
	p.shot("human, checking is off")

	if !p.has(`[data-at]`) || !p.has(`button[value="stop"]`) || !strings.Contains(p.body(), "Checking for new times is off, so these may have changed") {
		failf(t, "/human with checking off: the last times, their warning or who is followed are not there")
	}

	h.mu.Lock()
	h.open = true
	h.mu.Unlock()
	still("off")

	// On again: the next minute reads, and the email has what that reading found.
	const slot = "https://www.superhealth.co.in/appointment/koramangala/slot/s5"

	every("1", "check every 1 minute while")

	for end := time.Now().Add(150 * time.Second); mailOnce(adminEmail, slot) == ""; time.Sleep(time.Second) {
		if time.Now().After(end) {
			fatalf(t, "no email after checking was turned on again")
		}
	}

	p.eventually("one opening less today", `document.body.innerText.includes("9 left today")`)
	p.clickThrough("Stop alerts", `button[value="stop"]`)
	p.clean("/human for an admin", "HTTP 400")
}
