package competition

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
)

// ownPlace is the person's active Entrant in the Stage and the Competition's
// status. ErrNotFound for whoever has none, and where Mine would not show
// them the Competition: a draft, an archived one, a draft Event's.
func ownPlace(ctx context.Context, q querier, competitionID, stageID, person uuid.UUID) (entrant uuid.UUID, status Status, err error) {
	err = q.QueryRow(ctx, `
		SELECT e.id, c.status
		FROM competition_entrant_members m
		JOIN tickets t ON t.id = m.ticket_id AND t.owner_id = $2 AND t.status = 'active'
		JOIN competition_entrants e ON e.id = m.entrant_id AND e.status = 'active'
		JOIN competitions c ON c.id = m.competition_id
		JOIN events ev ON ev.id = c.event_id
		WHERE m.competition_id = $1
		  AND c.status <> 'draft' AND c.archived_at IS NULL AND c.status_before_event_cancel IS DISTINCT FROM 'draft'
		  AND ev.status <> 'draft' AND ev.archived_at IS NULL`, competitionID, person).Scan(&entrant, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, "", ErrNotFound
	}
	if err != nil {
		return uuid.Nil, "", err
	}
	stage, err := queryStage(ctx, q, competitionID, stageID)
	if errors.Is(err, ErrStageNotFound) || err == nil && !stage.has(entrant) {
		return uuid.Nil, "", ErrNotFound
	}
	return entrant, status, err
}

// lockPlace holds the person's Entrant in the Stage (ownPlace), and the
// Competition shared: its status, its Stages with what scores them and who is
// in it change under the same row, and the account's erasure holds it.
func lockPlace(ctx context.Context, tx pgx.Tx, competitionID, stageID, person uuid.UUID) (uuid.UUID, Status, error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM competitions WHERE id = $1 FOR SHARE`, competitionID); err != nil {
		return uuid.Nil, "", err
	}
	entrant, status, err := ownPlace(ctx, tx, competitionID, stageID, person)
	if err != nil {
		return uuid.Nil, "", err
	}
	_, err = tx.Exec(ctx, `SELECT 1 FROM competition_entrants WHERE id = $1 FOR NO KEY UPDATE`, entrant)
	return entrant, status, err
}

func (s *PostgresSubmissions) Mine(ctx context.Context, competitionID, stageID, person uuid.UUID) (out MySubmissions, err error) {
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		entrant, status, err := ownPlace(ctx, tx, competitionID, stageID, person)
		if err != nil {
			return err
		}
		out.EntrantID = entrant
		if out.Settings, err = querySubmissionSettings(ctx, tx, stageID); err != nil {
			return err
		}
		if out.Submissions, err = querySubmissions(ctx, tx, stageID, entrant, 0); err != nil {
			return err
		}
		now, err := writtenAt(ctx, tx)
		if err != nil {
			return err
		}
		out.VersionsLeft = MaxSubmissionVersions
		var last *StageSubmission
		if len(out.Submissions) > 0 {
			last = &out.Submissions[0]
			out.VersionsLeft = max(0, MaxSubmissionVersions-last.Version)
		}
		out.SubmitRefusal = out.Settings.refusal(SubmittedByEntrant, status, last, now)
		out.CanSubmit = out.SubmitRefusal == ""
		return nil
	})
	return out, err
}

// querySubmissions are the Entrant's versions for the Stage, the last one
// first; with limit above 0 no more than that.
func querySubmissions(ctx context.Context, q querier, stageID, entrantID uuid.UUID, limit int) ([]StageSubmission, error) {
	return selectSubmissions(ctx, q, `v.stage_id = $1 AND v.entrant_id = $2 ORDER BY v.version DESC LIMIT NULLIF($3, 0)`, stageID, entrantID, limit)
}

// selectSubmissions are the versions v that where, with its order, says, with
// their files.
func selectSubmissions(ctx context.Context, q querier, where string, args ...any) ([]StageSubmission, error) {
	rows, err := q.Query(ctx, `
		SELECT v.id, v.entrant_id, v.version, v.links, v.late, v.submitted_by, v.submitted_as, v.submitted_at,
			v.status, v.status_reason, v.status_at, v.content_removed_at IS NOT NULL
		FROM competition_submission_versions v WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sub StageSubmission, err error) {
		sub.Files = []SubmissionFile{}
		err = row.Scan(&sub.ID, &sub.EntrantID, &sub.Version, &sub.Links, &sub.Late, &sub.submittedBy, &sub.SubmittedAs, &sub.SubmittedAt,
			&sub.Status, &sub.StatusReason, &sub.StatusAt, &sub.ContentRemoved)
		return sub, err
	})
	if err != nil {
		return nil, err
	}
	return out, readSubmissionFiles(ctx, q, out)
}

