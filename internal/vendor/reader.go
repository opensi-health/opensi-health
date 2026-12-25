package vendor

import (
	"cmp"
	"context"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// How often a page's incident list is read.
const (
	// ReadBusy is for a page that reports an incident, or closed one within
	// BusyFor: vendors post the times people were affected as they close it
	// or soon after.
	ReadBusy = 2 * time.Minute
	BusyFor  = 2 * time.Hour
	// ReadQuiet is for every other page. It finds an incident the vendor
	// posted after it was over, and a text it has edited.
	ReadQuiet = 30 * time.Minute
)

const (
	// listLimit is the status reading's own limit: many of the lists are the
	// document that the status is read from.
	listLimit   = 4 << 20
	listTimeout = 30 * time.Second
	readers     = 2
	userAgent   = "opensi-health/1.0 (+status probe)"
)

// Reader reads the incident lists of the catalog's official pages. It is
// apart from the probes: a list that cannot be read changes no status.
type Reader struct {
	Client *probe.Client
	Keeper *Keeper
	// Catalog is the running catalog, and Busy reports whether a service has
	// an incident from its page open or lately closed.
	Catalog func() *catalog.Catalog
	Busy    func(service uint32) bool
	Now     func() time.Time
	Logf    func(format string, args ...any)

	mu      sync.Mutex
	running bool
	last    map[string]time.Time // by list address: when it was due
	failed  map[string]bool      // lists whose failure has been logged
}

// Run reads the lists that are due. It is called once a minute, and does
// nothing while an earlier call is still reading.
func (r *Reader) Run(ctx context.Context) {
	due := r.due()
	if due == nil {
		return
	}

	defer func() {
		r.mu.Lock()
		r.running = false
		r.mu.Unlock()
	}()

	var wg sync.WaitGroup

	gate := make(chan struct{}, readers)

	for _, src := range due {
		wg.Add(1)

		gate <- struct{}{}

		go func() {
			defer func() { <-gate; wg.Done() }()

			r.report(src, r.read(ctx, src))
		}()
	}

	wg.Wait()
}

// due picks the lists to read now, each once, and marks them read. It is nil
// when there is none or a run is still going.
func (r *Reader) due() []Source {
	c, now := r.Catalog(), r.Now()

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.running || c == nil {
		return nil
	}

	if r.last == nil {
		r.last, r.failed = map[string]time.Time{}, map[string]bool{}
	}

	type entry struct {
		src  Source
		at   uint64 // its place in the order of the quiet ones
		busy bool
		own  bool // from the service whose page it is
	}

	byList := map[string]*entry{}

	for _, s := range c.Services {
		src, ok := SourceOf(s)
		if !ok {
			continue
		}

		e := byList[src.List]
		if e == nil {
			e = &entry{src: src}
			byList[src.List] = e
		}

		if s.Official.Owner == "" && !e.own {
			e.src, e.own = src, true
		}

		e.busy = e.busy || (r.Busy != nil && r.Busy(s.ID))
	}

	due := make([]*entry, 0, len(byList))

	for list, e := range byList {
		h := fnv.New64a()
		_, _ = h.Write([]byte(list))
		e.at = h.Sum64()

		every := ReadQuiet
		if e.busy {
			every = ReadBusy
		}

		// A cron tick may come a little early.
		if last, ok := r.last[list]; !ok || now.Sub(last) >= every-10*time.Second {
			due = append(due, e)
		}
	}

	// Those with an incident first, then by a hash of the address, which
	// spreads the pages of one host.
	slices.SortFunc(due, func(a, b *entry) int {
		if a.busy != b.busy {
			if a.busy {
				return -1
			}

			return 1
		}

		return cmp.Or(cmp.Compare(a.at, b.at), cmp.Compare(a.src.List, b.src.List))
	})

	// After a start nothing has been read: the quiet lists are begun a few in
	// each minute, so that they take turns over ReadQuiet from then on.
	minutes := int(ReadQuiet / time.Minute)
	begin := (len(byList) + minutes - 1) / minutes

	var out []Source

	for _, e := range due {
		last, read := r.last[e.src.List]

		if !read && !e.busy {
			if begin == 0 {
				continue
			}

			begin--
		}

		// One that is late keeps its turn.
		if turn := last.Add(ReadQuiet); read && !e.busy && now.Sub(turn) < ReadQuiet {
			r.last[e.src.List] = turn
		} else {
			r.last[e.src.List] = now
		}

		out = append(out, e.src)
	}

	r.running = len(out) > 0

	return out
}

func (r *Reader) read(ctx context.Context, src Source) (err error) {
	// A document no test foresaw must not stop the site.
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("reading it failed: %v", p)
		}
	}()

	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.List, nil)
	if err != nil {
		return err
	}

	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json, application/rss+xml, application/atom+xml, application/xml;q=0.9, */*;q=0.5")

	resp, release, err := r.Client.Do(req)
	if err != nil {
		return err
	}
	defer release()
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, listLimit+1))
	if err != nil {
		return err
	}

	if len(body) > listLimit {
		return fmt.Errorf("it is larger than %d MB", listLimit>>20)
	}

	now := r.Now()

	list, err := Parse(src.Format, body, src.Page, src.Base, now)
	if err != nil {
		return err
	}

	// What was over long ago is on no page here.
	list = slices.DeleteFunc(list, func(i Incident) bool { return i.past(now) })

	if err := r.Keeper.Keep(ctx, list); err != nil {
		return fmt.Errorf("store: %w", err)
	}

	return nil
}

// report logs the first failure of a list, and its recovery.
func (r *Reader) report(src Source, err error) {
	r.mu.Lock()
	was := r.failed[src.List]
	r.failed[src.List] = err != nil
	r.mu.Unlock()

	if r.Logf == nil {
		return
	}

	switch {
	case err != nil && !was:
		r.Logf("incident list %s cannot be read: %v", src.List, err)
	case err == nil && was:
		r.Logf("incident list %s is read again", src.List)
	}
}
