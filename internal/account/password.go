package account

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed" // the list of common words
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"golang.org/x/text/unicode/norm"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// Passwords. What is stored is argon2id with a salt of its own, and never the
// password. No password reaches a log, an error or an address.

const (
	// PasswordMin is the shortest password, in characters. There is no rule
	// on which characters: length and not being a common one is what counts.
	PasswordMin = 10
	// passwordMax is far above what anybody types or a password manager
	// makes, and keeps a request from handing us a megabyte to hash.
	passwordMax = 256
)

// The cost of a hash: 19 MiB, two passes, one lane (OWASP's setting for
// argon2id). It is stored in the hash, so it can be raised: a sign-in with an
// older one stores a new hash.
const (
	argonMemory = 19 * 1024 // KiB
	argonTime   = 2
	argonLanes  = 1
	argonSalt   = 16
	argonKey    = 32
)

// One hash runs at a time, and a few wait for it for a few seconds: this may
// be a small server, and a burst of sign-ins must not take its memory or its
// processor away from the checks.
const (
	hashQueue = 12
	hashWait  = 8 * time.Second
	// Some places in the queue are kept for whoever was signed in here
	// before, and everybody else together gets so many hashes a minute.
	hashStrangers = 8
	hashMinute    = 60
	// One network's part of those, counted by httpx.Site: well below the
	// whole, so that the others keep theirs.
	hashSiteMinute = 10
)

// errNetworkBusy is a network that had its share of the minute's sign-ins.
var errNetworkBusy = httpx.TooMany("Too many sign-ins at once from your network. Try again in a minute.")

// ErrBusy is a sign-in that found too many before it.
var ErrBusy = httpx.Error{Code: http.StatusServiceUnavailable, Message: "Too many people are signing in right now. Please try again in a moment."}

// hasher makes and checks password hashes, one at a time.
type hasher struct {
	turn  chan struct{}
	queue chan struct{}
	// strangers is the part of the queue for browsers we do not know, and
	// minute what they get together in a minute.
	strangers chan struct{}
	minute    *httpx.Limiter
	site      *httpx.Limiter
	wait      time.Duration
	// dummy is what a password is checked against where there is none to
	// check, so that the answer takes as long.
	dummy string
}

func newHasher() *hasher {
	h := &hasher{
		turn: make(chan struct{}, 1), queue: make(chan struct{}, hashQueue), strangers: make(chan struct{}, hashStrangers),
		minute: httpx.NewLimiter(hashMinute, time.Minute), site: httpx.NewLimiter(hashSiteMinute, time.Minute), wait: hashWait,
	}
	h.dummy = encodeHash(make([]byte, argonSalt), make([]byte, argonKey))

	return h
}

// admit lets a browser we do not know in, or not. Its place is given back
// with the func.
func (h *hasher) admit() (func(), error) {
	select {
	case h.strangers <- struct{}{}:
	default:
		return nil, ErrBusy
	}

	if !h.minute.Allow("") {
		<-h.strangers

		return nil, ErrBusy
	}

	return func() { <-h.strangers }, nil
}

// fromSite counts one hash of a browser we do not know against its network's
// share of the minute, before admit.
func (h *hasher) fromSite(ip string) error {
	if !h.site.Allow(httpx.Site(ip)) {
		return errNetworkBusy
	}

	return nil
}

func (h *hasher) take(ctx context.Context) (func(), error) {
	select {
	case h.queue <- struct{}{}:
	default:
		return nil, ErrBusy
	}

	t := time.NewTimer(h.wait)
	defer t.Stop()

	select {
	case h.turn <- struct{}{}:
		return func() { <-h.turn; <-h.queue }, nil
	case <-t.C:
	case <-ctx.Done():
	}

	<-h.queue

	return nil, ErrBusy
}

// normal is a password as it is hashed: the same characters typed on two
// systems can be other bytes.
func normal(password string) string { return norm.NFKC.String(password) }

