package main

import (
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/competition"
)

func TestPublicCompetitionsSwitch(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		env     map[string]string
		on, bad bool
	}{
		"unset":        {},
		"off":          {env: map[string]string{"PUBLIC_COMPETITIONS": "off"}},
		"on":           {env: map[string]string{"PUBLIC_COMPETITIONS": " on "}, on: true},
		"own ttl":      {env: map[string]string{"PUBLIC_COMPETITIONS": "on", "PUBLIC_COMPETITIONS_CACHE_TTL": "30s"}, on: true},
		"unknown word": {env: map[string]string{"PUBLIC_COMPETITIONS": "true"}, bad: true},
		"no ttl":       {env: map[string]string{"PUBLIC_COMPETITIONS_CACHE_TTL": "0s"}, bad: true},
		"live ttl":     {env: map[string]string{"PUBLIC_COMPETITIONS": "on", "PUBLIC_COMPETITIONS_LIVE_TTL": "5s"}, on: true},
		"no live ttl":  {env: map[string]string{"PUBLIC_COMPETITIONS": "on", "PUBLIC_COMPETITIONS_LIVE_TTL": "0s"}, bad: true},
		"old live ttl": {env: map[string]string{"PUBLIC_COMPETITIONS_LIVE_TTL": "2m"}, bad: true},
		"long ttl":     {env: map[string]string{"PUBLIC_COMPETITIONS_CACHE_TTL": "1h"}, bad: true},
	} {
		public, err := publicCompetitions(func(key string) string { return tc.env[key] }, competition.NewMemoryStore(nil, nil, nil))
		if (err != nil) != tc.bad || (public != nil) != tc.on {
			t.Errorf("%s: %v %v", name, public, err)
		}
	}
}
