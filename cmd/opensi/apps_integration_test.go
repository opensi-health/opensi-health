//go:build integration

package main

import (
	"database/sql"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"gofr.dev/pkg/gofr/testutil"

	"github.com/opensi-health/opensi-health/internal/netguard/guardtest"
)

// The whole program, on a real database, with the websites people add in an
// internet of its own. It runs in a process of its own, because the program
// ends with its process.
//
// OPENSI_WALK=1 keeps it up on port 8097 for a look in a browser.

const appsChild = "OPENSI_APPS_CHILD"

func TestITAddingAnApp(t *testing.T) {
	if os.Getenv(appsChild) != "" {
		appsServer(t)

		return
	}

	walk := os.Getenv("OPENSI_WALK") != ""
	ports := testutil.NewServerConfigs(t)
	port, metrics := ports.HTTPPort, ports.MetricsPort

	if walk {
		port = 8097
	}

	base, outside := fmt.Sprintf("http://localhost:%d", port), fmt.Sprintf("http://127.0.0.1:%d", testutil.GetFreePort(t))
	cfg, name := appsDatabase(t)
	host, dbPort, _ := strings.Cut(cfg.Addr, ":")

	child := exec.Command(os.Args[0], "-test.run=^TestITAddingAnApp$", "-test.timeout=6h")
	child.Dir = t.TempDir()
	child.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + child.Dir, "TMPDIR=" + os.TempDir(), appsChild + "=" + strings.TrimPrefix(outside, "http://"), "GOFR_TELEMETRY=false", "LOG_LEVEL=INFO",
		fmt.Sprint("HTTP_PORT=", port), fmt.Sprint("METRICS_PORT=", metrics), "BASE_URL=" + base, "SIMULATE=true", "MODE=dev",
		"DB_DIALECT=mysql", "DB_HOST=" + host, "DB_PORT=" + dbPort, "DB_USER=" + cfg.User, "DB_PASSWORD=" + cfg.Passwd, "DB_NAME=" + name,
		"SESSION_SECRET=" + strings.Repeat("s", 32), "ENCRYPTION_KEY=" + strings.Repeat("0123456789abcdef", 4), "ADMIN_EMAILS=op@opensi.example",
		"CLIENT_IP_HEADER=X-Test-Client", "SITES_PUBLIC=on", "SITES_PRIVATE=on", "CONTACT_EMAIL=hello@opensi.health",
	}

	var out strings.Builder
	if walk {
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
	} else {
		child.Stdout, child.Stderr = &out, &out
	}

	if err := child.Start(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = child.Process.Signal(os.Interrupt)
		_ = child.Wait()

		if t.Failed() {
			t.Log(tail(out.String(), 4000))
		}

		// S11: the program's own log names no website that was added.
		if s := out.String(); strings.Contains(s, "acmebot") || strings.Contains(s, "mealmate") {
			t.Error("the log names a website somebody added")
		}
	})

	up(t, base)

	if walk {
		t.Log("up at", base)
		time.Sleep(5 * time.Hour)
	}

	b := newVisitor(t, base, outside, "198.51.100.1")

	// A maker adds an app, sees its page, and has its badge.
	b.get("/add", 200, "Add your app", "Who can see its page?")
	b.post("/add", url.Values{"address": {"https://AcmeBot.ai/pricing?x=1"}, "where": {"public"}})
	b.until("the page", func() bool { return b.path == "/site/acmebot.ai" })
	b.sees("The page is ready.", "Answering", "You added this page", "Take the page down", "OpenSI Health runs this page, not acmebot.ai")
	b.get("/site/acmebot.ai/badge.svg", 200, "acmebot.ai: answering, as OpenSI Health sees it")
	b.get("/api/v1/sites/acmebot.ai", 200, `"state":"answering"`)

	// A stranger reads it and can't take it down.
	c := newVisitor(t, base, outside, "198.51.100.2")
	c.get("/site/acmebot.ai", 200, "Is it yours?")
	c.lacks("You added this page")
	c.post("/site/acmebot.ai/remove", nil)
	c.get("/site/acmebot.ai", 200)

	// Its owner shows that it is theirs, and says what it runs on.
	c.get("/site/acmebot.ai/owner", 200, "Is acmebot.ai yours?")
	c.post("/site/acmebot.ai/owner", url.Values{"action": {"prove"}})
	c.sees("We couldn’t find it yet.")
	c.put("acmebot.ai")
	c.get("/site/acmebot.ai/owner", 200)
	c.post("/site/acmebot.ai/owner", url.Values{"action": {"prove"}})
	c.sees("Your page for acmebot.ai", "What does it run on?")
	c.post("/site/acmebot.ai/owner", url.Values{"action": {"say"}, "name": {"ChatGPT"}, "uses": {"openai"}})
	c.sees("close to the name of a service we track")
	c.post("/site/acmebot.ai/owner", url.Values{"action": {"say"}, "name": {"Acme Bot"}, "uses": {"openai", "supabase", "nonsense"}})
	c.sees("Acme Bot", "What it runs on", "OpenAI", "Supabase")

	// Whoever added it first can't take it down now.
	b.post("/site/acmebot.ai/remove", nil)
	b.get("/site/acmebot.ai", 200, "Acme Bot")

	// An app whose page doesn't say what it is made with: its owner says so.
	c.post("/add", url.Values{"address": {"mealmate.app"}, "where": {"public"}})
	c.until("an answer", func() bool { return !strings.Contains(c.body, "Looking at") })
	c.sees("Is it an SI app?")
	c.get("/site/mealmate.app/owner", 200)
	c.put("mealmate.app")
	c.post("/site/mealmate.app/owner", url.Values{"action": {"prove"}})
	c.sees("Add mealmate.app")
	c.post("/site/mealmate.app/owner", url.Values{"action": {"say"}, "name": {"MealMate"}})
	c.sees("Pick at least one service it runs on.")
	c.post("/site/mealmate.app/owner", url.Values{"action": {"say"}, "name": {"MealMate"}, "uses": {"anthropic"}})
	c.until("the page", func() bool { return c.path == "/site/mealmate.app" })
	c.sees("MealMate", "Anthropic")

	// Names that are held, and addresses that are none.
	b.post("/add", url.Values{"address": {"chatgpt-login.ai"}, "where": {"public"}})
	b.sees("We need the owner of chatgpt-login.ai")
	b.get("/add", 200, "chatgpt-login.ai</a> has no page yet.")

	// The owner of one shows that it is theirs, and it has its page. A name that
	// can still be mixed up with a known one waits for a person.
	b.post("/add", url.Values{"address": {"groq-recipes.com"}, "where": {"public"}})
	b.sees("We need the owner of groq-recipes.com")

	for host, want := range map[string]string{"groq-recipes.com": "What it runs on", "chatgpt-login.ai": "A person looks at chatgpt-login.ai first"} {
		d := newVisitor(t, base, outside, "198.51.100.3")
		d.get("/site/"+host+"/owner", 200)
		d.put(host)
		d.post("/site/"+host+"/owner", url.Values{"action": {"prove"}})
		d.post("/site/"+host+"/owner", url.Values{"action": {"say"}, "uses": {"openai"}})
		d.until(host, func() bool { return !strings.Contains(d.body, "Looking at") })
		d.sees(want)
	}

	b.post("/add", url.Values{"address": {"http://169.254.169.254/latest"}, "where": {"public"}})
	b.sees("We can’t use that address.")
	b.post("/add", url.Values{"address": {"inner.example.com"}, "where": {"public"}})
	b.until("an answer", func() bool { return !strings.Contains(b.body, "Looking at") })
	b.sees("We found no public website at this name.")

	// Whoever added one takes it down again.
	b.post("/add", url.Values{"address": {"otherbot.ai"}, "where": {"public"}})
	b.until("the page", func() bool { return b.path == "/site/otherbot.ai" })
	b.post("/site/otherbot.ai/remove", nil)
	b.sees("The page is gone")
	b.get("/site/otherbot.ai", 404)

	// The owner's no.
	c.post("/site/acmebot.ai/owner", url.Values{"action": {"stop"}})
	c.sees("We don’t check acmebot.ai")
	b.get("/site/acmebot.ai", 404)
	b.post("/add", url.Values{"address": {"www.acmebot.ai"}, "where": {"public"}})
	b.sees("Its owner asked us not to.")

	// Privately: nothing public comes of it.
	b.post("/add", url.Values{"address": {"secret.example.com"}, "where": {"private"}})

	if b.path != "/watch/tell" {
		t.Errorf("led to %s", b.path)
	}

	b.sees("secret.example.com", "Where should we tell you when it stops answering?")

	b.get("/site/secret.example.com", 404)
}

