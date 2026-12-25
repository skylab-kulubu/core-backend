package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/competition"
)

const (
	defaultPublicCompetitionsTTL = time.Minute
	maxPublicCompetitionsTTL     = 10 * time.Minute
	maxLiveTableTTL              = time.Minute
)

// publicCompetitions serves the published results to anyone
// (docs/public-competitions.md) with PUBLIC_COMPETITIONS on; nil, which
// answers 404 and keeps nothing, unset or off.
// PUBLIC_COMPETITIONS_CACHE_TTL is how long an answer is kept in memory,
// PUBLIC_COMPETITIONS_LIVE_TTL how long a live table is.
func publicCompetitions(getenv func(string) string, store competition.PublicStore) (*competition.Public, error) {
	on, err := onOff(getenv, "PUBLIC_COMPETITIONS")
	if err != nil {
		return nil, err
	}
	ttl, err := publicTTL(getenv, "PUBLIC_COMPETITIONS_CACHE_TTL", defaultPublicCompetitionsTTL, maxPublicCompetitionsTTL)
	if err != nil {
		return nil, err
	}
	live, err := publicTTL(getenv, "PUBLIC_COMPETITIONS_LIVE_TTL", competition.DefaultLiveTTL, maxLiveTableTTL)
	if err != nil {
		return nil, err
	}
	if !on {
		return nil, nil
	}
	return competition.NewPublic(store, ttl, competition.WithLiveTTL(live)), nil
}

func publicTTL(getenv func(string) string, name string, unset, longest time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(getenv(name))
	if raw == "" {
		return unset, nil
	}
	ttl, err := time.ParseDuration(raw)
	if err != nil || ttl < time.Second || ttl > longest {
		return 0, fmt.Errorf("%s must be a duration from 1s to %s, not %q", name, longest, raw)
	}
	return ttl, nil
}
