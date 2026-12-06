package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/skylab-kulubu/skykit-go/events"
)

func eventsEnv(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestEventsSettingsOffByDefault(t *testing.T) {
	for _, raw := range []string{"", "false", " false "} {
		config, err := eventsSettingsFromEnv(eventsEnv(map[string]string{eventsEnabledEnv: raw, events.HostEnv: "ignored"}))
		if err != nil || config.Enabled {
			t.Fatalf("%q: %+v %v", raw, config.Enabled, err)
		}
		// Off reads nothing else: no broker, no user.
		if config.Broker != (events.Broker{}) {
			t.Fatalf("%q: read the broker settings while off", raw)
		}
	}
	// Off reads no TLS setting either: a broken one does not matter.
	if _, err := eventsSettingsFromEnv(eventsEnv(map[string]string{events.TLSEnv: "yes", events.CACertFileEnv: "/nowhere"})); err != nil {
		t.Fatalf("off read the TLS settings: %v", err)
	}
}

func TestEventsSettingsOn(t *testing.T) {
	config, err := eventsSettingsFromEnv(eventsEnv(map[string]string{
		eventsEnabledEnv: "true", events.HostEnv: "rabbitmq", events.UsernameEnv: "core_a", events.PasswordEnv: " s3cret pass ",
	}))
	if err != nil {
		t.Fatal(err)
	}
	b := config.Broker
	if !config.Enabled || config.Publish || b.Host != "rabbitmq" || b.Port != events.DefaultPort || b.Vhost != events.DefaultVhost ||
		b.Username != "core_a" || b.Password != " s3cret pass " || b.ConnectionName != "core-backend" {
		t.Fatalf("config = %#v (password kept as given: %v)", config, b.Password == " s3cret pass ")
	}
}

func TestEventsSettingsRefuseWhatTheyCannotRead(t *testing.T) {
	base := map[string]string{eventsEnabledEnv: "true", events.HostEnv: "rabbitmq", events.UsernameEnv: "core_a", events.PasswordEnv: "the-password"}
	for name, change := range map[string]map[string]string{
		"flag":         {eventsEnabledEnv: "yes"},
		"no host":      {events.HostEnv: ""},
		"no password":  {events.PasswordEnv: ""},
		"publish flag": {eventsPublishEnv: "1"},
		"TLS flag":     {events.TLSEnv: "on"},
	} {
		values := map[string]string{}
		for k, v := range base {
			values[k] = v
		}
		for k, v := range change {
			values[k] = v
		}
		_, err := eventsSettingsFromEnv(eventsEnv(values))
		if err == nil {
			t.Fatalf("%s: accepted", name)
		}
		if strings.Contains(err.Error(), "the-password") {
			t.Fatalf("%s: the error carries a value: %v", name, err)
		}
	}
}

// The password appears in no summary, whatever verb prints the settings.
func TestEventsSettingsNeverPrintThePassword(t *testing.T) {
	config := eventsSettings{Enabled: true, Broker: events.Broker{Host: "rabbitmq", Port: 5672, Vhost: "skylab", Username: "core_a", Password: "hunter2-secret"}}
	for _, text := range []string{config.String(), fmt.Sprintf("%v", config), fmt.Sprintf("%+v", config), fmt.Sprintf("%#v", config), fmt.Sprint(config)} {
		if strings.Contains(text, "hunter2-secret") {
			t.Fatalf("printed the password: %s", text)
		}
	}
	if got := config.String(); got != `on, rabbitmq:5672 vhost "skylab" as "core_a"; core's events off (EVENTS_PUBLISH_ENABLED=false)` {
		t.Fatalf("String = %s", got)
	}
	config.Broker.TLS, config.Broker.Port = true, 5671
	if got := config.String(); !strings.HasPrefix(got, "on, rabbitmq:5671 over TLS vhost") {
		t.Fatalf("TLS String = %s", got)
	}
	if got := (eventsSettings{}).String(); !strings.Contains(got, "off") {
		t.Fatalf("off String = %s", got)
	}
}

// The publisher of core's own events has its own switch, off by default,
// and shares the consumer's broker settings: on without EVENTS_ENABLED it
// stops startup.
func TestEventsSettingsPublish(t *testing.T) {
	base := map[string]string{eventsEnabledEnv: "true", events.HostEnv: "rabbitmq", events.UsernameEnv: "core_a", events.PasswordEnv: "p"}
	base[eventsPublishEnv] = "true"
	config, err := eventsSettingsFromEnv(eventsEnv(base))
	if err != nil || !config.Publish || !strings.HasSuffix(config.String(), "core's events on core.events") {
		t.Fatalf("on: %v %v %s", config.Publish, err, config)
	}
	_, err = eventsSettingsFromEnv(eventsEnv(map[string]string{eventsPublishEnv: "true"}))
	if err == nil || !strings.Contains(err.Error(), eventsEnabledEnv) {
		t.Fatalf("on without the consumer's settings: %v", err)
	}
}
