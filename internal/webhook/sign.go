// Package webhook signs and delivers events to the endpoints clients register.
package webhook

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
)

// SignatureHeader carries "t=<unix seconds>,v1=<hex HMAC-SHA256>". The signed message is
// "<t>.<body>", so the timestamp cannot be changed without breaking the signature.
const SignatureHeader = "Ledgr-Signature"

// EventIDHeader carries the event id; receivers deduplicate on it (delivery is at least once).
const EventIDHeader = "Ledgr-Event-Id"

// DefaultTolerance is how far a signature's timestamp may be from the receiver's clock. A
// captured request replayed later than this is refused.
const DefaultTolerance = 5 * time.Minute

var (
	ErrBadHeader    = errors.New("malformed signature header")
	ErrBadSignature = errors.New("signature does not match")
	ErrOutsideTime  = errors.New("signature timestamp outside the tolerance")
)

// NewSecret returns a random endpoint secret.
func NewSecret() string {
	var b [32]byte
	rand.Read(b[:])
	return "whsec_" + base64.RawURLEncoding.EncodeToString(b[:])
}

func mac(secret string, ts int64, body []byte) []byte {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(strconv.FormatInt(ts, 10)))
	m.Write([]byte("."))
	m.Write(body)
	return m.Sum(nil)
}

// Sign returns the signature header value for body sent at time t.
func Sign(secret string, t time.Time, body []byte) string {
	ts := t.Unix()
	return "t=" + strconv.FormatInt(ts, 10) + ",v1=" + hex.EncodeToString(mac(secret, ts, body))
}

// Verify checks a signature header against body. Several v1 values are allowed (one per
// secret while a secret is being rotated); any one matching is enough. The comparison is
// constant-time, so response timing does not reveal how many bytes matched.
func Verify(secret, header string, body []byte, now time.Time, tolerance time.Duration) error {
	var ts int64 = -1
	var sigs [][]byte
	for part := range strings.SplitSeq(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			return ErrBadHeader
		}
		switch k {
		case "t":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 {
				return ErrBadHeader
			}
			ts = n
		case "v1":
			sig, err := hex.DecodeString(v)
			if err != nil || len(sig) != sha256.Size {
				return ErrBadHeader
			}
			sigs = append(sigs, sig)
		}
	}
	if ts < 0 || len(sigs) == 0 {
		return ErrBadHeader
	}
	if d := now.Sub(time.Unix(ts, 0)); d > tolerance || d < -tolerance {
		return ErrOutsideTime
	}
	want := mac(secret, ts, body)
	for _, sig := range sigs {
		if hmac.Equal(sig, want) {
			return nil
		}
	}
	return ErrBadSignature
}