func tail(s string, n int) string { return s[max(0, len(s)-n):] }

func up(t *testing.T, base string) {
	t.Helper()

	for range 240 {
		if r, err := http.Get(base + "/add"); err == nil {
			r.Body.Close()

			if r.StatusCode == http.StatusOK {
				// The websites are read a moment after the pages open.
				time.Sleep(time.Second)

				return
			}
		}

		time.Sleep(250 * time.Millisecond)
	}

	t.Fatal("the program did not start")
}

// appsDatabase is an empty database of this run, dropped at the end.
func appsDatabase(t *testing.T) (*mysql.Config, string) {
	t.Helper()

	cfg, err := mysql.ParseDSN(os.Getenv("OPENSI_IT_DSN"))
	if err != nil || cfg.Addr == "" || os.Getenv("OPENSI_IT_DSN") == "" {
		t.Skip("run it with scripts/itest.sh")
	}

	name := fmt.Sprintf("%s_%d", os.Getenv("OPENSI_IT_PREFIX"), 900000+os.Getpid())
	if !regexp.MustCompile(`^opensi_it_[0-9]+_[0-9]+$`).MatchString(name) {
		t.Fatalf("refusing to use database name %q", name)
	}

	conn, err := mysql.NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}

	db := sql.OpenDB(conn)
	t.Cleanup(func() { db.Close() })

	if _, err = db.Exec("CREATE DATABASE `" + name + "` CHARACTER SET utf8mb4"); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _, _ = db.Exec("DROP DATABASE IF EXISTS `" + name + "`") })

	return cfg, name
}

