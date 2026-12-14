package account

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
)

// ErrNoKey is returned by a nil Cipher: ENCRYPTION_KEY is not set, so
// anything that would store a customer credential is switched off.
var ErrNoKey = errors.New("ENCRYPTION_KEY is not set; storing credentials is disabled")

// ErrBadKey means ENCRYPTION_KEY is set but is neither a 32-byte key (hex or
// base64) nor a passphrase strong enough to derive one from.
var ErrBadKey = errors.New("ENCRYPTION_KEY must be 64 hex characters, 32 bytes in base64, " +
	"or a passphrase of at least 32 characters with at least 10 different characters")

// MinPassphraseLen is the shortest passphrase ENCRYPTION_KEY accepts. A
// random 32-character password from a password manager carries well over the
// 128 bits AES needs, so the key is derived with one HKDF step and no slow
// password hash.
const MinPassphraseLen = 32

// minPassphraseDistinct refuses a long value with almost no variety in it,
// such as 40 copies of one letter, which is long but guessable.
const minPassphraseDistinct = 10

// passphraseInfo binds a derived key to this one use. Changing it changes
// every derived key, which makes stored credentials unreadable: never change it.
const passphraseInfo = "opensi.health ENCRYPTION_KEY v1"

// NoKeyMessage is what the UI shows in place of a form that needs the key.
const NoKeyMessage = "Storing credentials is disabled on this server: ENCRYPTION_KEY is not set."

// Cipher seals customer credentials with AES-256-GCM. A nil *Cipher is valid
// and refuses every operation with ErrNoKey; there is no default key.
type Cipher struct {
	aead cipher.AEAD
}

// NewCipher reads ENCRYPTION_KEY: a 32-byte key written as 64 hex characters
// or as base64, used as it is, or else a passphrase of at least 32
// characters, from which the key is derived with HKDF-SHA256. A passphrase is
// what someone can make and paste from a phone, with no terminal.
//
// An empty key gives a nil Cipher and no error: the features that need it are
// disabled. Anything else that fits neither form is an error, so a typo is not
// mistaken for "unset", and a short or repetitive passphrase is refused rather
// than used.
func NewCipher(key string) (*Cipher, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, nil
	}

	raw := decodeKey(key)
	if raw == nil {
		raw = derivePassphrase(key)
	}

	if len(raw) != 32 {
		return nil, ErrBadKey
	}

	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}

	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	return &Cipher{aead: aead}, nil
}

func decodeKey(key string) []byte {
	if b, err := hex.DecodeString(key); err == nil && len(b) == 32 {
		return b
	}

	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(key); err == nil && len(b) == 32 {
			return b
		}
	}

	return nil
}

// derivePassphrase turns a passphrase into a 32-byte key, or nil when the
// value is too weak to be one. A value made only of hex digits is a hex key
// with a character missing or extra, not a passphrase: it stays an error so
// that a mistyped key is not quietly turned into a different key.
func derivePassphrase(pass string) []byte {
	if len(pass) < MinPassphraseLen || isHex(pass) {
		return nil
	}

	distinct := map[rune]bool{}
	for _, r := range pass {
		distinct[r] = true
	}

	if len(distinct) < minPassphraseDistinct {
		return nil
	}

	key, err := hkdf.Key(sha256.New, []byte(pass), nil, passphraseInfo, 32)
	if err != nil {
		return nil
	}

	return key
}

func isHex(s string) bool {
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}

	return true
}

// Enabled reports whether credentials can be stored.
func (c *Cipher) Enabled() bool { return c != nil }

// Seal encrypts. The output is nonce || ciphertext || tag, with a fresh
// random nonce per call.
func (c *Cipher) Seal(plain []byte) ([]byte, error) {
	if c == nil {
		return nil, ErrNoKey
	}

	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}

	return c.aead.Seal(nonce, nonce, plain, nil), nil
}

// Open decrypts what Seal produced. Any change to the bytes is an error.
func (c *Cipher) Open(sealed []byte) ([]byte, error) {
	if c == nil {
		return nil, ErrNoKey
	}

	n := c.aead.NonceSize()
	if len(sealed) < n {
		return nil, errors.New("ciphertext is too short")
	}

	return c.aead.Open(nil, sealed[:n], sealed[n:], nil)
}

// HashToken is the SHA-256 of a token, in hex. Tables store this, never the
// token, so a database read yields nothing that can be replayed.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))

	return hex.EncodeToString(sum[:])
}

func hmacHex(secret, msg string) string {
	m := hmac.New(sha256.New, []byte(secret))
	_, _ = m.Write([]byte(msg))

	return hex.EncodeToString(m.Sum(nil))
}

// Mask turns a secret into a hint that identifies it without revealing it:
// the last four characters, and nothing at all for a short secret.
func Mask(secret string) string {
	if len(secret) < 12 {
		return "••••"
	}

	return "••••" + secret[len(secret)-4:]
}
