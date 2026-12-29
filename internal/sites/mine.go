package sites

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/text/unicode/norm"

	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

// What the person who added a site, and its owner, can do with its page.
//
// Whoever adds a site can take its page down again from the same browser: it
// was theirs to make. Everything said about the site, its name and what it
// uses, is its owner's to say, and waits for the proof.

// FitOwner: its owner told us which services of the catalog it uses.
const FitOwner = "owner"

// The bounds of what an owner says.
const (
	MaxName = 40 // letters of a name
	MaxUses = 8  // services a site can name
	// AddedFor is how long the browser that added a site can take it down.
	AddedFor = 30 * 24 * time.Hour
	// ProvedFor is how long a proof counts in the browser that gave it.
	ProvedFor = time.Hour

	// addedWithin is how long after it was sent a site may start and still be
	// the one that this browser added.
	addedWithin = 15 * time.Minute
	// maxMarks is how many signs may stand on one letter of a name.
	maxMarks = 3
)

// mark signs words of ours for one browser to bring back.
func (s *Service) mark(kind string, parts ...string) string {
	m := hmac.New(sha256.New, []byte(s.o.Secret))
	_, _ = m.Write([]byte(kind + "|" + strings.Join(parts, "|")))

	return hex.EncodeToString(m.Sum(nil))
}

// AddedMark is what the browser that sends in a host keeps, given the answer
// to its own Submit. It is "" for one that sends a host somebody else sent
// already, however close behind, and on an instance without a secret.
func (s *Service) AddedMark(r Result) string {
	if s.o.Secret == "" || !r.Sent {
		return ""
	}

	// One of a name that was held only finds it again: the page it may get is
	// its owner's to make.
	kind := markAdded
	if r.Outcome == Held {
		kind = markHeld
	}

	at := strconv.FormatInt(r.At.Unix(), 10)

	return r.Host + "|" + at + "|" + s.mark(kind, r.Host, at)
}

// The kinds of marks of what a browser sent in.
const (
	markAdded = "site-added"
	markHeld  = "site-held"
	markMoved = "site-moved" // and the name its answer stands under
)

// Passed gives a mark on to the name a site got its page under, when its home
// page turned out to live there. A page that was there before stays with who
// added it.
func (s *Service) Passed(marks []string, from, to string) string {
	at, ok := s.addedAt(marks, from)
	if !ok || from == to {
		return ""
	}

	s.mu.Lock()
	r := s.results[from]
	s.mu.Unlock()

	if r.Site != to || r.Outcome != Started && r.Outcome != StartedPage {
		return ""
	}

	sent := strconv.FormatInt(at.Unix(), 10)

	return to + "|" + sent + "|" + s.mark(markAdded, to, sent)
}

// Moved is what a browser that sent in a host keeps where the answer stands
// under another name: a mark that finds that name, and one that leads there
// from the host. It is nil for any other browser.
func (s *Service) Moved(marks []string, from, to string) []string {
	for _, m := range marks {
		for _, kind := range []string{markAdded, markHeld} {
			h, at, ok := s.readMark(m, kind)
			if !ok || h != from || from == to {
				continue
			}

			sent := strconv.FormatInt(at.Unix(), 10)

			return []string{
				to + "|" + sent + "|" + s.mark(markHeld, to, sent),
				from + "|" + to + "|" + sent + "|" + s.mark(markMoved, from, to, sent),
			}
		}
	}

	return nil
}

// MovedTo is the name a browser with these marks was led to from a host, or "".
func (s *Service) MovedTo(marks []string, from string) string {
	for _, m := range marks {
		p := strings.Split(m, "|")
		if s.o.Secret == "" || len(p) != 4 || p[0] != from || !hmac.Equal([]byte(p[3]), []byte(s.mark(markMoved, p[0], p[1], p[2]))) {
			continue
		}

		if n, err := strconv.ParseInt(p[2], 10, 64); err == nil && s.now().Sub(time.Unix(n, 0)) < AddedFor {
			return p[1]
		}
	}

	return ""
}

// addedAt is when a browser with these marks sent in a host.
func (s *Service) addedAt(marks []string, host string) (time.Time, bool) {
	for _, m := range marks {
		if h, at, ok := s.readMark(m, markAdded); ok && h == host {
			return at, true
		}
	}

	return time.Time{}, false
}