func (h *hasher) hash(ctx context.Context, password string) (string, error) {
	done, err := h.take(ctx)
	if err != nil {
		return "", err
	}
	defer done()

	salt := make([]byte, argonSalt)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}

	return encodeHash(salt, argon2.IDKey([]byte(normal(password)), salt, argonTime, argonMemory, argonLanes, argonKey)), nil
}

func encodeHash(salt, key []byte) string {
	b := base64.RawStdEncoding

	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonLanes, b.EncodeToString(salt), b.EncodeToString(key))
}

// check reports whether password is the one stored. An empty stored is one
// that nobody has: it is false after the same work. old is true for a match
// whose hash is not of today's cost.
func (h *hasher) check(ctx context.Context, stored, password string) (match, old bool, err error) {
	none := stored == ""
	if none {
		stored = h.dummy
	}

	if utf8.RuneCountInString(password) > passwordMax {
		password, none = "", true
	}

	var (
		version, memory, passes int
		lanes                   uint8
	)

	part := strings.Split(stored, "$")
	if len(part) != 6 || part[1] != "argon2id" {
		return false, false, fmt.Errorf("a stored password hash has another form")
	}

	if _, err = fmt.Sscanf(part[2]+" "+part[3], "v=%d m=%d,t=%d,p=%d", &version, &memory, &passes, &lanes); err != nil || version != argon2.Version || memory < 8 || passes < 1 || lanes < 1 {
		return false, false, fmt.Errorf("a stored password hash has another form")
	}

	salt, err1 := base64.RawStdEncoding.DecodeString(part[4])
	want, err2 := base64.RawStdEncoding.DecodeString(part[5])

	if err1 != nil || err2 != nil || len(want) == 0 {
		return false, false, fmt.Errorf("a stored password hash has another form")
	}

	done, err := h.take(ctx)
	if err != nil {
		return false, false, err
	}
	defer done()

	got := argon2.IDKey([]byte(normal(password)), salt, uint32(passes), uint32(memory), lanes, uint32(len(want)))
	match = subtle.ConstantTimeCompare(got, want) == 1 && !none

	return match, match && (memory != argonMemory || passes != argonTime || lanes != argonLanes || len(want) != argonKey), nil
}

// ---- which passwords are refused ----

// commonWords are the first five bytes of the SHA-256 of about 60,000 common
// passwords, English words, first names and surnames, sorted: the lists of
// zxcvbn 4.4.2 (Dropbox, MIT licence). As hashes they are small, and nobody
// has to read them.
//
//go:embed common_words.bin
var commonWords []byte

const wordBytes = 5

func isCommon(word string) bool {
	sum := sha256.Sum256([]byte(word))
	key := sum[:wordBytes]
	n := len(commonWords) / wordBytes
	at := func(i int) []byte { return commonWords[i*wordBytes : (i+1)*wordBytes] }
	i := sort.Search(n, func(i int) bool { return bytes.Compare(at(i), key) >= 0 })

	return i < n && bytes.Equal(at(i), key)
}

var (
	errShortPassword = httpx.BadRequest(fmt.Sprintf("Use at least %d characters.", PasswordMin))
	errLongPassword  = httpx.BadRequest(fmt.Sprintf("Use at most %d characters.", passwordMax))
	errEasyPassword  = httpx.BadRequest("That one is easy to guess. Press “Make a strong one”, or use a few words that don’t belong together.")
)

// runs are the rows a finger follows.
var runs = []string{"abcdefghijklmnopqrstuvwxyz", "01234567890123456789", "qwertyuiopasdfghjklzxcvbnm", "qwertyuiop", "asdfghjkl", "zxcvbnm", "1q2w3e4r5t6y7u8i9o0p", "qazwsxedcrfvtgbyhnujmikolp"}

// leet undoes the swaps everybody knows.
var leet = strings.NewReplacer("@", "a", "4", "a", "3", "e", "1", "l", "!", "i", "0", "o", "$", "s", "5", "s", "7", "t")

