//go:build integration

package itest

// The harness: throwaway databases and real `opensi` processes.
//
// Isolation, in one place:
//   - every process is started with `env -i` and the environment built in
//     serverEnv: the calling shell reaches none of them
//   - it runs from an empty directory, so there is no configs/.env to load
//   - every provider, analytics, mail, billing and social setting is empty,
//     MODE=dev, GOFR_TELEMETRY=false
//   - ports are free ones picked at run time
//   - after a process connects, the line GoFr logs is read back: if it does
//     not name this test's own database on the DSN's host and port, the
//     process is killed and the test fails

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

var (
	seq    atomic.Int64
	dbName = regexp.MustCompile(`^opensi_it_[0-9]+_[0-9]+$`)
)

type harness struct {
	t      *testing.T
	cfg    *mysql.Config // no database, as the script exported it
	bin    string
	prefix string
	admin  *sql.DB
}

func setup(t *testing.T) *harness {
	t.Helper()

	dsn, bin, prefix := os.Getenv("OPENSI_IT_DSN"), os.Getenv("OPENSI_IT_BIN"), os.Getenv("OPENSI_IT_PREFIX")
	if dsn == "" || bin == "" || prefix == "" {
		t.Fatal("OPENSI_IT_DSN, OPENSI_IT_BIN and OPENSI_IT_PREFIX are not set: run `bash scripts/itest.sh` (or `make itest`)")
	}

	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal("OPENSI_IT_DSN does not parse") // the error could carry the DSN
	}

	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("OPENSI_IT_BIN: %v", err)
	}

	h := &harness{t: t, cfg: cfg, bin: bin, prefix: prefix}
	h.admin = h.open("")

	return h
}

// open connects with plain UTC times; name "" is the server itself.
func (h *harness) open(name string) *sql.DB {
	h.t.Helper()

	cfg := h.cfg.Clone()
	cfg.DBName = name
	cfg.ParseTime = true
	cfg.Loc = time.UTC

	conn, err := mysql.NewConnector(cfg)
	if err != nil {
		h.t.Fatal(err)
	}

	db := sql.OpenDB(conn)
	h.t.Cleanup(func() { db.Close() })

	if err := db.Ping(); err != nil {
		h.t.Fatalf("cannot reach MySQL at %s: %v", cfg.Addr, err)
	}

	return db
}

// newDB creates an empty database of this run and drops it when the test
// ends. Nothing that is not opensi_it_<pid>_<n> under the run's prefix is
// ever created or dropped.
func (h *harness) newDB() (string, *sql.DB) {
	h.t.Helper()

	name := fmt.Sprintf("%s_%d%03d", h.prefix, os.Getpid(), seq.Add(1))
	if !dbName.MatchString(name) || !strings.HasPrefix(name, "opensi_it_") {
		h.t.Fatalf("refusing to use database name %q", name)
	}

	if _, err := h.admin.Exec("CREATE DATABASE `" + name + "` CHARACTER SET utf8mb4"); err != nil {
		h.t.Fatalf("create %s: %v", name, err)
	}

	admin := h.admin

	h.t.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + name + "`"); err != nil {
			h.t.Errorf("drop %s: %v", name, err)
		}
	})

	return name, h.open(name)
}

// handedOut is every port freePort has returned in this test binary: a server
// launched with the same HTTP and metrics port answers /metrics with a 404
// from its HTTP side, which reads as a metric of 0.
var handedOut = struct {
	sync.Mutex
	ports map[int]bool
}{ports: map[int]bool{}}

// freePort returns a port nothing listens on and that no earlier call
// returned. It is below the range the kernel takes the ports of outgoing
// connections from (32768 and up): one of those could take the port between
// this call and the server's start. The developer's server (8765/2765) and
// the sandbox ports (20000 to 21000) are outside it too.
func freePort(t *testing.T) int {
	t.Helper()

	handedOut.Lock()
	defer handedOut.Unlock()

	for range 200 {
		port := 21001 + mathrand.IntN(32000-21001)
		if handedOut.ports[port] {
			continue
		}

		// The server listens on every address, so that is what is tried.
		l, err := net.Listen("tcp", ":"+strconv.Itoa(port))
		if err != nil {
			continue
		}

		l.Close()

		handedOut.ports[port] = true

		return port
	}

	t.Fatal("no free port")

	return 0
}