// readMark is the host of a mark of adding that still counts, and when it was
// sent in.
func (s *Service) readMark(m, kind string) (host string, at time.Time, ok bool) {
	p := strings.Split(m, "|")
	if s.o.Secret == "" || len(p) != 3 || !hmac.Equal([]byte(p[2]), []byte(s.mark(kind, p[0], p[1]))) {
		return "", time.Time{}, false
	}

	n, err := strconv.ParseInt(p[1], 10, 64)
	if err != nil {
		return "", time.Time{}, false
	}

	at = time.Unix(n, 0)

	return p[0], at, s.now().Sub(at) < AddedFor
}

// made reports whether the page of a host is the one that began when it was
// sent in at a time. A mark is good for one page: not for the next one at the
// same host. The lock is held.
func (s *Service) made(host string, at time.Time) bool {
	st := s.sites[host]

	return st != nil && !at.Before(s.down[host].Truncate(time.Second)) &&
		!st.CreatedAt.Before(at.Add(-time.Second)) && st.CreatedAt.Sub(at) < addedWithin
}

// Yours are the hosts whose pages a browser with these marks added and which
// are still there, the newest first. A page whose owner has shown that it is
// theirs, or that a person has looked at, stays on the list.
func (s *Service) Yours(marks []string) []string {
	type added struct {
		host string
		at   time.Time
	}

	var list []added

	for _, m := range marks {
		if host, at, ok := s.readMark(m, markAdded); ok {
			list = append(list, added{host, at})
		}
	}

	slices.SortStableFunc(list, func(a, b added) int { return b.at.Compare(a.at) })

	s.mu.Lock()
	defer s.mu.Unlock()

	var out []string

	for _, a := range list {
		if s.made(a.host, a.at) && s.said(a.host) == "" && !slices.Contains(out, a.host) {
			out = append(out, a.host)
		}
	}

	return out
}

