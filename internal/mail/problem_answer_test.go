package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
)

type answerTransport func(*http.Request) (*http.Response, error)

func (f answerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	return f(r)
}

func answerClient(rt answerTransport) *SkyNotify {
	return &SkyNotify{
		BaseURL: "https://notify.invalid/", Tokens: StaticToken("synthetic"),
		HTTP: &http.Client{Transport: rt},
	}
}

func sampleProblemAnswer() ProblemAnswer {
	return ProblemAnswer{
		Reporter: uuid.New(), Report: uuid.New(), AppName: "SkyApp",
		ReportDate: "18 Aralık 2026", Answer: "İlk satır.\n<İkinci> & son.",
	}
}

func TestProblemAnsweredPayloadAndRetry(t *testing.T) {
	a := sampleProblemAnswer()
	// The PATCH budget is in bytes. HTML escapes must not inflate the
	// notification above SkyNotify's HTTP request limit.
	a.Answer += strings.Repeat("<>&", ((1<<20)-256)/3)
	key := "core-mail-outbox:problem_answered:" + uuid.NewString()
	var calls, checks int
	var first []byte
	s := answerClient(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls != checks || req.Method != http.MethodPost || req.URL.String() != "https://notify.invalid/v1/notifications" ||
			req.Header.Get("Authorization") != "Bearer synthetic" || req.Header.Get("Content-Type") != "application/json" ||
			req.Header.Get("Idempotency-Key") != key {
			t.Fatal("missing final check or wrong HTTP request")
		}
		body, err := io.ReadAll(req.Body)
		if err != nil || len(body) > 4<<20 {
			t.Fatal("notification exceeds the request limit")
		}
		if calls == 1 {
			first = body
			return nil, errors.New("private transport failure")
		}
		if !bytes.Equal(first, body) {
			t.Fatal("request changed across retries")
		}
		return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody}, nil
	})
	recheck := func() error { checks++; return nil }
	var refused *SendError
	if err := s.ProblemAnswered(t.Context(), key, a, recheck); !errors.As(err, &refused) || refused.Permanent() || strings.Contains(err.Error(), "private") {
		t.Fatal("transport errors must be anonymous and retryable")
	}
	if err := s.ProblemAnswered(t.Context(), key, a, recheck); err != nil || calls != 2 {
		t.Fatal("lost reply did not retry under the original key")
	}
	var got map[string]any
	want := map[string]any{
		"type":       "app.problem-answered",
		"recipients": []any{map[string]any{"sub": a.Reporter.String(), "allowed_channels": []any{"email", "inbox"}}},
		"variables":  map[string]any{"AppName": "SkyApp", "ReportDate": a.ReportDate, "ReportId": a.Report.String(), "Answer": a.Answer},
	}
	if json.Unmarshal(first, &got) != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("unexpected recipient, channel, field or private content")
	}
}

func TestProblemAnsweredOutcomes(t *testing.T) {
	const reused = "notification.idempotency_key_reused"
	const accepted = `{"code":"notification.idempotency_key_reused","message":"other text","status":422}`
	for _, tc := range []struct {
		status     int
		body, want string
	}{
		{422, accepted, "replayed"},
		{422, `{"code":"notification.type_unknown"}`, "retry"},
		{422, `{"code":"mail_task.idempotency_key_reused"}`, "refused"},
		{422, `{"code":"other.idempotency_key_reused"}`, "refused"},
		{422, `{"message":"notification.idempotency_key_reused"}`, "refused"},
		{422, `{"code":"other","code":"notification.idempotency_key_reused"}`, "refused"},
		{422, accepted + strings.Repeat(" ", maxDiagnosticBody), "refused"},
		{422, accepted + " trailing", "refused"},
		{400, accepted, "refused"},
		{403, accepted, "retry"},
		{429, accepted, "retry"},
		{503, accepted, "retry"},
		{307, accepted, "retry"},
	} {
		calls := 0
		s := answerClient(func(*http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: tc.status, Header: http.Header{"Location": {"https://other.invalid/"}},
				Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})
		err := s.ProblemAnswered(t.Context(), "key", sampleProblemAnswer(), func() error { return nil })
		var refused *SendError
		if calls != 1 || !errors.As(err, &refused) || refused.Status != tc.status {
			t.Fatalf("followed redirect or lost status %d", tc.status)
		}
		got := "retry"
		if refused.KeyReused() && refused.Code == reused {
			got = "replayed"
		} else if refused.Permanent() {
			got = "refused"
		}
		if got != tc.want || (refused.KeyReused() && got != "replayed") {
			t.Errorf("status %d: got %s, want %s", tc.status, got, tc.want)
		}
	}
}

func TestProblemAnsweredCannotSendWithoutFinalCheck(t *testing.T) {
	s := answerClient(func(*http.Request) (*http.Response, error) {
		t.Fatal("unexpected HTTP request")
		return nil, nil
	})
	a := sampleProblemAnswer()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stop := errors.New("withdrawn")
	if err := s.ProblemAnswered(ctx, "key", a, func() error { return stop }); err != stop {
		t.Fatal("ignored withdrawal")
	}
	if err := s.ProblemAnswered(ctx, "key", a, func() error { cancel(); return nil }); err != context.Canceled {
		t.Fatal("ignored cancellation")
	}
	s.HTTP.Transport = nil
	if err := s.ProblemAnswered(t.Context(), "key", a, func() error { return nil }); err != ErrTemplateUnconfigured {
		t.Fatal("missing transport must disable delivery")
	}
}
