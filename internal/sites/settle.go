package sites

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode"

	"golang.org/x/net/idna"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

// What settles by itself on the review list, and what is left for a person.

// namesMost is how many names of a home page takenFor reads, and titleWords
// how many words of each at most.
const (
	namesMost  = 10
	titleWords = 5 * wordsMax
)

// piecesMost is how many pieces of name text takenFor reads of a page in all.
const piecesMost = 20

// pieces are a name of up to wordsMax words as it is, and a longer one as
// stretches of that many words, each beginning before the last one ends, so
// that all of it is read.
func pieces(name string) []string {
	words := wordsOf(name)
	if len(words) <= wordsMax {
		return []string{name}
	}

	var out []string

	for from := 0; ; from += wordsMax - 4 {
		if from+wordsMax >= len(words) {
			return append(out, strings.Join(words[len(words)-wordsMax:], " "))
		}

		out = append(out, strings.Join(words[from:from+wordsMax], " "))
	}
}

// takenFor reports whether a website waits for a person although its owner has
// shown that it is theirs.
func (s *Service) takenFor(v seen) bool {
	if v.leaves || v.a.Reason != netguard.Answered || len(v.head.Names) == 0 || v.head.Password {
		return true
	}

	if TooLong(v.host) || len(v.head.Names) > namesMost ||
		slices.ContainsFunc(v.head.Names, func(n string) bool { return len(wordsOf(n)) > titleWords || len(n) > titleWords*nameBytes/wordsMax }) {
		return true
	}

	host, err := idna.ToUnicode(v.host)
	if err != nil {
		return true
	}

	s.mu.Lock()
	l := s.looks
	s.mu.Unlock()

	c := s.o.Catalog()
	if hostTakenFor(c, l, host) {
		return true
	}

	var all []string
	for _, name := range v.head.Names {
		all = append(all, pieces(name)...)
	}

	return len(all) > piecesMost || slices.ContainsFunc(all, func(piece string) bool {
		_, ok := NameLikeKnown(c, piece, v.host)

		return ok
	})
}

// nearName is a length in letters that hostTakenFor uses.
const nearName = 6

// hostTakenFor reports whether a host reads as a known name. host is in its own
// script.
func hostTakenFor(c *catalog.Catalog, l looks, host string) bool {
	if strings.ContainsFunc(host, drawnLatin) || l.spells(host) || mixed(withoutSuffix(host)) {
		return true
	}

	words := strings.FieldsFunc(withoutSuffix(host), func(r rune) bool { return r == '.' || r == '-' })

	var kept []string

	for i, w := range words {
		if words[i] = bones(w); !madeOf(words[i], beside) {
			kept = append(kept, words[i])
		}
	}

	if _, ok := likeKnown(c, slices.Clone(words), true, ""); ok {
		return true
	}

	if besideName(c, words) {
		return true
	}

	alone, all := strings.Join(kept, ""), strings.Join(words, "")

	return slices.ContainsFunc(knownNames(c), func(k knownName) bool {
		if alone == k.bones || alone == "" && slices.Contains(words, k.bones) {
			return true
		}

		return len(k.bones) >= nearName && slices.ContainsFunc(append(words, all), func(w string) bool { return oneEdit(w, k.bones) })
	})
}

// mixed is a reading of the letters of a name that hostTakenFor uses.
func mixed(name string) bool {
	latin, other := false, false

	for _, r := range name {
		switch {
		case unicode.IsLetter(r):
			is := unicode.Is(unicode.Latin, r)
			latin, other = latin || is, other || !is
		case unicode.IsDigit(r) && r > unicode.MaxASCII:
			other = true
		}
	}

	return latin && other
}

// Words that hostTakenFor uses.
var (
	askingParts = []string{
		"login", "logon", "signin", "signup", "signon", "console", "dashboard", "account", "refund", "invoice", "payment", "billing",
		"checkout", "wallet", "airdrop", "parcel", "delivery", "verify", "verification", "secure", "security", "support",
		"password", "unlock", "presale", "tokensale", "tracking", "activate", "official", "idcheck",
	}
	askingWords = []string{"sign", "pay", "claim"}
	// nextWords are more words that hostTakenFor uses.
	nextWords = []string{"reset", "token", "tokens", "track", "update", "gift", "gifts"}
)

// isNext looks a word up in nextWords.
func isNext(word string) bool {
	return slices.ContainsFunc(nextWords, func(w string) bool { return word == bones(w) })
}

// nextTo is a reading of the words around one, which besideName uses.
func nextTo(words []string, i int) bool {
	for _, step := range []int{-1, 1} {
		for j := i + step; j >= 0 && j < len(words); j += step {
			if isNext(words[j]) {
				return true
			}

			if !madeOf(words[j], beside) {
				break
			}
		}
	}

	return false
}

// asks looks a word, read by bones, up in them.
func asks(word string) bool {
	return slices.ContainsFunc(askingWords, func(w string) bool { return word == bones(w) }) ||
		slices.ContainsFunc(askingParts, func(w string) bool { return strings.Contains(word, bones(w)) })
}

