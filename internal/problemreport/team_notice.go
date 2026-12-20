package problemreport

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/mailoutbox"
)

// TeamNoticeInterval is the least time between two team notices of an app:
// the first report after a quiet hour is told at once, later ones together
// in the next notice.
const TeamNoticeInterval = mailoutbox.ProblemReportedSpacing

// TeamNoticePanelPath is the panel page a team notice opens, under
// PANEL_URL. The panel has no route for problem reports yet: while this is
// empty, team notices cannot be turned on. SkyNotify's inbox link for
// app.problem-reported names the same path.
const TeamNoticePanelPath = ""

// TeamLeaders reads the current direct leaders of the Team that owns app
// (identity.ProblemReportLeaderSource). The setting for reading reports
// never adds recipients.
type TeamLeaders interface {
	ProblemReportLeaderIDs(ctx context.Context, app string, owner uuid.UUID) ([]uuid.UUID, error)
}

// appNames are the names the notices show, one for every app of
// config/problem-report-apps.json. NewTeamNoticeMailer refuses a register
// with an app missing here: its every notice would be skipped.
var appNames = map[string]string{"skyapp": "SkyApp"}

// checkAppNames names the first app of the register without a name.
func checkAppNames(apps []string) error {
	if len(apps) == 0 {
		return errors.New("no app register")
	}
	for _, app := range apps {
		if appNames[app] == "" {
			return fmt.Errorf("app %q has no name for its notices (problemreport.appNames)", app)
		}
	}
	return nil
}

// NotifyTeams turns the team notice of new reports on or off.
func (s *PostgresStore) NotifyTeams(on bool) { s.notifyTeams.Store(on) }

// teamNoticeLock serializes, per app and team, joining a notice with sealing
// it at its first try. Its own seed keeps it apart from subject locks.
const teamNoticeLock = `SELECT pg_advisory_xact_lock(hashtextextended($1::text || ':' || $2::text, 7364019284650193215))`

