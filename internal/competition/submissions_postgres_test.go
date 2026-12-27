package competition_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// upload is a file the person uploaded for a submission.
func (h handingIn) upload(t *testing.T, p authz.Principal, fileType string, size int) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := h.pool.Exec(t.Context(), `INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status, visibility,
			encryption_algorithm, wrapped_data_key, key_version, uploaded_by, expires_at)
		VALUES ($1, 'sunum.pdf', $2, $3, $4, 'FILE', 'competition_submission', 'scanning', 'private',
			'aes-256-gcm-chunked-v1', 'vault:v1:AAAA', 1, $5, now() + interval '1 day')`,
		id, fileType, "files/"+id.String(), size, p.ID); err != nil {
		t.Fatal(err)
	}
	return id
}

func (h handingIn) mine(t *testing.T, p authz.Principal) competition.MySubmissions {
	t.Helper()
	mine, err := h.subs.Mine(t.Context(), p, h.id, h.first)
	if err != nil {
		t.Fatal(err)
	}
	return mine
}

func (h handingIn) submit(p authz.Principal, in competition.SubmissionInput) (competition.StageSubmission, bool, error) {
	return h.subs.Submit(context.Background(), p, h.id, h.first, in)
}

func link(address string) competition.SubmissionInput {
	return competition.SubmissionInput{Links: []string{address}}
}

