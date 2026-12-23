package workspace

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
)

// The notices of a Team's work (docs/team-workspace.md "Work
// notifications"): what queues them. work_notice.go sends them.

// NoticeStreams are the notices that are on, one switch a stream.
type NoticeStreams struct {
	// Meetings: a meeting that starts in an hour, and one called off or
	// moved once its people heard of it.
	Meetings bool
	// Minutes: a meeting's minutes published.
	Minutes bool
	// Dues: a task due in a day, and a due that moved.
	Dues bool
	// Polls: a poll opened, and one that closes in a day.
	Polls bool
	// Notices: a notice written.
	Notices bool
	// Digest: the Leaders' week.
	Digest bool
	// Status: the Leaders' status update that is due.
	Status bool
}

// scheduled reports whether a stream needs the notice job.
func (n NoticeStreams) scheduled() bool {
	return n.Meetings || n.Dues || n.Polls || n.Digest || n.Status
}

// NotifyWork turns the streams on or off. Turned on, what was written before
// tells nobody.
func (s *PostgresStore) NotifyWork(on NoticeStreams) { s.streams.Store(&on) }

func (s *PostgresStore) notify() NoticeStreams {
	if on := s.streams.Load(); on != nil {
		return *on
	}
	return NoticeStreams{}
}

// queueWork queues, in tx, the notice of a record just written, TaskNoticeDelay
// later: what is taken back meanwhile tells nobody.
func queueWork(ctx context.Context, tx pgx.Tx, on bool, kind mailoutbox.Kind, ref uuid.UUID) error {
	if !on {
		return nil
	}
	_, err := mailoutbox.EnqueueAfter(ctx, tx, kind, []uuid.UUID{ref}, TaskNoticeDelay)
	return err
}

// effectiveDue is dueOf in SQL (GREATEST leaves a null out).
const effectiveDue = `GREATEST(a.due_at, t.due_at)`

// stillToTell keeps the outbox rows whose next try reads what holds then: not
// one a worker holds, nor one SkyNotify gave no answer to, which it may have
// taken as it was (under the same key it takes no other text).
const stillToTell = `m.done_at IS NULL AND m.claim_token IS NULL AND m.error_code IS DISTINCT FROM '` + mailoutbox.NoAnswer + `'`

// duesBefore reads, in tx, the dues of the assignments where picks before a
// write moves them; nothing while that tells nobody.
func (s *PostgresStore) duesBefore(ctx context.Context, tx pgx.Tx, where string, id uuid.UUID) (map[uuid.UUID]time.Time, error) {
	if !s.notify().Dues {
		return nil, nil
	}
	return dues(ctx, tx, where, id)
}

func dues(ctx context.Context, tx pgx.Tx, where string, arg any) (map[uuid.UUID]time.Time, error) {
	rows, err := tx.Query(ctx, `SELECT a.id, `+effectiveDue+` FROM team_task_assignments a JOIN team_tasks t ON t.id = a.task_id
		WHERE a.user_id IS NOT NULL AND `+where, arg)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]time.Time{}
	var id uuid.UUID
	var due time.Time
	_, err = pgx.ForEachRow(rows, []any{&id, &due}, func() error { out[id] = due; return nil })
	return out, err
}

