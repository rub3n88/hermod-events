// Package signature checks, and for test events makes, the signatures of webhooks.
// A signature always covers the exact bytes of the body, before anything parses them.
package signature

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Scheme is one way of signing a webhook.
type Scheme interface {
	// Verify returns nil only if the headers prove that the owner of the secret sent body.
	Verify(h http.Header, body []byte, now time.Time) error
	// Sign sets the headers that make Verify accept body. It is used by "hermod test".
	Sign(h http.Header, id string, body []byte, now time.Time)
}

var (
	ErrMissing = errors.New("signature header missing")
	ErrInvalid = errors.New("signature does not match")
	ErrTooOld  = errors.New("signed timestamp is too far from the current time")
)

func sum(key []byte, parts ...[]byte) []byte {
	mac := hmac.New(sha256.New, key)
	for _, p := range parts {
		mac.Write(p)
	}
	return mac.Sum(nil)
}

// HMAC is an HMAC-SHA256 of the body in one header. It covers GitHub, Holded and many
// others. The key is the secret exactly as the service shows it, prefix included.
type HMAC struct {
	Header string
	Prefix string // text before the digest, such as "sha256="
	Base64 bool   // the digest is base64 instead of hexadecimal
	Key    []byte
}

func (s HMAC) Verify(h http.Header, body []byte, _ time.Time) error {
	value := h.Get(s.Header)
	if value == "" {
		return ErrMissing
	}
	digest, ok := strings.CutPrefix(value, s.Prefix)
	if !ok {
		return ErrInvalid
	}
	decode := hex.DecodeString
	if s.Base64 {
		decode = base64.StdEncoding.DecodeString
	}
	got, err := decode(digest)
	if err != nil || !hmac.Equal(got, sum(s.Key, body)) {
		return ErrInvalid
	}
	return nil
}

func (s HMAC) Sign(h http.Header, _ string, body []byte, _ time.Time) {
	encode := hex.EncodeToString
	if s.Base64 {
		encode = base64.StdEncoding.EncodeToString
	}
	h.Set(s.Header, s.Prefix+encode(sum(s.Key, body)))
}

// Headers of the Standard Webhooks specification.
const (
	HeaderID        = "Webhook-Id"
	HeaderTimestamp = "Webhook-Timestamp"
	HeaderSignature = "Webhook-Signature"
)

// Tolerance is how far a signed timestamp may be from the local clock. The
// specification asks for a limit and leaves the value open.
const Tolerance = 5 * time.Minute

// Standard is the symmetric signature ("v1") of https://www.standardwebhooks.com.
type Standard struct{ Key []byte }

// NewStandard reads a secret as services show it: base64, usually after "whsec_".
func NewStandard(secret string) (Standard, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil {
		return Standard{}, errors.New("a Standard Webhooks secret must be base64, usually after \"whsec_\"")
	}
	if len(key) < 24 || len(key) > 64 {
		return Standard{}, fmt.Errorf("a Standard Webhooks secret must hold 24 to 64 bytes, not %d", len(key))
	}
	return Standard{Key: key}, nil
}

func (s Standard) Verify(h http.Header, body []byte, now time.Time) error {
	id, stamp, signatures := h.Get(HeaderID), h.Get(HeaderTimestamp), h.Get(HeaderSignature)
	if id == "" || stamp == "" || signatures == "" {
		return ErrMissing
	}
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil {
		return ErrInvalid
	}
	want := s.sum(id, stamp, body)
	// While a key is being rotated there are several signatures: one good one is enough.
	for _, one := range strings.Fields(signatures) {
		encoded, ok := strings.CutPrefix(one, "v1,")
		if !ok {
			continue
		}
		got, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || !hmac.Equal(got, want) {
			continue
		}
		if off := now.Unix() - seconds; off > int64(Tolerance/time.Second) || off < -int64(Tolerance/time.Second) {
			return ErrTooOld
		}
		return nil
	}
	return ErrInvalid
}

func (s Standard) Sign(h http.Header, id string, body []byte, now time.Time) {
	stamp := strconv.FormatInt(now.Unix(), 10)
	h.Set(HeaderID, id)
	h.Set(HeaderTimestamp, stamp)
	h.Set(HeaderSignature, "v1,"+base64.StdEncoding.EncodeToString(s.sum(id, stamp, body)))
}

func (s Standard) sum(id, stamp string, body []byte) []byte {
	return sum(s.Key, []byte(id+"."+stamp+"."), body)
}
