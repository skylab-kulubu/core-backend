package competition_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/metric"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

// privateFiles are the private objects by their key; none can be read while
// down.
type privateFiles struct {
	mu   sync.Mutex
	data map[string]string
	down error
}

func (f *privateFiles) Read(_ context.Context, obj media.SealedObject) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.data[obj.Key]
	if f.down != nil {
		return nil, f.down
	}
	if !ok {
		return nil, media.ErrNotFound
	}
	return []byte(data), nil
}

func (*privateFiles) Seal(context.Context, string, []byte) (media.SealedObject, error) {
	return media.SealedObject{}, errors.ErrUnsupported
}

func (*privateFiles) Delete(context.Context, string) error { return errors.ErrUnsupported }

// predicting is a running Competition whose first Stage files of predictions
// score: 20 rows, 7 of them public.
type predicting struct {
	several
	pool   *pgxpool.Pool
	files  *privateFiles
	preds  *competition.Predictions
	scorer *competition.PredictionScorer
	// public and private are the rows of the key by their part.
	public, private []int
}

const metricConfig = `{"metric":"accuracy","publicFraction":0.35,"dailyLimit":3,"finalSelections":2,"maxFileMib":1}`

// answers is a file of 20 rows, wrong at those numbers from 0.
func answers(wrong ...int) string {
	var b strings.Builder
	b.WriteString("id,label\n")
	for i := range 20 {
		label := "doğru"
		if slices.Contains(wrong, i) {
			label = "yanlış"
		}
		fmt.Fprintf(&b, "r%d,%s\n", i, label)
	}
	return b.String()
}

func newPredicting(t *testing.T, names ...string) predicting {
	t.Helper()
	f, pool := postgresFixture(t)
	p := predictionsOf(f, pool)
	p.several = p.fixture.several(t, names...)
	if _, err := p.change(t, metricConfig); err != nil {
		t.Fatal(err)
	}
	return p
}

// predictionsOf are the predictions of f's Competitions, of none yet.
func predictionsOf(f fixture, pool *pgxpool.Pool) predicting {
	p := predicting{pool: pool, files: &privateFiles{data: map[string]string{}}}
	az, store, mediaStore := authz.NewAuthorizer(authz.DefaultPolicy()), competition.NewPostgresPredictions(pool), media.NewPostgresStore(pool)
	files := competition.PredictionMedia{Store: mediaStore, Linker: media.NewLinker(mediaStore), Objects: p.files}
	f.svc = competition.NewService(f.store, f.events, az, competition.WithPredictions())
	p.preds, p.scorer = competition.NewPredictions(f.store, f.events, az, store, files), competition.NewPredictionScorer(store, files)
	p.fixture = f
	return p
}

// change scores the first Stage by files of predictions with that setting.
func (p predicting) change(t *testing.T, config string) (competition.Competition, error) {
	t.Helper()
	return p.svc.UpdateStage(t.Context(), agcLeader, p.id, p.first, competition.StageInput{Strategy: new("metric"), Config: json.RawMessage(config), Reason: "Ölçü"})
}

// alone is p with the first Stage the only one, so the result is its.
func (p predicting) alone(t *testing.T) predicting {
	t.Helper()
	if _, err := p.svc.ArchiveStage(t.Context(), agcLeader, p.id, p.final, "Tek aşama"); err != nil {
		t.Fatal(err)
	}
	return p
}

// upload is a file somebody uploaded for the purpose.
func (p predicting) upload(t *testing.T, who authz.Principal, purpose, data string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := p.pool.Exec(t.Context(), `INSERT INTO media (id, file_name, file_type, file_url, file_size, kind, purpose, status, visibility,
			encryption_algorithm, wrapped_data_key, key_version, uploaded_by, expires_at)
		VALUES ($1, 'tahmin.csv', 'text/csv', $2, $3, 'FILE', $4, 'pending', 'private', 'aes-256-gcm-chunked-v1', 'vault:v1:AAAA', 1, $5, now() + interval '1 day')`,
		id, "files/"+id.String(), len(data), purpose, who.ID); err != nil {
		t.Fatal(err)
	}
	p.files.mu.Lock()
	defer p.files.mu.Unlock()
	p.files.data["files/"+id.String()] = data
	return id
}

// keyed is p with its answer key, split by a seed the test knows.
func (p predicting) keyed(t *testing.T) predicting {
	t.Helper()
	key, err := p.preds.SetKey(t.Context(), agcLeader, p.id, p.first, p.upload(t, agcLeader, media.PurposeCompetitionAnswerKey, answers()))
	if err != nil || key.Rows != 20 || key.PublicRows != 7 || !slices.Equal(key.Columns, []string{"id", "label"}) || !key.Ready || key.Locked {
		t.Fatalf("the key: %+v, %v", key, err)
	}
	var seed []byte
	if err := p.pool.QueryRow(t.Context(), `SELECT split_seed FROM competition_metric_keys WHERE stage_id = $1`, p.first).Scan(&seed); err != nil {
		t.Fatal(err)
	}
	split, err := metric.ReadKey(t.Context(), []byte(answers()), scoring.MetricAccuracy, seed, 350)
	if err != nil {
		t.Fatal(err)
	}
	for row := range 20 {
		if public, _, err := split.Score(t.Context(), []byte(answers(row))); err != nil {
			t.Fatal(err)
		} else if public != 100*scoring.Scale {
			p.public = append(p.public, row)
		} else {
			p.private = append(p.private, row)
		}
	}
	return p
}

