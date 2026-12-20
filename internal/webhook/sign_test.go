package webhook

import (
	"errors"
	"strings"
	"testing"
	"time"
)

var t0 = time.Unix(1_800_000_000, 0)

func TestSignVerifyRoundTrip(t *testing.T) {
	secret, body := NewSecret(), []byte(`{"id":"e1","type":"transfer.posted"}`)
	h := Sign(secret, t0, body)
	if err := Verify(secret, h, body, t0.Add(4*time.Minute), DefaultTolerance); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyRefuses(t *testing.T) {
	secret, body := NewSecret(), []byte(`{"amount_minor":100}`)
	h := Sign(secret, t0, body)
	cases := []struct {
		name   string
		secret string
		header string
		body   string
		now    time.Time
		want   error
	}{
		{"tampered body", secret, h, `{"amount_minor":900}`, t0, ErrBadSignature},
		{"wrong secret", NewSecret(), h, string(body), t0, ErrBadSignature},
		{"replayed late", secret, h, string(body), t0.Add(6 * time.Minute), ErrOutsideTime},
		{"from the future", secret, h, string(body), t0.Add(-6 * time.Minute), ErrOutsideTime},
		{"timestamp changed", secret, strings.Replace(h, "t=1800000000", "t=1800000300", 1), string(body), t0.Add(5 * time.Minute), ErrBadSignature},
		{"empty", secret, "", string(body), t0, ErrBadHeader},
		{"no signature", secret, "t=1800000000", string(body), t0, ErrBadHeader},
		{"no time", secret, h[strings.Index(h, "v1"):], string(body), t0, ErrBadHeader},
		{"short signature", secret, "t=1800000000,v1=abcd", string(body), t0, ErrBadHeader},
		{"not hex", secret, "t=1800000000,v1=" + strings.Repeat("zz", 32), string(body), t0, ErrBadHeader},
	}
	for _, c := range cases {
		if err := Verify(c.secret, c.header, []byte(c.body), c.now, DefaultTolerance); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
}

func TestVerifyAcceptsAnyOfSeveralSignatures(t *testing.T) {
	old, cur, body := NewSecret(), NewSecret(), []byte("x")
	sigOld := Sign(old, t0, body)
	sigCur := Sign(cur, t0, body)
	h := sigOld + "," + sigCur[strings.Index(sigCur, "v1"):] // t=..,v1=<old>,v1=<new>
	for _, s := range []string{old, cur} {
		if err := Verify(s, h, body, t0, DefaultTolerance); err != nil {
			t.Error(err)
		}
	}
}

// FuzzVerify checks that no header crashes Verify or passes without the secret.
func FuzzVerify(f *testing.F) {
	f.Add(Sign("s", t0, []byte("b")), []byte("b"))
	f.Add("t=1,v1=", []byte(""))
	f.Add(",,,=", []byte("x"))
	f.Fuzz(func(t *testing.T, header string, body []byte) {
		if Verify("secret-the-fuzzer-does-not-know", header, body, t0, DefaultTolerance) == nil {
			t.Fatalf("accepted %q without the secret", header)
		}
	})
}
