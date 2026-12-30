package event

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/subjectlock"
)

type PostgresStore struct {
	pool *pgxpool.Pool
	// copyCompetitions copies an Event's Competitions into its copy
	// (CopyCompetitionsWith).
	copyCompetitions CompetitionCopier
	// notifyUpdated queues the change of a published Event's time or place
	// for its Ticket holders (event_update_notifications,
	// docs/event-updated-notification.md) in the transaction that writes
	// it, unless the editor said no. Set at startup, read by every
	// request: atomic.
	notifyUpdated atomic.Bool
	// notifyChanged also queues a change of a published Event's other
	// details (name, description, attendee note, capacity, links) when the
	// editor says to tell (EVENT_CHANGED_NOTIFICATION, event.changed).
	notifyChanged atomic.Bool
	// notifyTickets lets Publish queue a draft's Tickets' Notifications
	// (event.ticket-created) when the publisher asks (NotifyTicketsOnPublish).
	notifyTickets atomic.Bool
	// notifyDoorStaff queues the mail a person added to an Event's door
	// staff gets (DOOR_STAFF_MAIL, docs/door-staff-mail.md) in the write
	// that adds them.
	notifyDoorStaff atomic.Bool
	// notifyCoOrganizers queues the mail of a team or person added to, or
	// removed from, an Event's Co-organizers (co_organizer_notifications,
	// docs/co-organizers.md#mails) in the write of the list. Atomic, as
	// notifyDoorStaff.
	notifyCoOrganizers atomic.Bool
	// notifyStatus queues a Ticket promoted from the waiting list as
	// event.waitlist-promoted (TICKET_STATUS_MAIL, NotifyTicketStatus);
	// off, as the new Ticket's mail while notifyTickets is on.
	notifyStatus atomic.Bool
}

// NotifyTicketStatus turns the ticket status mails (TICKET_STATUS_MAIL,
// docs/event-capacity.md) on or off for the Tickets this store promotes.
func (s *PostgresStore) NotifyTicketStatus(on bool) { s.notifyStatus.Store(on) }

// promotionMail is what a Ticket this store promotes is told by.
func (s *PostgresStore) promotionMail() PromotionMail {
	return PromotionMailFor(s.notifyTickets.Load(), s.notifyStatus.Load())
}

// pointMovedSQL is an update's new point ($25, $26) differing from the
// row's.
const pointMovedSQL = `(location_lat IS DISTINCT FROM $25::double precision OR location_lng IS DISTINCT FROM $26::double precision)`

// mapSettleSQL is how long a point just set waits before its map is drawn:
// a pin moved a few times in the panel is drawn once.
const mapSettleSQL = `interval '1 minute'`

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

var eventCols = `e.id, e.name, e.description, e.location, e.location_lat, e.location_lng, e.location_address, e.owner_team, e.form_url, e.capacity, e.start_date, e.end_date, e.linkedin, ` + activeSQL + `, e.status, e.published_at, e.published_by, e.cancelled_at, e.cancelled_by, e.cancel_reason, e.cancel_notified_at, e.copied_from_event_id, e.ranked, e.prize_info, e.feedback_mode, e.feedback_form_url, e.feedback_form_alias, e.feedback_auto_send, e.registration_closed, e.registration_closes_at, e.registration_closed_at, ` + registrationOpenSQL + `, e.season_id, e.cover_image_id, ` + media.ServedKeySQL("m") + `, ` + media.LinkedImageSQL("m") + `, COALESCE(m.cover_colors, '{}'), e.attendance_rule, e.attendance_ratio, e.attendance_min_count, e.attendance_auto_finalize, e.extra_form_urls, e.mail_list_id, e.archived_at, e.archived_by, e.created_at, e.updated_at, ` +
	servableCountSQL(Files) + `, ` + servableCountSQL(Videos) + `, e.map_media_id, ` + media.ServableKeySQL("mm") + `, ` +
	`e.waitlist_enabled, ` + ticketCountSQL("active") + `, ` + ticketCountSQL("waitlisted") + `, ` +
	`e.entry_mode, ` + LiveSessionsSQL + `, e.external_registration_url, e.attendance_welcome_mail, e.attendance_recorded_mail, e.attendee_note, e.form_responses_auto_ticket, ` +
	`e.theme, e.ticket_accent_color, ` + media.LinkedImageSQL("etm") + `, e.ticket_note, e.attendance_summary_mail`

// ticketCountSQL counts the Event's Tickets of status: a subquery on the
// index of the Event's Tickets by status (docs/event-capacity.md).
func ticketCountSQL(status string) string {
	return `(SELECT count(*) FROM tickets tc WHERE tc.event_id = e.id AND tc.status = '` + status + `')`
}

// servableCountSQL counts the Event's items of the list anyone can see: a
// subquery of the query that reads the Event, so a list of Events costs no
// query more for them. An item is seen when its Media is current (as in
// the gallery) and can be served (media.ServableSQL).
func servableCountSQL(list MediaList) string {
	return `(SELECT count(*) FROM ` + list.table() + ` linked JOIN media lm ON lm.id = linked.media_id AND lm.deleted_at IS NULL
		WHERE linked.event_id = e.id AND ` + media.ServableSQL("lm") + `)`
}

const eventFrom = `events e LEFT JOIN media m ON m.id = e.cover_image_id AND m.deleted_at IS NULL
	LEFT JOIN media mm ON mm.id = e.map_media_id AND mm.deleted_at IS NULL
	LEFT JOIN event_ticket_images eti ON eti.event_id = e.id AND eti.source = 'upload'
	LEFT JOIN media etm ON etm.id = eti.media_id AND etm.deleted_at IS NULL`

func (s *PostgresStore) List(ctx context.Context, ownerTeam string, activeOnly bool) ([]Event, error) {
	return s.list(ctx, ownerTeam, "", activeOnly, false, lifecycle.CurrentOnly)
}

func (s *PostgresStore) ListIncludingDrafts(ctx context.Context, ownerTeam string) ([]Event, error) {
	return s.list(ctx, ownerTeam, "", false, true, lifecycle.CurrentOnly)
}

func (s *PostgresStore) ListLifecycle(ctx context.Context, ownerTeam string, visibility lifecycle.Visibility) ([]Event, error) {
	return s.list(ctx, ownerTeam, "", false, true, visibility)
}

func (s *PostgresStore) ListTeam(ctx context.Context, team string, activeOnly, drafts bool) ([]Event, error) {
	return s.list(ctx, "", team, activeOnly, drafts, lifecycle.CurrentOnly)
}

// teamListSQL is an Event team $n names as its Owner team or as one of its
// Co-organizer teams shown outside the panel (ListTeam): a helper team's
// row never matches.
func teamListSQL(n int) string {
	arg := fmt.Sprintf("$%d", n)
	return `(e.owner_team = ` + arg + ` OR EXISTS (SELECT 1 FROM event_co_organizers lc
		WHERE lc.event_id = e.id AND lc.team_code = ` + arg + ` AND lc.visibility = 'co_organizer'))`
}

func (s *PostgresStore) list(ctx context.Context, ownerTeam, team string, activeOnly, drafts bool, visibility lifecycle.Visibility) ([]Event, error) {
	q := `SELECT ` + eventCols + ` FROM ` + eventFrom
	args := []any{}
	where := make([]string, 0, 4)
	if condition := visibility.SQLCondition("e.archived_at"); condition != "" {
		where = append(where, condition)
	}
	if !drafts {
		where = append(where, notDraftSQL)
	}
	if ownerTeam != "" {
		args = append(args, ownerTeam)
		where = append(where, fmt.Sprintf(`e.owner_team = $%d`, len(args)))
	}
	if team != "" {
		args = append(args, team)
		where = append(where, teamListSQL(len(args)))
	}
	if activeOnly {
		where = append(where, activeSQL)
	}
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, ` AND `)
	}
	q += ` ORDER BY e.start_date NULLS LAST, e.created_at`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	return s.scanListed(ctx, rows)
}

