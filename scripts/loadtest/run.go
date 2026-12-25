package main

import (
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	_ "github.com/go-sql-driver/mysql" // the driver the site runs on

	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

type options struct {
	dsn, roots, do, profile string
	n, ballast              int
	every, lasts, warm      time.Duration
	limit                   limit
}

// perTeam is how many services a team has here: most have few.
const perTeam = 5

type logger struct{ lines atomic.Int64 }

func (l *logger) Infof(string, ...any) {}
func (l *logger) Errorf(f string, a ...any) {
	if l.lines.Add(1) <= 5 {
		log.Printf(f, a...)
	}
}

// watch stands between the runner and the client and notes when each site was
// asked and how late that was.
type watch struct {
	*netguard.Client
	every time.Duration

	mu     sync.Mutex
	on     bool
	due    map[string]time.Time
	late   []time.Duration
	asked  int
	now    int
	most   int
	failed int
	took   time.Duration
}

func (w *watch) Get(ctx context.Context, address string, ask netguard.Ask) netguard.Answer {
	start := time.Now()

	w.mu.Lock()
	if d, ok := w.due[address]; ok && w.on {
		w.late = append(w.late, max(0, start.Sub(d)))
	}

	w.due[address] = start.Add(w.every)
	w.now++
	w.most = max(w.most, w.now)
	w.mu.Unlock()

	a := w.Client.Get(ctx, address, ask)

	w.mu.Lock()
	defer w.mu.Unlock()

	w.now--

	if w.on {
		w.asked++
		w.took += time.Since(start)

		if a.Reason != netguard.Answered {
			w.failed++
		}
	}

	return a
}

func (w *watch) start() {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.on, w.asked, w.failed, w.most, w.late, w.took = true, 0, 0, w.now, nil, 0
}

// result adds what is overdue now to the lateness of what ran.
func (w *watch) result(now time.Time) (late []time.Duration, overdue int) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.on, late = false, slices.Clone(w.late)

	for _, d := range w.due {
		if l := now.Sub(d); l > 5*time.Second {
			late = append(late, l)
			overdue++
		}
	}

	slices.Sort(late)

	return late, overdue
}

func pct(s []time.Duration, p int) float64 {
	if len(s) == 0 {
		return 0
	}

	return s[min(len(s)-1, len(s)*p/100)].Seconds()
}

// usage is the processor time a process has used.
func usage() time.Duration {
	var u syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
		log.Fatal(err)
	}

	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// statusOf reads a number of /proc/self/status, in MB.
func statusOf(key string) float64 {
	raw, _ := os.ReadFile("/proc/self/status")
	for _, l := range strings.Split(string(raw), "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0] == key+":" {
			kb, _ := strconv.ParseFloat(f[1], 64)

			return kb / 1024
		}
	}

	return 0
}

// mysqlCPU is the processor time of the MySQL server on this machine, and 0
// where it cannot be seen.
func mysqlCPU() time.Duration {
	dirs, _ := os.ReadDir("/proc")
	for _, d := range dirs {
		if name, _ := os.ReadFile("/proc/" + d.Name() + "/comm"); strings.TrimSpace(string(name)) != "mysqld" {
			continue
		}

		raw, _ := os.ReadFile("/proc/" + d.Name() + "/stat")
		f := strings.Fields(string(raw[strings.LastIndexByte(string(raw), ')')+1:]))
		u, _ := strconv.ParseInt(f[11], 10, 64)
		s, _ := strconv.ParseInt(f[12], 10, 64)

		return time.Duration(u+s) * 10 * time.Millisecond
	}

	return 0
}

func counters(db *sql.DB) map[string]float64 {
	out := map[string]float64{}

	rows, err := db.Query(`SHOW GLOBAL STATUS WHERE Variable_name IN ('Questions', 'Innodb_rows_inserted', 'Innodb_rows_updated', 'Innodb_rows_read',
		'Bytes_received', 'Bytes_sent', 'Innodb_os_log_written', 'Threads_connected')`)
	if err != nil {
		log.Fatal(err)
	}

	defer rows.Close()

	for rows.Next() {
		var (
			k string
			v float64
		)

		if err := rows.Scan(&k, &v); err != nil {
			log.Fatal(err)
		}

		out[k] = v
	}

	logs, err := db.Query(`SHOW BINARY LOGS`)
	if err != nil {
		return out
	}

	defer logs.Close()

	for logs.Next() {
		var (
			name, enc string
			size      float64
		)

		if err := logs.Scan(&name, &size, &enc); err == nil {
			out["binlog"] += size
		}
	}

	return out
}

func exec(db *sql.DB, q string, args ...any) {
	if _, err := db.Exec(q, args...); err != nil {
		log.Fatalf("%.80s: %v", q, err)
	}
}

