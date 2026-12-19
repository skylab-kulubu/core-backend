package user

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// DeletionStepRecord is one checkpoint of the completion proof. Counts is set
// only on service erasure steps; it never holds an address, a name or the
// subject.
type DeletionStepRecord struct {
	Step        DeletionStep
	CompletedAt time.Time
	Counts      map[string]int64
}

// CompleteServiceErasureStep checkpoints a service erasure step with the
// service's counts under the lease fence. A repeated checkpoint keeps the
// first time and counts.
func (s *PostgresStore) CompleteServiceErasureStep(ctx context.Context, requestID, leaseToken uuid.UUID, step DeletionStep, at time.Time, counts map[string]int64) error {
	if counts == nil {
		counts = map[string]int64{}
	}
	raw, err := json.Marshal(counts)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `
		WITH fenced AS (
			UPDATE account_deletion_requests
			SET updated_at = $4
			WHERE id = $1 AND status = 'processing' AND lease_token = $2
			RETURNING id
		)
		INSERT INTO account_deletion_steps (request_id, step, completed_at, counts)
		SELECT id, $3, $4, $5::jsonb FROM fenced
		ON CONFLICT (request_id, step) DO UPDATE
		SET completed_at = account_deletion_steps.completed_at,
			counts = COALESCE(account_deletion_steps.counts, EXCLUDED.counts)
	`, requestID, leaseToken, step, at, string(raw))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return nil
}

// OperatorRecordedCount is the counts key RecordOperatorErasureStep adds, set
// to 1: the proof tells a step an operator carried out by hand from one the
// service confirmed.
const OperatorRecordedCount = "operator_recorded"

// OperatorStepErrorCodes are the only last_error_codes under which
// RecordOperatorErasureStep records step: the service answered 404, it has no
// erase endpoint yet, or its transport is manual. SkyMail's has no 404: its
// endpoint is there, so a 404 is a wrong ACCOUNT_ERASURE_SKYMAIL_URL, and
// recording the step by hand would complete the request with the person's data
// still in SkyMail.
func OperatorStepErrorCodes(step DeletionStep) []string {
	if step == DeletionStepEraseSkyMail {
		return []string{ManualErrorCode(step)}
	}
	return []string{string(step) + "_rejected_404", ManualErrorCode(step)}
}

// ManualErrorCode is the last_error_code of a request that waits for an
// operator to erase the person in a service whose transport is manual.
func ManualErrorCode(step DeletionStep) string { return string(step) + "_manual" }