// scanListed reads the Events of a list query, then every listed Event's
// gallery and door staff (withGalleriesAndDoorStaff).
func (s *PostgresStore) scanListed(ctx context.Context, rows pgx.Rows) ([]Event, error) {
	defer rows.Close()
	out := make([]Event, 0)
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := s.withGalleriesAndDoorStaff(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *PostgresStore) Get(ctx context.Context, id uuid.UUID) (Event, error) {
	return s.get(ctx, id, false)
}

func (s *PostgresStore) GetIncludingArchived(ctx context.Context, id uuid.UUID) (Event, error) {
	return s.get(ctx, id, true)
}

func (s *PostgresStore) get(ctx context.Context, id uuid.UUID, includeArchived bool) (Event, error) {
	q := `SELECT ` + eventCols + ` FROM ` + eventFrom + ` WHERE e.id = $1`
	if !includeArchived {
		q += ` AND e.archived_at IS NULL`
	}
	e, err := scanEvent(s.pool.QueryRow(ctx, q, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Event{}, ErrNotFound
	}
	if err != nil {
		return e, err
	}
	events := []Event{e}
	if err := s.withGalleriesAndDoorStaff(ctx, events); err != nil {
		return Event{}, err
	}
	return events[0], nil
}

// ListFiles reads the Event's files and videos, in one query, each in its
// organizers' order. An item whose Media was archived is left out, as in
// the gallery; one that cannot be served (media.ServableSQL: private,
// being purged, waiting for its malware scan or rejected by it) has no
// address, and only a rejected one its scan result. A video comes with its
// uploaded poster's Media and its frame's (MediaList.posterSQL), in the same
// query: an archived one is none, and one that cannot be served has no
// address.
func (s *PostgresStore) ListFiles(ctx context.Context, eventID uuid.UUID) ([]MediaItem, []MediaItem, error) {
	lists := Event{Files: make([]MediaItem, 0), Videos: make([]MediaItem, 0)}
	selects := make([]string, 0, 2)
	for _, list := range mediaLists {
		poster, posterJoin := list.posterSQL()
		selects = append(selects, `SELECT '`+string(list)+`' AS list, m.id, m.file_name, m.file_type, m.file_size, m.status,
			CASE WHEN m.status = '`+string(media.StatusRejected)+`' THEN COALESCE(m.scan_result, '') ELSE '' END,
			COALESCE(`+media.ServableKeySQL("m")+`, ''), `+poster+`,
			linked.order_index, linked.added_at
		FROM `+list.table()+` linked
		JOIN media m ON m.id = linked.media_id AND m.deleted_at IS NULL`+posterJoin+`
		WHERE linked.event_id = $1`)
	}
	rows, err := s.pool.Query(ctx, strings.Join(selects, "\n\t\tUNION ALL ")+`
		ORDER BY list, order_index, added_at, id`, eventID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var list MediaList
		var item MediaItem
		var poster, frame linkedPoster
		var posterID, frameID *uuid.UUID
		var order int
		var added time.Time
		if err := rows.Scan(&list, &item.ID, &item.Name, &item.Type, &item.Size, &item.Status, &item.ScanResult, &item.URL,
			&posterID, &poster.key, &poster.image, &frameID, &frame.key, &frame.image, &order, &added); err != nil {
			return nil, nil, err
		}
		if posterID != nil {
			poster.id = *posterID
			item.poster = &poster
		}
		if frameID != nil {
			frame.id = *frameID
			item.frame = &frame
		}
		lists = lists.withList(list, append(lists.list(list), item))
	}
	return lists.Files, lists.Videos, rows.Err()
}

// lockForFiles locks the current Event's row while one of its lists
// changes, so that the lists of one Event change one at a time: two
// organizers' additions take places one after the other, and an order is
// checked against the list it rewrites. It takes the lock an Event's update
// takes, which a link's foreign key check does not wait for.
func lockForFiles(ctx context.Context, tx pgx.Tx, eventID uuid.UUID) error {
	var locked uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM events WHERE id = $1 AND archived_at IS NULL FOR NO KEY UPDATE`, eventID).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func (s *PostgresStore) AddFiles(ctx context.Context, eventID uuid.UUID, list MediaList, ids []uuid.UUID) (Event, error) {
	if !list.known() {
		return Event{}, ErrInvalid
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Event{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockForFiles(ctx, tx, eventID); err != nil {
		return Event{}, err
	}
	// One statement: its trigger writes every new link's Media attachment,
	// and one Media that cannot be linked refuses them all.
	_, err = tx.Exec(ctx, `
		INSERT INTO `+list.table()+` (event_id, media_id, order_index)
		SELECT $1, added.media_id, COALESCE((SELECT max(order_index) FROM `+list.table()+` WHERE event_id = $1), 0) + added.n
		FROM unnest($2::uuid[]) WITH ORDINALITY AS added (media_id, n)
		WHERE added.media_id <> $3
		ON CONFLICT (event_id, media_id) DO NOTHING`, eventID, ids, uuid.Nil)
	if refusal, ok := media.DatabaseLinkRefusal(err); ok {
		return Event{}, refusal
	}
	if err != nil {
		return Event{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Event{}, err
	}
	return s.Get(ctx, eventID)
}

func (s *PostgresStore) Create(ctx context.Context, e Event) (Event, error) {
	if e.ID == uuid.Nil {
		e.ID = uuid.New()
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Event{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockFormPlaces(ctx, tx, e.formGuard); err != nil {
		return Event{}, err
	}
	if e.Status == "" {
		e.Status = StatusPublished
	}
	// active is derived (ADR 0066), never stored. published_by names the
	// actor only when they have an account row: the attribution never
	// fails a create, and the row's guard still refuses one being erased.
	_, err = tx.Exec(ctx, `
		INSERT INTO events (
			id, name, description, location, owner_team, form_url, capacity,
			start_date, end_date, linkedin, ranked, prize_info, season_id, cover_image_id,
			attendance_rule, attendance_ratio, extra_form_urls,
			status, published_at, published_by, registration_closed, registration_closes_at, registration_closed_at,
			feedback_mode, feedback_form_url, feedback_form_alias, feedback_auto_send,
			location_lat, location_lng, location_address, map_retry_at, attendance_min_count,
			attendance_auto_finalize, waitlist_enabled, entry_mode, external_registration_url,
			attendance_welcome_mail, attendance_recorded_mail, attendee_note, form_responses_auto_ticket,
			theme, ticket_accent_color, ticket_note, attendance_summary_mail
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,
			$18,
			CASE WHEN $18 = 'published' THEN now() END,
			CASE WHEN $18 = 'published' THEN (SELECT id FROM users WHERE id = $19) END,
			$20::boolean, $21, CASE WHEN $20::boolean THEN now() END,
			$22, $23, $24, $25,
			$26, $27, $28, CASE WHEN $26::double precision IS NOT NULL THEN now() + `+mapSettleSQL+` END, $29,
			$30, COALESCE($31::boolean, true), $32, $33,
			COALESCE($34::boolean, true), COALESCE($35::boolean, true), COALESCE($36::text, ''), COALESCE($37::boolean, true),
			$38, $39, COALESCE($40::text, ''), COALESCE($41::boolean, true))`,
		e.ID, e.Name, e.Description, e.Location, e.OwnerTeam, e.FormURL, e.Capacity,
		e.StartDate, e.EndDate, e.Linkedin, e.Ranked, e.PrizeInfo, e.SeasonID, e.CoverImageID,
		attendanceRule(e.AttendanceRule), e.AttendanceRatio, extraFormBytes(e),
		string(e.Status), e.PublishedBy, e.RegistrationClosed, e.RegistrationClosesAt,
		string(feedbackMode(e.FeedbackMode)), e.FeedbackFormURL, e.FeedbackFormAlias, e.FeedbackAutoSend,
		e.LocationLat, e.LocationLng, e.LocationAddress, e.AttendanceMinCount, e.AttendanceAutoFinalize, e.WaitlistEnabled,
		e.EntryMode, e.ExternalRegistrationURL, e.AttendanceWelcomeMail, e.AttendanceRecordedMail, e.AttendeeNote, e.FormResponsesAutoTicket,
		e.Theme, e.TicketAccentColor, e.TicketNote, e.AttendanceSummaryMail)
	if refusal, ok := media.DatabaseLinkRefusal(err); ok {
		return Event{}, refusal
	}
	if subjectlock.IsInactiveAccountReference(err) {
		return Event{}, ErrForbidden
	}
	if err != nil {
		return Event{}, err
	}
	if err := s.replaceDoorStaff(ctx, tx, e.ID, e.DoorStaffIDs); err != nil {
		return Event{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Event{}, err
	}
	return s.Get(ctx, e.ID)
}

// lockEventWrites takes the lock a write of events takes, for a tx that holds
// an Event's row before it writes. An account's erasure locks the table against
// writes and then the Events the person published, cancelled or archived:
// whoever had one of those rows and only then came to write would wait for the
// erasure, and the erasure for them.
func lockEventWrites(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `LOCK TABLE events IN ROW EXCLUSIVE MODE`)
	return err
}

func (s *PostgresStore) Update(ctx context.Context, e Event) (Event, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Event{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockFormPlaces(ctx, tx, e.formGuard); err != nil {
		return Event{}, err
	}
	if err := lockEventWrites(ctx, tx); err != nil {
		return Event{}, err
	}
	// Read always: the editor's answer about telling the Ticket holders is
	// recorded while the Notification is off too.
	before, err := readUpdateBefore(ctx, tx, e.ID)
	if err != nil {
		return Event{}, err
	}
	if before != nil && e.readUpdatedAt != nil && !before.updatedAt.Equal(*e.readUpdatedAt) {
		return Event{}, ErrChanged
	}
	tag, err := tx.Exec(ctx, `
		UPDATE events SET
			name = $2, description = $3, location = $4, owner_team = $5, form_url = $6,
			capacity = $7, start_date = $8, end_date = $9, linkedin = $10,
			ranked = $11, prize_info = $12, season_id = $13, cover_image_id = $14,
			attendance_rule = $15, attendance_ratio = $16, extra_form_urls = $17,
			-- registration_closed_at is when applying was closed by hand:
			-- set when the flag turns on, kept while it stays on, cleared
			-- when it turns off (the right-hand flag is the row's before).
			registration_closed_at = CASE
				WHEN $18::boolean AND NOT registration_closed THEN now()
				WHEN $18::boolean THEN registration_closed_at
			END,
			registration_closed = $18::boolean, registration_closes_at = $19,
			cancel_reason = CASE WHEN $20::text IS NOT NULL AND status = 'cancelled' THEN $20::text ELSE cancel_reason END,
			feedback_mode = $21, feedback_form_url = $22, feedback_form_alias = $23, feedback_auto_send = $24,
			location_lat = $25, location_lng = $26, location_address = $27,
			attendance_min_count = $28, attendance_auto_finalize = $29,
			waitlist_enabled = COALESCE($30::boolean, waitlist_enabled),
			entry_mode = $31,
			external_registration_url = $32,
			attendance_welcome_mail = COALESCE($33::boolean, attendance_welcome_mail),
			attendance_recorded_mail = COALESCE($34::boolean, attendance_recorded_mail),
			attendee_note = COALESCE($35::text, attendee_note),
			form_responses_auto_ticket = COALESCE($36::boolean, form_responses_auto_ticket),
			theme = $37, ticket_accent_color = $38,
			ticket_note = COALESCE($39::text, ticket_note),
			attendance_summary_mail = COALESCE($40::boolean, attendance_summary_mail),
			-- A new point clears the map drawn of the old one and its tries;
			-- the worker draws another once the point has settled
			-- (docs/event-map.md). The right-hand columns are the row's
			-- before.
			map_media_id = CASE WHEN `+pointMovedSQL+` THEN NULL ELSE map_media_id END,
			map_state = CASE WHEN `+pointMovedSQL+` THEN NULL ELSE map_state END,
			map_attempts = CASE WHEN `+pointMovedSQL+` THEN 0 ELSE map_attempts END,
			map_retry_at = CASE WHEN `+pointMovedSQL+` THEN now() + `+mapSettleSQL+` ELSE map_retry_at END,
			map_claim_id = CASE WHEN `+pointMovedSQL+` THEN NULL ELSE map_claim_id END,
			map_claimed_until = CASE WHEN `+pointMovedSQL+` THEN NULL ELSE map_claimed_until END,
			updated_at = now()
		WHERE id = $1 AND archived_at IS NULL`,
		e.ID, e.Name, e.Description, e.Location, e.OwnerTeam, e.FormURL, e.Capacity,
		e.StartDate, e.EndDate, e.Linkedin, e.Ranked, e.PrizeInfo, e.SeasonID, e.CoverImageID,
		attendanceRule(e.AttendanceRule), e.AttendanceRatio, extraFormBytes(e),
		e.RegistrationClosed, e.RegistrationClosesAt, sentCancelReason(e),
		string(feedbackMode(e.FeedbackMode)), e.FeedbackFormURL, e.FeedbackFormAlias, e.FeedbackAutoSend,
		e.LocationLat, e.LocationLng, e.LocationAddress, e.AttendanceMinCount, e.AttendanceAutoFinalize, e.WaitlistEnabled,
		e.EntryMode, e.ExternalRegistrationURL, e.AttendanceWelcomeMail, e.AttendanceRecordedMail, e.AttendeeNote, e.FormResponsesAutoTicket,
		e.Theme, e.TicketAccentColor, e.TicketNote, e.AttendanceSummaryMail)
	if refusal, ok := media.DatabaseLinkRefusal(err); ok {
		return Event{}, refusal
	}
	if err != nil {
		return Event{}, err
	}
	if tag.RowsAffected() == 0 {
		return Event{}, ErrNotFound
	}
	// The Unticketed respondents of a form the Event let go go with it, in
	// the same transaction (docs/form-respondents.md).
	for _, table := range []string{"event_form_respondents", "event_form_collect_counts"} {
		if _, err := tx.Exec(ctx, `
			DELETE FROM `+table+` WHERE event_id = $1 AND NOT (form_id = ANY($2::uuid[]))`,
			e.ID, ApplicationFormIDs(e)); err != nil {
			return Event{}, err
		}
	}
	// The Event's template follows its Owner team, in the same
	// transaction (docs/certificate-event-templates.md#copy-and-team-change).
	if _, err := tx.Exec(ctx, `UPDATE certificate_templates SET owner_team = upper(btrim($2))
		WHERE event_id = $1 AND owner_team IS DISTINCT FROM upper(btrim($2))`, e.ID, e.OwnerTeam); err != nil {
		return Event{}, err
	}
	if err := s.noticeChanges(ctx, tx, e, before); err != nil {
		return Event{}, err
	}
	// A larger capacity, none, or the waiting list turned on frees places:
	// the waiting list moves in the same transaction, under the row lock
	// the UPDATE took (docs/event-capacity.md).
	if _, err := PromoteWaitlist(ctx, tx, e.ID, s.promotionMail()); err != nil {
		return Event{}, err
	}
	if err := s.replaceDoorStaff(ctx, tx, e.ID, e.DoorStaffIDs); err != nil {
		return Event{}, err
	}
	// A Co-organizer team that becomes the Owner team leaves the list.
	if err := dropOwnerCoOrganizer(ctx, tx, e.ID, e.OwnerTeam); err != nil {
		return Event{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Event{}, err
	}
	return s.Get(ctx, e.ID)
}

func (s *PostgresStore) Archive(ctx context.Context, id uuid.UUID, actorID *uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE events
		SET archived_at = COALESCE(archived_at, now()),
			archived_by = CASE WHEN archived_at IS NULL THEN $2 ELSE archived_by END,
			updated_at = CASE WHEN archived_at IS NULL THEN now() ELSE updated_at END
		WHERE id = $1`, id, actorID)
	if err != nil {
		if subjectlock.IsInactiveAccountReference(err) {
			return ErrForbidden
		}
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) ArchiveDraft(ctx context.Context, id uuid.UUID, actorID *uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE events
		SET archived_at = COALESCE(archived_at, now()),
			archived_by = CASE WHEN archived_at IS NULL THEN $2 ELSE archived_by END,
			updated_at = CASE WHEN archived_at IS NULL THEN now() ELSE updated_at END
		WHERE id = $1 AND (status = 'draft' OR archived_at IS NOT NULL)`, id, actorID)
	if err != nil {
		if subjectlock.IsInactiveAccountReference(err) {
			return ErrForbidden
		}
		return err
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM events WHERE id = $1)`, id).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrNotDraft
	}
	return ErrNotFound
}

func (s *PostgresStore) Restore(ctx context.Context, id uuid.UUID, guard *formGuard) error {
	_, err := withFormGuard(ctx, s, guard, func(q querier) (struct{}, error) {
		var restored uuid.UUID
		err := q.QueryRow(ctx, `
			UPDATE events
			SET archived_at = NULL,
				archived_by = NULL,
				updated_at = CASE WHEN archived_at IS NOT NULL THEN now() ELSE updated_at END
			WHERE id = $1
			RETURNING id`, id).Scan(&restored)
		if errors.Is(err, pgx.ErrNoRows) {
			return struct{}{}, ErrNotFound
		}
		return struct{}{}, err
	})
	return err
}

func (s *PostgresStore) AddImages(ctx context.Context, eventID uuid.UUID, ids []uuid.UUID) (Event, error) {
	if _, err := s.Get(ctx, eventID); err != nil {
		return Event{}, err
	}
	for _, id := range ids {
		if id == uuid.Nil {
			continue
		}
		if _, err := s.pool.Exec(ctx, `
			INSERT INTO event_images (event_id, media_id) VALUES ($1, $2)
			ON CONFLICT DO NOTHING
		`, eventID, id); err != nil {
			if refusal, ok := media.DatabaseLinkRefusal(err); ok {
				return Event{}, refusal
			}
			return Event{}, err
		}
	}
	return s.Get(ctx, eventID)
}

func (s *PostgresStore) RemoveImages(ctx context.Context, eventID uuid.UUID, ids []uuid.UUID) (Event, error) {
	if _, err := s.Get(ctx, eventID); err != nil {
		return Event{}, err
	}
	for _, id := range ids {
		tag, err := s.pool.Exec(ctx, `DELETE FROM event_images WHERE event_id = $1 AND media_id = $2`, eventID, id)
		if err != nil {
			return Event{}, err
		}
		if tag.RowsAffected() == 0 {
			return Event{}, ErrNotFound
		}
	}
	return s.Get(ctx, eventID)
}

func (s *PostgresStore) RemoveFiles(ctx context.Context, eventID uuid.UUID, list MediaList, ids []uuid.UUID) (Event, error) {
	if !list.known() {
		return Event{}, ErrInvalid
	}
	gone := distinctIDs(ids)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Event{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockForFiles(ctx, tx, eventID); err != nil {
		return Event{}, err
	}
	// One statement: its trigger removes the links' Media attachments, and
	// the Media whose last one goes are detached.
	tag, err := tx.Exec(ctx, `DELETE FROM `+list.table()+` WHERE event_id = $1 AND media_id = ANY ($2)`, eventID, gone)
	if err != nil {
		return Event{}, err
	}
	if tag.RowsAffected() != int64(len(gone)) {
		return Event{}, ErrNotFound
	}
	if err := tx.Commit(ctx); err != nil {
		return Event{}, err
	}
	return s.Get(ctx, eventID)
}

func (s *PostgresStore) OrderFiles(ctx context.Context, eventID uuid.UUID, list MediaList, ids []uuid.UUID) (Event, error) {
	if !list.known() || len(distinctIDs(ids)) != len(ids) {
		return Event{}, ErrInvalid
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Event{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockForFiles(ctx, tx, eventID); err != nil {
		return Event{}, err
	}
	// The list as its answers show it: an item whose Media was archived is
	// not in it, and keeps its place.
	rows, err := tx.Query(ctx, `SELECT linked.media_id FROM `+list.table()+` linked
		JOIN media m ON m.id = linked.media_id AND m.deleted_at IS NULL
		WHERE linked.event_id = $1`, eventID)
	if err != nil {
		return Event{}, err
	}
	listed, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return Event{}, err
	}
	if len(listed) != len(ids) || slices.ContainsFunc(ids, func(id uuid.UUID) bool { return !slices.Contains(listed, id) }) {
		return Event{}, ErrConflict
	}
	if _, err := tx.Exec(ctx, `
		UPDATE `+list.table()+` linked SET order_index = wanted.n
		FROM unnest($2::uuid[]) WITH ORDINALITY AS wanted (media_id, n)
		WHERE linked.event_id = $1 AND linked.media_id = wanted.media_id`, eventID, ids); err != nil {
		return Event{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Event{}, err
	}
	return s.Get(ctx, eventID)
}

// SetVideoPoster links the poster Media to the Event's video, in place of
// the one it had, or clears it (nil). Under the Event's lock it first reads
// the video's poster: a poster is written only while it is still was, the
// one the caller decided its checks against (ErrConflict otherwise). The
// video's row is written in one statement: its trigger writes the new
// poster's Media attachment, checked as every new link is, and removes the
// old one's unless another video of the Event still shows it.
func (s *PostgresStore) SetVideoPoster(ctx context.Context, eventID, videoID uuid.UUID, posterID, was *uuid.UUID) (Event, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Event{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockForFiles(ctx, tx, eventID); err != nil {
		return Event{}, err
	}
	// The video as the list shows it: one whose Media was archived is not
	// in it.
	var current *uuid.UUID
	err = tx.QueryRow(ctx, `SELECT linked.poster_media_id FROM event_videos linked
		JOIN media m ON m.id = linked.media_id AND m.deleted_at IS NULL
		WHERE linked.event_id = $1 AND linked.media_id = $2`, eventID, videoID).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return Event{}, ErrNotFound
	}
	if err != nil {
		return Event{}, err
	}
	if posterID != nil && !sameID(current, was) {
		return Event{}, ErrConflict
	}
	_, err = tx.Exec(ctx, `UPDATE event_videos SET poster_media_id = $3 WHERE event_id = $1 AND media_id = $2`, eventID, videoID, posterID)
	if refusal, ok := media.DatabaseLinkRefusal(err); ok {
		return Event{}, refusal
	}
	if err != nil {
		return Event{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Event{}, err
	}
	return s.Get(ctx, eventID)
}

// distinctIDs are the ids, each once, in their first order.
func distinctIDs(ids []uuid.UUID) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func (s *PostgresStore) TeamsUsingMedia(ctx context.Context, mediaID, except uuid.UUID) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT e.owner_team
		FROM events e
		WHERE e.id <> $2
		  AND (e.cover_image_id = $1 OR EXISTS (
			SELECT 1 FROM event_images ei WHERE ei.event_id = e.id AND ei.media_id = $1
		  ) OR EXISTS (
			SELECT 1 FROM event_files ef WHERE ef.event_id = e.id AND ef.media_id = $1
		  ) OR EXISTS (
			SELECT 1 FROM event_videos ev WHERE ev.event_id = e.id AND (ev.media_id = $1 OR ev.poster_media_id = $1)
		  ) OR EXISTS (
			SELECT 1 FROM event_ticket_images eti WHERE eti.event_id = e.id AND eti.media_id = $1
		  ))
	`, mediaID, except)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	teams := make([]string, 0)
	for rows.Next() {
		var team string
		if err := rows.Scan(&team); err != nil {
			return nil, err
		}
		teams = append(teams, team)
	}
	return teams, rows.Err()
}

// withGalleriesAndDoorStaff reads the gallery images, door staff and
// Co-organizers of every Event, in one query each whatever the number of
// Events: a gallery image comes with the Media it is (media.LinkedImageSQL),
// so its sizes need no query either. Every Event gets empty gallery and door
// staff lists, never nil ones; its Co-organizer lists stay nil for none.
func (s *PostgresStore) withGalleriesAndDoorStaff(ctx context.Context, events []Event) error {
	if len(events) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, len(events))
	byID := make(map[uuid.UUID]int, len(events))
	for i := range events {
		ids[i] = events[i].ID
		byID[events[i].ID] = i
		events[i].Images = make([]GalleryImage, 0)
		events[i].ImageURLs = make([]string, 0)
		events[i].DoorStaffIDs = make([]uuid.UUID, 0)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT ei.event_id, m.id, COALESCE(`+media.ServedKeySQL("m")+`, ''), `+media.LinkedImageSQL("m")+`
		FROM event_images ei
		JOIN media m ON m.id = ei.media_id AND m.deleted_at IS NULL
		WHERE ei.event_id = ANY($1)
		ORDER BY m.created_at, m.id
	`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var eventID uuid.UUID
		var im GalleryImage
		if err := rows.Scan(&eventID, &im.ID, &im.URL, &im.image); err != nil {
			return err
		}
		e := &events[byID[eventID]]
		e.Images = append(e.Images, im)
		if im.URL != "" {
			e.ImageURLs = append(e.ImageURLs, im.URL)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	// The door staff and the Co-organizers in one query, a list costs no
	// more queries for them (coOrganizersSQL).
	people, err := s.pool.Query(ctx, `
		SELECT event_id, false, NULL::text, user_id, NULL::text, NULL::text
		FROM event_door_staff WHERE event_id = ANY($1)
		UNION ALL `+coOrganizersSQL+`
		ORDER BY 1, 2, 3 NULLS LAST, 4`, ids)
	if err != nil {
		return err
	}
	defer people.Close()
	for people.Next() {
		var eventID uuid.UUID
		var coOrganizer bool
		var code, management, visibility *string
		var userID *uuid.UUID
		if err := people.Scan(&eventID, &coOrganizer, &code, &userID, &management, &visibility); err != nil {
			return err
		}
		e := &events[byID[eventID]]
		switch {
		case coOrganizer:
			e.addCoOrganizer(code, userID, management, visibility)
		case userID != nil:
			e.DoorStaffIDs = append(e.DoorStaffIDs, *userID)
		}
	}
	return people.Err()
}

// replaceDoorStaff makes ids the Event's door staff: who is not among them
// goes, who is new is inserted and told. Who stays is not written again, so
// the account guard (a BEFORE INSERT trigger) looks at the new ones alone and
// a person whose account is being erased does not refuse the Event's other
// changes. A new person with no active account is a *DoorStaffError.
func (s *PostgresStore) replaceDoorStaff(ctx context.Context, tx pgx.Tx, eventID uuid.UUID, ids []uuid.UUID) error {
	if ids == nil {
		ids = []uuid.UUID{}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM event_door_staff WHERE event_id = $1 AND NOT (user_id = ANY($2::uuid[]))`, eventID, ids); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT user_id FROM event_door_staff WHERE event_id = $1`, eventID)
	if err != nil {
		return err
	}
	kept, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	added := addedDoorStaff(ids, kept)
	for _, id := range added {
		if _, err := tx.Exec(ctx, `INSERT INTO event_door_staff (event_id, user_id) VALUES ($1, $2)`, eventID, id); err != nil {
			if subjectlock.IsInactiveAccountReference(err) {
				return &DoorStaffError{ID: id}
			}
			return err
		}
	}
	return s.queueDoorStaffMail(ctx, tx, eventID, added)
}

func (s *PostgresStore) GetDay(ctx context.Context, id uuid.UUID) (Day, error) {
	return s.getDay(ctx, id, false)
}

func (s *PostgresStore) GetDayIncludingArchived(ctx context.Context, id uuid.UUID) (Day, error) {
	return s.getDay(ctx, id, true)
}

const dayCols = `id, event_id, name, start_date, end_date, archived_at, archived_by`

func (s *PostgresStore) getDay(ctx context.Context, id uuid.UUID, includeArchived bool) (Day, error) {
	var d Day
	q := `SELECT ` + dayCols + ` FROM event_days WHERE id = $1`
	if !includeArchived {
		q += ` AND archived_at IS NULL
			AND EXISTS (
				SELECT 1 FROM events
				WHERE events.id = event_days.event_id AND events.archived_at IS NULL
			)`
	}
	err := s.pool.QueryRow(ctx, q, id).Scan(&d.ID, &d.EventID, &d.Name, &d.StartDate, &d.EndDate, &d.ArchivedAt, &d.ArchivedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return Day{}, ErrNotFound
	}
	return d, err
}

func (s *PostgresStore) CreateDay(ctx context.Context, d Day) (Day, error) {
	if d.ID == uuid.Nil {
		d.ID = uuid.New()
	}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO event_days (id, event_id, name, start_date, end_date)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING `+dayCols+`
	`, d.ID, d.EventID, d.Name, d.StartDate, d.EndDate).Scan(&d.ID, &d.EventID, &d.Name, &d.StartDate, &d.EndDate, &d.ArchivedAt, &d.ArchivedBy)
	return d, err
}

func (s *PostgresStore) ListDays(ctx context.Context, eventID uuid.UUID) ([]Day, error) {
	return s.listDays(ctx, eventID, lifecycle.CurrentOnly, true)
}

func (s *PostgresStore) ListDaysLifecycle(ctx context.Context, eventID uuid.UUID, visibility lifecycle.Visibility) ([]Day, error) {
	return s.listDays(ctx, eventID, visibility, false)
}

func (s *PostgresStore) listDays(ctx context.Context, eventID uuid.UUID, visibility lifecycle.Visibility, requireCurrentParent bool) ([]Day, error) {
	q := `SELECT ` + dayCols + ` FROM event_days WHERE event_id = $1`
	if condition := visibility.SQLCondition("archived_at"); condition != "" {
		q += ` AND ` + condition
	}
	if requireCurrentParent {
		q += ` AND EXISTS (
			SELECT 1 FROM events
			WHERE events.id = event_days.event_id AND events.archived_at IS NULL
		)`
	}
	q += ` ORDER BY start_date NULLS LAST`
	rows, err := s.pool.Query(ctx, q, eventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Day, 0)
	for rows.Next() {
		var d Day
		if err := rows.Scan(&d.ID, &d.EventID, &d.Name, &d.StartDate, &d.EndDate, &d.ArchivedAt, &d.ArchivedBy); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpdateDay(ctx context.Context, d Day) (Day, error) {
	err := s.pool.QueryRow(ctx, `
		UPDATE event_days SET name = $2, start_date = $3, end_date = $4, updated_at = now()
		WHERE id = $1 AND archived_at IS NULL
		RETURNING `+dayCols+`
	`, d.ID, d.Name, d.StartDate, d.EndDate).Scan(&d.ID, &d.EventID, &d.Name, &d.StartDate, &d.EndDate, &d.ArchivedAt, &d.ArchivedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return Day{}, ErrNotFound
	}
	return d, err
}

func (s *PostgresStore) ArchiveDay(ctx context.Context, id uuid.UUID, actorID *uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE event_days
		SET archived_at = COALESCE(archived_at, now()),
			archived_by = CASE WHEN archived_at IS NULL THEN $2 ELSE archived_by END,
			updated_at = CASE WHEN archived_at IS NULL THEN now() ELSE updated_at END
		WHERE id = $1`, id, actorID)
	if err != nil {
		if subjectlock.IsInactiveAccountReference(err) {
			return ErrForbidden
		}
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) RestoreDay(ctx context.Context, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE event_days
		SET archived_at = NULL,
			archived_by = NULL,
			updated_at = CASE WHEN archived_at IS NOT NULL THEN now() ELSE updated_at END
		WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) ListBySeason(ctx context.Context, seasonID uuid.UUID) ([]Event, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+eventCols+` FROM `+eventFrom+` WHERE e.season_id = $1 AND e.archived_at IS NULL AND `+notDraftSQL+` ORDER BY e.start_date NULLS LAST, e.created_at`, seasonID)
	if err != nil {
		return nil, err
	}
	return s.scanListed(ctx, rows)
}

func (s *PostgresStore) SetSeason(ctx context.Context, eventID uuid.UUID, seasonID *uuid.UUID) (Event, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE events SET season_id = $2, updated_at = now() WHERE id = $1 AND archived_at IS NULL`, eventID, seasonID)
	if err != nil {
		return Event{}, err
	}
	if tag.RowsAffected() == 0 {
		return Event{}, ErrNotFound
	}
	return s.Get(ctx, eventID)
}

func (s *PostgresStore) SetMailListID(ctx context.Context, eventID, listID uuid.UUID) (Event, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE events SET mail_list_id = $2, updated_at = now() WHERE id = $1 AND archived_at IS NULL`, eventID, listID)
	if err != nil {
		return Event{}, err
	}
	if tag.RowsAffected() == 0 {
		return Event{}, ErrNotFound
	}
	return s.Get(ctx, eventID)
}

const sessionCols = `id, event_day_id, title, speaker_name, speaker_linkedin, description, start_time, end_time, order_index, session_type, cancelled, feedback_form_url, feedback_form_alias, feedback_auto_send, archived_at, archived_by, certificate_counted, certificate_required`

func (s *PostgresStore) GetSession(ctx context.Context, id uuid.UUID) (Session, error) {
	return s.getSession(ctx, id, false)
}

func (s *PostgresStore) GetSessionIncludingArchived(ctx context.Context, id uuid.UUID) (Session, error) {
	return s.getSession(ctx, id, true)
}

func (s *PostgresStore) getSession(ctx context.Context, id uuid.UUID, includeArchived bool) (Session, error) {
	q := `SELECT ` + sessionCols + ` FROM sessions WHERE id = $1`
	if !includeArchived {
		q += ` AND archived_at IS NULL
			AND EXISTS (
				SELECT 1
				FROM event_days
				JOIN events ON events.id = event_days.event_id
				WHERE event_days.id = sessions.event_day_id
				  AND event_days.archived_at IS NULL
				  AND events.archived_at IS NULL
			)`
	}
	sess, err := scanSession(s.pool.QueryRow(ctx, q, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	return sess, err
}

func (s *PostgresStore) ListSessions(ctx context.Context, eventDayID uuid.UUID) ([]Session, error) {
	return s.listSessions(ctx, eventDayID, lifecycle.CurrentOnly, true)
}

func (s *PostgresStore) ListSessionsLifecycle(ctx context.Context, eventDayID uuid.UUID, visibility lifecycle.Visibility) ([]Session, error) {
	return s.listSessions(ctx, eventDayID, visibility, false)
}

func (s *PostgresStore) listSessions(ctx context.Context, eventDayID uuid.UUID, visibility lifecycle.Visibility, requireCurrentParents bool) ([]Session, error) {
	q := `SELECT ` + sessionCols + ` FROM sessions WHERE event_day_id = $1`
	if condition := visibility.SQLCondition("archived_at"); condition != "" {
		q += ` AND ` + condition
	}
	if requireCurrentParents {
		q += ` AND EXISTS (
			SELECT 1
			FROM event_days
			JOIN events ON events.id = event_days.event_id
			WHERE event_days.id = sessions.event_day_id
			  AND event_days.archived_at IS NULL
			  AND events.archived_at IS NULL
		)`
	}
	q += ` ORDER BY order_index, start_time NULLS LAST`
	rows, err := s.pool.Query(ctx, q, eventDayID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Session, 0)
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

func (s *PostgresStore) CreateSession(ctx context.Context, sess Session) (Session, error) {
	if sess.ID == uuid.Nil {
		sess.ID = uuid.New()
	}
	return withFormGuard(ctx, s, sess.formGuard, func(q querier) (Session, error) {
		return createSession(ctx, q, sess)
	})
}

// querier is the pool or a transaction.
type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// withFormGuard runs write in a transaction that first takes the guard's
// form locks and applies its check; without a guard, on the pool.
func withFormGuard[T any](ctx context.Context, s *PostgresStore, g *formGuard, write func(q querier) (T, error)) (T, error) {
	var zero T
	if g == nil {
		return write(s.pool)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback(ctx)
	if err := lockFormPlaces(ctx, tx, g); err != nil {
		return zero, err
	}
	out, err := write(tx)
	if err != nil {
		return zero, err
	}
	return out, tx.Commit(ctx)
}

func createSession(ctx context.Context, q querier, sess Session) (Session, error) {
	return scanSession(q.QueryRow(ctx, `
		INSERT INTO sessions (
			id, event_day_id, title, speaker_name, speaker_linkedin, description,
			start_time, end_time, order_index, session_type, cancelled,
			feedback_form_url, feedback_form_alias, feedback_auto_send,
			certificate_counted, certificate_required
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
		RETURNING `+sessionCols, sess.ID, sess.EventDayID, sess.Title, sess.SpeakerName, sess.SpeakerLinkedin, sess.Description,
		sess.StartTime, sess.EndTime, sess.OrderIndex, sess.SessionType, sess.Cancelled,
		sess.FeedbackFormURL, sess.FeedbackFormAlias, sess.FeedbackAutoSend,
		sess.CertificateCounted, sess.CertificateRequired))
}

func (s *PostgresStore) UpdateSession(ctx context.Context, sess Session) (Session, error) {
	return withFormGuard(ctx, s, sess.formGuard, func(q querier) (Session, error) {
		return updateSession(ctx, q, sess)
	})
}

func updateSession(ctx context.Context, q querier, sess Session) (Session, error) {
	got, err := scanSession(q.QueryRow(ctx, `
		UPDATE sessions SET
			title = $2, speaker_name = $3, speaker_linkedin = $4, description = $5,
			start_time = $6, end_time = $7, order_index = $8, session_type = $9, cancelled = $10,
			feedback_form_url = $11, feedback_form_alias = $12, feedback_auto_send = $13,
			certificate_counted = $14, certificate_required = $15
		WHERE id = $1 AND archived_at IS NULL
		RETURNING `+sessionCols, sess.ID, sess.Title, sess.SpeakerName, sess.SpeakerLinkedin, sess.Description,
		sess.StartTime, sess.EndTime, sess.OrderIndex, sess.SessionType, sess.Cancelled,
		sess.FeedbackFormURL, sess.FeedbackFormAlias, sess.FeedbackAutoSend,
		sess.CertificateCounted, sess.CertificateRequired))
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	return got, err
}

func (s *PostgresStore) ArchiveSession(ctx context.Context, id uuid.UUID, actorID *uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE sessions
		SET archived_at = COALESCE(archived_at, now()),
			archived_by = CASE WHEN archived_at IS NULL THEN $2 ELSE archived_by END
		WHERE id = $1`, id, actorID)
	if err != nil {
		if subjectlock.IsInactiveAccountReference(err) {
			return ErrForbidden
		}
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) RestoreSession(ctx context.Context, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE sessions SET archived_at = NULL, archived_by = NULL WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func extraFormBytes(e Event) []byte {
	raw, err := EncodeExtraForm(e.FormAlias, e.ExtraFormURLs)
	if err != nil {
		return []byte(`[]`)
	}
	return raw
}

// sentCancelReason is the cancel reason an update writes: none (nil) unless
// the body sent one.
func sentCancelReason(e Event) *string {
	if !e.cancelReasonSent {
		return nil
	}
	return &e.CancelReason
}

func scanEvent(row rowScanner) (Event, error) {
	var e Event
	var coverURL, mapURL *string
	var extraRaw []byte
	var waitlist, liveSessions, welcomeMail, recordedMail, summaryMail, autoTicket bool
	var attendeeNote, ticketNote string
	err := row.Scan(
		&e.ID, &e.Name, &e.Description, &e.Location, &e.LocationLat, &e.LocationLng, &e.LocationAddress, &e.OwnerTeam, &e.FormURL, &e.Capacity,
		&e.StartDate, &e.EndDate, &e.Linkedin, &e.Active, &e.Status, &e.PublishedAt, &e.PublishedBy,
		&e.CancelledAt, &e.CancelledBy, &e.CancelReason, &e.CancelNotifiedAt, &e.CopiedFromEventID, &e.Ranked, &e.PrizeInfo,
		&e.FeedbackMode, &e.FeedbackFormURL, &e.FeedbackFormAlias, &e.FeedbackAutoSend,
		&e.RegistrationClosed, &e.RegistrationClosesAt, &e.RegistrationClosedAt, &e.RegistrationOpen, &e.SeasonID,
		&e.CoverImageID, &coverURL, &e.coverImage, &e.CoverColors, &e.AttendanceRule, &e.AttendanceRatio, &e.AttendanceMinCount, &e.AttendanceAutoFinalize, &extraRaw, &e.MailListID, &e.ArchivedAt, &e.ArchivedBy, &e.CreatedAt, &e.UpdatedAt,
		&e.FileCount, &e.VideoCount, &e.MapImageID, &mapURL,
		&waitlist, &e.ticketCount, &e.waitlistCount,
		&e.EntryMode, &liveSessions, &e.ExternalRegistrationURL, &welcomeMail, &recordedMail, &attendeeNote, &autoTicket,
		&e.Theme, &e.TicketAccentColor, &e.bannerImage, &ticketNote, &summaryMail,
	)
	e.Theme = readTheme(e.Theme)
	e.FormResponsesAutoTicket = &autoTicket
	e.AttendeeNote = &attendeeNote
	e.TicketNote = &ticketNote
	e.WaitlistEnabled = &waitlist
	e.AttendanceWelcomeMail, e.AttendanceRecordedMail, e.AttendanceSummaryMail = &welcomeMail, &recordedMail, &summaryMail
	e.EffectiveEntryMode = EffectiveEntryMode(e.EntryMode, liveSessions)
	e.Full = e.Capacity > 0 && e.ticketCount >= e.Capacity
	if coverURL != nil {
		e.CoverImageURL = *coverURL
	}
	if mapURL != nil {
		e.MapImageURL = *mapURL
	}
	if e.CoverColors == nil {
		e.CoverColors = []string{}
	}
	if err != nil {
		return e, err
	}
	alias, extra, decErr := DecodeExtraForm(extraRaw)
	if decErr != nil {
		return e, decErr
	}
	e.FormAlias = alias
	e.ExtraFormURLs = extra
	return e, nil
}

func scanSession(row rowScanner) (Session, error) {
	var sess Session
	err := row.Scan(
		&sess.ID, &sess.EventDayID, &sess.Title, &sess.SpeakerName, &sess.SpeakerLinkedin, &sess.Description,
		&sess.StartTime, &sess.EndTime, &sess.OrderIndex, &sess.SessionType, &sess.Cancelled,
		&sess.FeedbackFormURL, &sess.FeedbackFormAlias, &sess.FeedbackAutoSend, &sess.ArchivedAt, &sess.ArchivedBy,
		&sess.CertificateCounted, &sess.CertificateRequired,
	)
	return sess, err
}

func attendanceRule(rule string) string {
	if strings.TrimSpace(rule) == "" {
		return "none"
	}
	return rule
}

// Publish: published_by names the actor only when they have an account
// row, as on create.
func (s *PostgresStore) Publish(ctx context.Context, id uuid.UUID, by *uuid.UUID, notifyTickets bool) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE events SET status = 'published', published_at = now(),
			published_by = (SELECT id FROM users WHERE id = $2), updated_at = now()
		WHERE id = $1 AND archived_at IS NULL AND status = 'draft'
			AND btrim(name) <> '' AND btrim(location) <> '' AND start_date IS NOT NULL`, id, by)
	if subjectlock.IsInactiveAccountReference(err) {
		return false, ErrForbidden
	}
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() != 1 {
		return false, nil
	}
	// The draft's Tickets' Notifications, queued with the publication
	// every Ticket the Event has now was written
	// while it was a draft, since a published Event becomes a draft again
	// only without active Tickets (a cancelled one stays cancelled and is
	// not told). A row still queued is left as it is.
	queued := int64(0)
	if notifyTickets && s.notifyTickets.Load() {
		tag, err := tx.Exec(ctx, `
			INSERT INTO ticket_notifications (ticket_id)
			SELECT id FROM tickets WHERE event_id = $1 AND status = 'active'
			ON CONFLICT (ticket_id) DO NOTHING`, id)
		if err != nil {
			return false, err
		}
		queued = tag.RowsAffected()
	}
	// A place freed while it was a draft goes to the waiting list now.
	if _, err := PromoteWaitlist(ctx, tx, id, s.promotionMail()); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	if queued > 0 {
		log.Printf("event %s: published, %d ticket notifications queued", id, queued)
	}
	return true, nil
}

// NotifyTicketsOnPublish turns on or off what Publish's notifyTickets does:
// on while the new Ticket's Notification is (TICKET_CREATED_NOTIFICATION,
// docs/ticket-created-notification.md). Off, a publication queues nothing,
// whatever the publisher asked.
func (s *PostgresStore) NotifyTicketsOnPublish(on bool) { s.notifyTickets.Store(on) }

// Cancel: cancelled_by names the actor only when they have an account row,
// as published_by does.
func (s *PostgresStore) Cancel(ctx context.Context, id uuid.UUID, by *uuid.UUID, reason string, notify bool) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE events e SET status = 'cancelled', cancelled_at = now(),
			cancelled_by = (SELECT id FROM users WHERE id = $2), cancel_reason = $3,
			cancel_notified_at = CASE WHEN $4 THEN now() END, updated_at = now()
		WHERE e.id = $1 AND e.archived_at IS NULL AND e.status = 'published'
			AND (`+endsAtSQL+` IS NULL OR `+endsAtSQL+` > now())`, id, by, reason, notify)
	if subjectlock.IsInactiveAccountReference(err) {
		return false, ErrForbidden
	}
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	// Its Competitions, each with its earlier status (the right-hand
	// status is the row's before this UPDATE), so that undoing the
	// cancellation brings back these alone.
	competitionReason := reason
	if competitionReason == "" {
		competitionReason = CompetitionCancelReason
	}
	rows, err := tx.Query(ctx, `
		UPDATE competitions SET status = 'cancelled', cancel_reason = $2,
			status_before_event_cancel = status, cancelled_with_event_at = now(), updated_at = now()
		WHERE event_id = $1 AND archived_at IS NULL AND status <> 'cancelled'
		RETURNING id, status_before_event_cancel, status`, id, competitionReason)
	if err != nil {
		return false, err
	}
	if err := recordCompetitionMoves(ctx, tx, rows, by, competitionReason); err != nil {
		return false, err
	}
	// The Ticket holders' mail, queued with the cancellation.
	if notify {
		if _, err := tx.Exec(ctx, `INSERT INTO event_status_mails (id, event_id, kind) VALUES ($1, $2, 'cancelled')`, uuid.New(), id); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func (s *PostgresStore) Uncancel(ctx context.Context, id uuid.UUID, by *uuid.UUID, notify bool) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err := lockEventWrites(ctx, tx); err != nil {
		return false, err
	}
	// The reinstated mail follows the Event's latest
	// cancellation mail, only while that cancellation was mailed: read
	// before the UPDATE clears the mark, under the same row lock.
	var notified bool
	err = tx.QueryRow(ctx, `
		SELECT cancel_notified_at IS NOT NULL FROM events
		WHERE id = $1 AND archived_at IS NULL AND status = 'cancelled' FOR UPDATE`, id).Scan(&notified)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE events e SET status = 'published',
			cancelled_at = NULL, cancelled_by = NULL, cancel_reason = '', cancel_notified_at = NULL, updated_at = now()
		WHERE e.id = $1 AND e.archived_at IS NULL AND e.status = 'cancelled'`, id)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if notify && notified {
		if _, err := tx.Exec(ctx, `
			INSERT INTO event_status_mails (id, event_id, kind, follows_mail_id)
			SELECT $1, $2, 'reinstated', m.id FROM event_status_mails m
			WHERE m.event_id = $2 AND m.kind = 'cancelled'
			ORDER BY m.created_at DESC, m.id DESC LIMIT 1`, uuid.New(), id); err != nil {
			return false, err
		}
	}
	rows, err := tx.Query(ctx, `
		UPDATE competitions SET status = status_before_event_cancel, cancel_reason = '',
			status_before_event_cancel = NULL, cancelled_with_event_at = NULL, updated_at = now()
		WHERE event_id = $1 AND cancelled_with_event_at IS NOT NULL
		RETURNING id, 'cancelled', status`, id)
	if err != nil {
		return false, err
	}
	err = recordCompetitionMoves(ctx, tx, rows, by, "")
	if subjectlock.IsInactiveAccountReference(err) {
		return false, ErrForbidden
	}
	if err != nil {
		return false, err
	}
	// A place freed while it was cancelled goes to the waiting list now.
	if _, err := PromoteWaitlist(ctx, tx, id, s.promotionMail()); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// recordCompetitionMoves writes the lifecycle record of the Competitions an
// Event's cancellation, or its undoing, moved: rows are their id and their
// status before and after.
func recordCompetitionMoves(ctx context.Context, tx pgx.Tx, rows pgx.Rows, by *uuid.UUID, reason string) error {
	type move struct {
		id       uuid.UUID
		from, to string
	}
	moves, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (move, error) {
		var m move
		err := row.Scan(&m.id, &m.from, &m.to)
		return m, err
	})
	if err != nil {
		return err
	}
	for _, m := range moves {
		if err := audit.Record(ctx, tx, m.id, audit.Status, audit.Actor{ID: by},
			audit.Data{From: m.from, To: m.to, Reason: reason, WithEvent: true}); err != nil {
			return err
		}
	}
	return nil
}

func (s *PostgresStore) Unpublish(ctx context.Context, id uuid.UUID) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE events e SET status = 'draft', updated_at = now()
		WHERE e.id = $1 AND e.archived_at IS NULL AND e.status = 'published'
			AND NOT EXISTS (SELECT 1 FROM tickets t WHERE t.event_id = e.id AND t.status = 'active')
			AND NOT EXISTS (SELECT 1 FROM competitors c WHERE c.event_id = e.id AND c.withdrawn_at IS NULL)`, id)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 1 {
		return true, nil
	}
	// Nothing changed: say why when it is still a current published Event.
	var published, tickets, competitors bool
	err = s.pool.QueryRow(ctx, `
		SELECT e.status = 'published',
			EXISTS (SELECT 1 FROM tickets t WHERE t.event_id = e.id AND t.status = 'active'),
			EXISTS (SELECT 1 FROM competitors c WHERE c.event_id = e.id AND c.withdrawn_at IS NULL)
		FROM events e WHERE e.id = $1 AND e.archived_at IS NULL`, id).Scan(&published, &tickets, &competitors)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return false, unpublishRefusal(published, tickets, competitors)
}

// ListSessionFeedbackForms reads the Session feedback forms: of the Event
// (its current days' current Sessions, the Event archived or not), or, for
// uuid.Nil, of every current Event.
func (s *PostgresStore) ListSessionFeedbackForms(ctx context.Context, eventID uuid.UUID) ([]SessionFeedbackForm, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT e.id, s.id, s.title, s.feedback_form_url, s.feedback_form_alias
		FROM sessions s
		JOIN event_days d ON d.id = s.event_day_id AND d.archived_at IS NULL
		JOIN events e ON e.id = d.event_id
		WHERE s.archived_at IS NULL AND s.feedback_form_url <> ''
		  AND CASE WHEN $1 = '00000000-0000-0000-0000-000000000000'::uuid THEN e.archived_at IS NULL ELSE e.id = $1 END
		ORDER BY e.id, s.order_index, s.id`, eventID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SessionFeedbackForm, error) {
		var f SessionFeedbackForm
		err := row.Scan(&f.EventID, &f.SessionID, &f.Title, &f.URL, &f.Alias)
		return f, err
	})
}

func (s *PostgresStore) ListPlaces(ctx context.Context, ownerTeam string, drafts bool, limit int) ([]Place, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT location, location_address, location_lat, location_lng, used_at, uses FROM (
			SELECT DISTINCT ON (location, location_lat, location_lng)
				location, location_address, location_lat, location_lng,
				COALESCE(start_date, created_at) AS used_at,
				count(*) OVER (PARTITION BY location, location_lat, location_lng) AS uses
			FROM events
			WHERE archived_at IS NULL AND location_lat IS NOT NULL
			  AND ($1 = '' OR owner_team = $1)
			  AND ($2 OR status <> 'draft')
			ORDER BY location, location_lat, location_lng, COALESCE(start_date, created_at) DESC, id
		) places
		ORDER BY used_at DESC, location
		LIMIT $3`, ownerTeam, drafts, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Place, 0)
	for rows.Next() {
		var p Place
		if err := rows.Scan(&p.Name, &p.Address, &p.Lat, &p.Lng, &p.LastUsedAt, &p.Uses); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