// besideName is a further reading of the words of a host, read by bones,
// against the names of the catalog.
func besideName(c *catalog.Catalog, words []string) bool {
	with := slices.Concat(beside, askingParts, askingWords, nextWords, []string{"sale"})

	return slices.ContainsFunc(knownNames(c), func(k knownName) bool {
		if !k.common {
			return false
		}

		for i, w := range words {
			if w == k.bones {
				rest := slices.Concat(words[:i], words[i+1:])
				if slices.ContainsFunc(rest, asks) || asks(strings.Join(rest, "")) || nextTo(words, i) {
					return true
				}

				continue
			}

			for _, cut := range []func(string, string) (string, bool){strings.CutPrefix, strings.CutSuffix} {
				if rest, ok := cut(w, k.bones); ok && (asks(rest) || isNext(rest)) && madeOf(rest, with) {
					return true
				}
			}
		}

		return false
	})
}

// manySay is a number of reports that lookAgain uses.
const manySay = 3

// lookAgain looks again at a page that somebody reported. The page goes only
// where the safety filter lists its website now. A report that it is no AI app
// is settled where the website says that it is one, or a person or its owner
// said so. Every other report waits for a person.
func (s *Service) lookAgain(ctx context.Context, host string) {
	s.mu.Lock()
	st, v := s.sites[host], s.reviews[reviewKey{host, store.ReviewReport}]

	if st == nil || v == nil || !v.ClosedAt.IsZero() {
		s.mu.Unlock()

		return
	}

	said, n, fit, reviewed, ask := v.Said, v.N, st.Fit, !st.ReviewedAt.IsZero(), st.CheckHost
	s.mu.Unlock()

	if s.filter(ctx, host) == filterHarmful {
		s.settle(ctx, host, store.ReviewReport, "no")
		s.remove(ctx, st)

		return
	}

	if said != offTopic || !reviewed && n >= manySay {
		return
	}

	if !reviewed && fit == FitTerms {
		v := s.visit(ctx, ask)
		if !v.answered || v.leaves {
			return
		}

		ok, _ := judge(v.head)
		if !ok {
			ok, _, _ = judgeWhole(v.a.Body, v.a.Type)
		}

		if !ok {
			return
		}
	}

	// Somebody may have said something graver since.
	s.mu.Lock()
	same := v.ClosedAt.IsZero() && v.Said == offTopic
	s.mu.Unlock()

	if same {
		s.settle(ctx, host, store.ReviewReport, "yes")
	}
}

// forPerson reports whether an open entry of the review list waits for a
// person of ours. The others settle by themselves.
func (s *Service) forPerson(v *store.SiteReview) bool {
	switch v.Why {
	case store.ReviewReport:
		return true
	case store.ReviewFit:
		return v.Said == waitUnsure
	case store.ReviewHeld:
		return v.Said == waitOwner || v.Said == waitName && !s.CanProve()
	}

	return false
}

// Needs is what waits for a person of ours, in numbers.
type Needs struct {
	Harmful int // pages reported as harmful
	Other   int // pages reported for something else
	Names   int // names whose owner has shown that they are theirs
	Unsure  int // websites whose home page didn't settle whether they fit
	// Newest is when the last of them began to wait for a person.
	Newest time.Time
}

// Total is how many wait.
func (n Needs) Total() int { return n.Harmful + n.Other + n.Names + n.Unsure }

// lookFirst is how long a report is left to our own second look before a
// person is told of it.
const lookFirst = 10 * time.Minute

// Needs counts what waits for a person.
func (s *Service) Needs() Needs {
	now := s.now()

	s.mu.Lock()
	defer s.mu.Unlock()

	var n Needs

	for _, v := range s.reviews {
		if !v.ClosedAt.IsZero() || !s.forPerson(v) || now.Sub(v.CreatedAt) < lookFirst {
			continue
		}

		switch {
		case v.Why == store.ReviewHeld:
			n.Names++
		case v.Why == store.ReviewFit:
			n.Unsure++
		case s.sites[v.Host] == nil:
			continue // its page is gone: nothing is at stake
		case v.Said == harmful:
			n.Harmful++
		default:
			n.Other++
		}

		if at := v.CreatedAt.Add(lookFirst); at.After(n.Newest) {
			n.Newest = at
		}
	}

	return n
}

// Waiting is a name that a browser sent in and that has no page.
type Waiting struct {
	Host  string
	Until time.Time // when it lapses, zero where a person looks
	Owner bool      // its owner can end the wait
	Over  bool      // it got no page
}

// Waits are the names that a browser with these marks sent in and that were
// held, the newest first.
func (s *Service) Waits(marks []string) []Waiting {
	var out []Waiting

	for _, m := range marks {
		host, _, ok := s.readMark(m, markHeld)
		if !ok {
			host, _, ok = s.readMark(m, markAdded)
		}

		if !ok || slices.ContainsFunc(out, func(w Waiting) bool { return w.Host == host }) {
			continue
		}

		switch r, _ := s.known(host, s.now()); r.Outcome {
		case Held:
			out = append(out, Waiting{Host: host, Until: r.Until, Owner: r.Why == waitName})
		case Lapsed, SaidNo:
			out = append(out, Waiting{Host: host, Over: true})
		}
	}

	return out
}