func TestPostgresASubmissionIsAVersionOfTheEntrants(t *testing.T) {
	h := newHandingIn(t, "Ada", "Grace")
	ada, grace := h.people["Ada"], h.people["Grace"]
	if mine := h.mine(t, ada); !mine.CanSubmit || mine.SubmitRefusal != "" || mine.VersionsLeft != competition.MaxSubmissionVersions ||
		len(mine.Submissions) != 0 || mine.Settings == nil || mine.EntrantID != h.entrants["Ada"] {
		t.Fatalf("before anything: %+v", mine)
	}
	file := h.upload(t, ada, "application/pdf", 1<<20)
	in := competition.SubmissionInput{Links: []string{" https://github.com/ada/oyun "}, Files: []uuid.UUID{file}}
	first, created, err := h.submit(ada, in)
	if err != nil || !created || first.Version != 1 || first.Status != competition.SubmissionPending || first.Late ||
		first.SubmittedAs != competition.SubmittedByEntrant || !slices.Equal(first.Links, []string{"https://github.com/ada/oyun"}) ||
		len(first.Files) != 1 || first.Files[0].MediaID != file || first.Files[0].Scan != competition.ScanPending {
		t.Fatalf("first: %+v, %v, %v", first, created, err)
	}
	var attached bool
	if err := h.pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM media_attachments WHERE media_id = $1 AND owner_type = 'competition_submission' AND owner_id = $2)`,
		file, first.ID.String()).Scan(&attached); err != nil || !attached {
		t.Fatalf("the file's attachment: %v, %v", attached, err)
	}

	// The same again is an answer that got lost, not a version.
	again, created, err := h.submit(ada, in)
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("sent again: %+v, %v, %v", again, created, err)
	}
	// A file goes on into the next version, and the earlier one stays.
	second, created, err := h.submit(ada, competition.SubmissionInput{Files: []uuid.UUID{file}})
	if err != nil || !created || second.Version != 2 {
		t.Fatalf("second: %+v, %v, %v", second, created, err)
	}
	mine := h.mine(t, ada)
	if len(mine.Submissions) != 2 || mine.Submissions[0].ID != second.ID || mine.Submissions[1].ID != first.ID || mine.VersionsLeft != competition.MaxSubmissionVersions-2 {
		t.Fatalf("mine: %+v", mine)
	}

	if _, err := h.subs.FileLink(t.Context(), ada, h.id, h.first, first.ID, file); err != nil {
		t.Fatal(err)
	}
	if want := []string{"competition_submission " + ada.ID}; !slices.Equal(h.links.asked, want) {
		t.Fatalf("asked for %v, want %v", h.links.asked, want)
	}
	// Another Entrant has nothing of it, by any id.
	if mine := h.mine(t, grace); len(mine.Submissions) != 0 {
		t.Fatalf("Grace sees %+v", mine.Submissions)
	}
	for name, ids := range map[string][2]uuid.UUID{"another's": {first.ID, file}, "none": {uuid.New(), uuid.New()}, "another file": {first.ID, uuid.New()}} {
		if _, err := h.subs.FileLink(t.Context(), grace, h.id, h.first, ids[0], ids[1]); !errors.Is(err, competition.ErrNotFound) {
			t.Fatalf("a link to %s: %v", name, err)
		}
	}
}

// Whoever is not in the Stage gets the one answer a Competition that does not
// exist gives.
func TestPostgresOnlyAnEntrantOfTheStageSubmits(t *testing.T) {
	h := newHandingIn(t, "Ada", "Grace")
	ada := h.people["Ada"]
	outsider := authz.Principal{ID: h.registered(t, "Alan", "Turing").OwnerID.String()}
	h.set(t, h.final, openSettings())
	draft := h.create(t)
	refused := func(name string, p authz.Principal, id, stage uuid.UUID) {
		t.Helper()
		if _, err := h.subs.Mine(t.Context(), p, id, stage); !errors.Is(err, competition.ErrNotFound) {
			t.Errorf("%s reads: %v", name, err)
		}
		if _, _, err := h.subs.Submit(t.Context(), p, id, stage, link("https://example.com")); !errors.Is(err, competition.ErrNotFound) {
			t.Errorf("%s submits: %v", name, err)
		}
	}
	refused("who has a Ticket but does not compete", outsider, h.id, h.first)
	refused("an organizer", agcLeader, h.id, h.first)
	refused("who did not advance", ada, h.id, h.final)
	refused("no Stage", ada, h.id, uuid.New())
	refused("another Competition's Stage", ada, h.id, draft.Stages[0].ID)
	refused("no Competition", ada, uuid.New(), h.first)

	if _, err := h.svc.Withdraw(t.Context(), agcLeader, h.id, h.entrants["Ada"], "Vazgeçti"); err != nil {
		t.Fatal(err)
	}
	refused("who withdrew", ada, h.id, h.first)
	if _, err := h.svc.Disqualify(t.Context(), agcLeader, h.id, h.entrants["Grace"], "Kural dışı"); err != nil {
		t.Fatal(err)
	}
	refused("who was disqualified", h.people["Grace"], h.id, h.first)

	if _, err := h.subs.Mine(t.Context(), authz.Principal{ID: ada.ID, ServiceAccount: true}, h.id, h.first); !errors.Is(err, competition.ErrForbidden) {
		t.Fatalf("a service account: %v", err)
	}
}

// Where Entrants do not see the Competition its Stages are not there either. A
// cancelled one they see, with what they handed in, and it takes nothing more.
func TestPostgresSubmissionsFollowTheCompetitionsStatus(t *testing.T) {
	h := newHandingIn(t, "Ada")
	ada := h.people["Ada"]
	if _, _, err := h.submit(ada, link("https://example.com/1")); err != nil {
		t.Fatal(err)
	}
	hidden := func(name string) {
		t.Helper()
		if _, err := h.subs.Mine(t.Context(), ada, h.id, h.first); !errors.Is(err, competition.ErrNotFound) {
			t.Errorf("%s reads: %v", name, err)
		}
		if _, _, err := h.submit(ada, link("https://example.com/2")); !errors.Is(err, competition.ErrNotFound) {
			t.Errorf("%s submits: %v", name, err)
		}
	}
	set := func(sql string) {
		t.Helper()
		if _, err := h.pool.Exec(t.Context(), `UPDATE competitions SET `+sql+` WHERE id = $1`, h.id); err != nil {
			t.Fatal(err)
		}
	}
	set(`status = 'draft'`)
	hidden("a draft")
	set(`status = 'cancelled', cancel_reason = 'Ertelendi', cancelled_with_event_at = now(), status_before_event_cancel = 'draft'`)
	hidden("a draft cancelled with its Event")
	set(`status = 'running', cancel_reason = '', cancelled_with_event_at = NULL, status_before_event_cancel = NULL`)

	if _, err := h.svc.Cancel(t.Context(), agcLeader, h.id, "Ertelendi"); err != nil {
		t.Fatal(err)
	}
	if mine := h.mine(t, ada); len(mine.Submissions) != 1 || mine.SubmitRefusal != competition.RefusedStatus {
		t.Errorf("a cancelled one reads: %+v", mine)
	}
	if _, _, err := h.submit(ada, link("https://example.com/2")); !errors.Is(err, competition.RefusedStatus) {
		t.Errorf("a cancelled one submits: %v", err)
	}
	if err := h.svc.Archive(t.Context(), agcLeader, h.id); err != nil {
		t.Fatal(err)
	}
	hidden("an archived one")
}

func TestPostgresAStageTakesSubmissionsInItsWindowOnly(t *testing.T) {
	h := newHandingIn(t, "Ada")
	ada := h.people["Ada"]
	refused := func(want competition.SubmitRefusal) {
		t.Helper()
		if _, _, err := h.submit(ada, link("https://example.com/"+string(want))); !errors.Is(err, want) {
			t.Fatalf("submit: %v, want %v", err, want)
		}
		if mine := h.mine(t, ada); mine.CanSubmit || mine.SubmitRefusal != want {
			t.Fatalf("mine: %v %q, want %q", mine.CanSubmit, mine.SubmitRefusal, want)
		}
	}
	opens := time.Now().Add(time.Minute)
	soon := openSettings()
	soon.OpensAt = &opens
	h.set(t, h.first, soon)
	refused(competition.RefusedNotOpen)

	h.set(t, h.first, openSettings())
	kept, _, err := h.submit(ada, link("https://example.com/oyun"))
	if err != nil {
		t.Fatal(err)
	}
	late := openSettings()
	late.ClosesAt = time.Now().Add(-time.Second)
	h.set(t, h.first, late)
	refused(competition.RefusedClosed)
	// Whose answer got lost at the last second still learns it was taken.
	if again, created, err := h.submit(ada, link("https://example.com/oyun")); err != nil || created || again.ID != kept.ID {
		t.Fatalf("sent again after the close: %+v, %v, %v", again, created, err)
	}

	h.set(t, h.first, openSettings())
	if _, err := h.pool.Exec(t.Context(), `UPDATE competition_submission_versions SET status = 'disqualified', status_reason = 'Kural dışı' WHERE id = $1`, kept.ID); err != nil {
		t.Fatal(err)
	}
	refused(competition.RefusedDisqualified)
	if _, err := h.pool.Exec(t.Context(), `UPDATE competition_submission_versions SET status = 'pending', version = $2 WHERE id = $1`, kept.ID, competition.MaxSubmissionVersions); err != nil {
		t.Fatal(err)
	}
	refused(competition.RefusedLimit)
	if _, err := h.svc.Close(t.Context(), agcLeader, h.id); err != nil {
		t.Fatal(err)
	}
	refused(competition.RefusedStatus)
}

func TestPostgresAStageOfFilesTakesNoLink(t *testing.T) {
	h := newHandingIn(t, "Ada")
	files := openSettings()
	files.AcceptsLinks = false
	h.set(t, h.first, files)
	if _, _, err := h.submit(h.people["Ada"], link("https://example.com")); !errors.Is(err, competition.ErrLinksNotTaken) {
		t.Fatal(err)
	}
}

func TestPostgresAStageWithoutSettingsTakesNothing(t *testing.T) {
	h := newHandingIn(t, "Ada")
	if _, err := h.pool.Exec(t.Context(), `DELETE FROM competition_submission_settings`); err != nil {
		t.Fatal(err)
	}
	mine := h.mine(t, h.people["Ada"])
	if mine.Settings != nil || mine.CanSubmit || mine.SubmitRefusal != competition.RefusedNotTaken {
		t.Fatalf("mine: %+v", mine)
	}
	if _, _, err := h.submit(h.people["Ada"], link("https://example.com")); !errors.Is(err, competition.RefusedNotTaken) {
		t.Fatalf("submit: %v", err)
	}
}

// Of files not among the Entrant's own for the Stage yet, only what the caller
// uploaded and nothing holds is taken.
func TestPostgresASubmissionTakesOnlyTheCallersOwnFreeFiles(t *testing.T) {
	h := newHandingIn(t, "Ada", "Grace")
	ada, grace := h.people["Ada"], h.people["Grace"]
	hers := h.upload(t, grace, "application/pdf", 8)
	if _, _, err := h.submit(grace, competition.SubmissionInput{Files: []uuid.UUID{hers}}); err != nil {
		t.Fatal(err)
	}
	other := h.upload(t, ada, "application/pdf", 8)
	if _, err := h.pool.Exec(t.Context(), `UPDATE media SET purpose = 'answer_file' WHERE id = $1`, other); err != nil {
		t.Fatal(err)
	}
	// One of Ada's own that already is another Entrant's: an organizer's
	// hand-in for Grace.
	used := h.upload(t, ada, "application/pdf", 8)
	if _, err := h.pool.Exec(t.Context(), `INSERT INTO competition_submission_files (version_id, media_id, position)
		SELECT id, $1, 1 FROM competition_submission_versions`, used); err != nil {
		t.Fatal(err)
	}
	// Ada's own again, handed in for another Stage.
	final := h.upload(t, ada, "application/pdf", 8)
	if _, err := h.pool.Exec(t.Context(), `WITH v AS (INSERT INTO competition_submission_versions (id, competition_id, stage_id, entrant_id, version, submitted_by, submitted_as, submitted_at)
			VALUES (gen_random_uuid(), $1, $2, $3, 1, $4, 'entrant', now()) RETURNING id)
		INSERT INTO competition_submission_files (version_id, media_id, position) SELECT id, $5, 0 FROM v`, h.id, h.final, h.entrants["Ada"], ada.ID, final); err != nil {
		t.Fatal(err)
	}
	loose := h.upload(t, grace, "application/zip", 1<<20+1)
	for name, file := range map[string]uuid.UUID{"another's": hers, "another's that nothing holds": loose, "none": uuid.New(), "another purpose": other,
		"in use": used, "another Stage's": final} {
		if _, _, err := h.submit(ada, competition.SubmissionInput{Files: []uuid.UUID{file}}); !errors.Is(err, competition.ErrFileInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for want, in := range map[competition.InvalidReason]competition.SubmissionInput{
		competition.ErrFileTypeNotTaken: {Files: []uuid.UUID{h.upload(t, ada, "application/zip", 8)}},
		competition.ErrFileTooBig:       {Files: []uuid.UUID{h.upload(t, ada, "application/pdf", 1<<20+1)}},
		competition.ErrTooManyFiles: {Files: []uuid.UUID{h.upload(t, ada, "application/pdf", 8), h.upload(t, ada, "application/pdf", 8),
			h.upload(t, ada, "application/pdf", 8)}},
	} {
		if _, _, err := h.submit(ada, in); !errors.Is(err, want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	links := openSettings()
	links.AcceptsFiles = false
	h.set(t, h.first, links)
	if _, _, err := h.submit(ada, competition.SubmissionInput{Files: []uuid.UUID{h.upload(t, ada, "application/pdf", 8)}}); !errors.Is(err, competition.ErrFilesNotTaken) {
		t.Errorf("a file where only links are taken: %v", err)
	}
}

// A team hands in as one: whoever is in it now, however late they joined,
// submits, sees every version and opens its files, and who left it does not.
func TestPostgresATeamHandsInAsOne(t *testing.T) {
	f, pool := postgresFixture(t)
	ctx := t.Context()
	store := media.NewPostgresStore(pool)
	subs := competition.NewSubmissions(f.store, f.events, authz.NewAuthorizer(authz.DefaultPolicy()), competition.NewPostgresSubmissions(pool),
		competition.SubmissionMedia{Store: store, Linker: media.NewLinker(store), Links: &readLinks{}, Types: []string{"application/pdf"}})
	c, err := f.svc.Create(ctx, agcLeader, f.event.ID, competition.CreateInput{Name: "Jam", EntrantMode: competition.ModeTeam})
	if err != nil {
		t.Fatal(err)
	}
	tickets := []ticket.Ticket{f.registered(t, "Ada", "Lovelace"), f.registered(t, "Grace", "Hopper")}
	ada, grace := authz.Principal{ID: tickets[0].OwnerID.String()}, authz.Principal{ID: tickets[1].OwnerID.String()}
	team, err := f.svc.AddTeam(ctx, agcLeader, c.ID, "Oyuncular", []uuid.UUID{tickets[0].ID, tickets[1].ID})
	if err != nil {
		t.Fatal(err)
	}
	f.run(t, c)
	stage := c.Stages[0].ID
	if _, err := subs.SetSettings(ctx, agcLeader, c.ID, stage, openSettings()); err != nil {
		t.Fatal(err)
	}
	h := handingIn{pool: pool}
	file := h.upload(t, ada, "application/pdf", 8)
	first, _, err := subs.Submit(ctx, ada, c.ID, stage, competition.SubmissionInput{Files: []uuid.UUID{file}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := subs.FileLink(ctx, grace, c.ID, stage, first.ID, file); err != nil {
		t.Fatalf("a teammate opens the file: %v", err)
	}
	// Both at once: two versions, in some order.
	errs := make(chan error, 2)
	for _, p := range []authz.Principal{ada, grace} {
		go func() {
			_, _, err := subs.Submit(context.Background(), p, c.ID, stage, link("https://example.com/"+p.ID))
			errs <- err
		}()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	mine, err := subs.Mine(ctx, grace, c.ID, stage)
	if err != nil || len(mine.Submissions) != 3 || mine.Submissions[0].Version != 3 || mine.EntrantID != team.ID {
		t.Fatalf("the team's: %+v, %v", mine, err)
	}
	// A file of the team's goes on into a teammate's version; one Ada only
	// uploaded does not.
	graces := h.upload(t, grace, "application/pdf", 8)
	if fourth, _, err := subs.Submit(ctx, grace, c.ID, stage, competition.SubmissionInput{Files: []uuid.UUID{graces, file}}); err != nil || len(fourth.Files) != 2 {
		t.Fatalf("a teammate's file carried on: %+v, %v", fourth, err)
	}
	if _, _, err := subs.Submit(ctx, grace, c.ID, stage, competition.SubmissionInput{Files: []uuid.UUID{h.upload(t, ada, "application/pdf", 8)}}); !errors.Is(err, competition.ErrFileInvalid) {
		t.Fatalf("a teammate's upload the team never handed in: %v", err)
	}
	joining := f.registered(t, "Alan", "Turing")
	alan := authz.Principal{ID: joining.OwnerID.String()}
	if _, err := subs.Mine(ctx, alan, c.ID, stage); !errors.Is(err, competition.ErrNotFound) {
		t.Fatalf("before joining: %v", err)
	}
	if _, err := f.svc.ChangeTeam(ctx, agcLeader, c.ID, team.ID, competition.TeamInput{AddTicketIDs: []uuid.UUID{joining.ID}, RemoveTicketIDs: []uuid.UUID{tickets[0].ID}, Reason: "Değişti"}); err != nil {
		t.Fatal(err)
	}
	if mine, err := subs.Mine(ctx, alan, c.ID, stage); err != nil || len(mine.Submissions) != 4 {
		t.Fatalf("who joined later: %+v, %v", mine, err)
	}
	// With the file of the one who left.
	if fifth, _, err := subs.Submit(ctx, alan, c.ID, stage, competition.SubmissionInput{Files: []uuid.UUID{file}}); err != nil || fifth.Version != 5 {
		t.Fatalf("who joined later submits: %+v, %v", fifth, err)
	}
	if _, err := subs.Mine(ctx, ada, c.ID, stage); !errors.Is(err, competition.ErrNotFound) {
		t.Fatalf("who left the team: %v", err)
	}
}

// The close is read once the submission holds its place: one that waited for
// an organizer to close it is refused, whatever the clock said when it came.
func TestPostgresASubmissionThatWaitedForTheCloseIsRefused(t *testing.T) {
	h := newHandingIn(t, "Ada")
	ctx := t.Context()
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	for _, sql := range []string{`SELECT 1 FROM competitions WHERE id = $1 FOR NO KEY UPDATE`,
		`UPDATE competition_submission_settings SET closes_at = clock_timestamp() WHERE competition_id = $1`} {
		if _, err := tx.Exec(ctx, sql, h.id); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := h.submit(h.people["Ada"], link("https://example.com"))
		done <- err
	}()
	for waiting := false; !waiting; {
		select {
		case err := <-done:
			t.Fatalf("the submission did not wait: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
		if err := h.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%FROM competitions%')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, competition.RefusedClosed) {
		t.Fatalf("after the wait: %v", err)
	}
}

// A file archived while the submission waits its turn is one that may not be
// handed in, not an error of ours.
func TestPostgresAFileGoneMeanwhileIsRefused(t *testing.T) {
	h := newHandingIn(t, "Ada")
	ada := h.people["Ada"]
	file := h.upload(t, ada, "application/pdf", 8)
	waited(t, h.pool, h.id, holdCompetition, `UPDATE media SET deleted_at = now() WHERE purpose = 'competition_submission' AND $1::uuid IS NOT NULL`, func() error {
		if _, _, err := h.submit(ada, competition.SubmissionInput{Files: []uuid.UUID{file}}); !errors.Is(err, competition.ErrFileInvalid) {
			return fmt.Errorf("the submission: %v", err)
		}
		return nil
	})
}

// Two sent for the last place of the Entrant's versions take it once.
func TestPostgresTheLastVersionIsTakenOnce(t *testing.T) {
	h := newHandingIn(t, "Ada")
	ada := h.people["Ada"]
	if _, _, err := h.submit(ada, link("https://example.com/0")); err != nil {
		t.Fatal(err)
	}
	if _, err := h.pool.Exec(t.Context(), `UPDATE competition_submission_versions SET version = $1`, competition.MaxSubmissionVersions-1); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 2)
	for _, address := range []string{"https://example.com/1", "https://example.com/2"} {
		go func() {
			sub, created, err := h.submit(ada, link(address))
			if err == nil && (!created || sub.Version != competition.MaxSubmissionVersions) {
				err = fmt.Errorf("version %d, created %v", sub.Version, created)
			}
			errs <- err
		}()
	}
	one, other := <-errs, <-errs
	if one != nil {
		one, other = other, one
	}
	if one != nil || !errors.Is(other, competition.RefusedLimit) {
		t.Fatalf("both at once: %v, %v", one, other)
	}
	if mine := h.mine(t, ada); len(mine.Submissions) != 2 || mine.VersionsLeft != 0 || mine.SubmitRefusal != competition.RefusedLimit {
		t.Fatalf("afterwards: %+v", mine)
	}
}

// Whatever order a submission and its account's erasure come in, nothing of
// theirs is left.
func TestPostgresAnErasureMissesNoSubmission(t *testing.T) {
	names := []string{"Ada", "Grace", "Alan", "Edsger", "Barbara", "Donald"}
	h := newHandingIn(t, names...)
	ctx := t.Context()
	for _, name := range names {
		p := h.people[name]
		submitted := make(chan error, 1)
		go func() {
			_, _, err := h.submit(p, link("https://example.com/"+name))
			submitted <- err
		}()
		id := uuid.MustParse(p.ID)
		if _, err := h.users.RequestDeletion(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
		if err := user.NewPostgresStore(h.pool).AnonymizeAccount(ctx, id, time.Now().UTC(), nil); err != nil {
			t.Fatal(err)
		}
		if err := <-submitted; err != nil && !errors.Is(err, competition.ErrNotFound) && !errors.Is(err, competition.ErrForbidden) {
			t.Errorf("submit: %v", err)
		}
	}
	var left int
	if err := h.pool.QueryRow(ctx, `SELECT count(*) FROM competition_submission_versions
		WHERE links <> '{}' OR submitted_by IS NOT NULL OR content_removed_at IS NULL`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d submissions of erased accounts are left (%v)", left, err)
	}
}
