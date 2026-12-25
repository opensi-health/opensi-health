package account

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Passkeys (WebAuthn). A device keeps a key for this site and signs with it
// once its owner has shown a face, a finger or a PIN; we keep the public half.
//
//   - Adding one takes the same proof as setting a password: having just
//     signed in by email, with Google or with a passkey, or the password.
//   - What a browser is asked to sign is ours, once, for 15 minutes. It comes
//     back sealed with our secret, so nothing is stored for a visitor who
//     only opens the page.
//   - A passkey opens the account it was added to, and never makes one.

const (
	passkeysMost = 10
	passkeyTTL   = 15 * time.Minute
	passkeyTries = 30
	// passkeyNameMax is the longest name, which the column holds.
	passkeyNameMax = 60

	// passkeyBytes is more than any authenticator answers.
	passkeyBytes = 32 << 10
)

var (
	// ErrBadPasskey is a passkey that signs nobody in.
	ErrBadPasskey  = httpx.BadRequest("That passkey did not work. Try again, or sign in another way.")
	errNoPasskey   = httpx.BadRequest("We don’t know that passkey: it was removed here. Sign in another way.")
	errPasskeyOld  = httpx.BadRequest("That took more than 15 minutes. Please try again.")
	errPasskeyFull = httpx.BadRequest("You have 10 passkeys, and that is the most. Remove one first.")
	errPasskeyHas  = httpx.BadRequest("That passkey is here already.")
)

type passkeyAuth struct {
	// site is nil where there can be no passkeys: they belong to a domain,
	// and a browser gives none to an address of numbers.
	site        *webauthn.WebAuthn
	from, spent *httpx.Limiter
}

func newPasskeyAuth(baseURL string, now func() time.Time) passkeyAuth {
	p := passkeyAuth{from: httpx.NewLimiter(passkeyTries, passkeyTTL), spent: httpx.NewLimiter(1, 2*passkeyTTL)}
	p.from.SetClock(now)
	p.spent.SetClock(now)

	u, err := url.Parse(baseURL)
	if err != nil || u.Hostname() == "" || net.ParseIP(u.Hostname()) != nil || u.Scheme != "https" && u.Hostname() != "localhost" {
		return p
	}

	p.site, _ = webauthn.New(&webauthn.Config{
		RPID: u.Hostname(), RPDisplayName: "OpenSI Health", RPOrigins: []string{u.Scheme + "://" + u.Host},
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey: protocol.ResidentKeyRequirementRequired, RequireResidentKey: protocol.ResidentKeyRequired(),
			UserVerification: protocol.VerificationRequired,
		},
	})

	return p
}

// PasskeysOn reports whether passkeys work on this site.
func (a *Auth) PasskeysOn() bool { return a.pk.site != nil && a.pw.secret != "" }

// PasskeyAsk is what a browser needs to ask for a passkey: the options it
// hands to the device, and what it sends back to us with the answer.
type PasskeyAsk struct {
	PublicKey any    `json:"publicKey"`
	State     string `json:"state"`
}

// seal keeps what was asked, for whom (0 for a sign-in) and until when.
type sealed struct {
	Asked webauthn.SessionData `json:"asked"`
	For   uint64               `json:"for"`
	Until int64                `json:"until"`
}

func (a *Auth) seal(asked *webauthn.SessionData, user uint64) (string, error) {
	b, err := json.Marshal(sealed{Asked: *asked, For: user, Until: a.now().Add(passkeyTTL).Unix()})
	if err != nil {
		return "", err
	}

	body := base64.RawURLEncoding.EncodeToString(b)

	return body + "." + hmacHex(a.pw.secret, "passkey|"+body), nil
}