// seed fills the database with n services that have been watched for a day,
// their last checks spread evenly over the interval.
func seed(db *sql.DB, o options, w *watch) {
	for _, t := range []string{"private_outages", "private_days", "private_live", "private_targets", "teams", "users"} {
		exec(db, "DELETE FROM "+t)
	}

	now := time.Now().UTC()
	exec(db, `INSERT INTO users (id, email, created_at) VALUES (1, 'load@example.com', ?)`, store.T(now))

	teams := (o.n + perTeam - 1) / perTeam
	insert(db, `INSERT INTO teams (id, name, owner_id, plan, created_at) VALUES `, teams, func(i int) []any {
		return []any{i + 1, "team", 1, "free", store.T(now)}
	})

	insert(db, `INSERT INTO private_targets (id, team_id, name, kind, base_url, credentials_enc, service, every_s, fail_after, created_at) VALUES `, o.n, func(i int) []any {
		return []any{i + 1, i/perTeam + 1, "Service " + strconv.Itoa(i), store.ServiceKind, address(i), "", 1, int(o.every / time.Second), 3, store.T(now)}
	})

	perHour, today := int(time.Hour/o.every), int(now.Sub(now.Truncate(24*time.Hour))/o.every)

	hours := make([]string, 24)
	for i := range hours {
		hours[i] = fmt.Sprintf("%d:%d:%d:0", now.Unix()/3600-23+int64(i), perHour, perHour)
	}

	all := strings.Join(hours, " ")

	insert(db, `INSERT INTO private_live (target_id, state, state_since, last_at, last_code, last_ms, hours) VALUES `, o.n, func(i int) []any {
		at := lastPlace(address(i), o.every, now)
		w.due[address(i)] = at.Add(o.every)

		return []any{i + 1, 1, store.T(now.Add(-24 * time.Hour)), store.T(at), 200, 120, all}
	})

	insert(db, `INSERT INTO private_days (target_id, day, checks, answered, no_reading, median_ms) VALUES `, o.n, func(i int) []any {
		return []any{i + 1, now.Format(time.DateOnly), today, today, 0, 120}
	})
}

// lastPlace is when the runner checked an address last, had it run all along:
// at the address's place in the interval (internal/myservices/schedule.go).
func lastPlace(address string, every time.Duration, now time.Time) time.Time {
	h := fnv.New64a()
	_, _ = h.Write([]byte(address))

	place := time.Duration(h.Sum64()%uint64(every/time.Millisecond)) * time.Millisecond
	back := time.Duration(now.UnixMilli())*time.Millisecond%every - place

	if back < 0 {
		back += every
	}

	return now.Truncate(time.Millisecond).Add(-back)
}

func address(i int) string { return "https://s" + strconv.Itoa(i) + ".com/" }

func insert(db *sql.DB, head string, n int, row func(i int) []any) {
	for at := 0; at < n; at += 1000 {
		var (
			args []any
			vals []string
		)

		for i := at; i < min(at+1000, n); i++ {
			r := row(i)
			args = append(args, r...)
			vals = append(vals, "("+strings.TrimSuffix(strings.Repeat("?,", len(r)), ",")+")")
		}

		exec(db, head+strings.Join(vals, ","), args...)
	}
}

func client(o options) *netguard.Client {
	pool := x509.NewCertPool()
	if raw, err := os.ReadFile(o.roots); err != nil || !pool.AppendCertsFromPEM(raw) {
		log.Fatalf("the fake sites' roots: %v", err)
	}

	dialer := &net.Dialer{KeepAlive: -1}

	return netguard.NewClient(netguard.Options{
		RootCAs: pool,
		Resolver: &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "udp", sitesDNS)
		}},
		Connect: func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp", sitesTLS)
		},
	})
}

