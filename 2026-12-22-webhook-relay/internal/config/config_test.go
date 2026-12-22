package config

import (
	"testing"
	"time"
)

func TestFromEnvRoutes(t *testing.T) {
	t.Setenv("RELAY_ROUTES", "shopify, stripe")
	t.Setenv("RELAY_SHOPIFY_SCHEME", "shopify")
	t.Setenv("RELAY_SHOPIFY_SECRET", "a")
	t.Setenv("RELAY_SHOPIFY_TARGET", "http://erp.local/orders")
	t.Setenv("RELAY_STRIPE_SCHEME", "stripe")
	t.Setenv("RELAY_STRIPE_SECRET", "b")
	t.Setenv("RELAY_STRIPE_TARGET", "http://erp.local/payments")
	t.Setenv("RELAY_BASE_BACKOFF", "500ms")
	c, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Routes) != 2 || c.Routes["stripe"].Scheme != "stripe" || c.BaseBackoff != 500*time.Millisecond || c.Workers != 4 {
		t.Fatalf("%+v", c)
	}
}

func TestFromEnvValidation(t *testing.T) {
	t.Setenv("RELAY_ROUTES", "")
	if _, err := FromEnv(); err == nil {
		t.Fatal("expected error with no routes")
	}
	t.Setenv("RELAY_ROUTES", "shop")
	t.Setenv("RELAY_SHOP_TARGET", "http://x")
	if _, err := FromEnv(); err == nil {
		t.Fatal("expected error for missing secret on generic scheme")
	}
	t.Setenv("RELAY_SHOP_SCHEME", "none")
	if _, err := FromEnv(); err != nil {
		t.Fatalf("scheme none needs no secret: %v", err)
	}
}
