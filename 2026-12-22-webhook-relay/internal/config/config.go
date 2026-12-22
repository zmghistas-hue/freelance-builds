// Package config loads relay settings from environment variables.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Route says how events from one source are verified and where they are forwarded.
type Route struct {
	Source         string // path segment, e.g. "shopify"
	Scheme         string // signature scheme: shopify | stripe | generic | none
	InboundSecret  string // secret used to verify the provider's signature
	TargetURL      string // downstream endpoint that receives the event
	OutboundSecret string // secret used to sign the forwarded request
}

// Config holds every tunable of the relay.
type Config struct {
	Addr         string
	DBPath       string
	AdminToken   string
	Workers      int
	MaxAttempts  int
	BaseBackoff  time.Duration
	MaxBackoff   time.Duration
	PollInterval time.Duration
	HTTPTimeout  time.Duration
	Routes       map[string]Route
}

// FromEnv reads the configuration. Routes are declared with
// RELAY_ROUTES=shopify,stripe and, per route, RELAY_<NAME>_SCHEME,
// RELAY_<NAME>_SECRET, RELAY_<NAME>_TARGET and RELAY_<NAME>_OUT_SECRET.
func FromEnv() (Config, error) {
	c := Config{
		Addr:         env("RELAY_ADDR", ":8080"),
		DBPath:       env("RELAY_DB", "relay.db"),
		AdminToken:   os.Getenv("RELAY_ADMIN_TOKEN"),
		Workers:      envInt("RELAY_WORKERS", 4),
		MaxAttempts:  envInt("RELAY_MAX_ATTEMPTS", 8),
		BaseBackoff:  envDur("RELAY_BASE_BACKOFF", 2*time.Second),
		MaxBackoff:   envDur("RELAY_MAX_BACKOFF", 10*time.Minute),
		PollInterval: envDur("RELAY_POLL_INTERVAL", time.Second),
		HTTPTimeout:  envDur("RELAY_HTTP_TIMEOUT", 10*time.Second),
		Routes:       map[string]Route{},
	}
	for _, name := range strings.Split(os.Getenv("RELAY_ROUTES"), ",") {
		name = strings.TrimSpace(strings.ToLower(name))
		if name == "" {
			continue
		}
		key := "RELAY_" + strings.ToUpper(name) + "_"
		r := Route{
			Source:         name,
			Scheme:         env(key+"SCHEME", "generic"),
			InboundSecret:  os.Getenv(key + "SECRET"),
			TargetURL:      os.Getenv(key + "TARGET"),
			OutboundSecret: os.Getenv(key + "OUT_SECRET"),
		}
		if r.TargetURL == "" {
			return c, fmt.Errorf("route %q: %sTARGET is required", name, key)
		}
		if r.Scheme != "none" && r.InboundSecret == "" {
			return c, fmt.Errorf("route %q: %sSECRET is required for scheme %q", name, key, r.Scheme)
		}
		c.Routes[name] = r
	}
	if len(c.Routes) == 0 {
		return c, fmt.Errorf("no routes configured: set RELAY_ROUTES")
	}
	return c, nil
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil && v > 0 {
		return v
	}
	return def
}

func envDur(k string, def time.Duration) time.Duration {
	if v, err := time.ParseDuration(os.Getenv(k)); err == nil && v > 0 {
		return v
	}
	return def
}