// blank is every setting that could make a process talk to someone else.
// `env -i` already leaves them unset; naming them makes the intent checkable.
var blank = strings.Fields(`
	OPENAI_API_KEY ANTHROPIC_API_KEY GEMINI_API_KEY GROQ_API_KEY MISTRAL_API_KEY COHERE_API_KEY
	DEEPSEEK_API_KEY XAI_API_KEY TOGETHER_API_KEY FIREWORKS_API_KEY PERPLEXITY_API_KEY CEREBRAS_API_KEY
	OPENROUTER_API_KEY DASHSCOPE_API_KEY MOONSHOT_API_KEY AZURE_OPENAI_API_KEY AZURE_OPENAI_ENDPOINT
	VERCEL_AI_GATEWAY_KEY HF_TOKEN
	AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN AWS_REGION AWS_PROFILE
	POSTHOG_KEY POSTHOG_HOST RESEND_API_KEY GOOGLE_CLIENT_ID GOOGLE_CLIENT_SECRET
	STRIPE_SECRET_KEY STRIPE_WEBHOOK_SECRET STRIPE_PRICE_PRO STRIPE_PRICE_TEAM
	RAZORPAY_KEY_ID RAZORPAY_KEY_SECRET RAZORPAY_WEBHOOK_SECRET RAZORPAY_PLAN_PRO RAZORPAY_PLAN_TEAM
	BLUESKY_HANDLE BLUESKY_APP_PASSWORD X_API_TOKEN
	ADS_PROVIDER ADS_ID NEWSLETTER_SPONSOR TRACE_EXPORTER TRACER_URL TRACER_HOST SIMULATE_INCIDENT SIMULATE_CAUSE
	REDIS_HOST REDIS_PORT`)

var keyLike = regexp.MustCompile(`\b[A-Z][A-Z0-9]*(_[A-Z0-9]+)*_(API_KEY|KEY|TOKEN|SECRET|ENDPOINT|PASSWORD)\b`)

// catalogKeys lists every key name the catalog or the cost profiles mention,
// so a provider added later is blanked too.
func catalogKeys(t *testing.T) []string {
	t.Helper()

	seen := map[string]bool{}

	for _, glob := range []string{"../catalog/*.yaml", "../configs/*.yaml"} {
		files, _ := filepath.Glob(glob)
		for _, f := range files {
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}

			for _, k := range keyLike.FindAllString(string(raw), -1) {
				seen[k] = true
			}
		}
	}

	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}

	sort.Strings(out)

	return out
}

func secret() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)

	return hex.EncodeToString(b)
}

// proc is one running `opensi`.
type proc struct {
	t        *testing.T
	h        *harness
	name     string
	cmd      *exec.Cmd
	dir      string
	logPath  string
	http     int
	metrics  int
	base     string
	db       string // "" for ROLE=probe
	done     chan struct{}
	exitErr  error
	exitedAt time.Time
}

