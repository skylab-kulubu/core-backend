package main

import (
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/mail"
)

// setPhonePreferences reads COMMUNICATION_PREFERENCE_PHONE: the phone's
// switches beyond the Events (docs/communication-preferences.md "Phone
// notifications"), off unless it is on.
func setPhonePreferences(getenv func(string) string, preferences *commpref.Service) error {
	on, err := onOff(getenv, commpref.PhoneEnv)
	if err != nil {
		return err
	}
	preferences.SetPhone(on)
	return nil
}

// followPreferences has sky's notifications go by preferences: which channels
// each person allows, and whether the phone's switches count. Both come from
// the one service, so what a person is shown is what is sent.
func followPreferences(sky *mail.SkyNotify, preferences *commpref.Service) {
	sky.EventChannels = preferences.NotificationChannels
	sky.PhonePreferences = preferences.Phone()
}