// wrong is a file with so many public and private rows wrong.
func (p predicting) wrong(public, private int) string {
	return answers(append(slices.Clone(p.public[:public]), p.private[:private]...)...)
}

func (p predicting) submit(t *testing.T, name, data string) (competition.Prediction, error) {
	t.Helper()
	who := p.people[name]
	sent, _, err := p.preds.Submit(t.Context(), who, p.id, p.first, p.upload(t, who, media.PurposeCompetitionPrediction, data))
	return sent, err
}

func (p predicting) sent(t *testing.T, name, data string) uuid.UUID {
	t.Helper()
	sent, err := p.submit(t, name, data)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return sent.ID
}

// scored scores everything that waits.
func (p predicting) scored(t *testing.T) {
	t.Helper()
	for {
		found, err := p.scorer.Next(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			return
		}
	}
}

func (p predicting) mine(t *testing.T, name string) competition.MyPredictions {
	t.Helper()
	mine, err := p.preds.Mine(t.Context(), p.people[name], p.id, p.first)
	if err != nil {
		t.Fatal(err)
	}
	return mine
}

func wantRefusal(t *testing.T, what string, err error, want competition.PredictionRefusal) {
	t.Helper()
	var refusal competition.PredictionRefusal
	if !errors.As(err, &refusal) || refusal != want {
		t.Errorf("%s: %v, want %s", what, err, want)
	}
}

// From the answer key to the published result. While the contest runs nobody
// but the organizers learns what a file is worth on the private rows, of any of
// what an Entrant reads.
func TestPostgresPredictionsFromTheKeyToTheResult(t *testing.T) {
	p := newPredicting(t, "Ada", "Grace", "Alan").alone(t)
	ctx := t.Context()
	if mine := p.mine(t, "Ada"); mine.Settings != nil || mine.CanSubmit || mine.CanSelect || mine.SubmitRefusal != competition.PredictionsNotTaken || len(mine.Predictions) != 0 {
		t.Fatalf("without a key: %+v", mine)
	}
	_, err := p.submit(t, "Ada", answers())
	wantRefusal(t, "without a key", err, competition.PredictionsNotTaken)

	p = p.keyed(t)
	if mine := p.mine(t, "Ada"); mine.Settings == nil || mine.Settings.Rows != 20 || mine.Settings.DailyLimit != 3 || !slices.Equal(mine.Settings.Columns, []string{"id", "label"}) ||
		!mine.CanSubmit || !mine.CanSelect || mine.LeftToday != 3 || mine.EntrantID != p.entrants["Ada"] {
		t.Fatalf("with a key: %+v", mine)
	}
	// Ada is ahead of the public rows and behind on the private ones.
	file := p.upload(t, p.people["Ada"], media.PurposeCompetitionPrediction, p.wrong(1, 6))
	first, created, err := p.preds.Submit(ctx, p.people["Ada"], p.id, p.first, file)
	if err != nil || !created || first.State != competition.PredictionQueued || first.PublicScore != nil {
		t.Fatalf("sent: %+v, %v, %v", first, created, err)
	}
	if again, created, err := p.preds.Submit(ctx, p.people["Ada"], p.id, p.first, file); err != nil || created || again.ID != first.ID {
		t.Fatalf("sent again: %+v, %v, %v", again, created, err)
	}
	p.sent(t, "Grace", p.wrong(2, 1))
	if preview := p.preview(t, p.id); !slices.ContainsFunc(preview.Warnings, func(w competition.ResultWarning) bool {
		return w.Code == competition.WarningPredictionsWaiting && len(w.EntrantIDs) == 2
	}) {
		t.Errorf("nobody waits: %+v", preview.Warnings)
	}
	p.scored(t)

	// 6 of 7 and 7 of 13 are right; 5 of 7 and 12 of 13.
	const adasPrivate, gracesPrivate = "53.846", "92.308"
	if got, want := p.table(t, p.first), "1 Grace 92.308, 2 Ada 53.846, - Alan"; got != want {
		t.Errorf("the organizers' table: %s, want %s", got, want)
	}
	if board := p.board(t, p.first); !board.AheadOfPublic || board.Rows[0].PublicScore == nil || *board.Rows[0].PublicScore != 71429 {
		t.Errorf("the organizers' table: %+v", board)
	}
	list, err := p.preds.List(ctx, agcLeader, p.id, p.first, p.entrants["Ada"])
	if err != nil || len(list) != 1 || list[0].PublicScore == nil || *list[0].PublicScore != 85714 || list[0].PrivateScore == nil || *list[0].PrivateScore != 53846 {
		t.Fatalf("the organizers' list: %+v, %v", list, err)
	}

	if _, err := p.svc.UpdateStage(ctx, agcLeader, p.id, p.first, competition.StageInput{Visibility: new(competition.VisibilityLive), Reason: "Açık"}); err != nil {
		t.Fatal(err)
	}
	public := competition.NewPublic(p.store.(competition.PublicStore), time.Hour)
	theirs := map[string]any{"mine": p.mine(t, "Ada")}
	if theirs["anyone's table"], err = public.Leaderboard(ctx, p.slug); err != nil {
		t.Fatal(err)
	}
	if theirs["their table"], err = public.MyLeaderboard(ctx, p.people["Ada"], p.id); err != nil {
		t.Fatal(err)
	}
	if theirs["their competitions"], err = p.svc.Mine(ctx, p.people["Ada"]); err != nil {
		t.Fatal(err)
	}
	if theirs["their file again"], _, err = p.preds.Submit(ctx, p.people["Ada"], p.id, p.first, file); err != nil {
		t.Fatal(err)
	}
	for what, read := range theirs {
		raw := asJSON(t, read)
		if strings.Contains(raw, "privateScore") || strings.Contains(raw, adasPrivate) || strings.Contains(raw, gracesPrivate) {
			t.Errorf("%s tells a private score: %s", what, raw)
		}
	}
	board, _ := public.MyLeaderboard(ctx, p.people["Ada"], p.id)
	if len(board.Rows) != 2 || board.Rows[0].DisplayName != "Ada Işık" || board.Rows[0].Score != 85714 {
		t.Errorf("the table while it runs: %+v", board.Rows)
	}
	if mine := p.mine(t, "Ada"); *mine.Predictions[0].PublicScore != 85714 || mine.LeftToday != 2 {
		t.Errorf("Ada reads %+v", mine)
	}

	if _, err := p.svc.Close(ctx, agcLeader, p.id); err != nil {
		t.Fatal(err)
	}
	result := p.publish(t, p.id, "")
	if len(result.Rows) != 2 || result.Rows[0].DisplayName != "Grace Işık" || result.Rows[0].Score != 92308 {
		t.Fatalf("the result: %+v", result.Rows)
	}
	if mine := p.mine(t, "Ada"); mine.Predictions[0].PrivateScore == nil || *mine.Predictions[0].PrivateScore != 53846 || mine.CanSubmit || mine.CanSelect {
		t.Errorf("once it is published: %+v", mine)
	}
	_, err = p.submit(t, "Ada", answers())
	wantRefusal(t, "once it is published", err, competition.PredictionsStatus)
}