// unseal returns what was asked, once.
func (a *Auth) unseal(state string, user uint64) (webauthn.SessionData, error) {
	var s sealed

	body, mac, ok := strings.Cut(state, ".")
	if !ok || !a.PasskeysOn() || !httpx.Equal(mac, hmacHex(a.pw.secret, "passkey|"+body)) {
		return s.Asked, ErrBadPasskey
	}

	b, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil || json.Unmarshal(b, &s) != nil || s.For != user {
		return s.Asked, ErrBadPasskey
	}

	if !a.now().Before(time.Unix(s.Until, 0)) {
		return s.Asked, errPasskeyOld
	}

	if !a.pk.spent.Allow(s.Asked.Challenge) {
		return s.Asked, ErrBadPasskey
	}

	return s.Asked, nil
}

func passkeyID(raw []byte) string {
	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:])
}

// passkeyUser is a person as the library wants them.
type passkeyUser struct {
	handle      []byte
	email, name string
	keys        []webauthn.Credential
}

func (u passkeyUser) WebAuthnID() []byte                         { return u.handle }
func (u passkeyUser) WebAuthnName() string                       { return u.email }
func (u passkeyUser) WebAuthnDisplayName() string                { return cmp.Or(u.name, u.email) }
func (u passkeyUser) WebAuthnCredentials() []webauthn.Credential { return u.keys }

// PasskeyAsk starts a sign-in. It names nobody and reads nothing: the device
// knows which accounts it has passkeys for.
func (a *Auth) PasskeyAsk() (PasskeyAsk, error) {
	if !a.PasskeysOn() {
		return PasskeyAsk{}, httpx.NotFound("There are no passkeys here.")
	}

	options, asked, err := a.pk.site.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return PasskeyAsk{}, err
	}

	state, err := a.seal(asked, 0)

	return PasskeyAsk{PublicKey: options.Response, State: state}, err
}

// PasskeySignIn exchanges a device's answer for a session cookie value.
func (a *Auth) PasskeySignIn(ctx context.Context, state, answer, ip string) (string, error) {
	if !a.pk.from.Allow(httpx.Network(ip)) {
		return "", ErrTooMany
	}

	asked, err := a.unseal(state, 0)
	if err != nil {
		return "", err
	}

	if len(answer) > passkeyBytes {
		return "", ErrBadPasskey
	}

	said, err := protocol.ParseCredentialRequestResponseBytes([]byte(answer))
	if err != nil {
		return "", ErrBadPasskey
	}

	var (
		k      store.Passkey
		failed error
	)

	_, key, err := a.pk.site.ValidatePasskeyLogin(func(raw, handle []byte) (webauthn.User, error) {
		var ok bool

		if k, ok, failed = a.repo.PasskeyByID(ctx, passkeyID(raw)); failed != nil {
			return nil, failed
		}

		if !ok {
			failed = errNoPasskey

			return nil, failed
		}

		u := passkeyUser{handle: handle, email: k.Email, keys: make([]webauthn.Credential, 1)}
		if !httpx.Equal(hex.EncodeToString(handle), k.Handle) {
			return nil, ErrBadPasskey
		}

		return u, json.Unmarshal([]byte(k.Record), &u.keys[0])
	}, asked, said)

	// A counter that went back is that of a copy of the device.
	if err != nil || key.Authenticator.CloneWarning {
		return "", cmp.Or(failed, error(ErrBadPasskey))
	}

	record, err := json.Marshal(key)
	if err != nil {
		return "", err
	}

	if ok, err := a.repo.UsePasskey(ctx, k.ID, k.Record, string(record), a.now()); err != nil || !ok {
		return "", cmp.Or(err, error(ErrBadPasskey))
	}

	token, err := a.signInHere(ctx, k.Email)
	if err != nil {
		return "", err
	}

	// Removed while it was being checked: it opens nothing any more.
	if _, still, err := a.repo.PasskeyByID(ctx, k.ID); err != nil || !still {
		return "", cmp.Or(err, a.repo.DeleteSession(ctx, HashToken(token)), error(errNoPasskey))
	}

	return token, nil
}

// PasskeyRow is a passkey as Settings lists it.
type PasskeyRow struct{ ID, Name, Added, Used string }

