package erasure_test

import (
	"strings"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/erasure"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

func TestTransportsNameEveryServiceOnce(t *testing.T) {
	t.Parallel()
	read := func(raw string) (erasure.Transports, error) {
		return erasure.TransportsFromEnv(func(name string) string {
			if name != "ACCOUNT_ERASURE_TRANSPORTS" {
				t.Fatalf("read %s", name)
			}
			return raw
		})
	}
	unset, err := read(" ")
	if err != nil || unset != nil || unset.Publishes() || unset.Of(user.DeletionStepEraseCMS) != erasure.TransportHTTP {
		t.Fatalf("unset = %v %v", unset, err)
	}
	got, err := read(" skynotify=event, skymail=both ,forms=http,cms=manual")
	if err != nil || !got.Publishes() {
		t.Fatalf("transports %v %v", got, err)
	}
	for step, want := range map[user.DeletionStep]erasure.Transport{
		user.DeletionStepEraseSkyNotify: erasure.TransportEvent, user.DeletionStepEraseSkyMail: erasure.TransportBoth,
		user.DeletionStepEraseForms: erasure.TransportHTTP, user.DeletionStepEraseCMS: erasure.TransportManual,
	} {
		if got.Of(step) != want {
			t.Fatalf("%s = %s, want %s", step, got.Of(step), want)
		}
	}
	for name, raw := range map[string]string{
		"a missing service":          "skynotify=event,skymail=event,forms=http",
		"a service twice":            "skynotify=event,skynotify=http,skymail=event,forms=http,cms=manual",
		"an unknown service":         "skynotify=event,skymail=event,forms=http,cms=manual,place=http",
		"an unknown transport":       "skynotify=event,skymail=event,forms=http,cms=secret-value",
		"no transport":               "skynotify,skymail=event,forms=http,cms=manual",
		"an event nobody reads":      "skynotify=event,skymail=event,forms=http,cms=event",
		"both for a service without": "skynotify=event,skymail=event,forms=http,cms=both",
		"a trailing comma":           "skynotify=event,skymail=event,forms=http,cms=manual,",
	} {
		if _, err := read(raw); err == nil || !strings.HasPrefix(err.Error(), "ACCOUNT_ERASURE_TRANSPORTS") || strings.Contains(err.Error(), "secret-value") {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// A service core sends no command to needs no URL, and with no such service
// left core needs no erasure client.
func TestConfigRequiresOnlyWhatTheTransportsUse(t *testing.T) {
	t.Parallel()
	env := completeEnv()
	env["ACCOUNT_ERASURE_TRANSPORTS"] = "skynotify=event,skymail=both,forms=http,cms=manual"
	env["ACCOUNT_ERASURE_REPLY_TIMEOUT"] = "36h"
	delete(env, "ACCOUNT_ERASURE_SKYNOTIFY_URL")
	delete(env, "ACCOUNT_ERASURE_CMS_URL")
	config, err := erasure.ConfigFromEnv(func(name string) string { return env[name] }, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Endpoints) != 2 || config.Endpoints[0].Service.Name != "forms" || config.Endpoints[1].Service.Name != "skymail" || config.ReplyTimeout != 36*time.Hour {
		t.Fatalf("config = %+v", config)
	}
	delete(env, "ACCOUNT_ERASURE_SKYMAIL_URL")
	if _, err := erasure.ConfigFromEnv(func(name string) string { return env[name] }, true); err == nil || !strings.Contains(err.Error(), "ACCOUNT_ERASURE_SKYMAIL_URL") {
		t.Fatalf("a service sent the command without a URL: %v", err)
	}

	events := map[string]string{"ACCOUNT_ERASURE_TRANSPORTS": "skynotify=event,skymail=event,forms=event,cms=manual"}
	config, err = erasure.ConfigFromEnv(func(name string) string { return events[name] }, true)
	if err != nil || len(config.Endpoints) != 0 || config.ClientSecret != nil || config.ReplyTimeout != erasure.DefaultReplyTimeout {
		t.Fatalf("events only: %+v %v", config, err)
	}
	for _, bad := range []string{"0s", "-1h", "soon"} {
		events["ACCOUNT_ERASURE_REPLY_TIMEOUT"] = bad
		if _, err := erasure.ConfigFromEnv(func(name string) string { return events[name] }, true); err == nil || strings.Contains(err.Error(), "soon") {
			t.Fatalf("%s: %v", bad, err)
		}
	}
}