// Who may send what, and how often.
func TestPostgresPredictionRules(t *testing.T) {
	p := newPredicting(t, "Ada", "Grace").keyed(t)
	ctx, ada, grace := t.Context(), p.people["Ada"], p.people["Grace"]
	for name, file := range map[string]uuid.UUID{
		"another's":          p.upload(t, grace, media.PurposeCompetitionPrediction, answers()),
		"of another purpose": p.upload(t, ada, media.PurposeCompetitionSubmission, answers()),
		"none":               uuid.New(),
	} {
		if _, _, err := p.preds.Submit(ctx, ada, p.id, p.first, file); !errors.Is(err, competition.ErrFileInvalid) {
			t.Errorf("a file %s: %v", name, err)
		}
	}
	if _, err := p.submit(t, "Ada", strings.Repeat("a", 1<<20+1)); !errors.Is(err, competition.ErrFileTooBig) {
		t.Errorf("a big file: %v", err)
	}
	outsider := authz.Principal{ID: p.registered(t, "Hedy", "Lamarr").OwnerID.String()}
	for name, who := range map[string]authz.Principal{"who does not compete": outsider, "an organizer": agcLeader} {
		if _, _, err := p.preds.Submit(ctx, who, p.id, p.first, uuid.New()); !errors.Is(err, competition.ErrFileInvalid) {
			t.Errorf("%s sends a file that is none: %v", name, err)
		}
		if _, _, err := p.preds.Submit(ctx, who, p.id, p.first, p.upload(t, who, media.PurposeCompetitionPrediction, answers())); !errors.Is(err, competition.ErrNotFound) {
			t.Errorf("%s sends: %v", name, err)
		}
		if _, err := p.preds.Mine(ctx, who, p.id, p.first); !errors.Is(err, competition.ErrNotFound) {
			t.Errorf("%s reads: %v", name, err)
		}
	}

	// A file that cannot be scored is not one of the day's.
	broken := p.sent(t, "Ada", "id,label\nr0,doğru\n")
	p.scored(t)
	if mine := p.mine(t, "Ada"); mine.LeftToday != 3 || mine.Predictions[0].ID != broken || mine.Predictions[0].State != competition.PredictionFailed || mine.Predictions[0].Failure != metric.ErrRowCount {
		t.Fatalf("a broken file: %+v", mine)
	}
	for range 3 {
		p.sent(t, "Ada", answers())
	}
	_, err := p.submit(t, "Ada", answers())
	wantRefusal(t, "a fourth", err, competition.PredictionsLimit)
	if mine := p.mine(t, "Ada"); mine.LeftToday != 0 || mine.CanSubmit || mine.SubmitRefusal != competition.PredictionsLimit || !mine.CanSelect {
		t.Errorf("after three: %+v", mine)
	}
	// The day is Istanbul's: what was sent the evening before its midnight is
	// yesterday's.
	if _, err := p.pool.Exec(ctx, `UPDATE competition_predictions
		SET submitted_at = (date_trunc('day', now() AT TIME ZONE 'Europe/Istanbul') AT TIME ZONE 'Europe/Istanbul') - interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	if mine := p.mine(t, "Ada"); mine.LeftToday != 3 {
		t.Errorf("the day after: %d left", mine.LeftToday)
	}
	if _, err := p.pool.Exec(ctx, `UPDATE competition_predictions
		SET submitted_at = date_trunc('day', now() AT TIME ZONE 'Europe/Istanbul') AT TIME ZONE 'Europe/Istanbul'`); err != nil {
		t.Fatal(err)
	}
	if mine := p.mine(t, "Ada"); mine.LeftToday != 0 {
		t.Errorf("since midnight: %d left", mine.LeftToday)
	}

	// Broken ones have an end too.
	for range 20 {
		p.sent(t, "Grace", "x")
		p.scored(t)
	}
	_, err = p.submit(t, "Grace", answers())
	wantRefusal(t, "after 20 broken ones", err, competition.PredictionsLimit)

	// Only between the Stage's dates.
	window := func(startsAt, endsAt string) {
		t.Helper()
		if _, err := p.pool.Exec(ctx, `UPDATE competition_stages SET starts_at = now() + $2::interval, ends_at = now() + $3::interval WHERE id = $1`, p.first, startsAt, endsAt); err != nil {
			t.Fatal(err)
		}
	}
	window("1 hour", "2 hours")
	_, err = p.submit(t, "Ada", answers())
	wantRefusal(t, "before it starts", err, competition.PredictionsNotOpen)
	window("-2 hours", "-1 hour")
	_, err = p.submit(t, "Ada", answers())
	wantRefusal(t, "after it ended", err, competition.PredictionsClosed)
	wantRefusal(t, "a choice after it ended", errOf(p.preds.Select(ctx, ada, p.id, p.first, []uuid.UUID{})), competition.PredictionsClosed)
}

func errOf[T any](_ T, err error) error { return err }

// A team sends together: one count for the day, for all of them.
func TestPostgresATeamSharesTheDay(t *testing.T) {
	p := newPredicting(t, "Alan")
	ctx := t.Context()
	c := p.createMode(t, competition.CreateInput{EntrantMode: competition.ModeTeam})
	ada, grace := p.registered(t, "Ada", "Işık"), p.registered(t, "Grace", "Işık")
	p.team(t, c.ID, "Kediler", ada.ID, grace.ID)
	p.run(t, c)
	p.id, p.first = c.ID, c.Stages[0].ID
	p.people = map[string]authz.Principal{"Ada": {ID: ada.OwnerID.String()}, "Grace": {ID: grace.OwnerID.String()}}
	if _, err := p.change(t, metricConfig); err != nil {
		t.Fatal(err)
	}
	p = p.keyed(t)
	names := []string{"Ada", "Grace", "Ada", "Grace", "Ada", "Grace"}
	files := make([]uuid.UUID, len(names))
	for i, name := range names {
		files[i] = p.upload(t, p.people[name], media.PurposeCompetitionPrediction, answers())
	}
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() { _, _, errs[i] = p.preds.Submit(ctx, p.people[name], p.id, p.first, files[i]) })
	}
	wg.Wait()
	taken := 0
	for _, err := range errs {
		if err == nil {
			taken++
			continue
		}
		wantRefusal(t, "one too many", err, competition.PredictionsLimit)
	}
	if taken != 3 {
		t.Errorf("%d were taken, want 3", taken)
	}
	if a, g := p.mine(t, "Ada"), p.mine(t, "Grace"); len(a.Predictions) != 3 || asJSON(t, a) != asJSON(t, g) {
		t.Errorf("Ada reads %+v, Grace %+v", a, g)
	}
}

// What the Entrant chose makes the result, and nothing else of theirs.
func TestPostgresChoosingPredictions(t *testing.T) {
	p := newPredicting(t, "Ada", "Grace").keyed(t)
	ctx, ada := t.Context(), p.people["Ada"]
	// The best public score, a better private one, and the best private one.
	best, chosen, missed := p.sent(t, "Ada", p.wrong(0, 9)), p.sent(t, "Ada", p.wrong(3, 5)), p.sent(t, "Ada", p.wrong(6, 1))
	graces := p.sent(t, "Grace", p.wrong(0, 0))
	// One that waits to be scored may be chosen.
	if _, err := p.preds.Select(ctx, ada, p.id, p.first, []uuid.UUID{chosen, chosen}); err != nil {
		t.Fatal(err)
	}
	p.scored(t)
	if got, want := p.table(t, p.first), "1 Grace 100, 2 Ada 61.538"; got != want {
		t.Errorf("one chosen: %s, want %s", got, want)
	}
	mine, err := p.preds.Select(ctx, ada, p.id, p.first, []uuid.UUID{best, missed})
	if err != nil {
		t.Fatal(err)
	}
	for _, sent := range mine.Predictions {
		if sent.Final != (sent.ID != chosen) {
			t.Errorf("%s: final %v", sent.ID, sent.Final)
		}
	}
	if got, want := p.table(t, p.first), "1 Grace 100, 2 Ada 92.308"; got != want {
		t.Errorf("two chosen: %s, want %s", got, want)
	}
	for name, tc := range map[string]struct {
		ids  []uuid.UUID
		want error
	}{
		"three":     {[]uuid.UUID{best, chosen, missed}, competition.ErrTooManySelected},
		"another's": {[]uuid.UUID{graces}, competition.ErrPredictionNotFound},
		"none such": {[]uuid.UUID{best, uuid.New()}, competition.ErrPredictionNotFound},
	} {
		if _, err := p.preds.Select(ctx, ada, p.id, p.first, tc.ids); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	// A preview made before the choice is not published after it.
	seen := p.preview(t, p.id).BasedOn
	if _, err := p.preds.Select(ctx, ada, p.id, p.first, []uuid.UUID{}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.svc.PublishResult(ctx, agcLeader, p.id, competition.PublishInput{BasedOn: seen}); !errors.Is(err, competition.ErrResultChanged) {
		t.Errorf("published over a new choice: %v", err)
	}
	if got, want := p.table(t, p.first), "1 Grace 100, 2 Ada 61.538"; got != want {
		t.Errorf("none chosen: %s, want %s", got, want)
	}
}

// Whose the key is, and until when it changes.
func TestPostgresTheAnswerKey(t *testing.T) {
	p := newPredicting(t, "Ada")
	ctx := t.Context()
	if key, err := p.preds.Key(ctx, agcLeader, p.id, p.first); err != nil || key != nil {
		t.Fatalf("without a key: %+v, %v", key, err)
	}
	set := func(who authz.Principal, stage uuid.UUID, data string) error {
		t.Helper()
		return errOf(p.preds.SetKey(ctx, who, p.id, stage, p.upload(t, who, media.PurposeCompetitionAnswerKey, data)))
	}
	var refused *metric.FileError
	if err := set(agcLeader, p.first, "id,label\nr0,doğru\nr0,yanlış\n"); !errors.As(err, &refused) || refused.Reason != metric.ErrRowTwice || refused.Line != 3 {
		t.Errorf("a key that is none: %v", err)
	}
	if err := set(agcLeader, p.final, answers()); !errors.Is(err, competition.ErrNotPredicted) {
		t.Errorf("a Stage scored by hand: %v", err)
	}
	if err := set(agcLeader, uuid.New(), answers()); !errors.Is(err, competition.ErrStageNotFound) {
		t.Errorf("no Stage: %v", err)
	}
	for name, who := range map[string]authz.Principal{"a member": agcMember, "a competitor": p.people["Ada"]} {
		if err := set(who, p.first, answers()); !errors.Is(err, competition.ErrForbidden) {
			t.Errorf("%s sets it: %v", name, err)
		}
		if _, err := p.preds.Key(ctx, who, p.id, p.first); !errors.Is(err, competition.ErrForbidden) {
			t.Errorf("%s reads it: %v", name, err)
		}
		if _, err := p.preds.List(ctx, who, p.id, p.first, p.entrants["Ada"]); !errors.Is(err, competition.ErrForbidden) {
			t.Errorf("%s lists: %v", name, err)
		}
	}
	if _, err := p.preds.SetKey(ctx, agcLeader, p.id, p.first, p.upload(t, ykMember, media.PurposeCompetitionAnswerKey, answers())); !errors.Is(err, competition.ErrFileInvalid) {
		t.Errorf("another's upload: %v", err)
	}
	p = p.keyed(t)

	// The same file again writes nothing; another one takes its place and the
	// split stays.
	seed := func() (seed string, at time.Time) {
		t.Helper()
		if err := p.pool.QueryRow(ctx, `SELECT encode(split_seed, 'hex'), updated_at FROM competition_metric_keys WHERE stage_id = $1`, p.first).Scan(&seed, &at); err != nil {
			t.Fatal(err)
		}
		return seed, at
	}
	before, at := seed()
	var file uuid.UUID
	if err := p.pool.QueryRow(ctx, `SELECT media_id FROM competition_metric_keys WHERE stage_id = $1`, p.first).Scan(&file); err != nil {
		t.Fatal(err)
	}
	if _, err := p.preds.SetKey(ctx, agcLeader, p.id, p.first, file); err != nil {
		t.Fatal(err)
	}
	if same, again := seed(); same != before || !again.Equal(at) {
		t.Error("the same file was written again")
	}
	if err := set(agcLeader, p.first, answers(3)); err != nil {
		t.Fatal(err)
	}
	if same, again := seed(); same != before || again.Equal(at) {
		t.Error("another file was not written, or drew another split")
	}
	var detached bool
	if err := p.pool.QueryRow(ctx, `SELECT status = 'detached' FROM media WHERE id = $1`, file).Scan(&detached); err != nil || !detached {
		t.Errorf("the replaced file is detached: %v, %v", detached, err)
	}

	// For another metric it has to be set again.
	if _, err := p.change(t, `{"metric":"rmse"}`); err != nil {
		t.Fatal(err)
	}
	if key, err := p.preds.Key(ctx, agcLeader, p.id, p.first); err != nil || key.Ready {
		t.Errorf("another metric: %+v, %v", key, err)
	}
	_, err := p.submit(t, "Ada", answers())
	wantRefusal(t, "a key of another metric", err, competition.PredictionsNotTaken)
	if _, err := p.change(t, metricConfig); err != nil {
		t.Fatal(err)
	}

	// A key nobody could match failed what came; it is not kept for that.
	if err := set(agcLeader, p.first, "id,label\nx0,doğru\nx1,yanlış\n"); err != nil {
		t.Fatal(err)
	}
	p.sent(t, "Ada", answers())
	if key, err := p.preds.Key(ctx, agcLeader, p.id, p.first); err != nil || !key.Locked {
		t.Errorf("while one waits: %+v, %v", key, err)
	}
	if err := set(agcLeader, p.first, answers()); !errors.Is(err, competition.ErrPredictionsExist) {
		t.Errorf("another key while one waits: %v", err)
	}
	p.scored(t)
	if key, err := p.preds.Key(ctx, agcLeader, p.id, p.first); err != nil || key.Locked {
		t.Errorf("after one that failed: %+v, %v", key, err)
	}
	for _, config := range []string{`{"metric":"f1_macro","publicFraction":0.5}`, metricConfig} {
		if _, err := p.change(t, config); err != nil {
			t.Errorf("%s after one that failed: %v", config, err)
		}
	}
	if err := set(agcLeader, p.first, answers()); err != nil {
		t.Errorf("a key that matches, after one that failed: %v", err)
	}

	// From the first one scored on nothing that made its scores changes.
	p.sent(t, "Ada", answers())
	p.scored(t)
	if key, err := p.preds.Key(ctx, agcLeader, p.id, p.first); err != nil || !key.Locked {
		t.Errorf("after a prediction: %+v, %v", key, err)
	}
	if err := set(agcLeader, p.first, answers()); !errors.Is(err, competition.ErrPredictionsExist) {
		t.Errorf("another key: %v", err)
	}
	for name, config := range map[string]string{"the metric": `{"metric":"f1_macro","publicFraction":0.35}`, "the public rows": `{"metric":"accuracy","publicFraction":0.5}`} {
		if _, err := p.change(t, config); !errors.Is(err, competition.ErrPredictionsExist) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := p.svc.UpdateStage(ctx, agcLeader, p.id, p.first, competition.StageInput{Strategy: new("manual"), Config: json.RawMessage(`{}`), Reason: "Elle"}); !errors.Is(err, competition.ErrPredictionsExist) {
		t.Errorf("another strategy: %v", err)
	}
	if _, err := p.change(t, `{"metric":"accuracy","publicFraction":0.35,"dailyLimit":4}`); err != nil {
		t.Errorf("the daily limit: %v", err)
	}
	history, err := p.svc.History(ctx, agcLeader, p.id)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(asJSON(t, history), `"metricKey"`); n != 4 {
		t.Errorf("%d changes of the key in the history, want 4", n)
	}
}

// An organizer who competes neither sets the key nor reads what anybody's
// predictions are worth before a result is published.
func TestPostgresPredictionsOfAnOrganizerWhoCompetes(t *testing.T) {
	p := newPredicting(t, "Ada").alone(t).keyed(t)
	ctx := t.Context()
	tk, err := p.tickets.Create(ctx, ticket.Ticket{EventID: p.event.ID, TicketType: ticket.Registered, OwnerID: new(uuid.MustParse(agcLeader.ID))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.svc.AddEntrants(ctx, ykMember, p.id, []uuid.UUID{tk.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.preds.SetKey(ctx, agcLeader, p.id, p.first, p.upload(t, agcLeader, media.PurposeCompetitionAnswerKey, answers())); !errors.Is(err, competition.ErrCompetesHere) {
		t.Errorf("sets the key: %v", err)
	}
	if _, err := p.preds.List(ctx, agcLeader, p.id, p.first, p.entrants["Ada"]); !errors.Is(err, competition.ErrCompetesHere) {
		t.Errorf("lists: %v", err)
	}
	if _, err := p.svc.LeaderboardAt(ctx, agcLeader, p.id, &p.first, nil); !errors.Is(err, competition.ErrCompetesHere) {
		t.Errorf("reads the table: %v", err)
	}
	if _, err := p.svc.PreviewResult(ctx, agcLeader, p.id); !errors.Is(err, competition.ErrCompetesHere) {
		t.Errorf("previews the result: %v", err)
	}
	if _, err := p.preds.List(ctx, ykMember, p.id, p.first, p.entrants["Ada"]); err != nil {
		t.Errorf("another organizer: %v", err)
	}
}

// Nor does one who tried to stop competing, whichever way they came in, nor one
// who came into a team that has a prediction.
func TestPostgresAnOrganizerDoesNotStopPredicting(t *testing.T) {
	s := newSignup(t)
	ctx := t.Context()
	c, err := s.svc.Get(ctx, agcLeader, s.id)
	if err != nil {
		t.Fatal(err)
	}
	p := predictionsOf(s.fixture, s.pool)
	p.id, p.first = s.id, c.Stages[0].ID
	if _, err := p.change(t, metricConfig); err != nil {
		t.Fatal(err)
	}
	p = p.keyed(t)
	ada, linus := s.someone(t, "Ada"), s.someone(t, "Linus")
	p.people = map[string]authz.Principal{"Ada": ada}
	team := s.opened(t, ada, "Kediler").Team.ID
	organizers := s.competingOrganizers(t)
	refusedThem(t, organizers, map[string]func(authz.Principal) error{"sets the key": func(who authz.Principal) error {
		_, err := p.preds.SetKey(ctx, who, p.id, p.first, p.upload(t, who, media.PurposeCompetitionAnswerKey, answers()))
		return err
	}})

	code := s.code(t, ada)
	p.sent(t, "Ada", p.wrong(0, 1))
	_, err = s.teams.Join(ctx, linus, s.id, code)
	teamRefused(t, "into a prediction that waits", err, competition.TeamRefusedScored)
	p.scored(t)
	_, err = s.teams.Join(ctx, linus, s.id, code)
	teamRefused(t, "into a scored prediction", err, competition.TeamRefusedScored)
	closedToThem(t, organizers, map[string]func(authz.Principal) error{
		"a team's predictions": func(who authz.Principal) error {
			_, err := p.preds.List(ctx, who, p.id, p.first, team)
			return err
		},
		"the table": func(who authz.Principal) error {
			_, err := p.svc.LeaderboardAt(ctx, who, p.id, &p.first, nil)
			return err
		},
		"the table's file": func(who authz.Principal) error {
			_, err := p.svc.ExportLeaderboard(ctx, who, p.id, &p.first, false)
			return err
		},
	})

	// A file that could not be scored gives nothing to come into.
	bora := s.someone(t, "Bora")
	p.people["Bora"] = bora
	s.opened(t, bora, "Köpekler")
	code = s.code(t, bora)
	p.sent(t, "Bora", "id,label\nr0,doğru\n")
	p.scored(t)
	s.joined(t, linus, code)
}

// What the scorer does when it, or what it reads, fails.
func TestPostgresPredictionScorer(t *testing.T) {
	p := newPredicting(t, "Ada", "Grace").keyed(t)
	ctx := t.Context()
	row := func(id uuid.UUID) (got string) {
		t.Helper()
		if err := p.pool.QueryRow(ctx, `SELECT concat_ws(' ', state, attempts, failure, claimed_until > now()) FROM competition_predictions WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	later := func() {
		t.Helper()
		if _, err := p.pool.Exec(ctx, `UPDATE competition_predictions SET claimed_until = now() - interval '1 second' WHERE claimed_until IS NOT NULL`); err != nil {
			t.Fatal(err)
		}
	}
	if found, err := p.scorer.Next(ctx); found || err != nil {
		t.Fatalf("nothing waits: %v, %v", found, err)
	}
	id := p.sent(t, "Grace", answers())
	p.files.down = media.ErrPrivateUnavailable
	if found, err := p.scorer.Next(ctx); !found || !errors.Is(err, media.ErrPrivateUnavailable) {
		t.Fatalf("a storage that is down: %v, %v", found, err)
	}
	if got := row(id); got != "queued 1 t" {
		t.Errorf("after it: %s", got)
	}
	if found, err := p.scorer.Next(ctx); found || err != nil {
		t.Errorf("tried again at once: %v, %v", found, err)
	}
	// However long the storage is down, whoever sent it does not send it again:
	// it waits at most five minutes between two tries, and does not hold up the
	// others.
	for range 11 {
		later()
		if _, err := p.scorer.Next(ctx); err == nil {
			t.Fatal("scored without its file")
		}
	}
	if got := row(id); got != "queued 12 t" {
		t.Errorf("after twelve tries: %s", got)
	}
	var soon bool
	if err := p.pool.QueryRow(ctx, `SELECT claimed_until < now() + interval '6 minutes' FROM competition_predictions WHERE id = $1`, id).Scan(&soon); err != nil || !soon {
		t.Errorf("tried again soon: %v, %v", soon, err)
	}
	p.files.down = nil
	later()
	if found, err := p.scorer.Next(ctx); !found || err != nil || row(id) != "scored 13" {
		t.Errorf("once it is back: %v, %v, %s", found, err, row(id))
	}

	// One whose file is not there is given up after six tries, however often the
	// storage was down in between.
	lost := p.sent(t, "Grace", answers())
	var file string
	if err := p.pool.QueryRow(ctx, `SELECT 'files/' || media_id FROM competition_predictions WHERE id = $1`, lost).Scan(&file); err != nil {
		t.Fatal(err)
	}
	delete(p.files.data, file)
	for try := range 9 {
		p.files.down = nil
		if try < 3 {
			p.files.down = media.ErrPrivateUnavailable
		}
		if _, err := p.scorer.Next(ctx); err == nil {
			t.Fatal("scored without its file")
		}
		if want := "failed 9 not_scored"; try == 8 && row(lost) != want {
			t.Errorf("after six tries: %s, want %s", row(lost), want)
		} else if try == 7 && row(lost) != "queued 8 t" {
			t.Errorf("after five: %s", row(lost))
		}
		later()
	}

	// Two scorers take one each.
	a, b := p.sent(t, "Ada", answers()), p.sent(t, "Ada", p.wrong(0, 1))
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if found, err := p.scorer.Next(ctx); !found || err != nil {
				t.Errorf("one of two: %v, %v", found, err)
			}
		})
	}
	wg.Wait()
	if row(a) != "scored 1" || row(b) != "scored 1" {
		t.Errorf("two scorers: %s and %s", row(a), row(b))
	}

	// What went out of the queue meanwhile is not written over.
	gone := p.sent(t, "Ada", answers())
	if _, err := p.pool.Exec(ctx, `UPDATE competition_predictions SET state = 'failed', failure = 'removed', media_id = NULL WHERE id = $1`, gone); err != nil {
		t.Fatal(err)
	}
	if found, err := p.scorer.Next(ctx); found || err != nil {
		t.Errorf("a file that went: %v, %v", found, err)
	}
	stopping, stop := context.WithCancel(ctx)
	stopped := p.scorer.Run(stopping, t.Logf)
	last := p.sent(t, "Ada", answers())
	for deadline := time.Now().Add(20 * time.Second); row(last) != "scored 1"; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("never scored: %s", row(last))
		}
	}
	stop()
	<-stopped
}

