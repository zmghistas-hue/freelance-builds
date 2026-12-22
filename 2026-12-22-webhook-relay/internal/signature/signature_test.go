package signature

import (
	"net/http"
	"testing"
	"time"
)

func TestVerifySchemes(t *testing.T) {
	body := []byte(`{"id":1}`)
	now := time.Unix(1_800_000_000, 0)
	cases := []struct {
		name, scheme string
		header       http.Header
		wantErr      bool
	}{
		{"shopify ok", "shopify", http.Header{"X-Shopify-Hmac-Sha256": {SignShopify("s", body)}}, false},
		{"shopify wrong secret", "shopify", http.Header{"X-Shopify-Hmac-Sha256": {SignShopify("x", body)}}, true},
		{"shopify missing", "shopify", http.Header{}, true},
		{"generic ok", "generic", http.Header{"X-Signature": {SignGeneric("s", body)}}, false},
		{"generic garbage", "generic", http.Header{"X-Signature": {"sha256=zz"}}, true},
		{"stripe ok", "stripe", http.Header{"Stripe-Signature": {SignStripe("s", body, now)}}, false},
		{"stripe too old", "stripe", http.Header{"Stripe-Signature": {SignStripe("s", body, now.Add(-10*time.Minute))}}, true},
		{"stripe no v1", "stripe", http.Header{"Stripe-Signature": {"t=1800000000"}}, true},
		{"none", "none", http.Header{}, false},
		{"unknown scheme", "md5", http.Header{}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Verify(tc.scheme, "s", tc.header, body, now)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
		})
	}
}

func TestStripeAcceptsAnyMatchingV1(t *testing.T) {
	body := []byte(`{}`)
	now := time.Unix(1_800_000_000, 0)
	good := SignStripe("s", body, now)
	h := http.Header{"Stripe-Signature": {good + ",v1=deadbeef"}}
	if err := Verify("stripe", "s", h, body, now); err != nil {
		t.Fatal(err)
	}
}

func TestTamperedBodyFails(t *testing.T) {
	h := http.Header{"X-Shopify-Hmac-Sha256": {SignShopify("s", []byte(`{"total":"10.00"}`))}}
	if Verify("shopify", "s", h, []byte(`{"total":"0.01"}`), time.Now()) == nil {
		t.Fatal("tampered body verified")
	}
}
