package auth

// WebAuthn verification for passkeys (plan 0013, ADR 0020), on the standard
// library only. Attestation is "none", so the server never verifies an
// attestation statement: the browser hands over the credential public key as
// SPKI DER (AuthenticatorAttestationResponse.getPublicKey()) and the raw
// authenticator data (getAuthenticatorData()), whose fixed layout is parsed here
// with bounds checks. No CBOR decoder is needed.

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
)

// COSE algorithm identifiers accepted for passkeys (plan 0013 D2).
const (
	AlgES256 = -7
	AlgEdDSA = -8
	AlgRS256 = -257
)

// Size caps of the values a browser sends (plan 0013, security notes).
const (
	maxCredentialID   = 1023 // WebAuthn §5.8.3
	maxSPKI           = 2048
	maxClientDataJSON = 4 << 10
	maxAuthData       = 4 << 10
	maxSignature      = 1024
	maxUserHandle     = 64
)

// Passkey challenge rules (plan 0013 D3).
const (
	PasskeyChallengeTTL = 2 * time.Minute
	// maxLiveChallenges bounds the live challenges of each purpose, so anonymous
	// sign-in requests cannot use up the room of a registration or a second factor
	// (L2); maxLoginPerClient bounds one client's live sign-in challenges, so one
	// address cannot use up the sign-in room of everyone else.
	maxLiveChallenges = 32
	maxLoginPerClient = 4
)

// Authenticator data flags.
const (
	flagUP = 0x01 // user present
	flagUV = 0x04 // user verified
	flagBE = 0x08 // backup eligible
	flagBS = 0x10 // backed up
	flagAT = 0x40 // attested credential data included
)

// Errors of the passkey ceremonies. ErrPasskeyInvalid is deliberately vague: the
// caller learns that the passkey was not accepted, never which check failed.
var (
	ErrPasskeyInvalid     = errors.New("auth: the passkey was not accepted")
	ErrPasskeyCounter     = errors.New("auth: the passkey's signature counter went backwards; it may have been copied")
	ErrPasskeyUnavailable = errors.New("auth: passkeys work only on the panel's domain")
	ErrPasskeyChallenge   = errors.New("auth: the passkey request expired or was already used; try again")
	ErrPasskeyDuplicate   = errors.New("auth: that passkey is already registered")
	ErrPasskeyBusy        = errors.New("auth: too many passkey requests are in progress; try again in a moment")
)

// passkeyRefusal is ErrPasskeyInvalid with the check that failed. The text is the same for
// every check, so that no answer can tell them apart; the reason is for the audit log only.
type passkeyRefusal string

func (passkeyRefusal) Error() string        { return ErrPasskeyInvalid.Error() }
func (passkeyRefusal) Is(target error) bool { return target == ErrPasskeyInvalid }

// The checks a passkey can fail at sign-in. Fixed words: never a handle, a key or a credential id.
const (
	refusedMalformed  passkeyRefusal = "malformed"
	refusedClientData passkeyRefusal = "client_data"
	refusedCredential passkeyRefusal = "unknown_or_cannot_sign_in" // no such passkey here, or its account has no password or authenticator
	refusedOtherUser  passkeyRefusal = "other_user"
	refusedRPID       passkeyRefusal = "rp_id"
	refusedPresence   passkeyRefusal = "user_presence"
	refusedVerified   passkeyRefusal = "user_verification"
	refusedSignature  passkeyRefusal = "signature"
	refusedHandle     passkeyRefusal = "user_handle"
	refusedAccount    passkeyRefusal = "cannot_sign_in"
)

// PasskeyRefusalReason says which check refused a passkey, for the audit log. It is never
// sent to the browser. "" when err is not a refusal.
func PasskeyRefusalReason(err error) string {
	var r passkeyRefusal
	var le *LoginError
	switch {
	case errors.As(err, &r):
		return string(r)
	case errors.As(err, &le) && le.passkey != "":
		return le.passkey
	case errors.Is(err, ErrPasskeyInvalid):
		return string(refusedMalformed)
	case errors.Is(err, ErrPasskeyChallenge):
		return "challenge"
	case errors.Is(err, ErrPasskeyCounter):
		return "counter"
	}
	return ""
}

// PasskeyPurpose binds a challenge to one ceremony.
type PasskeyPurpose string

// The three ceremonies.
const (
	PurposeRegister     PasskeyPurpose = "register"
	PurposeLogin        PasskeyPurpose = "login"
	PurposeSecondFactor PasskeyPurpose = "second_factor"
)