// queueDueMoves queues, in tx, a notice for each person whose due is no
// longer the one in before, while their work is still to be handed in. Not
// where another notice that will name the new due still waits: the task
// assigned or returned to them, or the due's earlier move. Such a row is
// locked until tx ends, so no worker reads the old due in it meanwhile; one
// that may have gone with it already does not count.
func queueDueMoves(ctx context.Context, tx pgx.Tx, before map[uuid.UUID]time.Time) error {
	if len(before) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, 0, len(before))
	for id := range before {
		ids = append(ids, id)
	}
	now, err := dues(ctx, tx, `a.id = ANY($1::uuid[]) AND a.status IN ('assigned', 'returned') AND NOT a.out_of_scope`, ids)
	if err != nil {
		return err
	}
	ids = slices.DeleteFunc(ids, func(id uuid.UUID) bool {
		due, open := now[id]
		return !open || due.Equal(before[id])
	})
	if len(ids) == 0 {
		return nil
	}
	for _, q := range []string{
		`SELECT m.ref_id FROM mail_outbox m WHERE m.kind IN ('task_assigned', 'task_reviewed') AND m.ref_id = ANY($1::uuid[])
			AND ` + stillToTell + ` ORDER BY m.id FOR UPDATE`,
		`SELECT n.ref_id FROM mail_outbox m JOIN team_work_notices n ON n.id = m.ref_id
			WHERE m.kind = 'team_task_changed' AND n.ref_id = ANY($1::uuid[]) AND ` + stillToTell + ` ORDER BY m.id FOR UPDATE OF m`,
	} {
		rows, err := tx.Query(ctx, q, ids)
		if err != nil {
			return err
		}
		waiting, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		ids = slices.DeleteFunc(ids, func(id uuid.UUID) bool { return slices.Contains(waiting, id) })
	}
	notices, was := make([]uuid.UUID, len(ids)), make([]time.Time, len(ids))
	for i, id := range ids {
		notices[i], was[i] = uuid.New(), before[id]
	}
	if _, err := tx.Exec(ctx, `INSERT INTO team_work_notices (id, kind, ref_id, occasion)
		SELECT n.id, $1, n.ref, n.was FROM unnest($2::uuid[], $3::uuid[], $4::timestamptz[]) AS n(id, ref, was)`,
		string(mailoutbox.KindTeamTaskChanged), notices, ids, was); err != nil {
		return err
	}
	_, err = mailoutbox.EnqueueAfter(ctx, tx, mailoutbox.KindTeamTaskChanged, notices, TaskNoticeDelay)
	return err
}

// dropDueMove settles, in tx, the assignment's waiting notice of a moved due:
// the notice of its return names the due.
func dropDueMove(ctx context.Context, tx pgx.Tx, assignmentID uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE mail_outbox m SET done_at = now(), outcome = 'skipped', error_code = 'superseded'
		FROM team_work_notices n
		WHERE n.id = m.ref_id AND n.ref_id = $1 AND m.kind = 'team_task_changed' AND m.done_at IS NULL AND m.claim_token IS NULL`, assignmentID)
	return err
}

// MeetingChangeLead is how long before its start a meeting called off or
// moved is told, whether it has reminded yet or not. Before that its new
// time's reminder is enough.
const MeetingChangeLead = 24 * time.Hour

// knownMeeting is a meeting as its people know it: when, where, and whether
// it is on. One archived is off.
type knownMeeting struct {
	starts, ends time.Time
	place        string
	off          bool
}

func (k knownMeeting) equal(o knownMeeting) bool {
	return k.off == o.off && (k.off || k.starts.Equal(o.starts) && k.place == o.place)
}

func (k knownMeeting) near(now time.Time) bool { return k.starts.Before(now.Add(MeetingChangeLead)) }

// meetingsBefore reads and locks, in tx, the meetings where picks before a
// write changes them; nothing while that tells nobody.
func (s *PostgresStore) meetingsBefore(ctx context.Context, tx pgx.Tx, where string, args ...any) (map[uuid.UUID]knownMeeting, error) {
	if !s.notify().Meetings {
		return nil, nil
	}
	return knownMeetings(ctx, tx, where, args...)
}

func knownMeetings(ctx context.Context, tx pgx.Tx, where string, args ...any) (map[uuid.UUID]knownMeeting, error) {
	rows, err := tx.Query(ctx, `SELECT m.id, m.starts_at, m.ends_at, m.location, m.status = 'cancelled' OR m.archived_at IS NOT NULL
		FROM team_meetings m WHERE `+where+` ORDER BY m.id FOR UPDATE`, args...)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]knownMeeting{}
	var id uuid.UUID
	var k knownMeeting
	_, err = pgx.ForEachRow(rows, []any{&id, &k.starts, &k.ends, &k.place, &k.off}, func() error { out[id] = k; return nil })
	return out, err
}

// toldMeetings are those of ids whose people were told of them: by the
// reminder, or by a change since. A notice that may have gone counts.
func toldMeetings(ctx context.Context, tx pgx.Tx, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT n.ref_id FROM team_work_notices n JOIN mail_outbox m ON m.ref_id = n.id AND m.kind = n.kind
		WHERE n.kind IN ('team_meeting_reminder', 'team_meeting_changed') AND n.ref_id = ANY($1::uuid[])
		  AND (m.outcome = 'sent' OR m.done_at IS NULL AND NOT (`+stillToTell+`))`, ids)
	if err != nil {
		return nil, err
	}
	var id uuid.UUID
	_, err = pgx.ForEachRow(rows, []any{&id}, func() error { out[id] = true; return nil })
	return out, err
}