// queueTeamNotice counts a new report toward its app's next team notice in
// the report's transaction. A notice not tried yet takes it. Otherwise a new
// notice starts, due now or TeamNoticeInterval after the previous one was
// first tried.
func queueTeamNotice(ctx context.Context, tx pgx.Tx, app string, team uuid.UUID) error {
	if _, err := tx.Exec(ctx, teamNoticeLock, app, team); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE problem_report_team_notices n SET report_count = n.report_count + 1
        WHERE n.app=$1 AND n.team_group_id=$2 AND n.sealed_at IS NULL AND EXISTS (
            SELECT 1 FROM mail_outbox m WHERE m.kind='problem_reported' AND m.ref_id=n.id AND m.done_at IS NULL)`, app, team)
	if err != nil || tag.RowsAffected() == 1 {
		return err
	}
	// A notice whose row settled before any try (it expired while notices
	// were off) can take no more reports.
	if _, err := tx.Exec(ctx, `DELETE FROM problem_report_team_notices
        WHERE app=$1 AND team_group_id=$2 AND sealed_at IS NULL`, app, team); err != nil {
		return err
	}
	id := uuid.New()
	var due time.Time
	if err := tx.QueryRow(ctx, `INSERT INTO problem_report_team_notices (id, app, team_group_id, report_count)
        SELECT $1, $2, $3, 1 RETURNING GREATEST(statement_timestamp(), (
            SELECT COALESCE(max(sealed_at), '-infinity') FROM problem_report_team_notices
            WHERE app=$2 AND team_group_id=$3 AND sealed_at IS NOT NULL) + make_interval(secs => $4))`,
		id, app, team, TeamNoticeInterval.Seconds()).Scan(&due); err != nil {
		return err
	}
	added, err := mailoutbox.EnqueueAt(ctx, tx, mailoutbox.KindProblemReported, id, due)
	if err == nil && !added {
		err = errors.New("problem report: team notice not queued")
	}
	return err
}

type teamNotice struct {
	app        string
	team       uuid.UUID
	count      int
	recipients []uuid.UUID
}

// noticeOwner reads which app and team a notice is for.
func (s *PostgresStore) noticeOwner(ctx context.Context, id uuid.UUID) (teamNotice, error) {
	var n teamNotice
	err := s.pool.QueryRow(ctx, `SELECT app, team_group_id FROM problem_report_team_notices WHERE id=$1`, id).Scan(&n.app, &n.team)
	if errors.Is(err, pgx.ErrNoRows) {
		return teamNotice{}, mailoutbox.ErrNothingToSend
	}
	if err != nil {
		return teamNotice{}, ErrUnavailable
	}
	return n, nil
}

// sealNotice freezes the notice's count at its first try and records the
// leaders read then. A later try keeps both and gets the recorded leaders.
func (s *PostgresStore) sealNotice(ctx context.Context, id uuid.UUID, n teamNotice, leaders []uuid.UUID) (teamNotice, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return teamNotice{}, ErrUnavailable
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, teamNoticeLock, n.app, n.team); err != nil {
		return teamNotice{}, ErrUnavailable
	}
	if leaders == nil {
		leaders = []uuid.UUID{}
	}
	err = tx.QueryRow(ctx, `UPDATE problem_report_team_notices
        SET sealed_at = COALESCE(sealed_at, clock_timestamp()), recipients = COALESCE(recipients, $2)
        WHERE id=$1 AND app=$3 AND team_group_id=$4 RETURNING report_count, recipients`,
		id, leaders, n.app, n.team).Scan(&n.count, &n.recipients)
	if errors.Is(err, pgx.ErrNoRows) {
		return teamNotice{}, mailoutbox.ErrNothingToSend
	}
	if err != nil || tx.Commit(ctx) != nil {
		return teamNotice{}, ErrUnavailable
	}
	return n, nil
}

type teamNoticeMailer struct {
	store   *PostgresStore
	leaders TeamLeaders
	sky     *mail.SkyNotify
	panel   string
}

// NewTeamNoticeMailer sends the team notices of new reports. panelURL is
// the page the notice opens (TeamNoticePanelURL); apps are the register's
// app keys (identity.ProblemReportApps.ProblemReportAppKeys).
func NewTeamNoticeMailer(store *PostgresStore, leaders TeamLeaders, sky *mail.SkyNotify, panelURL string, apps []string) (mailoutbox.Deliverer, error) {
	if err := checkAppNames(apps); err != nil {
		return nil, err
	}
	switch {
	case store == nil || store.pool == nil:
		return nil, errors.New("no database")
	case leaders == nil:
		return nil, errors.New("the Team directory cannot be read")
	case sky == nil || sky.URLMissing || strings.TrimSpace(sky.BaseURL) == "" || sky.Tokens == nil || sky.HTTP == nil:
		return nil, errors.New("SkyNotify is not configured")
	case strings.TrimSpace(panelURL) == "":
		return nil, errors.New("no panel link")
	}
	return &teamNoticeMailer{store: store, leaders: leaders, sky: sky, panel: panelURL}, nil
}

// TeamNoticePanelURL is the team notice's link: PANEL_URL, the panel's bare
// https origin, and TeamNoticePanelPath.
func TeamNoticePanelURL(origin string) (string, error) {
	return teamNoticePanelURL(origin, TeamNoticePanelPath)
}

func teamNoticePanelURL(origin, path string) (string, error) {
	if path == "" {
		return "", errors.New("the panel has no problem report page yet (TeamNoticePanelPath)")
	}
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	u, err := url.Parse(origin)
	local := u != nil && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1")
	if origin == "" || err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && local)) {
		return "", errors.New("PANEL_URL must be the panel's https origin, e.g. https://admin.example")
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#") {
		return "", fmt.Errorf("TeamNoticePanelPath must be a path, not %q", path)
	}
	return origin + path, nil
}

// DeliverMail reads the leaders before it seals the notice, so a directory
// failure leaves the notice open for more reports and tries again. A notice
// with no recipient left is settled as skipped.
func (m *teamNoticeMailer) DeliverMail(ctx context.Context, ref uuid.UUID, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	n, err := m.store.noticeOwner(ctx, ref)
	if err != nil {
		return err
	}
	name, ok := appNames[n.app]
	if !ok {
		return mailoutbox.ErrNothingToSend
	}
	current, err := m.leaders.ProblemReportLeaderIDs(ctx, n.app, n.team)
	if err != nil {
		// Never pass the directory's text on: it can name a person.
		return ErrUnavailable
	}
	if n, err = m.store.sealNotice(ctx, ref, n, current); err != nil {
		return err
	}
	to := make([]uuid.UUID, 0, len(n.recipients))
	for _, id := range n.recipients {
		if slices.Contains(current, id) && !slices.Contains(to, id) {
			to = append(to, id)
		}
	}
	if len(to) == 0 {
		return mailoutbox.ErrNothingToSend
	}
	return m.sky.ProblemReported(ctx, key, mail.ProblemReport{Leaders: to, AppName: name, Count: n.count, PanelURL: m.panel})
}