type challengeEntry struct {
	purpose PasskeyPurpose
	userID  int64 // 0 for a passkey-only sign-in (the user is not known yet)
	rpID    string
	client  string // the client address of a sign-in challenge ("" for the others)
	handle  []byte // the user handle sent with a registration challenge (nil for the others)
	expires time.Time
}

// challenges is the in-memory, single-use challenge store. No timer: expired
// entries are pruned when a new one is issued.
type challenges struct {
	mu sync.Mutex
	m  map[string]challengeEntry
}

func (c *challenges) issue(now time.Time, p PasskeyPurpose, userID int64, rpID, client string, handle []byte) (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	key := base64.RawURLEncoding.EncodeToString(b[:])
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]challengeEntry{}
	}
	for k, e := range c.m {
		if !now.Before(e.expires) {
			delete(c.m, k)
		}
	}
	same, fromClient := 0, 0
	for _, e := range c.m {
		if e.purpose == p {
			same++
			if client != "" && e.client == client {
				fromClient++
			}
		}
	}
	if same >= maxLiveChallenges || (p == PurposeLogin && fromClient >= maxLoginPerClient) {
		return "", ErrPasskeyBusy
	}
	c.m[key] = challengeEntry{purpose: p, userID: userID, rpID: rpID, client: client, handle: handle, expires: now.Add(PasskeyChallengeTTL)}
	return key, nil
}

// take removes the challenge (single use, whatever the outcome) and reports
// whether it was live and bound to exactly this purpose, user and RP ID. For a
// registration it gives back the user handle that was sent with it.
func (c *challenges) take(now time.Time, key string, p PasskeyPurpose, userID int64, rpID string) (handle []byte, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok {
		return nil, false
	}
	delete(c.m, key)
	if !now.Before(e.expires) || e.purpose != p || e.userID != userID || e.rpID != rpID {
		return nil, false
	}
	return e.handle, true
}

// PasskeyOrigin works out the RP ID and the expected origin for a request, or
// reports that passkeys are not offered there. host is the request's Host header
// (already allowlisted); panelDomain is the committed panel domain ("" when there
// is none). Only the panel domain itself qualifies: never an IP literal,
// localhost or a --panel-host name.
func PasskeyOrigin(host, panelDomain string) (rpID, origin string, ok bool) {
	if panelDomain == "" || host == "" || strings.ContainsAny(host, "[]/@ \t") {
		return "", "", false
	}
	name, port, hasPort := strings.Cut(host, ":")
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	if name != panelDomain {
		return "", "", false
	}
	if hasPort && port != "443" {
		for _, ch := range port {
			if ch < '0' || ch > '9' {
				return "", "", false
			}
		}
		if port == "" || len(port) > 5 {
			return "", "", false
		}
		return panelDomain, "https://" + panelDomain + ":" + port, true
	}
	return panelDomain, "https://" + panelDomain, true
}

