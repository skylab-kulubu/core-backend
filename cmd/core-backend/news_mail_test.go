package main

import (
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/news"
)

func TestNewsMailSwitches(t *testing.T) {
	t.Parallel()
	read := func(mail, summary string) (bool, bool, error) {
		return newsMailOn(func(name string) string {
			return map[string]string{"NEWS_MAIL": mail, "NEWS_MAIL_SUMMARY": summary}[name]
		})
	}
	for _, c := range []struct {
		mail, summary string
		on, pages     bool
	}{{"", "", false, false}, {"off", "off", false, false}, {"on", "", true, false}, {"on", "on", true, true}} {
		if on, pages, err := read(c.mail, c.summary); err != nil || on != c.on || pages != c.pages {
			t.Errorf("%q %q: %v %v %v", c.mail, c.summary, on, pages, err)
		}
	}
	for name, values := range map[string][2]string{"NEWS_MAIL": {"yes", ""}, "NEWS_MAIL_SUMMARY": {"on", "1"}} {
		if _, _, err := read(values[0], values[1]); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: an unknown value was read: %v", name, err)
		}
	}
	var logs lines
	prepareNewsMail(false, true, nil, news.Mail{}, logs.logf)
}
