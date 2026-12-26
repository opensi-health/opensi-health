package sites

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/official"
)

// Asker asks one address once. netguard.Client is the one in use: nothing
// submitted is ever asked through another client.
type Asker interface {
	Get(ctx context.Context, address string, ask netguard.Ask) netguard.Answer
}

// verdict is what the safety filter says of a name.
type verdict uint8

const (
	filterSilent verdict = iota // it did not answer
	filterClean
	filterHarmful
)

// filterURL is Cloudflare's resolver for families. It answers 0.0.0.0 for a
// name it lists as harmful or adult.
const filterURL = "https://family.cloudflare-dns.com/dns-query?type=A&name="

// filter asks the safety filter about a name.
func (s *Service) filter(ctx context.Context, host string) verdict {
	return askFilter(ctx, s.o.Asker, host)
}

func askFilter(ctx context.Context, asker Asker, host string) verdict {
	a := asker.Get(ctx, filterURL+url.QueryEscape(host), netguard.Ask{Body: 64 << 10, Accept: "application/dns-json"})
	if a.Reason != netguard.Answered || a.Code != 200 {
		return filterSilent
	}

	return readFilter(a.Body)
}

func readFilter(body []byte) verdict {
	var got struct {
		Status *int `json:"Status"`
		Answer []struct {
			Data string `json:"data"`
		} `json:"Answer"`
	}

	if err := json.Unmarshal(body, &got); err != nil || got.Status == nil {
		return filterSilent
	}

	for _, a := range got.Answer {
		if a.Data == "0.0.0.0" || a.Data == "::" {
			return filterHarmful
		}
	}

	// 0 is an answer and 3 a name that does not exist: neither is listed.
	// Anything else is a lookup that did not work.
	if *got.Status == 0 || *got.Status == 3 {
		return filterClean
	}

	return filterSilent
}

// robotsName is the name a robots.txt speaks to us by.
const robotsName = "opensi-health"

// refusedByRobots reports whether the site's robots.txt turns us away by name.
// One that cannot be read says nothing.
func (s *Service) refusedByRobots(ctx context.Context, host string) (refused, read bool) {
	a := s.o.Asker.Get(ctx, "https://"+host+"/robots.txt", netguard.Ask{Body: 64 << 10, Follow: netguard.MaxFollow, Accept: "text/plain"})
	if a.Reason != netguard.Answered || a.Challenged {
		return false, false
	}

	if a.Code < 200 || a.Code > 299 {
		return false, a.Code == 404 || a.Code == 410
	}

	return robotsRefuse(a.Body), true
}

// robotsRefuse reports whether a robots.txt has a group that names us and
// disallows the whole site. A general group ("*") is not taken for one: we
// open one page as a visitor would and follow nothing.
func robotsRefuse(body []byte) bool {
	var (
		sc      = bufio.NewScanner(bytes.NewReader(body))
		ours    bool // the group read now names us
		inRules bool // its rules have begun
		no, yes bool
	)

	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "#")

		field, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}

		value = strings.TrimSpace(value)

		switch strings.ToLower(strings.TrimSpace(field)) {
		case "user-agent":
			if inRules {
				ours, inRules = false, false
			}

			// "opensi-health/1.0" is us too.
			name, _, _ := strings.Cut(value, "/")
			ours = ours || strings.EqualFold(strings.TrimSpace(name), robotsName)
		case "disallow":
			inRules = true
			no = no || ours && (value == "/" || value == "/*")
		case "allow":
			inRules = true
			yes = yes || ours && (value == "/" || value == "/*" || value == "/$")
		}
	}

	return no && !yes
}

// documents are where the status page services keep the document we read. An
// incident.io page answers at the first address too.
var documents = []struct{ path, format string }{
	{"/api/v2/summary.json", "statuspage"},
	{"/summary.json", "instatus"},
	{"/index.json", "betterstack"},
}

// page is a status page found at a host.
type page struct {
	URL, Format string
	State       State
}

// statusPage looks for a status document at a host.
func (s *Service) statusPage(ctx context.Context, host string) (page, bool) {
	for _, d := range documents {
		p := page{URL: "https://" + host + d.path, Format: d.format}

		if p.State = s.readPage(ctx, p.URL, p.Format); p.State != PageUnread {
			return p, true
		}

		if ctx.Err() != nil {
			return page{}, false
		}
	}

	return page{}, false
}

// readPage reads one status document; PageUnread when it cannot.
func (s *Service) readPage(ctx context.Context, address, format string) State {
	a := s.o.Asker.Get(ctx, address, netguard.Ask{Body: netguard.MaxBody, Follow: netguard.MaxFollow, Accept: "application/json"})
	if a.Reason != netguard.Answered || a.Code != 200 || a.Cut {
		return PageUnread
	}

	got, err := official.Read(format, a.Body, s.o.Now())
	if err != nil {
		return PageUnread
	}

	return pageState(got.State)
}

// reading turns an answer of our own check into what it says.
func reading(a netguard.Answer) (Reading, string) {
	switch a.Verdict() {
	case netguard.OK:
		return DidAnswer, ""
	case netguard.Failed:
		return DidFail, failReason(a)
	}

	return NoReading, ""
}

// httpReason is how a stored reason begins when the site answered with an
// error: the status follows.
const httpReason = "http_"

// failReason is what is stored of a failure: a word, or the status.
func failReason(a netguard.Answer) string {
	if a.Reason != netguard.Answered {
		return string(a.Reason)
	}

	return httpReason + strconv.Itoa(a.Code)
}

// ReasonText is a stored reason in words.
func ReasonText(r string) string {
	if code, ok := strings.CutPrefix(r, httpReason); ok {
		return "It answered with an error (" + code + ")."
	}

	if r == "" {
		return ""
	}

	return netguard.Reason(r).Text()
}

// submissionTimeout bounds everything one submission may take, its status page and
// robots.txt included.
const submissionTimeout = 90 * time.Second