func farmSent() (asked, sent float64) {
	resp, err := http.Get("http://" + sitesCtl + "/")
	if err != nil {
		log.Fatal(err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(resp.Body)
	_, _ = fmt.Sscan(string(raw), &asked, &sent)

	return asked, sent
}

func farmDo(what string) {
	resp, err := http.Get("http://" + sitesCtl + "/all?do=" + url.QueryEscape(what))
	if err != nil {
		log.Fatal(err)
	}

	_ = resp.Body.Close()
}

// report is the line of one run, written as JSON.
type report struct {
	Services    int     `json:"services"`
	Every       string  `json:"every"`
	Wanted      float64 `json:"wanted_per_s"`
	Checks      float64 `json:"checks_per_s"`
	MSPerCheck  float64 `json:"cpu_ms_per_check"`
	CPU         float64 `json:"cpu_percent_of_a_core"`
	RSS         float64 `json:"rss_mb"`
	PeakRSS     float64 `json:"peak_rss_mb"`
	Heap        float64 `json:"live_heap_mb"`
	GC          uint32  `json:"gc_runs"`
	Held        float64 `json:"held_percent_of_time"`
	Most        int     `json:"most_at_once"`
	Failed      int     `json:"no_answer"`
	LateP50     float64 `json:"late_p50_s"`
	LateP95     float64 `json:"late_p95_s"`
	LateMax     float64 `json:"late_max_s"`
	Overdue     int     `json:"overdue_at_end"`
	DBQueries   float64 `json:"db_queries_per_s"`
	DBWritten   float64 `json:"db_rows_written_per_s"`
	DBRead      float64 `json:"db_rows_read_per_s"`
	DBLogMBDay  float64 `json:"db_binlog_mb_per_day"`
	DBCPU       float64 `json:"db_cpu_percent_of_a_core"`
	Connections float64 `json:"db_connections"`
	Alerts      int64   `json:"alerts"`
	Messages    int64   `json:"messages"`
	ReadSeconds float64 `json:"first_read_s"`
	KBSent      float64 `json:"kb_sent_by_a_site_per_check"`
	LogLines    int64   `json:"error_log_lines"`
}

func run(o options) {
	db := must(sql.Open("mysql", o.dsn))
	db.SetMaxOpenConns(10)

	w := &watch{Client: client(o), every: o.every, due: map[string]time.Time{}}
	seed(db, o, w)

	// What the website itself keeps in memory, so that the limit bites here
	// as it does there.
	ballast := make([][]byte, o.ballast)
	for i := range ballast {
		ballast[i] = make([]byte, 1<<20)
		for j := 0; j < len(ballast[i]); j += 4096 {
			ballast[i][j] = 1
		}
	}

	debug.FreeOSMemory()

	var alerts, messages atomic.Int64

	logs := &logger{}
	r := myservices.NewRunner(myservices.Options{
		Repo: store.New(db), Checker: w, Log: logs,
		Limits: func(string) myservices.Limits {
			return myservices.Limits{Services: -1, Fastest: time.Minute, HistoryDays: 30}
		},
		Alert: func(_ context.Context, a []myservices.Alert) error {
			alerts.Add(int64(len(a)))
			messages.Add(1)

			return nil
		},
	})

	begun := time.Now()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() { defer close(done); r.Run(ctx) }()

	first := time.Duration(0)
	for r.Load() == 0 && time.Since(begun) < time.Minute {
		time.Sleep(20 * time.Millisecond)
	}

	first = time.Since(begun)

	time.Sleep(o.warm)
	o.limit.set()

	if o.profile != "" {
		f := must(os.Create(o.profile))
		_ = pprof.StartCPUProfile(f)

		defer f.Close()
	}

	var m0, m1 runtime.MemStats

	runtime.ReadMemStats(&m0)
	w.start()

	c0, s0, my0, at := counters(db), usage(), mysqlCPU(), time.Now()
	_, sent0 := farmSent()
	held := o.limit.held()

	if o.do != "" {
		time.Sleep(o.lasts / 2)
		farmDo(o.do)
		time.Sleep(o.lasts / 2)
	} else {
		time.Sleep(o.lasts)
	}

	secs := time.Since(at).Seconds()
	held = o.limit.held() - held
	c1, s1, my1 := counters(db), usage(), mysqlCPU()
	_, sent1 := farmSent()
	runtime.ReadMemStats(&m1)

	if o.profile != "" {
		pprof.StopCPUProfile()
	}

	late, overdue := w.result(time.Now())
	per := func(k string) float64 { return (c1[k] - c0[k]) / secs }

	out := report{
		Services: o.n, Every: o.every.String(), Wanted: float64(o.n) / o.every.Seconds(), Checks: float64(w.asked) / secs,
		CPU: 100 * (s1 - s0).Seconds() / secs, RSS: statusOf("VmRSS"), PeakRSS: statusOf("VmHWM"), GC: m1.NumGC - m0.NumGC, Held: 100 * held.Seconds() / secs,
		Most: w.most, Failed: w.failed, LateP50: pct(late, 50), LateP95: pct(late, 95), LateMax: pct(late, 100), Overdue: overdue,
		DBQueries: per("Questions"), DBWritten: per("Innodb_rows_inserted") + per("Innodb_rows_updated"), DBRead: per("Innodb_rows_read"),
		DBLogMBDay: per("binlog") * 86400 / 1e6, DBCPU: 100 * (my1 - my0).Seconds() / secs, Connections: c1["Threads_connected"],
		Alerts: alerts.Load(), Messages: messages.Load(), ReadSeconds: first.Seconds(), LogLines: logs.lines.Load(),
	}
	if w.asked > 0 {
		out.MSPerCheck = (s1 - s0).Seconds() * 1000 / float64(w.asked)
		out.KBSent = (sent1 - sent0) / 1024 / float64(w.asked)
	}

	runtime.GC()
	runtime.ReadMemStats(&m1)
	out.Heap = float64(m1.HeapAlloc)/1e6 - float64(o.ballast)*1.048576

	runtime.KeepAlive(ballast)

	if o.do != "" {
		farmDo("")
	}

	raw, _ := json.Marshal(out)
	fmt.Println(string(raw))
	stop()

	select {
	case <-done:
	case <-time.After(15 * time.Second):
		log.Print("the runner did not stop within 15 seconds")
	}
}