// Passkeys lists the person's passkeys, with times in their own zone.
func (a *Auth) Passkeys(ctx context.Context, s *Session) ([]PasskeyRow, error) {
	keys, err := a.repo.Passkeys(ctx, s.UserID)
	if err != nil {
		return nil, err
	}

	out := make([]PasskeyRow, len(keys))
	for i, k := range keys {
		out[i] = PasskeyRow{ID: k.ID, Name: k.Name, Added: k.CreatedAt.In(s.location()).Format("2 Jan 2006")}
		if !k.UsedAt.IsZero() {
			out[i].Used = k.UsedAt.In(s.location()).Format("2 Jan 2006")
		}
	}

	return out, nil
}

// PasskeyAskNew starts the adding of a passkey to the account signed in.
func (a *Auth) PasskeyAskNew(ctx context.Context, s *Session, proved bool) (PasskeyAsk, error) {
	if !a.PasskeysOn() {
		return PasskeyAsk{}, httpx.NotFound("There are no passkeys here.")
	}

	if !proved {
		return PasskeyAsk{}, ErrProveFirst
	}

	keys, err := a.repo.Passkeys(ctx, s.UserID)
	if err != nil {
		return PasskeyAsk{}, err
	}

	if len(keys) >= passkeysMost {
		return PasskeyAsk{}, errPasskeyFull
	}

	// All of one person's passkeys share a handle. It is random, and says
	// nothing to whoever finds it in a device.
	handle := httpx.Token(32)
	if len(keys) > 0 {
		handle = keys[0].Handle
	}

	u := passkeyUser{email: s.Email, name: s.Name}
	if u.handle, err = hex.DecodeString(handle); err != nil {
		return PasskeyAsk{}, err
	}

	// A device that has one already is not asked for a second.
	var have []protocol.CredentialDescriptor

	for _, k := range keys {
		var c webauthn.Credential
		if json.Unmarshal([]byte(k.Record), &c) == nil {
			have = append(have, c.Descriptor())
		}
	}

	options, asked, err := a.pk.site.BeginRegistration(u, webauthn.WithExclusions(have))
	if err != nil {
		return PasskeyAsk{}, err
	}

	state, err := a.seal(asked, s.UserID)

	return PasskeyAsk{PublicKey: options.Response, State: state}, err
}

// AddPasskey keeps the passkey a device has just made. name is what its owner
// typed, which can be nothing, and device the kind of device it was made on.
func (a *Auth) AddPasskey(ctx context.Context, s *Session, state, answer, name, device string, proved bool) error {
	if !proved {
		return ErrProveFirst
	}

	asked, err := a.unseal(state, s.UserID)
	if err != nil {
		return err
	}

	if len(answer) > passkeyBytes {
		return ErrBadPasskey
	}

	said, err := protocol.ParseCredentialCreationResponseBytes([]byte(answer))
	if err != nil {
		return ErrBadPasskey
	}

	key, err := a.pk.site.CreateCredential(passkeyUser{handle: asked.UserID, email: s.Email}, asked, said)
	if err != nil {
		return ErrBadPasskey
	}

	// What a device says of itself is not checked, so it is not kept.
	key.Attestation = webauthn.CredentialAttestation{}

	record, err := json.Marshal(key)
	if err != nil {
		return err
	}

	name = a.passkeyName(s, name, device)

	k := store.Passkey{ID: passkeyID(key.ID), UserID: s.UserID, Handle: hex.EncodeToString(asked.UserID), Name: name, Record: string(record), CreatedAt: a.now()}

	ok, err := a.repo.AddPasskey(ctx, k, s.id, passkeysMost)
	if err != nil {
		return err
	}

	if !ok {
		if keys, err := a.repo.Passkeys(ctx, s.UserID); err != nil || len(keys) >= passkeysMost {
			return cmp.Or(err, error(errPasskeyFull))
		}

		return errPasskeyHas
	}

	a.audit.Record(ctx, Entry{TeamID: s.TeamID, Actor: s.UserID, Action: ActPasskeyAdd, TargetType: targetUser, TargetID: idText(s.UserID), Detail: Detail{Name: name}})
	a.tellAccount(ctx, s, passkeyMail(s.Email, name, a.baseURL+passkeysPath, a.now()))

	return nil
}