// serverEnv is the whole environment of a process. extra overrides it.
func (h *harness) serverEnv(dir, db string, httpPort, metricsPort int, extra map[string]string) []string {
	host, port, err := net.SplitHostPort(h.cfg.Addr)
	if err != nil {
		h.t.Fatal(err)
	}

	env := map[string]string{
		"PATH": "/usr/bin:/bin", "HOME": dir, "TMPDIR": dir,
		"APP_NAME": "opensi-itest", "HTTP_PORT": strconv.Itoa(httpPort), "METRICS_PORT": strconv.Itoa(metricsPort),
		"ROLE": "all", "REGION": "bom", "LOG_LEVEL": "INFO",
		"BASE_URL": fmt.Sprintf("http://127.0.0.1:%d", httpPort),
		"MODE":     "dev", "GOFR_TELEMETRY": "false",
		"SESSION_SECRET": secret(), "ENCRYPTION_KEY": secret(),
		"INGEST_SECRET": "", "MAIN_URL": "", "CONFIG_DIR": "",
	}

	if db != "" {
		env["DB_DIALECT"], env["DB_HOST"], env["DB_PORT"] = "mysql", host, port
		env["DB_USER"], env["DB_PASSWORD"], env["DB_NAME"] = h.cfg.User, h.cfg.Passwd, db
	}

	for _, k := range append(append([]string{}, blank...), catalogKeys(h.t)...) {
		env[k] = ""
	}

	for k, v := range extra {
		env[k] = v
	}

	// The claim "every key is empty" is checked, not assumed.
	out := make([]string, 0, len(env))

	for k, v := range env {
		own := k == "SESSION_SECRET" || k == "ENCRYPTION_KEY" || k == "DB_PASSWORD" || k == "INGEST_SECRET" || k == "MAIN_URL" ||
			k == "AI_GATEWAY_KEY" && strings.HasPrefix(env["AI_GATEWAY_URL"], "http://127.0.0.1:")
		if !own && v != "" && (keyLike.MatchString(k) || regexp.MustCompile(`^(AWS|AZURE|POSTHOG|STRIPE|RAZORPAY|BLUESKY|GOOGLE|RESEND)_`).MatchString(k)) {
			h.t.Fatalf("%s would reach the process with a value", k)
		}

		if k == "MAIN_URL" && v != "" && !strings.HasPrefix(v, "http://127.0.0.1:") {
			h.t.Fatalf("MAIN_URL %q is not on this machine", v)
		}

		out = append(out, k+"="+v)
	}

	sort.Strings(out)

	return out
}

// start runs the binary under `env -i` from an empty directory and waits
// until it is ready. db "" starts it without MySQL (ROLE=probe). args are
// passed to the binary (for `migrate`).
func (h *harness) start(name, db string, extra map[string]string, args ...string) *proc {
	h.t.Helper()

	p := h.launch(name, db, extra, args...)
	p.waitReady()

	return p
}

func (h *harness) launch(name, db string, extra map[string]string, args ...string) *proc {
	h.t.Helper()

	dir := h.t.TempDir() // empty: no configs/.env to load
	p := &proc{t: h.t, h: h, name: name, dir: dir, db: db, http: freePort(h.t), metrics: freePort(h.t), done: make(chan struct{})}
	p.base = fmt.Sprintf("http://127.0.0.1:%d", p.http)
	p.logPath = filepath.Join(dir, name+".log")

	logFile, err := os.Create(p.logPath)
	if err != nil {
		h.t.Fatal(err)
	}

	argv := append([]string{"-i"}, h.serverEnv(dir, db, p.http, p.metrics, extra)...)
	argv = append(argv, h.bin)
	argv = append(argv, args...)

	// env replaces itself with the binary, so the PID is the server's.
	p.cmd = exec.Command("/usr/bin/env", argv...)
	p.cmd.Dir = dir
	p.cmd.Env = []string{}
	p.cmd.Stdout, p.cmd.Stderr = logFile, logFile

	if err := p.cmd.Start(); err != nil {
		h.t.Fatalf("start %s: %v", name, err)
	}

	go func() {
		p.exitErr = p.cmd.Wait()
		p.exitedAt = time.Now()
		logFile.Close()
		close(p.done)
	}()

	h.t.Cleanup(func() {
		if p.alive() {
			_ = p.cmd.Process.Signal(syscall.SIGTERM)

			select {
			case <-p.done:
			case <-time.After(10 * time.Second):
				_ = p.cmd.Process.Kill()
				<-p.done
			}
		}

		if h.t.Failed() {
			h.t.Logf("last lines of %s:\n%s", name, tail(p.log(), 25))
		}
	})

	return p
}