// b64 decodes base64url (padding optional) with a size cap.
func b64(s string, max int) ([]byte, error) {
	if len(s) > base64.RawURLEncoding.EncodedLen(max)+2 {
		return nil, ErrPasskeyInvalid
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
	if err != nil || len(b) > max {
		return nil, ErrPasskeyInvalid
	}
	return b, nil
}

type clientData struct {
	Type        string `json:"type"`
	Challenge   string `json:"challenge"`
	Origin      string `json:"origin"`
	CrossOrigin bool   `json:"crossOrigin"`
	TopOrigin   string `json:"topOrigin"`
}

// checkClientData parses clientDataJSON and checks type, origin and that it is
// not cross-origin. It returns the challenge for the caller to take.
func checkClientData(raw []byte, wantType, origin string) (string, error) {
	var cd clientData
	if err := json.Unmarshal(raw, &cd); err != nil {
		return "", ErrPasskeyInvalid
	}
	if cd.Type != wantType || cd.CrossOrigin || cd.TopOrigin != "" || subtle.ConstantTimeCompare([]byte(cd.Origin), []byte(origin)) != 1 || cd.Challenge == "" {
		return "", refusedClientData
	}
	return strings.TrimRight(cd.Challenge, "="), nil
}

type authData struct {
	rpIDHash []byte
	flags    byte
	counter  uint32
	aaguid   []byte
	credID   []byte
}

// parseAuthData reads the fixed part of the authenticator data and, when the AT
// flag is set, the AAGUID and credential id of the attested credential data. The
// COSE key and any extensions after it are not read (the key comes as SPKI).
func parseAuthData(b []byte) (authData, error) {
	var a authData
	if len(b) < 37 {
		return a, ErrPasskeyInvalid
	}
	a.rpIDHash, a.flags, a.counter = b[:32], b[32], binary.BigEndian.Uint32(b[33:37])
	if a.flags&flagAT == 0 {
		return a, nil
	}
	rest := b[37:]
	if len(rest) < 18 {
		return a, ErrPasskeyInvalid
	}
	a.aaguid = rest[:16]
	n := int(binary.BigEndian.Uint16(rest[16:18]))
	rest = rest[18:]
	if n == 0 || n > maxCredentialID || len(rest) < n {
		return a, ErrPasskeyInvalid
	}
	a.credID = rest[:n]
	if len(rest) == n { // a credential public key must follow
		return a, ErrPasskeyInvalid
	}
	return a, nil
}

func rpHash(rpID string) []byte {
	h := sha256.Sum256([]byte(rpID))
	return h[:]
}

// parsePasskeyKey parses SPKI DER and checks it fits the declared algorithm.
func parsePasskeyKey(spki []byte, alg int) (crypto.PublicKey, error) {
	if len(spki) == 0 || len(spki) > maxSPKI {
		return nil, ErrPasskeyInvalid
	}
	k, err := x509.ParsePKIXPublicKey(spki)
	if err != nil {
		return nil, ErrPasskeyInvalid
	}
	switch alg {
	case AlgES256:
		if p, ok := k.(*ecdsa.PublicKey); ok && p.Curve == elliptic.P256() {
			return p, nil
		}
	case AlgEdDSA:
		if p, ok := k.(ed25519.PublicKey); ok {
			return p, nil
		}
	case AlgRS256:
		if p, ok := k.(*rsa.PublicKey); ok && p.N.BitLen() >= 2048 {
			return p, nil
		}
	}
	return nil, ErrPasskeyInvalid
}

// verifyPasskeySig checks an assertion signature over authData || SHA-256(clientDataJSON).
func verifyPasskeySig(spki []byte, alg int, authDataRaw, clientDataRaw, sig []byte) error {
	k, err := parsePasskeyKey(spki, alg)
	if err != nil {
		return err
	}
	cdh := sha256.Sum256(clientDataRaw)
	msg := make([]byte, 0, len(authDataRaw)+len(cdh))
	msg = append(append(msg, authDataRaw...), cdh[:]...)
	digest := sha256.Sum256(msg)
	ok := false
	switch p := k.(type) {
	case *ecdsa.PublicKey:
		ok = ecdsa.VerifyASN1(p, digest[:], sig)
	case ed25519.PublicKey:
		ok = ed25519.Verify(p, msg, sig)
	case *rsa.PublicKey:
		ok = rsa.VerifyPKCS1v15(p, crypto.SHA256, digest[:], sig) == nil
	}
	if !ok {
		return refusedSignature
	}
	return nil
}

// PasskeyRegistration is what the browser returns from navigator.credentials.create,
// base64url-encoded.
type PasskeyRegistration struct {
	CredentialID      string   `json:"credential_id"`
	ClientDataJSON    string   `json:"client_data_json"`
	AuthenticatorData string   `json:"authenticator_data"`
	PublicKey         string   `json:"public_key"`
	Algorithm         int      `json:"algorithm"`
	Transports        []string `json:"transports,omitempty"`
	// AttestationObject, when set, is the source of the authenticator data, the key
	// and its algorithm (authenticator_data, public_key and algorithm are then
	// ignored). Passkey providers that run as browser extensions often give nothing
	// else.
	AttestationObject string `json:"attestation_object,omitempty"`
}

// PasskeyAssertion is what the browser returns from navigator.credentials.get,
// base64url-encoded.
type PasskeyAssertion struct {
	CredentialID      string `json:"credential_id"`
	ClientDataJSON    string `json:"client_data_json"`
	AuthenticatorData string `json:"authenticator_data"`
	Signature         string `json:"signature"`
	UserHandle        string `json:"user_handle,omitempty"`
}

// verifiedRegistration is a registration that passed every check.
type verifiedRegistration struct {
	credID, spki, aaguid []byte
	alg                  int
	counter              uint32
	backupEligible       bool
	transports           string
}

var knownTransports = map[string]bool{"usb": true, "nfc": true, "ble": true, "internal": true, "hybrid": true, "smart-card": true}

// verifyRegistration checks a registration response (the challenge is taken by
// the caller with the value this returns, so a bad response still uses it up).
func verifyRegistration(in PasskeyRegistration, rpID, origin string, take func(challenge string) bool) (verifiedRegistration, error) {
	var v verifiedRegistration
	credID, err := b64(in.CredentialID, maxCredentialID)
	if err != nil || len(credID) == 0 {
		return v, ErrPasskeyInvalid
	}
	cdRaw, err := b64(in.ClientDataJSON, maxClientDataJSON)
	if err != nil {
		return v, err
	}
	var adRaw, spki []byte
	alg := in.Algorithm
	if in.AttestationObject != "" {
		ao, err := b64(in.AttestationObject, maxAttestationObject)
		if err != nil {
			return v, err
		}
		att, err := parseAttestationObject(ao)
		if err != nil {
			return v, err
		}
		adRaw, spki, alg = att.authData, att.spki, att.alg
	} else {
		if adRaw, err = b64(in.AuthenticatorData, maxAuthData); err != nil {
			return v, err
		}
		if spki, err = b64(in.PublicKey, maxSPKI); err != nil {
			return v, err
		}
	}
	chal, err := checkClientData(cdRaw, "webauthn.create", origin)
	if err != nil {
		return v, err
	}
	if !take(chal) {
		return v, ErrPasskeyChallenge
	}
	ad, err := parseAuthData(adRaw)
	if err != nil {
		return v, err
	}
	if subtle.ConstantTimeCompare(ad.rpIDHash, rpHash(rpID)) != 1 || ad.flags&flagUP == 0 || ad.flags&flagUV == 0 || ad.flags&flagAT == 0 {
		return v, ErrPasskeyInvalid
	}
	if !bytes.Equal(ad.credID, credID) {
		return v, ErrPasskeyInvalid
	}
	if _, err := parsePasskeyKey(spki, alg); err != nil {
		return v, err
	}
	var ts []string
	for _, t := range in.Transports {
		if knownTransports[t] && len(ts) < 6 {
			ts = append(ts, t)
		}
	}
	return verifiedRegistration{credID: credID, spki: spki, aaguid: append([]byte(nil), ad.aaguid...), alg: alg, counter: ad.counter,
		backupEligible: ad.flags&flagBE != 0, transports: strings.Join(ts, ",")}, nil
}

// decodedAssertion is an assertion with its fields decoded, before the key is known.
type decodedAssertion struct {
	credID, cdRaw, adRaw, sig, userHandle []byte
	challenge                             string
	ad                                    authData
}

// decodeAssertion decodes the fields and checks the client data (type, origin).
func decodeAssertion(in PasskeyAssertion, origin string) (decodedAssertion, error) {
	var d decodedAssertion
	var err error
	if d.credID, err = b64(in.CredentialID, maxCredentialID); err != nil || len(d.credID) == 0 {
		return d, ErrPasskeyInvalid
	}
	if d.cdRaw, err = b64(in.ClientDataJSON, maxClientDataJSON); err != nil {
		return d, err
	}
	if d.adRaw, err = b64(in.AuthenticatorData, maxAuthData); err != nil {
		return d, err
	}
	if d.sig, err = b64(in.Signature, maxSignature); err != nil || len(d.sig) == 0 {
		return d, ErrPasskeyInvalid
	}
	if in.UserHandle != "" {
		if d.userHandle, err = b64(in.UserHandle, maxUserHandle); err != nil {
			return d, err
		}
	}
	if d.challenge, err = checkClientData(d.cdRaw, "webauthn.get", origin); err != nil {
		return d, err
	}
	if d.ad, err = parseAuthData(d.adRaw); err != nil {
		return d, err
	}
	return d, nil
}

// checkAssertion checks the authenticator data and the signature against a stored
// passkey. needUV is true for a passkey-only sign-in. The user handle is not signed:
// the caller checks it after everything else (checkPasskey).
func checkAssertion(d decodedAssertion, rpID string, needUV bool, spki []byte, alg int) error {
	switch {
	case subtle.ConstantTimeCompare(d.ad.rpIDHash, rpHash(rpID)) != 1:
		return refusedRPID
	case d.ad.flags&flagUP == 0:
		return refusedPresence
	case needUV && d.ad.flags&flagUV == 0:
		return refusedVerified
	}
	return verifyPasskeySig(spki, alg, d.adRaw, d.cdRaw, d.sig)
}

// counterOK is plan 0013 D6: both zero is fine; otherwise the counter must grow.
func counterOK(stored int64, presented uint32) bool {
	if stored == 0 && presented == 0 {
		return true
	}
	return int64(presented) > stored
}
