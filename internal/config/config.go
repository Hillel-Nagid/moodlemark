// Package config loads runtime configuration from environment variables,
// with latency-oriented defaults tuned for short-TTL attendance links.
package config

import (
	"os"
	"time"
)

type Config struct {
	Addr             string        // listen address of the API server
	DBPath           string        // sqlite database file
	KeyFile          string        // master key file for credential encryption
	SessionFreshness time.Duration // how long a verified Moodle session is trusted
	MarkDeadline     time.Duration // hard cap for one mark request
	LoginTimeout     time.Duration // time budget for a Moodle login
	OpenTimeout      time.Duration // time budget for opening the attendance link
	SubmitTimeout    time.Duration // time budget for a manual form submit
	PingInterval     time.Duration // TCP keepalive ping cadence per Moodle host
	TokenTTL         time.Duration // lifetime of an API auth token
}

func FromEnv() Config {
	return Config{
		Addr:             envOr("ADDR", ":9623"),
		DBPath:           envOr("DB_PATH", "moodlemark.db"),
		KeyFile:          envOr("KEY_FILE", "moodlemark.key"),
		SessionFreshness: envDur("SESSION_FRESHNESS", 4*time.Minute),
		MarkDeadline:     envDur("MARK_DEADLINE", 60*time.Second),
		LoginTimeout:     envDur("LOGIN_TIMEOUT", 12*time.Second),
		OpenTimeout:      envDur("OPEN_TIMEOUT", 12*time.Second),
		SubmitTimeout:    envDur("SUBMIT_TIMEOUT", 12*time.Second),
		PingInterval:     envDur("PING_INTERVAL", 3*time.Second),
		TokenTTL:         envDur("TOKEN_TTL", 30*24*time.Hour),
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envDur(key string, def time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return def
	}
	return d
}