// The account's erasure takes the files and who sent them; the scores, and with
// them the result, stay.
func TestPostgresAnErasureTakesThePredictions(t *testing.T) {
	p := newPredicting(t, "Ada", "Grace").keyed(t)
	ctx := t.Context()
	scored := p.sent(t, "Ada", p.wrong(1, 1))
	p.scored(t)
	waits := p.sent(t, "Ada", answers())
	graces := p.sent(t, "Grace", answers())
	id := uuid.MustParse(p.people["Ada"].ID)
	if _, err := p.users.RequestDeletion(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if err := user.NewPostgresStore(p.pool).AnonymizeAccount(ctx, id, time.Now().UTC(), nil); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[uuid.UUID]string{scored: "scored 85714 92308 0", waits: "failed removed 0", graces: "queued 2"} {
		var got string
		if err := p.pool.QueryRow(ctx, `SELECT concat_ws(' ', state, failure, public_score, private_score, num_nonnulls(media_id, submitted_by))
			FROM competition_predictions WHERE id = $1`, id).Scan(&got); err != nil || got != want {
			t.Errorf("%s, %v; want %s", got, err, want)
		}
	}
	var purged int
	if err := p.pool.QueryRow(ctx, `SELECT count(*) FROM media WHERE purpose = 'competition_prediction' AND status = 'detached' AND uploaded_by IS NULL`).Scan(&purged); err != nil || purged != 2 {
		t.Errorf("%d files let go, want 2 (%v)", purged, err)
	}
	if row := p.board(t, p.first).Rows[0]; row.EntrantID != p.entrants["Ada"] || row.Score == nil || *row.Score != 92308 || strings.Contains(row.DisplayName, "Ada") {
		t.Errorf("the table: %+v", row)
	}
}

// Off, no Stage is made one; one there is stays, and is ranked as it was.
func TestPostgresPredictionsOff(t *testing.T) {
	p := newPredicting(t, "Ada").keyed(t)
	ctx := t.Context()
	p.sent(t, "Ada", p.wrong(0, 1))
	p.scored(t)
	off := competition.NewService(p.store, p.events, authz.NewAuthorizer(authz.DefaultPolicy()))
	if got := off.Strategies(); !slices.Equal(got, []string{"manual", "problems"}) {
		t.Errorf("offered: %v", got)
	}
	if got := p.svc.Strategies(); !slices.Equal(got, []string{"manual", "metric", "problems"}) {
		t.Errorf("offered while on: %v", got)
	}
	_, err := off.UpdateStage(ctx, agcLeader, p.id, p.final, competition.StageInput{Strategy: new("metric"), Config: json.RawMessage(metricConfig), Reason: "Ölçü"})
	wantFields(t, err, competition.ErrStrategyUnknown, "strategy")
	p.svc = off
	if got := p.table(t, p.first); got != "1 Ada 92.308" {
		t.Errorf("the table there is: %s", got)
	}
}