// RecordOperatorErasureStep checkpoints a service erasure step an operator
// carried out by hand, for a service that has no erase endpoint yet: the
// worker's call got 404, or the service's transport is manual, and the request
// went to manual intervention under `<step>_rejected_404` or `<step>_manual`.
// counts are what the operator's change reported;
// OperatorRecordedCount is added to them. The request goes back to pending,
// as the person's retry does (RetrySelfDeletion), and the worker goes on with
// the saga. Only SkyNotify's, the CMS's, Forms' and SkyMail's steps are recorded this way,
// and only under those two codes: any other failure (a refused token, a 409, an
// unreachable service) is the operator's to fix and retry, never to record by
// hand. A request that does not wait on that step by one of them, or has the step
// checkpointed, is refused with ErrOperatorStepRefused and nothing changes.
func (s *PostgresStore) RecordOperatorErasureStep(ctx context.Context, requestID uuid.UUID, step DeletionStep, at time.Time, counts map[string]int64) error {
	if step != DeletionStepEraseSkyNotify && step != DeletionStepEraseCMS && step != DeletionStepEraseForms && step != DeletionStepEraseSkyMail {
		return ErrOperatorStepRefused
	}
	recorded := maps.Clone(counts)
	if recorded == nil {
		recorded = map[string]int64{}
	}
	recorded[OperatorRecordedCount] = 1
	raw, err := json.Marshal(recorded)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var status DeletionRequestStatus
	var code string
	err = tx.QueryRow(ctx, `
		SELECT status, last_error_code FROM account_deletion_requests WHERE id = $1 FOR UPDATE
	`, requestID).Scan(&status, &code)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if status != DeletionRequestManualIntervention || !slices.Contains(OperatorStepErrorCodes(step), code) {
		return ErrOperatorStepRefused
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO account_deletion_steps (request_id, step, completed_at, counts, transport)
		VALUES ($1, $2, $3, $4::jsonb, 'operator')
		ON CONFLICT (request_id, step) DO NOTHING
	`, requestID, step, at, string(raw))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrOperatorStepRefused
	}
	if _, err := tx.Exec(ctx, `
		UPDATE account_deletion_requests
		SET status = 'pending', attempt_count = 0, next_attempt_at = $2,
			lease_until = NULL, lease_token = NULL, last_error_code = '', updated_at = $2
		WHERE id = $1
	`, requestID, at); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// DeletionStepRecords returns a request's checkpoints, oldest first.
func (s *PostgresStore) DeletionStepRecords(ctx context.Context, requestID uuid.UUID) ([]DeletionStepRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT step, completed_at, counts
		FROM account_deletion_steps
		WHERE request_id = $1
		ORDER BY completed_at, step
	`, requestID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := make([]DeletionStepRecord, 0)
	for rows.Next() {
		var record DeletionStepRecord
		var raw []byte
		if err := rows.Scan(&record.Step, &record.CompletedAt, &raw); err != nil {
			return nil, err
		}
		if raw != nil {
			if err := json.Unmarshal(raw, &record.Counts); err != nil {
				return nil, err
			}
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

// OpenDeletionRequests returns every request that is not completed, including
// those waiting for manual intervention, oldest first.
func (s *PostgresStore) OpenDeletionRequests(ctx context.Context) ([]DeletionRequest, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+deletionRequestCols+`
		FROM account_deletion_requests
		WHERE status <> 'completed'
		ORDER BY created_at, id
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanDeletionRequests(rows)
}

func (s *MemoryStore) CompleteServiceErasureStep(_ context.Context, requestID, leaseToken uuid.UUID, step DeletionStep, at time.Time, counts map[string]int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.holdsLeaseLocked(requestID, leaseToken) {
		return ErrLeaseLost
	}
	if s.deletionSteps[requestID] == nil {
		s.deletionSteps[requestID] = make(map[DeletionStep]time.Time)
	}
	if _, exists := s.deletionSteps[requestID][step]; exists {
		return nil
	}
	s.deletionSteps[requestID][step] = at
	if s.deletionStepCounts[requestID] == nil {
		s.deletionStepCounts[requestID] = make(map[DeletionStep]map[string]int64)
	}
	stored := maps.Clone(counts)
	if stored == nil {
		stored = map[string]int64{}
	}
	s.deletionStepCounts[requestID][step] = stored
	return nil
}

func (s *MemoryStore) DeletionStepRecords(_ context.Context, requestID uuid.UUID) ([]DeletionStepRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	records := make([]DeletionStepRecord, 0, len(s.deletionSteps[requestID]))
	for step, at := range s.deletionSteps[requestID] {
		records = append(records, DeletionStepRecord{Step: step, CompletedAt: at, Counts: maps.Clone(s.deletionStepCounts[requestID][step])})
	}
	slices.SortFunc(records, func(a, b DeletionStepRecord) int {
		if c := a.CompletedAt.Compare(b.CompletedAt); c != 0 {
			return c
		}
		return strings.Compare(string(a.Step), string(b.Step))
	})
	return records, nil
}

func (s *MemoryStore) OpenDeletionRequests(context.Context) ([]DeletionRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	open := make([]DeletionRequest, 0)
	for _, request := range s.deletionRequests {
		if request.Status != DeletionRequestCompleted {
			open = append(open, request)
		}
	}
	slices.SortFunc(open, func(a, b DeletionRequest) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID.String(), b.ID.String())
	})
	return open, nil
}

// ErasureClaimState is what a service's claim check of one deletion request
// rests on (docs/account-erasure-command.md §12): whose request it is,
// whether it is finished, whether core has published the erasure event for
// it and whether the service's own step is checkpointed. It holds no
// address.
type ErasureClaimState struct {
	SubjectID     uuid.UUID
	Finished      bool
	Dispatched    bool
	StepCompleted bool
}

// ErasureClaimState reads the request's claim check state for the step. A
// request core does not hold is ErrNotFound. Dispatched only when an erasure
// event was meant for that step.
func (s *PostgresStore) ErasureClaimState(ctx context.Context, requestID uuid.UUID, step DeletionStep) (ErasureClaimState, error) {
	var state ErasureClaimState
	err := s.pool.QueryRow(ctx, `
		SELECT request.subject_id, request.status = 'completed',
			EXISTS (SELECT 1 FROM account_deletion_steps done WHERE done.request_id = request.id AND done.step = $2),
			EXISTS (SELECT 1 FROM account_deletion_dispatches dispatch WHERE dispatch.request_id = request.id AND $2 = ANY (dispatch.steps))
		FROM account_deletion_requests request
		WHERE request.id = $1
	`, requestID, string(step)).Scan(&state.SubjectID, &state.Finished, &state.StepCompleted, &state.Dispatched)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErasureClaimState{}, ErrNotFound
	}
	if err != nil {
		return ErasureClaimState{}, err
	}
	return state, nil
}

// ErasureClaimState is PostgresStore.ErasureClaimState over the memory store,
// which publishes no erasure event: no request is dispatched.
func (s *MemoryStore) ErasureClaimState(_ context.Context, requestID uuid.UUID, step DeletionStep) (ErasureClaimState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, request := range s.deletionRequests {
		if request.ID != requestID {
			continue
		}
		_, done := s.deletionSteps[requestID][step]
		return ErasureClaimState{
			SubjectID:     request.SubjectID,
			Finished:      request.Status == DeletionRequestCompleted,
			StepCompleted: done,
		}, nil
	}
	return ErasureClaimState{}, ErrNotFound
}
