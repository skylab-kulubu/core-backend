package main

import (
	"encoding/base64"
	"errors"
	"strings"

	"github.com/skylab-kulubu/core-backend/internal/competition"
)

// competitionFlagsOn reads COMPETITION_CTF and the key the flags are stored
// with. On without the key it is off all the same, and says so: no flag is
// ever kept in plain text. A key that is not one refuses the start.
func competitionFlagsOn(getenv func(string) string, logf func(string, ...any)) (*competition.FlagKey, error) {
	on, err := onOff(getenv, "COMPETITION_CTF")
	if err != nil {
		return nil, err
	}
	raw := strings.TrimSpace(getenv("COMPETITION_FLAG_KEY"))
	if !on || raw == "" {
		if on {
			logf("competition ctf: off, COMPETITION_CTF=on needs COMPETITION_FLAG_KEY")
		} else {
			logf("competition ctf: off (COMPETITION_CTF)")
		}
		return nil, nil
	}
	// Neither the value nor what the decoder says of it is in the error.
	secret, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(secret) != competition.FlagKeyBytes {
		return nil, errors.New("COMPETITION_FLAG_KEY must be an unpadded base64url-encoded 32-byte key")
	}
	logf("competition ctf: on (COMPETITION_CTF)")
	return competition.NewFlagKey(secret)
}
