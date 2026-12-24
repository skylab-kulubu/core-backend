package main

import (
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/newsnotice"
)

func TestNewsNotificationSwitch(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]bool{"": false, "off": false, "on": true} {
		if got, err := newsNotificationOn(func(string) string { return value }); err != nil || got != want {
			t.Errorf("%q: %v %v", value, got, err)
		}
	}
	if _, err := newsNotificationOn(func(string) string { return "yes" }); err == nil || !strings.Contains(err.Error(), "NEWS_NOTIFICATION") {
		t.Errorf("an unknown value was read: %v", err)
	}
	var logs lines
	prepareNewsNotices(false, true, nil, &newsnotice.Sender{}, logs.logf)
}
