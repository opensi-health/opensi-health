package account

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net"
	"strings"
	"testing"
)

const testKeyHex = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

// The key HKDF-SHA256 gives for the test passphrase, written down once so a
// change to the derivation fails a test.
const pinnedPassphraseKey = "c85371657f3acae60a09a99ce449ae1d48a31f321eac20989b08e64f7c5d65fc"

func testCipher(t *testing.T) *Cipher {
	t.Helper()

	c, err := NewCipher(testKeyHex)
	if err != nil || c == nil {
		t.Fatalf("NewCipher: %v", err)
	}

	return c
}

func TestCipherRoundTrip(t *testing.T) {
	c := testCipher(t)
	plain := []byte("sk-live-very-secret")

	a, err := c.Seal(plain)
	if err != nil {
		t.Fatal(err)
	}

	b, _ := c.Seal(plain)
	if bytes.Equal(a, b) {
		t.Fatal("two seals of one plaintext are identical: the nonce is not random")
	}

	if bytes.Contains(a, plain) {
		t.Fatal("ciphertext contains the plaintext")
	}

	got, err := c.Open(a)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("Open = %q, %v", got, err)
	}
}

func TestCipherDetectsTampering(t *testing.T) {
	c := testCipher(t)
	sealed, _ := c.Seal([]byte("https://hooks.example.com/abc"))

	// Flip one bit in the nonce, the body and the tag in turn.
	for _, i := range []int{0, 14, len(sealed) - 1} {
		bad := append([]byte(nil), sealed...)
		bad[i] ^= 1

		if _, err := c.Open(bad); err == nil {
			t.Errorf("a flipped bit at %d was not detected", i)
		}
	}

	if _, err := c.Open(sealed[:5]); err == nil {
		t.Error("a truncated ciphertext was accepted")
	}

	other, _ := NewCipher(strings.Repeat("ab", 32))
	if _, err := other.Open(sealed); err == nil {
		t.Error("a different key opened the ciphertext")
	}
}

func TestCipherKeyFormats(t *testing.T) {
	raw := bytes.Repeat([]byte{7}, 32)

	for name, key := range map[string]string{
		"hex":         strings.Repeat("07", 32),
		"base64":      base64.StdEncoding.EncodeToString(raw),
		"raw base64":  base64.RawStdEncoding.EncodeToString(raw),
		"url base64":  base64.URLEncoding.EncodeToString(raw),
		"with spaces": "  " + strings.Repeat("07", 32) + "\n",
	} {
		c, err := NewCipher(key)
		if err != nil || !c.Enabled() {
			t.Errorf("%s key refused: %v", name, err)
		}
	}

	for name, key := range map[string]string{
		"short hex": "0011", "16 bytes": strings.Repeat("07", 16), "words": "correct horse battery staple",
	} {
		if c, err := NewCipher(key); !errors.Is(err, ErrBadKey) || c != nil {
			t.Errorf("%s key: got %v, %v; want ErrBadKey", name, c, err)
		}
	}
}

// With no key the cipher is nil, and a nil cipher refuses instead of
// crashing or falling back to a built-in key.
func TestCipherUnsetKeyDisables(t *testing.T) {
	c, err := NewCipher("")
	if err != nil || c != nil {
		t.Fatalf("NewCipher(\"\") = %v, %v; want nil, nil", c, err)
	}

	if c.Enabled() {
		t.Fatal("a nil cipher reports enabled")
	}

	if _, err := c.Seal([]byte("x")); !errors.Is(err, ErrNoKey) {
		t.Fatalf("Seal on nil cipher: %v", err)
	}

	if _, err := c.Open([]byte("x")); !errors.Is(err, ErrNoKey) {
		t.Fatalf("Open on nil cipher: %v", err)
	}
}

func TestMask(t *testing.T) {
	if got := Mask("https://hooks.slack.com/services/T0/B0/abcdWXYZ"); got != "••••WXYZ" {
		t.Errorf("Mask = %q", got)
	}

	if got := Mask("short"); strings.Contains(got, "short") || strings.ContainsAny(got, "hort") {
		t.Errorf("Mask of a short secret leaks it: %q", got)
	}
}

func TestHashToken(t *testing.T) {
	// SHA-256("abc"), from FIPS 180-2.
	if got := HashToken("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Errorf("HashToken = %s", got)
	}
}

// ---- SSRF guard ----

type fakeResolver map[string][]string

func (f fakeResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	ips, ok := f[host]
	if !ok {
		return nil, errors.New("no such host")
	}

	var out []net.IPAddr
	for _, ip := range ips {
		out = append(out, net.IPAddr{IP: net.ParseIP(ip)})
	}

	return out, nil
}