// AddedHere reports whether a browser with these marks added the page of a
// host, and may take it down: nobody has confirmed the site since.
func (s *Service) AddedHere(marks []string, host string) bool {
	at, ok := s.addedAt(marks, host)
	if !ok {
		return false
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	st := s.sites[host]

	return s.made(host, at) && !st.owned() && st.ReviewedAt.IsZero()
}

// TakeDown removes the page of a host for the browser that added it.
func (s *Service) TakeDown(ctx context.Context, marks []string, host string) bool {
	if !s.AddedHere(marks, host) {
		return false
	}

	s.mu.Lock()
	st := s.sites[host]
	s.mu.Unlock()

	if st == nil {
		return false
	}

	s.remove(ctx, st)

	if s.tracked(host) {
		return false
	}

	now := s.now()

	s.mu.Lock()
	defer s.mu.Unlock()

	for h, at := range s.down {
		if now.Sub(at) > addedWithin {
			delete(s.down, h)
		}
	}

	s.down[host] = now

	return true
}

func (s *Service) tracked(host string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.sites[host] != nil
}

// ProvedMark is what a browser keeps once it has shown that a host is its
// owner's, so that each change does not read the proof again.
func (s *Service) ProvedMark(host, random string) string {
	until := strconv.FormatInt(s.now().Add(ProvedFor).Unix(), 10)

	return host + "|" + until + "|" + s.mark("site-proved", host, until, random)
}

// Proved reports whether a mark still counts for a host and this browser.
func (s *Service) Proved(m, host, random string) bool {
	p := strings.Split(m, "|")
	if s.o.Secret == "" || random == "" || len(p) != 3 || p[0] != host || !hmac.Equal([]byte(p[2]), []byte(s.mark("site-proved", p[0], p[1], random))) {
		return false
	}

	until, err := strconv.ParseInt(p[1], 10, 64)

	return err == nil && s.now().Unix() < until
}

// OwnerMeta is the name of the tag in a home page that holds an owner's value.
const OwnerMeta = "opensi-verify"

// ownerMeta looks for the value in the head of the home page. Only the head
// counts: what visitors write on a page stands in its body.
func (s *Service) ownerMeta(ctx context.Context, host, want string) bool {
	a := s.o.Asker.Get(ctx, "https://"+host+"/", netguard.Ask{Body: netguard.MaxBody})

	return a.Reason == netguard.Answered && a.Code == 200 && headHolds(a.Body, want)
}

// headHolds reports whether a page's head has the owner's tag with a value.
func headHolds(body []byte, want string) bool {
	z := html.NewTokenizer(bytes.NewReader(bytes.TrimPrefix(body, []byte("\ufeff"))))
	raw := false // the text that comes next is a title's or a script's

	for {
		kind := z.Next()
		inRaw := raw
		raw = false

		switch kind {
		case html.ErrorToken:
			return false
		case html.TextToken:
			// Text of its own opens the body, as a tag of the body does.
			if !inRaw && len(bytes.TrimSpace(z.Raw())) > 0 {
				return false
			}
		case html.EndTagToken:
			if name, _ := z.TagName(); atom.Lookup(name) == atom.Head {
				return false
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			t := z.Token()

			switch t.DataAtom {
			case atom.Title, atom.Script, atom.Style, atom.Noscript:
				raw = true
			case atom.Html, atom.Head, atom.Link, atom.Base, atom.Template:
			case atom.Meta:
				name, content := "", ""

				for _, at := range t.Attr {
					switch at.Key {
					case "name":
						name = at.Val
					case "content":
						content = at.Val
					}
				}

				if name == OwnerMeta && hmac.Equal([]byte(content), []byte(want)) {
					return true
				}
			default:
				// The first tag that belongs in a body opens it.
				return false
			}
		}
	}
}

// Confirm records that an owner has shown that a site is theirs.
func (s *Service) Confirm(ctx context.Context, host string) {
	now := s.now()

	s.mu.Lock()

	st := s.sites[host]
	if st == nil || st.owned() {
		s.mu.Unlock()

		return
	}

	st.OwnerAt = now
	s.rank(now)
	delete(s.pages, host)
	s.mu.Unlock()

	s.save(ctx, st)
}

// NameProblem says why a name can't be the one on a page.
type NameProblem uint8

// The problems.
const (
	NameFine NameProblem = iota
	NameLength
	NameSigns
	NameTaken // it is, or is close to, the name of a service we track
)

// Name reads the name an owner gives a site. "" takes the name away.
func (s *Service) Name(host, raw string) (string, NameProblem) {
	name := squeeze(raw)
	if name == "" {
		return "", NameFine
	}

	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > MaxName {
		return "", NameLength
	}

	letter, marks := false, 0

	for _, r := range name {
		marks++

		if !unicode.IsMark(r) {
			marks = 0
		}

		switch {
		// Letters nobody sees, and signs piled up over the lines around.
		case unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r), marks > maxMarks:
			return "", NameSigns
		case unicode.IsLetter(r):
			letter = true

			if drawnLatin(r) {
				return "", NameSigns
			}
		case unicode.IsMark(r), unicode.IsDigit(r) && r < 0x80, strings.ContainsRune(" .-'’&+!", r):
		default:
			return "", NameSigns
		}
	}

	if !letter {
		return "", NameSigns
	}

	// A name with a dot reads as an address: only the site's own, or one above
	// it that is not shared with others.
	if low := strings.ToLower(name); strings.Contains(name, ".") && low != host {
		if domain, _ := netguard.Domain(host); !strings.HasSuffix("."+host, "."+low) || !strings.HasSuffix("."+low, "."+domain) {
			return "", NameSigns
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// The site's own address, and the name a reviewer gave it, need no look.
	if st := s.sites[host]; st != nil && !st.ReviewedAt.IsZero() && name == st.Name || strings.EqualFold(name, host) {
		return name, NameFine
	}

	if s.looks.likeName(name) {
		return "", NameTaken
	}

	return name, NameFine
}

// drawnLatin reports whether a letter passes for a Latin one, or is a Latin one
// drawn otherwise.
func drawnLatin(r rune) bool {
	return unicode.In(r, unicode.Cyrillic, unicode.Greek, unicode.Armenian, unicode.Cherokee, unicode.Coptic, unicode.Lisu) ||
		unicode.Is(unicode.Latin, r) && r > 0x17F && norm.NFD.String(string(r))[0] >= utf8.RuneSelf ||
		r >= 0x2100 && r <= 0x214F || r >= 0x1D400 && r <= 0x1D7FF
}

// plain are the Latin letters that no decomposition leads back to a to z.
var plain = strings.NewReplacer("ø", "o", "Ø", "o", "ł", "l", "Ł", "l", "đ", "d", "Đ", "d", "ð", "d", "Ð", "d", "ħ", "h", "Ħ", "h", "ı", "i",
	"ŧ", "t", "Ŧ", "t", "ĸ", "k", "ŋ", "n", "Ŋ", "n", "ß", "ss", "æ", "ae", "Æ", "ae", "œ", "oe", "Œ", "oe")

// bare takes the accents off a name: "Öpen" reads as "Open" at a glance.
func bare(name string) string {
	return plain.Replace(strings.Map(func(r rune) rune {
		if unicode.IsMark(r) {
			return -1
		}

		return r
	}, norm.NFKD.String(name)))
}

// likeName reports whether a name on a page is close to one in the catalog.
func (l looks) likeName(name string) bool {
	name = strings.ToLower(bare(name))
	words := strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })

	// "Acme AI" is Acme.
	first := name
	for _, t := range trailing {
		first = strings.TrimSuffix(first, t)
	}

	whole, first := letters(name), letters(first)

	for _, form := range []func(string) string{func(s string) string { return s }, undone.Replace} {
		if in(l.common, form(whole)) || in(l.common, form(first)) || l.near(form(whole)) || in(l.short, form(whole)) {
			return true
		}

		for _, w := range words {
			// A short name counts with a version, or "ai", at its end too.
			short := strings.TrimSuffix(strings.TrimRight(w, "0123456789"), "ai")
			if w = form(letters(w)); in(l.short, w) || in(l.short, short) || l.near(w) {
				return true
			}
		}
	}

	return false
}

// uses reads the services an owner picked: those the catalog has, each once.
func (s *Service) uses(picked []string) []string {
	c := s.o.Catalog()

	var out []string

	for _, slug := range picked {
		if len(out) < MaxUses && !slices.Contains(out, slug) && c.Service(slug) != nil {
			out = append(out, slug)
		}
	}

	return out
}

// Say writes what an owner says of their site: its name, and what it uses. A
// new name on a page that a person has looked at is looked at again.
func (s *Service) Say(ctx context.Context, host, name string, picked []string) (NameProblem, bool) {
	name, problem := s.Name(host, name)
	if problem != NameFine {
		return problem, false
	}

	list := s.uses(picked)

	s.mu.Lock()

	st := s.sites[host]
	if st == nil {
		s.mu.Unlock()

		return NameFine, false
	}

	if name != "" && name != st.Name {
		st.ReviewedAt = time.Time{}
	}

	st.Name, st.Uses, st.dirty = name, list, true
	delete(s.pages, host)
	s.mu.Unlock()

	s.save(ctx, st)

	return NameFine, true
}

// OwnerAdds starts a site for its owner, who has shown that it is theirs and
// says which services it uses. That settles what we could not read in its page,
// and a name that was held for its owner. Some names still wait for a person.
func (s *Service) OwnerAdds(ctx context.Context, host, name string, picked []string, who Visitor) Result {
	list := s.uses(picked)
	if len(list) == 0 {
		return Result{Outcome: DoesntFit, Host: host, Site: host}
	}

	// A name they can't have is left out: the page then shows the host.
	name, _ = s.Name(host, name)

	s.mu.Lock()
	asked := s.reviews[reviewKey{host, store.ReviewFit}]
	open := asked != nil && asked.ClosedAt.IsZero()
	waits := s.reviews[reviewKey{host, store.ReviewHeld}] != nil

	switch s.results[host].Outcome {
	case DoesntFit, Held, Lapsed:
		delete(s.results, host)
	}
	s.mu.Unlock()

	// Their own word is the answer to the question they, or another, asked.
	if open && !waits {
		s.forget(ctx, host)
	}

	return s.submit(ctx, job{host: host, who: who, name: name, uses: list})
}
