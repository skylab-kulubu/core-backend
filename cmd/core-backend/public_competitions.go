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
)

// publicCompetitions serves the published results to anyone
// (docs/public-competitions.md) with PUBLIC_COMPETITIONS on; nil, which
// answers 404 and keeps nothing, unset or off.
// PUBLIC_COMPETITIONS_CACHE_TTL is how long an answer is kept in memory.
func publicCompetitions(getenv func(string) string, store competition.PublicStore) (*competition.Public, error) {
	on, err := onOff(getenv, "PUBLIC_COMPETITIONS")
	if err != nil {
		return nil, err
	}
	ttl := defaultPublicCompetitionsTTL
	if raw := strings.TrimSpace(getenv("PUBLIC_COMPETITIONS_CACHE_TTL")); raw != "" {
		if ttl, err = time.ParseDuration(raw); err != nil || ttl < time.Second || ttl > maxPublicCompetitionsTTL {
			return nil, fmt.Errorf("PUBLIC_COMPETITIONS_CACHE_TTL must be a duration from 1s to %s, not %q", maxPublicCompetitionsTTL, raw)
		}
	}
	if !on {
		return nil, nil
	}
	return competition.NewPublic(store, ttl), nil
}