func TestCipherNonceAndFraming(t *testing.T) {
	c := testCipher(t)
	seen := map[string]bool{}

	for range 200 {
		sealed, err := c.Seal([]byte("same plaintext"))
		if err != nil {
			t.Fatal(err)
		}

		// 12 bytes of nonce, the text, 16 bytes of tag.
		if len(sealed) != 12+len("same plaintext")+16 {
			t.Fatalf("sealed length = %d", len(sealed))
		}

		if seen[string(sealed[:12])] {
			t.Fatal("a nonce was used twice")
		}

		seen[string(sealed[:12])] = true
	}

	// An empty secret round-trips; anything shorter than nonce and tag does not open.
	sealed, err := c.Seal(nil)
	if err != nil {
		t.Fatal(err)
	}

	if plain, err := c.Open(sealed); err != nil || len(plain) != 0 {
		t.Fatalf("empty round trip = %q, %v", plain, err)
	}

	for _, n := range []int{0, 1, 11, 12, 27} {
		if _, err := c.Open(sealed[:n]); err == nil {
			t.Errorf("%d bytes of ciphertext opened", n)
		}
	}

	if _, err := c.Open(nil); err == nil {
		t.Error("nil ciphertext opened")
	}

	// Appended bytes are a change too.
	if _, err := c.Open(append(append([]byte(nil), sealed...), 0)); err == nil {
		t.Error("ciphertext with a byte appended opened")
	}
}

// A passphrase from a password manager, pasted on a phone with no terminal,
// is a valid ENCRYPTION_KEY: the key is derived from it, the same way every
// time, so what was stored under it opens after a restart.
func TestCipherAcceptsPassphrase(t *testing.T) {
	pass := "Tq7#vL2!mZp9@xR4wK8$nB3^hF6&dJ1*" // 32 characters

	a, err := NewCipher(pass)
	if err != nil || !a.Enabled() {
		t.Fatalf("a 32-character passphrase was refused: %v", err)
	}

	sealed, err := a.Seal([]byte("sk-ant-secret"))
	if err != nil {
		t.Fatal(err)
	}

	b, _ := NewCipher("  " + pass + "\n")
	if got, err := b.Open(sealed); err != nil || string(got) != "sk-ant-secret" {
		t.Fatalf("the same passphrase, with spaces around it, did not open it: %q, %v", got, err)
	}

	other, _ := NewCipher(pass[:31] + "+")
	if _, err := other.Open(sealed); err == nil {
		t.Fatal("a passphrase that differs in one character opened it")
	}
}

// The derivation is pinned. Changing it would make every credential stored
// under a passphrase unreadable after the next deploy.
func TestPassphraseDerivationIsPinned(t *testing.T) {
	got := hex.EncodeToString(derivePassphrase("Tq7#vL2!mZp9@xR4wK8$nB3^hF6&dJ1*"))

	want := hex.EncodeToString(func() []byte {
		k, err := hkdf.Key(sha256.New, []byte("Tq7#vL2!mZp9@xR4wK8$nB3^hF6&dJ1*"), nil, "opensi.health ENCRYPTION_KEY v1", 32)
		if err != nil {
			t.Fatal(err)
		}

		return k
	}())
	if got != want || got != pinnedPassphraseKey {
		t.Fatalf("derived key = %s, want %s (pinned %s)", got, want, pinnedPassphraseKey)
	}
}

// A 64-hex key is used exactly as before: its bytes are the AES key, nothing
// is derived from it. Credentials sealed before passphrases were accepted
// still open.
func TestCipherHexKeyUnchanged(t *testing.T) {
	raw, _ := hex.DecodeString(testKeyHex)
	block, _ := aes.NewCipher(raw)
	aead, _ := cipher.NewGCM(block)

	nonce := bytes.Repeat([]byte{1}, aead.NonceSize())
	sealed := aead.Seal(append([]byte(nil), nonce...), nonce, []byte("old secret"), nil)

	got, err := testCipher(t).Open(sealed)
	if err != nil || string(got) != "old secret" {
		t.Fatalf("a hex key no longer opens what the raw key sealed: %q, %v", got, err)
	}
}

// Values too weak to derive a key from are refused, so storing keys stays
// off instead of running on a guessable key.
func TestCipherRefusesWeakPassphrase(t *testing.T) {
	for name, key := range map[string]string{
		"31 characters":  "Tq7#vL2!mZp9@xR4wK8$nB3^hF6&dJ1",
		"one letter x40": strings.Repeat("a", 40),
		"two words x8":   strings.Repeat("ab cd ", 8),
		"hex, one short": strings.Repeat("07", 32)[:63],
		"hex, one extra": strings.Repeat("07", 32) + "7",
		"hex, 48 chars":  strings.Repeat("0a", 24),
		"spaces only":    strings.Repeat(" ", 40) + "x",
		"28-char phrase": "correct horse battery staple",
		"9 distinct x4":  strings.Repeat("abcdefghi", 4),
	} {
		if c, err := NewCipher(key); !errors.Is(err, ErrBadKey) || c != nil {
			t.Errorf("%s: got %v, %v; want ErrBadKey", name, c, err)
		}
	}

	// Ten different characters, 32 long, is the least that is accepted.
	if c, err := NewCipher(strings.Repeat("abcdefghij", 4)[:32]); err != nil || !c.Enabled() {
		t.Errorf("a 32-character passphrase with 10 different characters was refused: %v", err)
	}
}