func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}

	// A DSN or password never appears in GoFr's log; cut long lines anyway.
	for i, l := range lines {
		if len(l) > 400 {
			lines[i] = l[:400] + "…"
		}
	}

	return strings.Join(lines, "\n")
}

func (p *proc) alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *proc) log() string {
	raw, _ := os.ReadFile(p.logPath)

	return string(raw)
}

// logged waits for a line containing every one of the fragments.
func (p *proc) logged(within time.Duration, fragments ...string) bool {
	deadline := time.Now().Add(within)

	for {
		for _, line := range strings.Split(p.log(), "\n") {
			all := true

			for _, f := range fragments {
				if !strings.Contains(line, f) {
					all = false

					break
				}
			}

			if all {
				return true
			}
		}

		if time.Now().After(deadline) || !p.alive() {
			return false
		}

		time.Sleep(100 * time.Millisecond)
	}
}

// waitReady checks which database the process reached before anything else.
func (p *proc) waitReady() {
	p.t.Helper()

	if p.db == "" {
		if !p.logged(30*time.Second, "opensi probe ready") {
			p.t.Fatalf("%s did not become ready", p.name)
		}

		if strings.Contains(p.log(), "database at") {
			p.kill()
			p.t.Fatalf("%s connected to a database; a probe instance must not", p.name)
		}

		return
	}

	want := fmt.Sprintf("'%s' database at '%s'", p.db, p.h.cfg.Addr)

	if !p.logged(30*time.Second, "database at '") {
		p.kill()
		p.t.Fatalf("%s did not report a database connection", p.name)
	}

	for _, line := range strings.Split(p.log(), "\n") {
		if strings.Contains(line, "database at '") && !strings.Contains(line, want) {
			p.kill()
			p.t.Fatalf("%s reached another database than %s at %s; killed", p.name, p.db, p.h.cfg.Addr)
		}
	}

	if !p.logged(60*time.Second, "opensi ready") {
		p.t.Fatalf("%s did not become ready", p.name)
	}

	deadline := time.Now().Add(20 * time.Second)
	for {
		if code, _ := p.get("/.well-known/alive"); code == 200 {
			break
		}

		if time.Now().After(deadline) {
			p.t.Fatalf("%s does not answer /.well-known/alive", p.name)
		}

		time.Sleep(100 * time.Millisecond)
	}

	log := p.log()
	if !strings.Contains(log, "MODE=dev") || !strings.Contains(log, "SIMULATE=true: monitors without a key are generated") {
		p.t.Fatalf("%s is not simulating", p.name)
	}

	if strings.Contains(log, "Loaded config from file") {
		p.t.Fatalf("%s loaded a config file; it must run on its environment alone", p.name)
	}
}