// GoodPassword is nil for a password somebody may use with that address, or
// says what is wrong with it.
func GoodPassword(password, email string) error {
	switch n := utf8.RuneCountInString(password); {
	case !utf8.ValidString(password), n > passwordMax:
		return errLongPassword
	case n < PasswordMin:
		return errShortPassword
	}

	p := strings.ToLower(normal(password))
	if isCommon(p) || guessable(p) {
		return errEasyPassword
	}

	// The address, or the name of this site, with a little beside it. All of
	// them are taken out together, the longest first.
	local, domain, _ := strings.Cut(strings.ToLower(email), "@")
	domain, _, _ = strings.Cut(domain, ".")

	owns := []string{local, domain, "opensi", "health"}
	sort.SliceStable(owns, func(i, j int) bool { return len(owns[i]) > len(owns[j]) })

	// As typed, and with the swaps everybody knows undone.
	for _, form := range []string{p, leet.Replace(p)} {
		rest := form

		for _, own := range owns {
			if len(own) >= 4 {
				rest = strings.ReplaceAll(rest, own, "")
			}
		}

		if rest != form && utf8.RuneCountInString(rest) < PasswordMin-2 {
			return errEasyPassword
		}
	}

	return nil
}

func guessable(p string) bool {
	seen := map[rune]bool{}
	digits := true

	for _, r := range p {
		seen[r] = true
		digits = digits && !unicode.IsLetter(r)
	}

	// One or two keys over and over, or a number: a date or a phone number.
	if len(seen) < 5 || digits && utf8.RuneCountInString(p) < 16 {
		return true
	}

	core := strings.TrimFunc(p, func(r rune) bool { return !unicode.IsLetter(r) })
	beside := utf8.RuneCountInString(p) - utf8.RuneCountInString(core)

	if beside <= 8 {
		for _, s := range []string{core, leet.Replace(core), leet.Replace(p)} {
			if oneWord(s) || doubled(bare(s)) || phrase(bare(s)) {
				return true
			}
		}
	}

	if doubled(bare(p)) {
		return true
	}

	for _, run := range runs {
		for _, line := range []string{run, backwards(run)} {
			if longest(p, line) >= utf8.RuneCountInString(p)-4 {
				return true
			}
		}
	}

	return false
}

// oneWord is a common word, or one written twice.
func oneWord(s string) bool { return len(s) >= 3 && (isCommon(s) || doubled(s)) }

// doubled is a common word written twice.
func doubled(s string) bool {
	return len(s) >= 6 && len(s)%2 == 0 && s[:len(s)/2] == s[len(s)/2:] && isCommon(s[:len(s)/2])
}

// bare is s without what stands between words: spaces, dashes, dots.
func bare(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}

		return -1
	}, s)
}

// Phrases that are tried early and are no single word of the lists: a few of
// our own, and "I love" before a common word.
var (
	phrases     = []string{"correcthorse", "correcthorsebatterystaple", "changethispassword", "thisismypassword", "letmeinplease"}
	loveOpeners = []string{"iloveyou", "ilovemy", "ilove", "iluvmy", "iluv"}
)

func phrase(s string) bool {
	if slices.Contains(phrases, s) {
		return true
	}

	for _, opener := range loveOpeners {
		if word, ok := strings.CutPrefix(s, opener); ok && len(word) >= 3 && isCommon(word) {
			return true
		}
	}

	return false
}

func backwards(s string) string {
	b := []byte(s)
	for i, j := 0, len(b)-1; i < j; i, j = i+1, j-1 {
		b[i], b[j] = b[j], b[i]
	}

	return string(b)
}

// longest is the length of the longest piece of p that is in line.
func longest(p, line string) int {
	best := 0

	for i := range p {
		for n := best + 1; i+n <= len(p) && strings.Contains(line, p[i:i+n]); n++ {
			best = n
		}
	}

	return best
}