// visitor is a browser with cookies and an address of its own.
type visitor struct {
	t          *testing.T
	base, addr string
	c          *http.Client
	path, body string
	outside    string // where the websites themselves are changed
}

func newVisitor(t *testing.T, base, outside, addr string) *visitor {
	jar, _ := cookiejar.New(nil)

	return &visitor{t: t, base: base, outside: outside, addr: addr, c: &http.Client{Jar: jar, Timeout: 30 * time.Second}}
}

func (v *visitor) do(method, path string, form url.Values) int {
	v.t.Helper()

	q, _ := http.NewRequest(method, v.base+path, strings.NewReader(form.Encode()))
	q.Header.Set("X-Test-Client", v.addr)

	if method == http.MethodPost {
		q.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		q.Header.Set("Origin", v.base)
	}

	r, err := v.c.Do(q)
	if err != nil {
		v.t.Fatal(err)
	}
	defer r.Body.Close()

	b, _ := io.ReadAll(r.Body)
	v.body, v.path = html.UnescapeString(string(b)), r.Request.URL.Path

	return r.StatusCode
}

func (v *visitor) get(path string, code int, want ...string) {
	v.t.Helper()

	if got := v.do(http.MethodGet, path, nil); got != code {
		v.t.Fatalf("GET %s: %d, want %d", path, got, code)
	}

	v.sees(want...)
}

func (v *visitor) post(path string, form url.Values) {
	v.t.Helper()
	v.do(http.MethodPost, path, form)
}