func (p *proc) kill() {
	if p.alive() {
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}

// stop sends a signal and waits for the exit; it returns how long that took.
func (p *proc) stop(sig syscall.Signal, within time.Duration) time.Duration {
	p.t.Helper()

	sent := time.Now()

	if err := p.cmd.Process.Signal(sig); err != nil {
		p.t.Fatalf("signal %s: %v", p.name, err)
	}

	select {
	case <-p.done:
		return p.exitedAt.Sub(sent)
	case <-time.After(within):
		p.kill()
		p.t.Fatalf("%s did not exit within %s of %s", p.name, within, sig)

		return 0
	}
}

var client = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (p *proc) get(path string) (int, []byte) {
	resp, err := client.Get(p.base + path)
	if err != nil {
		return 0, nil
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)

	return resp.StatusCode, body
}

func (p *proc) post(path string, header map[string]string, body []byte) (int, []byte) {
	p.t.Helper()

	req, err := http.NewRequest(http.MethodPost, p.base+path, bytes.NewReader(body))
	if err != nil {
		p.t.Fatal(err)
	}

	for k, v := range header {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	if err != nil {
		p.t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()

	out, _ := io.ReadAll(resp.Body)

	return resp.StatusCode, out
}

// metric sums a Prometheus series over all of its labels.
func (p *proc) metric(name string) float64 {
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/metrics", p.metrics))
	if err != nil {
		return 0
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(resp.Body)

	var sum float64

	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, name) || (len(line) > len(name) && line[len(name)] != '{' && line[len(name)] != ' ') {
			continue
		}

		if i := strings.LastIndexByte(line, ' '); i > 0 {
			v, _ := strconv.ParseFloat(line[i+1:], 64)
			sum += v
		}
	}

	return sum
}

// serviceStatus is what /api/v1/status says about one service.
type serviceStatus struct {
	Slug      string   `json:"slug"`
	Status    string   `json:"status"`
	Uptime24h *float64 `json:"uptime_24h"`
	Sample    bool     `json:"sample_data"`
}

func (p *proc) status() map[string]serviceStatus {
	p.t.Helper()

	code, body := p.get("/api/v1/status")
	if code != 200 {
		p.t.Fatalf("/api/v1/status = %d", code)
	}

	var out struct {
		Data struct {
			Services []serviceStatus `json:"services"`
		} `json:"data"`
	}

	if err := json.Unmarshal(body, &out); err != nil {
		p.t.Fatalf("/api/v1/status: %v", err)
	}

	by := map[string]serviceStatus{}
	for _, s := range out.Data.Services {
		by[s.Slug] = s
	}

	return by
}

// noRealCalls fails the test when the process shows any sign of a call that
// was not simulated.
func (p *proc) noRealCalls(db *sql.DB) {
	p.t.Helper()

	log := p.log()

	for _, bad := range []string{"panic:", "goroutine 1 [running]", "GoFr records the number of active servers", "Loaded config from file"} {
		if strings.Contains(log, bad) {
			p.t.Errorf("the log of %s contains %q", p.name, bad)
		}
	}

	if db != nil {
		// A real probe is recorded by the cost guard and flushed to
		// spend_daily; a simulated one is not (internal/sched/sched.go, emit).
		if n := count(p.t, db, `SELECT COALESCE(SUM(calls), 0) FROM spend_daily`); n != 0 {
			p.t.Errorf("spend_daily records %d real provider calls", n)
		}
	}
}

func count(t *testing.T, db *sql.DB, q string, args ...any) int {
	t.Helper()

	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}

	return n
}

// eventually polls until fn is true.
func eventually(t *testing.T, within time.Duration, what string, fn func() bool) {
	t.Helper()

	deadline := time.Now().Add(within)

	for !fn() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", within, what)
		}

		time.Sleep(250 * time.Millisecond)
	}
}

// sleepUntil waits until the wall clock reaches t.
func sleepUntil(t time.Time) {
	if d := time.Until(t); d > 0 {
		time.Sleep(d)
	}
}

// sqlTime formats a time for a DATETIME(3) comparison.
func sqlTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05.000") }

// migrate runs `opensi migrate` on a database, as `make migrate` does. A
// command logs to CMD_LOGS_FILE; the connection line is checked there.
func (h *harness) migrate(db string) {
	h.t.Helper()

	gofrLog := filepath.Join(h.t.TempDir(), "gofr.log")
	p := h.launch("migrate", db, map[string]string{"CMD_LOGS_FILE": gofrLog}, "migrate")

	select {
	case <-p.done:
	case <-time.After(60 * time.Second):
		p.kill()
		h.t.Fatal("opensi migrate did not finish")
	}

	if p.exitErr != nil || !strings.Contains(p.log(), "migrations applied") {
		h.t.Fatalf("opensi migrate: %v\n%s", p.exitErr, tail(p.log(), 20))
	}

	raw, _ := os.ReadFile(gofrLog)
	if want := fmt.Sprintf("'%s' database at '%s'", db, h.cfg.Addr); !strings.Contains(string(raw), want) {
		h.t.Fatalf("opensi migrate did not report connecting to %s at %s", db, h.cfg.Addr)
	}
}
