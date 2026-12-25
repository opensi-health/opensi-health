package vitals

import (
	"net/http"
	"strings"
	"sync"
	"time"
)

// steps are the bounds a page's time is counted under. The page of figures
// says "within", so a bound is always true of what it counts.
var steps = [...]time.Duration{
	5 * time.Millisecond, 10 * time.Millisecond, 20 * time.Millisecond, 30 * time.Millisecond, 50 * time.Millisecond,
	75 * time.Millisecond, 100 * time.Millisecond, 150 * time.Millisecond, 200 * time.Millisecond, 300 * time.Millisecond,
	500 * time.Millisecond, 750 * time.Millisecond, time.Second, 1500 * time.Millisecond, 2 * time.Second, 3 * time.Second,
	5 * time.Second, 10 * time.Second, 30 * time.Second,
}

const (
	hour = 60
	// slow is the time that nineteen of twenty pages should stay within, and
	// fewReads how many there must be before it is marked.
	slow     = time.Second
	fewReads = 20
)

// pages counts the pages of the last hour by how long they took: one row of
// counts for each minute.
type pages struct {
	mu   sync.Mutex
	rows [hour]struct {
		minute int64
		counts [len(steps) + 1]uint32
	}
}

func (p *pages) add(took time.Duration, now time.Time) {
	at := len(steps)

	for i, s := range steps {
		if took <= s {
			at = i

			break
		}
	}

	m := now.Unix() / 60

	p.mu.Lock()
	defer p.mu.Unlock()

	row := &p.rows[m%hour]
	if row.minute != m {
		row.minute, row.counts = m, [len(steps) + 1]uint32{}
	}

	row.counts[at]++
}

// Pages is how long the pages of the last hour took on the server. Half were
// ready within Half, nineteen of twenty within Most; over the longest bound
// both are that bound and Over is set.
type Pages struct {
	Read       int
	Half, Most time.Duration
	Over, Slow bool
}

func (p *pages) view(now time.Time) Pages {
	var (
		v      Pages
		counts [len(steps) + 1]int
		m      = now.Unix() / 60
	)

	p.mu.Lock()

	for i := range p.rows {
		if row := &p.rows[i]; row.minute > m-hour && row.minute <= m {
			for k, n := range row.counts {
				counts[k] += int(n)
				v.Read += int(n)
			}
		}
	}

	p.mu.Unlock()

	if v.Read == 0 {
		return v
	}

	within := func(share float64) (time.Duration, bool) {
		sum := 0

		for i, n := range counts {
			if sum += n; float64(sum) >= share*float64(v.Read) && i < len(steps) {
				return steps[i], false
			}
		}

		return steps[len(steps)-1], true
	}

	v.Half, _ = within(0.5)
	v.Most, v.Over = within(0.95)
	v.Slow = v.Read >= fewReads && v.Most > slow

	return v
}

// Middleware times every page this server answers a reader with: what is sent
// as HTML, and not a file, a feed or the API. It goes outside what does the
// work and changes nothing.
func (s *Server) Middleware(now func() time.Time) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			from := time.Now()

			next.ServeHTTP(w, r)

			if r.Method == http.MethodGet && strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
				s.pages.add(time.Since(from), now())
			}
		})
	}
}
