// Package human serves a shared, read-only appointment snapshot.
package human

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	directoryURL = "https://www.superhealth.co.in/appointment/koramangala/doctors"
	slotsURL     = "https://gateway.superhealth.co.in/api/appointments/branch/koramangala/resource-slots/"
	maxPages     = 15
	// maxName and maxSpecialty are bytes. A specialty is stored with a watch.
	maxName, maxSpecialty = 200, 100
	spacing               = 3 * time.Second
	ahead                 = 14 // days that one reading covers
)

var (
	ist            = time.FixedZone("IST", 19800)
	identifier     = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
	errInvalidFeed = errors.New("incomplete appointment feed")
)

type doctor struct {
	ID        string `json:"doctor_id"`
	Name      string `json:"name"`
	Specialty string `json:"specialization"`
}

type slot struct {
	Doctor, ID string
	Start      time.Time
	// Absent is when the last reading without this time was made. Zero: it was
	// there in the first one, or before anybody looked.
	Absent time.Time `json:",omitzero"`
	// Entered says that it was too far ahead for that reading, so it may have
	// been open all along.
	Entered bool `json:",omitzero"`
}

// openedAfter reports whether a reading made since then did not list the time.
func (s slot) openedAfter(since time.Time) bool {
	return !s.Absent.IsZero() && s.Absent.Unix() >= since.Unix()
}

// tell parts the times that opened from those that prev listed already. An ID
// can change, so a time is known by its doctor and its start.
func (s *snapshot) tell(prev snapshot) {
	type at struct {
		doctor string
		start  int64
	}
	before := map[at]slot{}
	for _, o := range prev.Slots {
		before[at{o.Doctor, o.Start.Unix()}] = o
	}
	for i := range s.Slots {
		n := &s.Slots[i]
		if o, ok := before[at{n.Doctor, n.Start.Unix()}]; ok {
			n.Absent, n.Entered = o.Absent, o.Entered
		} else if n.Absent = prev.Checked; !prev.Checked.IsZero() {
			n.Entered = !n.Start.Before(prev.Checked.AddDate(0, 0, ahead))
		}
	}
}

func (s slot) URL() string {
	return "https://www.superhealth.co.in/appointment/koramangala/slot/" + s.ID
}

type snapshot struct {
	Listed, Checked time.Time
	Doctors         []doctor
	Slots           []slot
	// Refused says that the last try was turned away; see refusal.
	Refused bool `json:",omitzero"`
}

// Decode the public page's streamed JSON strings without evaluating JavaScript.
func directory(body []byte) ([]doctor, error) {
	var data strings.Builder
	for _, chunk := range bytes.Split(body, []byte("self.__next_f.push([1,"))[1:] {
		var part string
		if err := json.NewDecoder(bytes.NewReader(chunk)).Decode(&part); err != nil {
			return nil, errInvalidFeed
		}
		data.WriteString(part)
	}
	var list []doctor
	seen := map[string]bool{}
	for _, part := range strings.Split(data.String(), `"available_doctors":`)[1:] {
		var group []doctor
		if err := json.NewDecoder(strings.NewReader(part)).Decode(&group); err != nil {
			return nil, errInvalidFeed
		}
		for _, d := range group {
			if !identifier.MatchString(d.ID) || d.Name == "" || len(d.Name) > maxName || d.Specialty == "" || len(d.Specialty) > maxSpecialty {
				return nil, errInvalidFeed
			}
			if !seen[d.ID] {
				list = append(list, d)
				seen[d.ID] = true
			}
		}
	}
	if len(list) == 0 || len(list) > 100 {
		return nil, errInvalidFeed
	}
	slices.SortFunc(list, func(a, b doctor) int { return strings.Compare(a.Name, b.Name) })
	return list, nil
}

// StandIn is the address of a made-up provider on this machine, for running the
// page with nobody asked: "" for anything that is not a plain loopback address,
// so that no setting can point the reader at another website.
func StandIn(raw string) string {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.User != nil || u.Path != "" || u.RawQuery != "" {
		return ""
	}
	return "http://" + u.Host
}

type source struct {
	client *http.Client
	// standIn is asked in place of the provider; see StandIn.
	standIn string
	// about is the page of ours that a request names, for whoever reads the
	// provider's log.
	about string
	last  time.Time
	pause time.Duration
	// refused says that the provider doesn't let us read; see refusal.
	refused bool
}

// refusal reports whether a status says that we may not read, and not that
// something is wrong for now. A plain GET of a public page that is answered with
// "method not allowed" is turned away too. We don't look for a way round it.
func refusal(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusMethodNotAllowed
}

