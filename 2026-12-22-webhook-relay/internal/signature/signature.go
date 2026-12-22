// Package signature verifies inbound webhook signatures and signs outbound ones.
//
// Supported inbound schemes:
//   - shopify: base64(HMAC-SHA256(body)) in X-Shopify-Hmac-Sha256
//   - stripe:  Stripe-Signature: t=<unix>,v1=<hex HMAC-SHA256("t.body")>, with a replay window
//   - generic: X-Signature: sha256=<hex HMAC-SHA256(body)>
//   - none:    no verification (for trusted internal sources only)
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

// ErrInvalid is returned for any signature that does not verify.
var ErrInvalid = errors.New("invalid signature")

// StripeTolerance is how old a Stripe-style timestamp may be.
var StripeTolerance = 5 * time.Minute

// Verify checks the request headers against body using scheme and secret.
func Verify(scheme, secret string, h http.Header, body []byte, now time.Time) error {
	switch scheme {
	case "none":
		return nil
	case "shopify":
		got, err := base64.StdEncoding.DecodeString(h.Get("X-Shopify-Hmac-Sha256"))
		if err != nil || !hmac.Equal(got, mac(secret, body)) {
			return ErrInvalid
		}
		return nil
	case "generic":
		sig := strings.TrimPrefix(h.Get("X-Signature"), "sha256=")
		got, err := hex.DecodeString(sig)
		if err != nil || !hmac.Equal(got, mac(secret, body)) {
			return ErrInvalid
		}
		return nil
	case "stripe":
		return verifyStripe(secret, h.Get("Stripe-Signature"), body, now)
	default:
		return fmt.Errorf("unknown signature scheme %q", scheme)
	}
}

func verifyStripe(secret, header string, body []byte, now time.Time) error {
	var ts string
	var sigs []string
	for _, part := range strings.Split(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch k {
		case "t":
			ts = v
		case "v1":
			sigs = append(sigs, v)
		}
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || len(sigs) == 0 {
		return ErrInvalid
	}
	if d := now.Sub(time.Unix(sec, 0)); d > StripeTolerance || d < -StripeTolerance {
		return fmt.Errorf("%w: timestamp outside tolerance", ErrInvalid)
	}
	want := mac(secret, append([]byte(ts+"."), body...))
	for _, s := range sigs {
		if got, err := hex.DecodeString(s); err == nil && hmac.Equal(got, want) {
			return nil
		}
	}
	return ErrInvalid
}

// Sign returns the value for the X-Relay-Signature header: t=<unix>,v1=<hex>,
// computed over "t.body" so the receiver can reject replays.
func Sign(secret string, body []byte, now time.Time) string {
	ts := strconv.FormatInt(now.Unix(), 10)
	return "t=" + ts + ",v1=" + hex.EncodeToString(mac(secret, append([]byte(ts+"."), body...)))
}

// SignShopify, SignStripe and SignGeneric build valid provider headers. They are
// used by tests and the load generator to produce realistic traffic.
func SignShopify(secret string, body []byte) string {
	return base64.StdEncoding.EncodeToString(mac(secret, body))
}

func SignStripe(secret string, body []byte, now time.Time) string { return Sign(secret, body, now) }

func SignGeneric(secret string, body []byte) string {
	return "sha256=" + hex.EncodeToString(mac(secret, body))
}

func mac(secret string, data []byte) []byte {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(data)
	return m.Sum(nil)
}