// calledOff are those of ids whose people were last told that they are off,
// with the start and place that notice named: what they still know. A notice
// that was skipped told nothing.
func calledOff(ctx context.Context, tx pgx.Tx, ids []uuid.UUID) (map[uuid.UUID]knownMeeting, error) {
	out := map[uuid.UUID]knownMeeting{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT ON (n.ref_id) n.ref_id, n.occasion, n.place,
			COALESCE(m.outcome = 'sent' OR m.done_at IS NULL AND NOT (`+stillToTell+`), false)
		FROM team_work_notices n JOIN mail_outbox m ON m.ref_id = n.id AND m.kind = n.kind
		WHERE n.kind = 'team_meeting_changed' AND n.ref_id = ANY($1::uuid[]) AND m.outcome IS DISTINCT FROM 'skipped'
		ORDER BY n.ref_id, n.created_at DESC`, ids)
	if err != nil {
		return nil, err
	}
	var id uuid.UUID
	var told bool
	k := knownMeeting{off: true}
	_, err = pgx.ForEachRow(rows, []any{&id, &k.starts, &k.place, &told}, func() error {
		if told {
			out[id] = k
		}
		return nil
	})
	return out, err
}

// waitingChanges are those of ids with a change still to be told. Its row is
// locked until tx ends, so no worker takes it meanwhile; read before
// toldMeetings and calledOff, which count one a worker has taken.
func waitingChanges(ctx context.Context, tx pgx.Tx, ids []uuid.UUID) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `SELECT n.ref_id FROM mail_outbox m JOIN team_work_notices n ON n.id = m.ref_id
		WHERE m.kind = 'team_meeting_changed' AND n.ref_id = ANY($1::uuid[]) AND `+stillToTell+` ORDER BY m.id FOR UPDATE OF m`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// heardOf are the meetings of before whose people are to hear that they are
// off: they start within MeetingChangeLead, the people were told of them, or
// a change of them waits to be told.
func heardOf(ctx context.Context, tx pgx.Tx, before map[uuid.UUID]knownMeeting, now time.Time) ([]uuid.UUID, error) {
	ids := slices.Collect(maps.Keys(before))
	waiting, err := waitingChanges(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	told, err := toldMeetings(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	out := []uuid.UUID{}
	for id, was := range before {
		if !was.off && (was.near(now) || told[id] || slices.Contains(waiting, id)) {
			out = append(out, id)
		}
	}
	return out, nil
}

// queueMeetingChanges queues, in tx, a notice for each meeting that is no
// longer as in before: called off, on again, or at another time or place. Only
// of one that starts within MeetingChangeLead, before the change or after it,
// or whose people were told of it; one that is on again, only when they were
// told that it was off, against the start and place they were told then. A
// meeting that had ended tells nobody.
// Not while an earlier change still waits: its notice says what holds when it
// goes, against what people knew before the first of them.
func queueMeetingChanges(ctx context.Context, tx pgx.Tx, before map[uuid.UUID]knownMeeting, now time.Time) error {
	if len(before) == 0 {
		return nil
	}
	ids := slices.Collect(maps.Keys(before))
	after, err := knownMeetings(ctx, tx, `m.id = ANY($1::uuid[])`, ids)
	if err != nil {
		return err
	}
	waiting, err := waitingChanges(ctx, tx, ids)
	if err != nil {
		return err
	}
	told, err := toldMeetings(ctx, tx, ids)
	if err != nil {
		return err
	}
	off, err := calledOff(ctx, tx, slices.DeleteFunc(slices.Clone(ids), func(id uuid.UUID) bool { return !before[id].off }))
	if err != nil {
		return err
	}
	ids = slices.DeleteFunc(ids, func(id uuid.UUID) bool {
		was, is := before[id], after[id]
		if _, there := after[id]; !there || is.equal(was) || slices.Contains(waiting, id) {
			return true
		}
		if was.off {
			_, heard := off[id]
			return !heard || !is.ends.After(now)
		}
		return !was.ends.After(now) || !told[id] && !was.near(now) && !is.near(now)
	})
	notices := make([]uuid.UUID, len(ids))
	for i, id := range ids {
		notices[i] = uuid.New()
		was := before[id]
		if was.off {
			was = off[id]
		}
		if _, err := tx.Exec(ctx, `INSERT INTO team_work_notices (id, kind, ref_id, occasion, place, cancelled) VALUES ($1, $2, $3, $4, $5, $6)`,
			notices[i], string(mailoutbox.KindTeamMeetingChanged), id, was.starts, was.place, was.off); err != nil {
			return err
		}
	}
	_, err = mailoutbox.EnqueueAfter(ctx, tx, mailoutbox.KindTeamMeetingChanged, notices, TaskNoticeDelay)
	return err
}

// meetingChange is a changed meeting's notice: the meeting, as people knew it
// before, and who wrote it last (nil: nobody known).
func (s *PostgresStore) meetingChange(ctx context.Context, id uuid.UUID) (meeting uuid.UUID, was knownMeeting, by *uuid.UUID, err error) {
	err = s.pool.QueryRow(ctx, `SELECT n.ref_id, n.occasion, n.place, n.cancelled, m.updated_by
		FROM team_work_notices n JOIN team_meetings m ON m.id = n.ref_id WHERE n.id = $1`, id).Scan(&meeting, &was.starts, &was.place, &was.off, &by)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return meeting, was, by, err
}

// The notices due at a time are queued noticeHorizon before it, for what
// stands then, and sent if it still does. So a time that is past already when
// a meeting, a poll or a due is written tells nobody, and a core that is away
// for less than the horizon misses none.
const (
	noticeHorizon = 6 * time.Hour
	// MeetingReminderLead is how long before its start a meeting reminds.
	MeetingReminderLead = time.Hour
	// DueSoonLead is how long before a due or a poll's close people are told.
	DueSoonLead = 24 * time.Hour
)

// queueTimed makes the notice of kind for each (ref, at) of source not made
// yet, due lead before at, and answers how many. source answers (ref, at), at
// after $2 and until $3; $1 is now.
func (s *PostgresStore) queueTimed(ctx context.Context, kind mailoutbox.Kind, lead time.Duration, source string, now time.Time) (int, error) {
	return s.queueOnce(ctx, kind, func(at time.Time) time.Time { return at.Add(-lead) }, source,
		now, now.Add(lead), now.Add(lead+noticeHorizon))
}

func (s *PostgresStore) queueOnce(ctx context.Context, kind mailoutbox.Kind, due func(occasion time.Time) time.Time, source string, args ...any) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	// The kind is a constant of ours.
	rows, err := tx.Query(ctx, `INSERT INTO team_work_notices (id, kind, ref_id, occasion, created_at)
		SELECT gen_random_uuid(), '`+string(kind)+`', x.ref, x.at, $1::timestamptz FROM (`+source+`) AS x(ref, at)
		ON CONFLICT DO NOTHING RETURNING id, occasion`, args...)
	if err != nil {
		return 0, err
	}
	var ids []uuid.UUID
	var dues []time.Time
	var id uuid.UUID
	var occasion time.Time
	if _, err := pgx.ForEachRow(rows, []any{&id, &occasion}, func() error {
		ids, dues = append(ids, id), append(dues, due(occasion))
		return nil
	}); err != nil {
		return 0, err
	}
	n, err := mailoutbox.EnqueueEach(ctx, tx, kind, ids, dues)
	if err != nil {
		return 0, err
	}
	return int(n), tx.Commit(ctx)
}

// QueueMeetingReminders queues the reminders of the meetings to come.
func (s *PostgresStore) QueueMeetingReminders(ctx context.Context, now time.Time) (int, error) {
	return s.queueTimed(ctx, mailoutbox.KindTeamMeetingReminder, MeetingReminderLead, `SELECT m.id, m.starts_at FROM team_meetings m
		WHERE m.status IN ('scheduled', 'open') AND m.archived_at IS NULL AND m.starts_at > $2 AND m.starts_at <= $3`, now)
}

// QueueDueSoon queues the notices of the dues to come, one a person.
func (s *PostgresStore) QueueDueSoon(ctx context.Context, now time.Time) (int, error) {
	return s.queueTimed(ctx, mailoutbox.KindTeamTaskDueSoon, DueSoonLead, `SELECT a.id, `+effectiveDue+`
		FROM team_tasks t JOIN team_task_assignments a ON a.task_id = t.id
		WHERE t.status = 'published' AND t.archived_at IS NULL AND a.user_id IS NOT NULL AND NOT a.out_of_scope
		  AND a.status IN ('assigned', 'returned') AND `+effectiveDue+` > $2 AND `+effectiveDue+` <= $3`, now)
}

// QueuePollsClosing queues the notices of the polls about to close.
func (s *PostgresStore) QueuePollsClosing(ctx context.Context, now time.Time) (int, error) {
	return s.queueTimed(ctx, mailoutbox.KindTeamPollClosing, DueSoonLead, `SELECT p.id, p.closes_at FROM team_polls p
		WHERE p.closed_at IS NULL AND p.archived_at IS NULL AND p.closes_at > $2 AND p.closes_at <= $3`, now)
}

// leadersNoticeAt is when a Leaders' notice queued at now goes: a moment
// later, as what is written does (TaskNoticeDelay). A core that starts with
// its switch just turned on queues it at once, while the core it replaces,
// where the stream is off, still works the outbox.
func leadersNoticeAt(now time.Time) func(time.Time) time.Time {
	return func(time.Time) time.Time { return now.Add(TaskNoticeDelay) }
}

// QueueDigests queues the digest of the week that began on monday, one a Team.
func (s *PostgresStore) QueueDigests(ctx context.Context, teams []uuid.UUID, monday, now time.Time) (int, error) {
	return s.queueOnce(ctx, mailoutbox.KindTeamWeeklyDigest, leadersNoticeAt(now),
		`SELECT team, $3::timestamptz FROM unnest($2::uuid[]) AS team`, now, teams, monday)
}

// QueueStatusReminders queues day's reminder of each Team whose last status
// update is StatusReminderDays old, or that has none, and that was not
// reminded in as many days.
func (s *PostgresStore) QueueStatusReminders(ctx context.Context, teams []uuid.UUID, day, now time.Time) (int, error) {
	return s.queueOnce(ctx, mailoutbox.KindTeamStatusReminder, leadersNoticeAt(now),
		`SELECT team, $3::timestamptz FROM unnest($2::uuid[]) AS team
		WHERE NOT EXISTS (SELECT 1 FROM team_status_updates u WHERE u.team_group_id = team AND u.written_at > $4)
		  AND NOT EXISTS (SELECT 1 FROM team_work_notices n WHERE n.kind = 'team_status_reminder' AND n.ref_id = team AND n.occasion > $5)`,
		now, teams, day, now.AddDate(0, 0, -StatusReminderDays), day.AddDate(0, 0, -StatusReminderDays))
}

// workNoticeKept is how long a notice is remembered: far longer than any
// could be told again, or its outbox row is kept.
const workNoticeKept = 60 * 24 * time.Hour

// PruneWorkNotices forgets the notices made workNoticeKept ago.
func (s *PostgresStore) PruneWorkNotices(ctx context.Context, now time.Time) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM team_work_notices WHERE created_at < $1`, now.Add(-workNoticeKept))
	return err
}