// passkeyName is what a passkey is called: what its owner typed, or the kind
// of device and the day it was added.
func (a *Auth) passkeyName(s *Session, typed, device string) string {
	name := []rune(strings.Join(strings.Fields(strings.ToValidUTF8(typed, "")), " "))
	if len(name) == 0 {
		return device + ", " + a.now().In(s.location()).Format("2 Jan 2006")
	}

	return strings.TrimSpace(string(name[:min(len(name), passkeyNameMax)]))
}

// RemovePasskey removes one of the person's own, after the same proof as
// adding one, and signs them out everywhere else.
func (a *Auth) RemovePasskey(ctx context.Context, s *Session, id string, proved bool) error {
	if !proved {
		return ErrProveFirst
	}

	keys, err := a.repo.Passkeys(ctx, s.UserID)
	if err != nil {
		return err
	}

	name := ""

	for _, k := range keys {
		if k.ID == id {
			name = k.Name
		}
	}

	ok, err := a.repo.DeletePasskey(ctx, s.UserID, id)
	if err != nil {
		return err
	}

	if !ok {
		return httpx.NotFound("That passkey is not here any more.")
	}

	a.audit.Record(ctx, Entry{TeamID: s.TeamID, Actor: s.UserID, Action: ActPasskeyRemove, TargetType: targetUser, TargetID: idText(s.UserID)})

	// Said even when the other sessions could not be ended.
	err = a.repo.DeleteOtherSessions(ctx, s.UserID, s.id)
	a.tellAccount(ctx, s, passkeyRemovedMail(s.Email, name, a.baseURL+passkeysPath, a.now()))

	return err
}

// passkeyRemovedMail tells somebody that a passkey of theirs was removed.
func passkeyRemovedMail(to, name, passkeys string, at time.Time) Message {
	what := "A passkey (" + name + ") was removed from your OpenSI Health account on " + at.UTC().Format("2 Jan 2006 15:04") + " UTC. It no longer signs in, and your other browsers were signed out."

	return Message{
		To:      to,
		Subject: "A passkey was removed from your OpenSI Health account",
		Text:    what + "\n\nIf this was you, there is nothing to do. If it was not, sign in, check your passkeys here and choose a new password:\n\n" + passkeys + "\n",
		HTML: mailtpl.Part(mailtpl.Email{
			Preheader: "If this was you, there is nothing to do.",
			Heading:   "A passkey was removed",
			Lead:      []string{what},
			Button:    mailtpl.Link{Label: "It was not me", URL: passkeys},
			Note:      "If this was you, there is nothing to do. If it was not, press the button, sign in, check your passkeys and choose a new password.",
			Why:       "You got this email because a passkey was removed from the OpenSI Health account with this address.",
		}),
	}
}

// ProveByPassword is having shown who it is with the password of now.
func (a *Auth) ProveByPassword(ctx context.Context, s *Session, password string) error {
	stored, _, has, err := a.repo.PasswordOf(ctx, s.UserID)
	if err != nil {
		return err
	}

	if !has {
		return ErrProveFirst
	}

	if !a.pw.setting.Allow("person|" + strconv.FormatUint(s.UserID, 10)) {
		return ErrTooMany
	}

	match, _, err := a.pw.hasher.check(ctx, stored, password)
	if err != nil {
		return err
	}

	if !match {
		return errWrongNow
	}

	return nil
}

// passkeyRefused reports whether err is a passkey's own fault, not ours.
func passkeyRefused(err error) bool {
	return errors.Is(err, ErrBadPasskey) || errors.Is(err, errNoPasskey) || errors.Is(err, errPasskeyOld)
}
