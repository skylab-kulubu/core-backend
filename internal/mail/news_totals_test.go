package mail

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

// The question and what is read of each answer, as SkyNotify's contract for
// a News's totals says.
func TestSkyNotifyNewsSendTotals(t *testing.T) {
	t.Parallel()
	n := func(v int64) *int64 { return &v }
	until := time.Date(2027, 3, 25, 9, 14, 3, 512e6, time.UTC)
	var status int
	var answer, asked string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.Method + " " + r.URL.Path + " " + r.URL.Query().Get("slug")
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("authorization %q", r.Header.Get("Authorization"))
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	var logs bytes.Buffer
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), HTTP: srv.Client(), Logger: log.New(&logs, "", 0)}

	for _, c := range []struct {
		name, answer string
		want         NewsSendTotals
	}{
		{"known", `{"sends":2,"recipients":412,"sent":409,"undelivered":3,"tracked":298,"openers":171,"clickers":0,"settled":true,"tracking_open_until":"2027-03-25T09:14:03.512Z"}`,
			NewsSendTotals{Sends: 2, Recipients: 412, Sent: 409, Undelivered: n(3), Tracked: n(298), Openers: n(171), Clickers: n(0), Settled: true, TrackingOpenUntil: &until}},
		{"not known", `{"sends":1,"recipients":4,"sent":4,"undelivered":null,"tracked":null,"openers":null,"clickers":null,"settled":true,"tracking_open_until":null}`,
			NewsSendTotals{Sends: 1, Recipients: 4, Sent: 4, Settled: true}},
		{"scheduled", `{"sends":0,"recipients":0,"sent":0,"undelivered":0,"tracked":null,"openers":null,"clickers":null,"settled":false,"tracking_open_until":null}`,
			NewsSendTotals{Undelivered: n(0)}},
	} {
		status, answer = 200, c.answer
		got, err := sky.NewsSendTotals(context.Background(), "bahar-donemi & kayit")
		if err != nil || !reflect.DeepEqual(got, c.want) || asked != "GET /v1/news_sends bahar-donemi & kayit" {
			t.Errorf("%s: %q %+v %v", c.name, asked, got, err)
		}
	}
	for _, c := range []struct {
		status int
		answer string
		want   int
	}{
		// A SkyNotify from before the route, one that is down, an answer that is
		// not one.
		{405, `{"code":"server.method_not_allowed"}`, 405},
		{503, `<html>`, 503},
		{200, `<html>`, 0},
		{200, `{}`, 0},
	} {
		status, answer = c.status, c.answer
		_, err := sky.NewsSendTotals(context.Background(), "atolye")
		var refused *NewsSendError
		if !errors.As(err, &refused) || refused.Status != c.want {
			t.Errorf("%d %s: %v", c.status, c.answer, err)
		}
	}
	if logs.Len() != 0 {
		t.Errorf("logged, which is the reader's: %s", &logs)
	}
}