// OverdueWorkNotices counts the notices that should have gone
// noticeOverdueAfter ago and still wait.
func (s *PostgresStore) OverdueWorkNotices(ctx context.Context) (int, error) {
	kinds := make([]string, len(mailoutbox.TeamWorkKinds))
	for i, k := range mailoutbox.TeamWorkKinds {
		kinds[i] = string(k)
	}
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM mail_outbox WHERE done_at IS NULL AND kind = ANY($1::text[])
		AND COALESCE(first_tried_at, next_attempt_at) < now() - make_interval(secs => $2)`, kinds, noticeOverdueAfter.Seconds()).Scan(&n)
	return n, err
}

// workNotice is what a notice is about and the time it stands for.
func (s *PostgresStore) workNotice(ctx context.Context, id uuid.UUID) (ref uuid.UUID, occasion time.Time, err error) {
	err = s.pool.QueryRow(ctx, `SELECT ref_id, occasion FROM team_work_notices WHERE id = $1`, id).Scan(&ref, &occasion)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return ref, occasion, err
}

// untoldAfter is how long a core that does not tell a notice (its stream is
// off there, or the Team's workspace closed) leaves it to one that may: longer
// than an update keeps the old core beside the new one, which queues from its
// startup on (docs/health-and-shutdown.md: up to three minutes until it is
// healthy or given up, then the old one's stop within 30 seconds), for two
// replicas one after the other.
const untoldAfter = 10 * time.Minute

// errLeftToAnother leaves a notice waiting: it is tried again.
var errLeftToAnother = errors.New("workspace: the notice is not told here, and too new to give up")

// untold answers a notice this core does not tell: errLeftToAnother while it
// is younger than untoldAfter, then mailoutbox.ErrNothingToSend. Its row of
// team_work_notices goes with it, so its week or day does not count as told
// and is queued again if the stream is turned on in time. ref is the outbox
// row's; one without such a row (what was just written) is settled at once.
func (s *PostgresStore) untold(ctx context.Context, ref uuid.UUID, now time.Time) error {
	var young bool
	if err := s.pool.QueryRow(ctx, `WITH gone AS (DELETE FROM team_work_notices WHERE id = $1 AND created_at <= $2)
		SELECT EXISTS (SELECT 1 FROM team_work_notices WHERE id = $1 AND created_at > $2)`, ref, now.Add(-untoldAfter)).Scan(&young); err != nil {
		return err
	}
	if young {
		return errLeftToAnother
	}
	return mailoutbox.ErrNothingToSend
}

type untoldNotices struct {
	store *PostgresStore
	now   func() time.Time
}

// DeliverMail is mailoutbox.Deliverer: nothing is sent.
func (u untoldNotices) DeliverMail(ctx context.Context, ref uuid.UUID, _ string) error {
	return u.store.untold(ctx, ref, u.now())
}

// Untold settles, unsent, the notices of a stream that is off here (untold).
func (s *PostgresStore) Untold(now func() time.Time) mailoutbox.Deliverer {
	return untoldNotices{store: s, now: now}
}

// noticeMeeting, noticePoll and noticeRecord read a notice's record, archived
// or not, whichever Team's it is.
func (s *PostgresStore) noticeMeeting(ctx context.Context, id uuid.UUID) (Meeting, error) {
	return scanMeeting(s.pool.QueryRow(ctx, `SELECT `+meetingColumns+` FROM team_meetings m WHERE m.id = $1`, id))
}

func (s *PostgresStore) noticePoll(ctx context.Context, id uuid.UUID) (Poll, error) {
	return scanPoll(s.pool.QueryRow(ctx, `SELECT `+pollColumns+` FROM team_polls p WHERE p.id = $1`, id))
}

func (s *PostgresStore) noticeRecord(ctx context.Context, id uuid.UUID) (TeamNotice, error) {
	return scanNotice(s.pool.QueryRow(ctx, `SELECT `+noticeColumns+` FROM team_notices n WHERE n.id = $1`, id))
}

// minutesPublisher is who published a meeting's minutes; nil for nobody
// known. ErrNotFound while they are a draft.
func (s *PostgresStore) minutesPublisher(ctx context.Context, meetingID uuid.UUID) (*uuid.UUID, error) {
	var by *uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT published_by FROM team_meeting_minutes WHERE meeting_id = $1 AND published_at IS NOT NULL`, meetingID).Scan(&by)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return by, err
}
