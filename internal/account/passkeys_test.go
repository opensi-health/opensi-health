package account

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// device is an authenticator with one passkey, as a phone is one: it signs
// what it is asked to, for one site.
type device struct {
	t      *testing.T
	key    *ecdsa.PrivateKey
	id     []byte
	handle []byte
	count  uint32
	// What a wrong device or a wrong page would say.
	site, origin string
	flags        byte
}

const (
	flagPresent, flagVerified, flagNewKey = 0x01, 0x04, 0x40
	flagsSynced                           = 0x18
)

func newDevice(t *testing.T) *device {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	id := make([]byte, 32)
	_, _ = rand.Read(id)

	return &device{t: t, key: key, id: id, site: "health.example", origin: "https://health.example", flags: flagPresent | flagVerified | flagsSynced}
}

var b64 = base64.RawURLEncoding

func (d *device) said(kind, challenge string) []byte {
	b, _ := json.Marshal(map[string]any{"type": kind, "challenge": challenge, "origin": d.origin, "crossOrigin": false})

	return b
}

func (d *device) data(more byte) []byte {
	site := sha256.Sum256([]byte(d.site))
	out := append(site[:], d.flags|more)

	return binary.BigEndian.AppendUint32(out, d.count)
}

// options are what the page hands to a device.
type options struct {
	PublicKey struct {
		Challenge string `json:"challenge"`
		RPID      string `json:"rpId"`
		RP        struct {
			ID string `json:"id"`
		} `json:"rp"`
		User struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"user"`
		UserVerification string `json:"userVerification"`
		Selection        struct {
			ResidentKey      string `json:"residentKey"`
			UserVerification string `json:"userVerification"`
		} `json:"authenticatorSelection"`
		Exclude []struct {
			ID string `json:"id"`
		} `json:"excludeCredentials"`
	} `json:"publicKey"`
	State string `json:"state"`
}

// make answers a page that adds a passkey.
func (d *device) make(o options) string {
	d.t.Helper()

	d.handle, _ = b64.DecodeString(o.PublicKey.User.ID)

	pub, err := d.key.PublicKey.Bytes()
	if err != nil {
		d.t.Fatal(err)
	}

	data := append(d.data(flagNewKey), make([]byte, 16)...)
	data = binary.BigEndian.AppendUint16(data, uint16(len(d.id)))
	data = append(data, d.id...)
	// The public key in COSE: an EC key for ES256 on P-256, x and y.
	data = append(data, 0xa5, 0x01, 0x02, 0x03, 0x26, 0x20, 0x01, 0x21, 0x58, 0x20)
	data = append(data, pub[1:33]...)
	data = append(append(data, 0x22, 0x58, 0x20), pub[33:]...)

	object := append([]byte{0xa3}, "\x63fmt\x64none\x67attStmt\xa0\x68authData\x58"...)
	object = append(append(object, byte(len(data))), data...)

	return d.answer(map[string]any{
		"clientDataJSON": b64.EncodeToString(d.said("webauthn.create", o.PublicKey.Challenge)), "attestationObject": b64.EncodeToString(object), "transports": []string{"internal"},
	})
}

// sign answers a page that signs in.
func (d *device) sign(o options) string {
	d.t.Helper()

	said, data := d.said("webauthn.get", o.PublicKey.Challenge), d.data(0)
	hash := sha256.Sum256(said)
	sum := sha256.Sum256(append(bytes.Clone(data), hash[:]...))

	sig, err := ecdsa.SignASN1(rand.Reader, d.key, sum[:])
	if err != nil {
		d.t.Fatal(err)
	}

	return d.answer(map[string]any{
		"clientDataJSON": b64.EncodeToString(said), "authenticatorData": b64.EncodeToString(data), "signature": b64.EncodeToString(sig), "userHandle": b64.EncodeToString(d.handle),
	})
}

func (d *device) answer(response map[string]any) string {
	id := b64.EncodeToString(d.id)
	b, _ := json.Marshal(map[string]any{"id": id, "rawId": id, "type": "public-key", "response": response, "clientExtensionResults": map[string]any{}})

	return string(b)
}

func (b *browser) asked(new bool) options {
	b.t.Helper()

	h := b.r.h.PasskeyAsk
	if new {
		h = b.r.h.PasskeyAskNew
	}

	page, _, err := b.do(h, nil, nil)
	if err != nil {
		b.t.Fatalf("the options: %v", err)
	}

	var o options
	if err := json.Unmarshal([]byte(page), &o); err != nil || o.State == "" || o.PublicKey.Challenge == "" {
		b.t.Fatalf("the options are %q: %v", page, err)
	}

	return o
}

func (b *browser) add(d *device) error {
	b.t.Helper()

	o := b.asked(true)
	_, to, err := b.do(b.r.h.PasskeyAdd, url.Values{"csrf": {b.session().CSRF}, "state": {o.State}, "answer": {d.make(o)}}, nil)

	if err == nil && to != passkeysPath+"?msg=added" {
		b.t.Fatalf("a new passkey leads to %q", to)
	}

	return err
}

func (b *browser) touch(d *device, next string) (string, error) {
	b.t.Helper()

	o := b.asked(false)
	_, to, err := b.do(b.r.h.PasskeySignin, url.Values{"state": {o.State}, "answer": {d.sign(o)}, "next": {next}}, nil)

	return to, err
}

func passkeyRig(t *testing.T) *handlerRig {
	t.Helper()

	r := pwRig(t)
	if !r.h.Auth.PasskeysOn() {
		t.Fatal("there are no passkeys on https://health.example")
	}

	return r
}

func TestAPasskeySignsIn(t *testing.T) {
	r := passkeyRig(t)
	b, d := r.browser(t), newDevice(t)
	b.signUp("ada@example.com", goodOne)

	mails := r.mail.count()

	o := b.asked(true)
	if p := o.PublicKey; p.RP.ID != "health.example" || p.Selection.ResidentKey != "required" || p.Selection.UserVerification != "required" || p.User.Name != "ada@example.com" {
		t.Errorf("a device is asked for %+v", p)
	}

	if err := b.add(d); err != nil {
		t.Fatalf("adding a passkey: %v", err)
	}

	if m := r.mail.last(); r.mail.count() != mails+1 || !strings.Contains(m.Text, "signs in to your account without a password") || !strings.Contains(m.Text, passkeysPath) {
		t.Errorf("the email that a passkey was added is %q", m.Text)
	}

	page, _, _ := b.do(r.h.PasskeysPage, nil, nil)
	if !strings.Contains(page, passkeyID(d.id)) {
		t.Error("the new passkey is not on its page")
	}

	// The device has one for the account: it is not asked for a second.
	if o := b.asked(true); len(o.PublicKey.Exclude) != 1 || o.PublicKey.Exclude[0].ID != b64.EncodeToString(d.id) || b64.EncodeToString(d.handle) != o.PublicKey.User.ID {
		t.Errorf("the second time a device is asked for %+v", o.PublicKey)
	}

	if o := b.asked(false); o.PublicKey.RPID != "health.example" || o.PublicKey.UserVerification != "required" {
		t.Errorf("at a sign-in a device is asked for %+v", o.PublicKey)
	}

	other := r.browser(t)
	if to, err := other.touch(d, "/app/alerts"); err != nil || to != "/app/alerts" {
		t.Fatalf("the passkey leads to %q, %v", to, err)
	}

	if s := other.session(); s == nil || s.UserID != b.session().UserID || other.jar[SessionCookie] == b.jar[SessionCookie] {
		t.Errorf("the passkey signs in %+v", s)
	}

	if !r.h.Auth.IsProved(other.session(), other.jar[provedCookie]) {
		t.Error("a passkey does not count as having shown who it is")
	}
}

func TestAPasskeyThatIsNotRight(t *testing.T) {
	r := passkeyRig(t)
	b, d := r.browser(t), newDevice(t)
	b.signUp("ada@example.com", goodOne)

	if err := b.add(d); err != nil {
		t.Fatal(err)
	}

	for name, c := range map[string]struct {
		is   error
		with func(*device)
	}{
		"another page":            {ErrBadPasskey, func(d *device) { d.origin = "https://health.example.evil.example" }},
		"another site":            {ErrBadPasskey, func(d *device) { d.site = "evil.example" }},
		"no face, finger or PIN":  {ErrBadPasskey, func(d *device) { d.flags &^= flagVerified }},
		"nobody there":            {ErrBadPasskey, func(d *device) { d.flags &^= flagPresent }},
		"another key":             {ErrBadPasskey, func(d *device) { d.key = newDevice(t).key }},
		"another person's handle": {ErrBadPasskey, func(d *device) { d.handle = bytes.Repeat([]byte{7}, 32) }},
		"no handle":               {ErrBadPasskey, func(d *device) { d.handle = nil }},
		"an unknown one":          {errNoPasskey, func(d *device) { d.id = newDevice(t).id }},
	} {
		bad := *d
		c.with(&bad)

		v := r.browser(t)
		if _, err := v.touch(&bad, ""); !errors.Is(err, c.is) || v.jar[SessionCookie] != "" {
			t.Errorf("%s: %v", name, err)
		}
	}

	send := func(o options, answer string) error {
		_, _, err := r.browser(t).do(r.h.PasskeySignin, url.Values{"state": {o.State}, "answer": {answer}}, nil)

		return err
	}

	o := b.asked(false)
	answer := d.sign(o)

	if err := send(o, answer); err != nil {
		t.Fatal(err)
	}

	if err := send(o, answer); !errors.Is(err, ErrBadPasskey) {
		t.Errorf("the same answer a second time: %v", err)
	}

	first, second := b.asked(false), b.asked(false)
	if err := send(second, d.sign(first)); !errors.Is(err, ErrBadPasskey) {
		t.Errorf("the answer to another question: %v", err)
	}

	forged := first
	forged.State = "e30" + first.State[strings.Index(first.State, "."):]

	if err := send(forged, d.sign(first)); !errors.Is(err, ErrBadPasskey) {
		t.Errorf("a state that is not ours: %v", err)
	}

	// The question of adding one is not that of signing in, nor another
	// person's.
	if o := b.asked(true); !errors.Is(send(o, d.sign(o)), ErrBadPasskey) {
		t.Error("the options for a new passkey sign in")
	}

	late := b.asked(false)
	r.clk.add(passkeyTTL)

	if err := send(late, d.sign(late)); !errors.Is(err, errPasskeyOld) {
		t.Errorf("15 minutes later: %v", err)
	}

	for _, answer := range []string{"", "{}", "null", strings.Repeat("[", passkeyBytes-1), strings.Repeat("a", passkeyBytes+1)} {
		if err := send(b.asked(false), answer); !errors.Is(err, ErrBadPasskey) {
			t.Errorf("%.10q: %v", answer, err)
		}
	}
}

// A counter that goes back is that of a copy.
func TestACopiedDeviceSignsNobodyIn(t *testing.T) {
	r := passkeyRig(t)
	b, d := r.browser(t), newDevice(t)
	b.signUp("ada@example.com", goodOne)

	d.flags &^= flagsSynced
	d.count = 5

	if err := b.add(d); err != nil {
		t.Fatal(err)
	}

	copied := *d
	d.count = 9

	if _, err := r.browser(t).touch(d, ""); err != nil {
		t.Fatal(err)
	}

	copied.count = 6
	if _, err := r.browser(t).touch(&copied, ""); !errors.Is(err, ErrBadPasskey) {
		t.Errorf("a copy signs in: %v", err)
	}

	d.count = 10
	if _, err := r.browser(t).touch(d, ""); err != nil {
		t.Errorf("the device itself no longer does: %v", err)
	}
}

// A session alone adds no passkey: whoever took it would keep the account.
func TestAddingAPasskeyTakesProof(t *testing.T) {
	r := passkeyRig(t)
	b := r.browser(t)
	b.signUp("ada@example.com", goodOne)

	o := b.asked(true)
	delete(b.jar, provedCookie)

	if _, _, err := r.browser(t).do(r.h.PasskeyAskNew, nil, nil); statusOf(err) != http.StatusForbidden {
		t.Errorf("signed out: %v", err)
	}

	if _, _, err := b.do(r.h.PasskeyAskNew, nil, nil); !errors.Is(err, ErrProveFirst) {
		t.Errorf("the options without proof: %v", err)
	}

	if _, _, err := b.do(r.h.PasskeyAdd, url.Values{"csrf": {b.session().CSRF}, "state": {o.State}, "answer": {newDevice(t).make(o)}}, nil); !errors.Is(err, ErrProveFirst) || len(r.repo.passkeys) != 0 {
		t.Errorf("a passkey without proof: %v", err)
	}

	page, _, _ := b.do(r.h.PasskeysPage, nil, nil)
	if !strings.Contains(page, passkeysPath+"/prove") || strings.Contains(page, `id="passkey-new"`) {
		t.Error("the page does not ask for the password first")
	}

	prove := func(password string) error {
		_, _, err := b.do(r.h.PasskeyProve, url.Values{"csrf": {b.session().CSRF}, "current": {password}}, nil)

		return err
	}

	if err := prove("not-this-one-1"); !errors.Is(err, errWrongNow) || b.jar[provedCookie] != "" {
		t.Errorf("a wrong password proves it: %v", err)
	}

	if err := prove(goodOne); err != nil {
		t.Fatal(err)
	}

	if err := b.add(newDevice(t)); err != nil {
		t.Errorf("after the password: %v", err)
	}

	// By email, and back to the same page.
	delete(b.jar, provedCookie)

	page, _, err := b.do(r.h.PasswordMail, url.Values{"csrf": {b.session().CSRF}, "next": {passkeysPath}}, nil)
	if err != nil || !strings.Contains(page, `name="next" value="`+passkeysPath+`"`) {
		t.Errorf("an email leads elsewhere: %v", err)
	}

	// Somebody else's options, and more than there can be.
	bob := r.browser(t)
	bob.signUp("bob@example.com", goodOne)

	o = bob.asked(true)
	if err := prove(goodOne); err != nil {
		t.Fatal(err)
	}

	if _, _, err := b.do(r.h.PasskeyAdd, url.Values{"csrf": {b.session().CSRF}, "state": {o.State}, "answer": {newDevice(t).make(o)}}, nil); !errors.Is(err, ErrBadPasskey) {
		t.Errorf("a passkey made for bob: %v", err)
	}

	d := newDevice(t)
	if err := b.add(d); err != nil {
		t.Fatal(err)
	}

	if err := bob.add(d); !errors.Is(err, errPasskeyHas) {
		t.Errorf("one passkey for two people: %v", err)
	}

	for len(r.repo.passkeys) < passkeysMost {
		if err := b.add(newDevice(t)); err != nil {
			t.Fatal(err)
		}
	}

	if _, _, err := b.do(r.h.PasskeyAskNew, nil, nil); !errors.Is(err, errPasskeyFull) {
		t.Errorf("an eleventh: %v", err)
	}
}

func TestARemovedPasskeyOpensNothing(t *testing.T) {
	r := passkeyRig(t)
	b, bob, d := r.browser(t), r.browser(t), newDevice(t)
	b.signUp("ada@example.com", goodOne)
	bob.signUp("bob@example.com", goodOne)

	if err := b.add(d); err != nil {
		t.Fatal(err)
	}

	remove := func(b *browser) error {
		_, _, err := b.do(r.h.PasskeyRemove, url.Values{"csrf": {b.session().CSRF}, "id": {passkeyID(d.id)}}, nil)

		return err
	}

	if err := remove(bob); statusOf(err) != http.StatusNotFound || len(r.repo.passkeys) != 1 {
		t.Errorf("bob removes ada's: %v", err)
	}

	if err := remove(b); err != nil {
		t.Fatal(err)
	}

	if _, err := r.browser(t).touch(d, ""); !errors.Is(err, errNoPasskey) {
		t.Errorf("it still signs in: %v", err)
	}
}

func TestPasskeysAreOnlyWhereTheyWork(t *testing.T) {
	for base, want := range map[string]bool{
		"https://opensi.health": true, "https://status.example:8443": true, "http://localhost:8000": true,
		"http://127.0.0.1:8000": false, "https://203.0.113.9": false, "http://health.example": false, "": false,
	} {
		if got := newPasskeyAuth(base, time.Now).site != nil; got != want {
			t.Errorf("%q: %v, want %v", base, got, want)
		}
	}

	r := passkeyRig(t)
	b := r.browser(t)

	page, _, _ := b.do(r.h.SigninPage, nil, nil)
	if !strings.Contains(page, `autocomplete="username webauthn"`) || !strings.Contains(page, `id="passkey-form"`) {
		t.Error("the sign-in page has no passkeys")
	}

	r.h.Auth.SetSecret("")

	page, _, _ = b.do(r.h.SigninPage, nil, nil)
	if strings.Contains(page, "passkey") || strings.Contains(page, "webauthn") {
		t.Error("the sign-in page speaks of passkeys where there are none")
	}

	if _, _, err := b.do(r.h.PasskeyAsk, nil, nil); statusOf(err) != http.StatusNotFound {
		t.Errorf("the options where there are none: %v", err)
	}
}

// A page of another site gets nobody signed in with somebody's passkey.
func TestAPasskeyFormOfAnotherSite(t *testing.T) {
	r := passkeyRig(t)
	b, d := r.browser(t), newDevice(t)
	b.signUp("ada@example.com", goodOne)

	if err := b.add(d); err != nil {
		t.Fatal(err)
	}

	o := b.asked(false)
	ex := exchange("", url.Values{"state": {o.State}, "answer": {d.sign(o)}})
	ex.Header = maps.Clone(ex.Header)
	ex.Header.Set("Origin", "https://evil.example")
	ex.Header.Set("Sec-Fetch-Site", "cross-site")

	if _, err := r.req(r.h.PasskeySignin, ex, ""); statusOf(err) != http.StatusForbidden || len(ex.ResponseCookies()) != 0 {
		t.Errorf("a form of another site: %v", err)
	}

}

// What ends or goes while a device is asked stays ended and gone.
func TestPasskeysAndWhatHappensMeanwhile(t *testing.T) {
	r := passkeyRig(t)
	b, d := r.browser(t), newDevice(t)
	b.signUp("ada@example.com", goodOne)

	// The owner sets a new password while a session somebody took adds one.
	s, o, a := b.session(), b.asked(true), r.h.Auth
	delete(r.repo.sessions, s.id)

	if err := a.AddPasskey(t.Context(), s, o.State, d.make(o), "", "Mac", true); err == nil || len(r.repo.passkeys) != 0 {
		t.Errorf("a session that ended adds a passkey: %v", err)
	}

	back := r.browser(t)
	if err := back.enter("ada@example.com", goodOne); err != nil {
		t.Fatal(err)
	}

	back.jar[provedCookie] = a.Proved(back.jar[SessionCookie])
	if err := back.add(d); err != nil {
		t.Fatal(err)
	}

	// The account is deleted while its passkey, or its password, is checked.
	if token, err := a.signInHere(t.Context(), "gone@example.com"); !errors.Is(err, errGone) || token != "" || len(r.repo.users) != 1 {
		t.Errorf("a deleted account comes back: %v, %d accounts", err, len(r.repo.users))
	}
}

func TestTheWayToAPasskeyWithoutMail(t *testing.T) {
	r := passkeyRig(t)
	r.h.caps = Capabilities{SignIn: true, Google: true}
	r.h.Auth.googleID, r.h.Auth.googleSecret = "id", "secret"
	b := r.browser(t)

	if page, _, _ := b.do(r.h.SigninPage, nil, nil); strings.Count(page, `id="passkey-spot"`) != 1 || !strings.Contains(page, `id="passkey-form"`) {
		t.Error("without mail the sign-in page has no way to use a passkey")
	}

	r.h.caps.Mail = true
	if page, _, _ := b.do(r.h.SigninPage, nil, nil); strings.Count(page, `id="passkey-spot"`) != 1 {
		t.Error("with mail the sign-in page has not one way to use a passkey")
	}

	if page, _, _ := b.do(r.h.SignupPage, nil, nil); strings.Contains(page, "passkey") {
		t.Error("a new account is offered a passkey it can't have yet")
	}
}
