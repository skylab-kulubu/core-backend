package main

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/mail"
)

// The one setting turns on both what a person is shown and what is sent.
func TestPhonePreferences(t *testing.T) {
	for value, want := range map[string]bool{"": false, "off": false, "on": true} {
		preferences := commpref.NewService(commpref.Config{}, commpref.NewMemoryStore(), nil, nil)
		if err := setPhonePreferences(func(name string) string {
			if name != "COMMUNICATION_PREFERENCE_PHONE" {
				t.Errorf("read %s", name)
			}
			return value
		}, preferences); err != nil {
			t.Fatal(err)
		}
		sky := &mail.SkyNotify{}
		followPreferences(sky, preferences)
		_, _, err := preferences.ParseSwitch("account:security", "push")
		if preferences.Phone() != want || sky.PhonePreferences != want || (err == nil) != want {
			t.Errorf("%q: the service %v, the mail %v, a switch %v; want %v", value, preferences.Phone(), sky.PhonePreferences, err, want)
		}
		person := uuid.New()
		channels, err := sky.EventChannels(t.Context(), "security", []uuid.UUID{person})
		if err != nil || slices.Contains(channels[person], "push") != want {
			t.Errorf("%q: channels %v %v", value, channels, err)
		}
	}
	if err := setPhonePreferences(func(string) string { return "yes" }, commpref.NewService(commpref.Config{}, commpref.NewMemoryStore(), nil, nil)); err == nil {
		t.Error("another value is taken")
	}
}