func retryDelay(now time.Time, status int, retry string) time.Duration {
	var d time.Duration
	switch {
	case status == http.StatusTooManyRequests:
		d = time.Hour
	case refusal(status):
		d = 24 * time.Hour
	}
	if sec, err := strconv.ParseUint(retry, 10, 32); err == nil {
		return max(d, time.Duration(sec)*time.Second)
	}
	if t, err := http.ParseTime(retry); err == nil {
		return max(d, t.Sub(now))
	}
	return d
}

func backoff(n int, pause time.Duration) time.Duration {
	return max(pause, (2*time.Minute<<min(n, 8))) + rand.N(30*time.Second)
}

func (s *source) get(ctx context.Context, address string) ([]byte, error) {
	if s.standIn != "" {
		_, path, _ := strings.Cut(strings.TrimPrefix(address, "https://"), "/")
		address = s.standIn + "/" + path
	}
	if wait := spacing - time.Since(s.last); wait > 0 {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; OpenSI Health; +https://opensi.health"+s.about+")")
	s.last = time.Now()
	res, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		s.pause = retryDelay(time.Now(), res.StatusCode, res.Header.Get("Retry-After"))
		s.refused = refusal(res.StatusCode)
		return nil, fmt.Errorf("appointment provider HTTP %d", res.StatusCode)
	}
	const limit = 4 << 20
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(raw) > limit {
		return nil, errInvalidFeed
	}
	return raw, nil
}

type page struct {
	Count   *int   `json:"count"`
	Next    string `json:"next"`
	Results []struct {
		Doctor string `json:"resource_id"`
		Slots  []struct {
			ID     string `json:"slot_id"`
			Date   string `json:"date"`
			Time   string `json:"start_time"`
			Status string `json:"status"`
		} `json:"slots"`
	} `json:"results"`
}

func (s *source) scan(ctx context.Context, now time.Time, prev snapshot) (snapshot, error) {
	out := snapshot{Doctors: prev.Doctors, Listed: prev.Listed, Checked: now}
	if len(out.Doctors) == 0 || now.Sub(out.Listed) >= 6*time.Hour {
		raw, err := s.get(ctx, directoryURL)
		if err != nil {
			return snapshot{}, err
		}
		out.Doctors, err = directory(raw)
		if err != nil {
			return snapshot{}, err
		}
		out.Listed = now
	}
	var ids []string
	for _, d := range out.Doctors {
		ids = append(ids, d.ID)
	}
	start := now.In(ist)
	const layout = "2006-01-02T15:04:05"
	query := url.Values{"limit": {"200"}, "resource_type": {"DOCTOR"}, "slot_type": {"CONSULTATION"}, "availability": {"AT_HOSPITAL"}, "user_facing": {"true"}, "resource_ids": {strings.Join(ids, ",")}, "start_datetime": {start.Format(layout)}, "end_datetime": {start.AddDate(0, 0, ahead).Format(layout)}}
	total := 0
	for i := 1; i <= maxPages; i++ {
		// Never follow a pagination URL returned by the provider.
		query.Set("page", strconv.Itoa(i))
		raw, err := s.get(ctx, slotsURL+"?"+query.Encode())
		if err != nil {
			return snapshot{}, err
		}
		var p page
		if json.Unmarshal(raw, &p) != nil || p.Count == nil || p.Results == nil || *p.Count > 200*maxPages {
			return snapshot{}, errInvalidFeed
		}
		for _, g := range p.Results {
			if !slices.Contains(ids, g.Doctor) {
				return snapshot{}, errInvalidFeed
			}
			total += len(g.Slots)
			for _, r := range g.Slots {
				if r.Status != "AVAILABLE" {
					continue
				}
				when, err := time.ParseInLocation(layout, r.Date+"T"+r.Time, ist)
				if err != nil || !identifier.MatchString(r.ID) {
					return snapshot{}, errInvalidFeed
				}
				if when.After(now) {
					out.Slots = append(out.Slots, slot{Doctor: g.Doctor, ID: r.ID, Start: when})
				}
			}
		}
		if p.Next == "" {
			if total != *p.Count {
				return snapshot{}, errInvalidFeed
			}
			slices.SortStableFunc(out.Slots, func(a, b slot) int { return a.Start.Compare(b.Start) })
			out.tell(prev)
			return out, nil
		}
	}
	return snapshot{}, errInvalidFeed
}

// Long is a time for somebody who reads it in an email, days later.
func (s slot) Long() string { return s.Start.In(ist).Format("Monday 2 January, 3:04 pm") + " (IST)" }

func (s slot) Clock() string { return s.Start.In(ist).Format("3:04 pm") }
func (s slot) Flags() string {
	flags := anytime
	if matches(saturday, s.Start) {
		flags += " sat"
	}
	if matches(morning, s.Start) {
		flags += " nine"
	}
	return flags
}