// readSubmissionFiles gives each of list its files, in their order.
func readSubmissionFiles(ctx context.Context, q querier, list []StageSubmission) error {
	ids, index := make([]uuid.UUID, len(list)), make(map[uuid.UUID]int, len(list))
	for i, sub := range list {
		ids[i], index[sub.ID] = sub.ID, i
	}
	rows, err := q.Query(ctx, `
		SELECT f.version_id, f.media_id, m.file_name, m.file_type, m.file_size,
			CASE m.status WHEN 'scanning' THEN 'pending' WHEN 'rejected' THEN 'rejected' ELSE 'clean' END
		FROM competition_submission_files f JOIN media m ON m.id = f.media_id
		WHERE f.version_id = ANY($1) ORDER BY f.version_id, f.position`, ids)
	if err != nil {
		return err
	}
	var version uuid.UUID
	var file SubmissionFile
	_, err = pgx.ForEachRow(rows, []any{&version, &file.MediaID, &file.Name, &file.Type, &file.Size, &file.Scan}, func() error {
		sub := &list[index[version]]
		sub.Files = append(sub.Files, file)
		return nil
	})
	return err
}

func (s *PostgresSubmissions) Submit(ctx context.Context, w SubmissionWrite) (out StageSubmission, created bool, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// The status, the settings, the teams and who is in a Stage change
		// under the same row, and the account's erasure holds it.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM competitions WHERE id = $1 FOR SHARE`, w.CompetitionID); err != nil {
			return err
		}
		place := ownPlace
		if w.Entrant != nil {
			place = placeFor(*w.Entrant)
		}
		entrant, status, err := place(ctx, tx, w.CompetitionID, w.StageID, w.Person)
		if err != nil {
			return err
		}
		// One version of the Entrant's at a time.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM competition_entrants WHERE id = $1 FOR NO KEY UPDATE`, entrant); err != nil {
			return err
		}
		had, err := querySubmissions(ctx, tx, w.StageID, entrant, 1)
		if err != nil {
			return err
		}
		var last *StageSubmission
		next := 1
		if len(had) > 0 {
			last, next = &had[0], had[0].Version+1
			if last.same(w) {
				out = *last
				return nil
			}
		}
		if w.BasedOnVersion != nil && *w.BasedOnVersion != next-1 {
			return changedTo(last)
		}
		settings, err := querySubmissionSettings(ctx, tx, w.StageID)
		if err != nil {
			return err
		}
		// The clock is read here, after every wait.
		now, err := writtenAt(ctx, tx)
		if err != nil {
			return err
		}
		if refusal := settings.refusal(w.as(), status, last, now); refusal != "" {
			return refusal
		}
		if err := mayHandIn(ctx, tx, w, entrant); err != nil {
			return err
		}
		if err := settings.take(w); err != nil {
			return err
		}
		if out, err = writeSubmission(ctx, tx, w, entrant, next, now, !now.Before(settings.ClosesAt)); err != nil {
			return err
		}
		created = true
		if w.Entrant == nil {
			return nil
		}
		return audit.Record(ctx, tx, w.CompetitionID, audit.SubmissionSent, w.By, audit.Data{StageID: &w.StageID, EntrantID: &entrant, Version: out.Version})
	})
	if err != nil {
		return StageSubmission{}, false, writeErr(err)
	}
	return out, created, nil
}

// changedTo is SubmissionChanged with the last version, nil for none.
func changedTo(last *StageSubmission) error {
	if last == nil {
		return SubmissionChanged{}
	}
	return SubmissionChanged{Version: last.Version, Status: last.Status}
}

func (w SubmissionWrite) fileIDs() []uuid.UUID {
	ids := make([]uuid.UUID, len(w.Files))
	for i, f := range w.Files {
		ids[i] = f.MediaID
	}
	return ids
}

// mayHandIn is ErrFileInvalid unless each file is in one of the Entrant's
// versions for the Stage already, whoever uploaded it, or is the person's own
// upload that nothing holds.
func mayHandIn(ctx context.Context, tx pgx.Tx, w SubmissionWrite, entrant uuid.UUID) error {
	var refused bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM media m WHERE m.id = ANY($1)
			AND NOT EXISTS (SELECT 1 FROM competition_submission_files f JOIN competition_submission_versions v ON v.id = f.version_id
				WHERE f.media_id = m.id AND v.stage_id = $2 AND v.entrant_id = $3)
			AND (m.uploaded_by IS DISTINCT FROM $4 OR EXISTS (SELECT 1 FROM media_attachments a WHERE a.media_id = m.id)))`,
		w.fileIDs(), w.StageID, entrant, w.Person).Scan(&refused); err != nil {
		return err
	}
	if refused {
		return ErrFileInvalid
	}
	return nil
}

// writeSubmission writes the Entrant's version, whose row the caller holds.
func writeSubmission(ctx context.Context, tx pgx.Tx, w SubmissionWrite, entrant uuid.UUID, version int, at time.Time, late bool) (StageSubmission, error) {
	id := uuid.New()
	if _, err := tx.Exec(ctx, `
		INSERT INTO competition_submission_versions (id, competition_id, stage_id, entrant_id, version, links, late, submitted_by, submitted_as, submitted_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		id, w.CompetitionID, w.StageID, entrant, version, w.Links, late, w.Person, w.as(), at); err != nil {
		return StageSubmission{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO competition_submission_files (version_id, media_id, position)
		SELECT $1, media_id, position FROM unnest($2::uuid[]) WITH ORDINALITY AS f (media_id, position)`, id, w.fileIDs()); err != nil {
		return StageSubmission{}, err
	}
	written, err := querySubmissions(ctx, tx, w.StageID, entrant, 1)
	if err != nil {
		return StageSubmission{}, err
	}
	return written[0], nil
}