func (v *visitor) sees(want ...string) {
	v.t.Helper()

	for _, s := range want {
		if !strings.Contains(v.body, s) {
			v.t.Fatalf("%s does not say %q:\n%s", v.path, s, seen(v.body))
		}
	}
}

func (v *visitor) lacks(s string) {
	v.t.Helper()

	if strings.Contains(v.body, s) {
		v.t.Errorf("%s says %q", v.path, s)
	}
}

// until looks at the page it is on again, as its refresh does.
func (v *visitor) until(what string, ok func() bool) {
	v.t.Helper()

	for range 80 {
		if ok() {
			return
		}

		time.Sleep(250 * time.Millisecond)
		v.do(http.MethodGet, v.path, nil)
	}

	v.t.Fatalf("no %s after 20 seconds, at %s:\n%s", what, v.path, seen(v.body))
}

var tags = regexp.MustCompile(`(?s)<(script|style).*?</(script|style)>|<[^>]*>|\s+`)

// seen is a page without its tags, for a failure to show.
func seen(page string) string {
	return strings.Join(strings.Fields(tags.ReplaceAllString(page, " ")), " ")
}

var metaLine = regexp.MustCompile(`opensi-verify=[0-9a-f]{64}`)

// put puts the line of the page it is on in the head of a website.
func (v *visitor) put(host string) {
	v.t.Helper()

	r, err := http.PostForm(v.outside+"/put", url.Values{"host": {host}, "value": {metaLine.FindString(v.body)}})
	if err != nil || r.StatusCode != http.StatusOK {
		v.t.Fatal("the line was not put in place", err)
	}

	r.Body.Close()
}

// appsServer is the program itself, with the websites of the test.
func appsServer(t *testing.T) {
	n := guardtest.New(t)
	websiteClient = n.Client

	var mu sync.Mutex

	heads, down := map[string]string{}, map[string]bool{}

	site := func(host, title string) {
		n.Site(host, func(w http.ResponseWriter, q *http.Request) {
			mu.Lock()
			defer mu.Unlock()

			switch {
			case down[host]:
				w.WriteHeader(http.StatusServiceUnavailable)
			case q.URL.Path != "/":
				http.NotFound(w, q)
			default:
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				fmt.Fprintf(w, `<!doctype html><html><head><title>%s</title>%s</head><body><h1>Hello</h1></body></html>`, title, heads[host])
			}
		})
	}

	for host, title := range map[string]string{
		"acmebot.ai": "Acme AI: answers for your shop", "otherbot.ai": "Other AI", "mealmate.app": "MealMate: plan your week",
		"secret.example.com": "Secret", "chatgpt-login.ai": "Sign in to ChatGPT", "downbot.ai": "Down AI", "groq-recipes.com": "Dinner with AI", "tulipshop.com": "Tulips", "a-name-that-is-rather-long-for-a-small-screen.vercel.app": "Long AI",
	} {
		site(host, title)
	}

	n.Site("turnsawaybot.ai", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
	n.Site("statusbot.ai", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "<title>Status AI</title>") })
	n.Site("status.statusbot.ai", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"page":{"name":"Status"},"status":{"indicator":"minor","description":"x"},"components":[{"name":"API","status":"degraded_performance"}],"incidents":[]}`)
	})
	n.Site("family.cloudflare-dns.com", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"Status":0,"Answer":[{"data":"93.184.216.34"}]}`)
	})

	// What a website's owner does to it: a line in its head, or an outage.
	outside := http.NewServeMux()
	outside.HandleFunc("/put", func(_ http.ResponseWriter, q *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		heads[q.FormValue("host")] = `<meta name="opensi-verify" content="` + q.FormValue("value") + `">`
	})
	outside.HandleFunc("/down", func(_ http.ResponseWriter, q *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		down[q.FormValue("host")] = q.FormValue("on") != ""
	})

	go func() { _ = http.ListenAndServe(os.Getenv(appsChild), outside) }() //nolint:gosec // a test, on this machine

	serve()
}
