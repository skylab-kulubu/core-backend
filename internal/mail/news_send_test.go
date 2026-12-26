package mail

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/google/uuid"
)

// The body, the key and what is read of each answer, as SkyNotify's contract
// for core's approved News says.
func TestSkyNotifySendsApprovedNews(t *testing.T) {
	t.Parallel()
	task, approver := uuid.New(), uuid.New()
	var status int
	var answer, key, path string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, path, body = r.Header.Get("Idempotency-Key"), r.Method+" "+r.URL.Path, nil
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("authorization %q", r.Header.Get("Authorization"))
		}
		if r.Method == http.MethodPost {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	sky := &SkyNotify{BaseURL: srv.URL, Tokens: StaticToken("tok"), HTTP: srv.Client()}
	send := NewsSend{Slug: "atolye", Audience: NewsSendAudience{Type: "members"}, Format: "summary", Subject: "Atölye",
		CommercialContentAbsent: true, ExpectedVersion: 7, ApprovedIn: "core", ApprovedBy: approver}

	status, answer = 202, `{"id":"`+task.String()+`","format":"full","queued":3,"failed":1,"counts":{"members":4,"followers":1,"total":5,"already_received":1}}`
	got, err := sky.SendNews(context.Background(), "news:1:v1:a", send)
	if err != nil || got.ID != task || got.Format != "full" || got.Queued != 3 || got.Failed != 1 || got.Counts.Total != 5 || got.Counts.AlreadyReceived != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	if want := map[string]any{"slug": "atolye", "audience": map[string]any{"type": "members"}, "format": "summary", "subject": "Atölye",
		"preheader": "", "commercial_content_absent": true, "expected_version": 7.0, "approved_in": "core", "approved_by": approver.String(),
		"requested_by": nil, "self_approved": false}; !reflect.DeepEqual(body, want) || key != "news:1:v1:a" || path != "POST /v1/news_sends/approved" {
		t.Fatalf("%s %s %v", path, key, body)
	}

	season, ofYear := uuid.New(), send
	ofYear.Audience = NewsSendAudience{Type: "year_members", SeasonID: &season}
	if _, err := sky.SendNews(context.Background(), "news:1:v1:b", ofYear); err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{"type": "year_members", "season_id": season.String()}; !reflect.DeepEqual(body["audience"], want) {
		t.Fatalf("audience %v, want %v", body["audience"], want)
	}

	for _, c := range []struct {
		status int
		answer string
		want   int
		code   string
		task   bool
	}{
		{409, `{"code":"news_send.already_sent","params":{"task_id":"` + task.String() + `"}}`, 409, "news_send.already_sent", true},
		{503, `<html>`, 503, "", false},
		// Taken, but what it said is lost.
		{202, `{"id":`, 0, "", false},
		{202, `{}`, 0, "", false},
	} {
		status, answer = c.status, c.answer
		_, err := sky.SendNews(context.Background(), "k", send)
		var refused *NewsSendError
		if !errors.As(err, &refused) || refused.Status != c.want || refused.Code != c.code || (refused.TaskID != nil) != c.task {
			t.Errorf("%d %s: %+v", c.status, c.answer, err)
		}
	}

	status, answer = 200, `{"status":"sent","recipient_counts":{"pending":1,"processing":2,"sent":3,"failed":4,"undelivered":null}}`
	how, err := sky.NewsSendStatus(context.Background(), task)
	if err != nil || how.Status != "sent" || how.Recipients.Pending != 1 || how.Recipients.Processing != 2 || how.Recipients.Sent != 3 ||
		how.Recipients.Failed != 4 || how.Recipients.Undelivered != nil || how.ScheduledAt != nil || how.FireError != nil || how.Stopped != nil || how.Remaining != nil || path != "GET /v1/news_sends/"+task.String() {
		t.Fatalf("%s %+v %v", path, how, err)
	}

	answer = `{"status":"scheduled","scheduled_at":"2027-01-04T18:00:00+03:00","fire_error":null}`
	if how, err = sky.NewsSendStatus(context.Background(), task); err != nil || how.ScheduledAt == nil || how.ScheduledAt.UTC().Hour() != 15 || how.FireError != nil {
		t.Fatalf("%+v %v", how, err)
	}
	answer = `{"status":"fire_failed","scheduled_at":null,"fire_error":"audience_empty"}`
	if how, err = sky.NewsSendStatus(context.Background(), task); err != nil || how.ScheduledAt != nil || how.FireError == nil || *how.FireError != "audience_empty" {
		t.Fatalf("%+v %v", how, err)
	}
	answer = `{"status":"sent","stopped":"cancelled_partway","remaining":0}`
	if how, err = sky.NewsSendStatus(context.Background(), task); err != nil || how.Stopped == nil || *how.Stopped != "cancelled_partway" || how.Remaining == nil || *how.Remaining != 0 {
		t.Fatalf("%+v %v", how, err)
	}

	status, answer = 202, `{}`
	if err := sky.SendNewsTest(context.Background(), "t", "a@example.test", "Ada", map[string]any{"Title": "x"}); err != nil ||
		body["template_key"] != "club.news" || body["recipient_email"] != "a@example.test" || path != "POST /v1/mail_tasks/single" {
		t.Fatalf("%s %v %v", path, body, err)
	}
	if err := (&SkyNotify{}).SendNewsTest(context.Background(), "t", "a@example.test", "", nil); !errors.Is(err, ErrTemplateUnconfigured) {
		t.Fatalf("unconfigured: %v", err)
	}
}
