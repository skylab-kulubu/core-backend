package problemreport

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
)

// Each change has its own pending text. A later correction may already be
// visible in problem_reports.answer when the first notification is retried.
type answerNotice struct {
	outbox, claim, report, reporter uuid.UUID
	app, text                       string
	reported                        time.Time // Istanbul wall time
}

type answerStore interface {
	pendingAnswer(context.Context, uuid.UUID) (answerNotice, error)
	checkAnswer(context.Context, uuid.UUID, answerNotice) error
}

type answerMailer struct {
	store answerStore
	sky   *mail.SkyNotify
}

// NewAnswerMailer is registered only while problem reports are enabled.
// An unconfigured process leaves the rows for another worker or the sweep.
// A register with an app that has no notice name refuses the mailer.
func NewAnswerMailer(store *PostgresStore, sky *mail.SkyNotify, apps []string) (mailoutbox.Deliverer, error) {
	if err := checkAppNames(apps); err != nil {
		return nil, err
	}
	if store == nil || store.pool == nil || sky == nil || sky.URLMissing || strings.TrimSpace(sky.BaseURL) == "" ||
		sky.Tokens == nil || sky.HTTP == nil || sky.HTTP.Transport == nil {
		return nil, nil
	}
	return &answerMailer{store: store, sky: sky}, nil
}

func (m *answerMailer) DeliverMail(ctx context.Context, ref uuid.UUID, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	n, err := m.store.pendingAnswer(ctx, ref)
	if err != nil {
		return err
	}
	if n.outbox == uuid.Nil || n.claim == uuid.Nil || key != mailoutbox.IdempotencyKey(mailoutbox.KindProblemAnswered, n.outbox) {
		return mailoutbox.ErrLeaseLost
	}
	name, ok := appNames[n.app]
	if !ok {
		return ErrAppUnknown
	}
	months := [...]string{"", "Ocak", "Şubat", "Mart", "Nisan", "Mayıs", "Haziran", "Temmuz", "Ağustos", "Eylül", "Ekim", "Kasım", "Aralık"}
	year, month, day := n.reported.Date()
	return m.sky.ProblemAnswered(ctx, key, mail.ProblemAnswer{
		Reporter: n.reporter, Report: n.report, AppName: name, Answer: n.text,
		ReportDate: fmt.Sprintf("%d %s %d", day, months[month], year),
	}, func() error {
		return m.store.checkAnswer(ctx, ref, n)
	})
}

const pendingAnswerFrom = `
 FROM problem_report_answer_notices n
 JOIN problem_reports r ON r.id = n.report_id
 JOIN mail_outbox q ON q.ref_id = n.id AND q.kind = 'problem_answered'
 WHERE n.id = $1 AND q.done_at IS NULL AND q.claim_token IS NOT NULL
   AND q.created_at > clock_timestamp() - make_interval(secs => $2)
   AND ` + visibleReport

func (s *PostgresStore) pendingAnswer(ctx context.Context, ref uuid.UUID) (answerNotice, error) {
	var n answerNotice
	var leased bool
	err := s.pool.QueryRow(ctx, `SELECT (q.claimed_until > clock_timestamp()) IS TRUE,
        q.id, q.claim_token, r.id, r.reporter_id, r.app, n.answer,
        r.created_at AT TIME ZONE 'Europe/Istanbul'`+pendingAnswerFrom,
		ref, mailoutbox.MailKeyLimit.Seconds()).Scan(&leased, &n.outbox, &n.claim, &n.report, &n.reporter, &n.app, &n.text, &n.reported)
	if errors.Is(err, pgx.ErrNoRows) {
		return answerNotice{}, mailoutbox.ErrNothingToSend
	}
	if err != nil {
		return answerNotice{}, ErrUnavailable
	}
	if !leased {
		return answerNotice{}, mailoutbox.ErrLeaseLost
	}
	return n, nil
}

// Check again after acquiring the service token. No transaction is held
// across either HTTP call. No recipient address or report body is needed.
func (s *PostgresStore) checkAnswer(ctx context.Context, ref uuid.UUID, n answerNotice) error {
	var leased bool
	err := s.pool.QueryRow(ctx, `SELECT q.claim_token = $4 AND (q.claimed_until > clock_timestamp()) IS TRUE`+pendingAnswerFrom+`
   AND q.id = $3 AND r.id = $5 AND r.reporter_id = $6`,
		ref, mailoutbox.MailKeyLimit.Seconds(), n.outbox, n.claim, n.report, n.reporter).Scan(&leased)
	if errors.Is(err, pgx.ErrNoRows) {
		return mailoutbox.ErrNothingToSend
	}
	if err != nil {
		return ErrUnavailable
	}
	if !leased {
		return mailoutbox.ErrLeaseLost
	}
	return nil
}
