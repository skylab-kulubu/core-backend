package httpx_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// keyedNotifier is a Notify that keeps what each key was sent with.
type keyedNotifier struct {
	mu    sync.Mutex
	fail  bool
	err   error
	tries []string
	items map[string][]news.NoticeItem
}

func (f *keyedNotifier) NewsNotice(_ context.Context, key string, b news.NoticeBatch) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tries = append(f.tries, key)
	if f.items == nil {
		f.items = map[string][]news.NoticeItem{}
	}
	if before, ok := f.items[key]; ok && !slices.EqualFunc(before, b.Items, func(a, b news.NoticeItem) bool { return a.NewsID == b.NewsID }) {
		return fmt.Errorf("key %s: another body", key)
	}
	f.items[key] = b.Items
	if f.fail {
		return fmt.Errorf("notify down")
	}
	return f.err
}

func (e *newsEnv) at(shift time.Duration) {
	e.clock.Lock()
	defer e.clock.Unlock()
	e.shift = shift
}

func (e *newsEnv) waits(title string) string {
	e.t.Helper()
	id, _ := e.mustCreate("leader", newsAirlab, `{"kind":"haber","title":"`+title+`","summary":"s","body":"<p>b</p>"}`)
	e.mustAction("leader", id, "submit", "")
	return id
}

func (e *newsEnv) noticeOutcomes(kind string) []string {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT COALESCE(outcome, 'waiting') FROM news_notices WHERE kind = $1 ORDER BY created_at, id`, kind)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// A try again carries the same News under the same key; one that came
// meanwhile goes in a batch of its own.
func TestNewsNoticeBatchStaysTheSame(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.waits("Bir")
	e.waits("İki")
	notify := &keyedNotifier{fail: true}
	svc := e.service(notify)
	e.at(16 * time.Minute)
	if r, err := svc.NoticePass(context.Background()); err != nil || r.Retried != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	e.waits("Üç")
	notify.fail = false
	e.at(40 * time.Minute)
	if r, err := svc.NoticePass(context.Background()); err != nil || r.Sent != 2 {
		t.Fatalf("%+v %v", r, err)
	}
	if len(notify.tries) != 3 || notify.tries[0] != notify.tries[1] || notify.tries[2] == notify.tries[0] ||
		len(notify.items[notify.tries[0]]) != 2 || len(notify.items[notify.tries[2]]) != 1 {
		t.Fatalf("tries %v items %v", notify.tries, notify.items)
	}
}

// While a deployment is replaced, the core with the switch off leaves a due
// notice to the one that sends: whichever wrote it and whichever looks first.
func TestNewsNoticeIsLeftToTheCoreThatSends(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.waits("Bir")
	off, notify := e.service(nil), &keyedNotifier{}
	e.at(20 * time.Minute)
	if r, err := off.NoticePass(context.Background()); err != nil || r.Unsent != 0 {
		t.Fatalf("the switched-off core took it: %+v %v", r, err)
	}
	if r, err := e.service(notify).NoticePass(context.Background()); err != nil || r.Sent != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	// Alone, it closes what has waited ten minutes, and not what is newer.
	e.waits("İki")
	e.at(26 * time.Minute)
	e.waits("Üç")
	e.at(46 * time.Minute)
	if r, err := off.NoticePass(context.Background()); err != nil || r.Unsent != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	if got := e.noticeOutcomes("approval_requested"); fmt.Sprint(got) != "[sent unsent waiting]" {
		t.Fatalf("outcomes %v", got)
	}
}

// Two cores at once send a batch once, whole.
func TestNewsNoticesTwoCores(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	for i := range 6 {
		e.waits(fmt.Sprintf("Haber %d", i))
	}
	notify := &keyedNotifier{}
	e.at(16 * time.Minute)
	var wg sync.WaitGroup
	for _, svc := range []*news.Service{e.service(notify), e.service(notify), e.service(nil)} {
		wg.Go(func() {
			if _, err := svc.NoticePass(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(notify.tries) != 1 || len(notify.items[notify.tries[0]]) != 6 {
		t.Fatalf("tries %v items %v", notify.tries, notify.items)
	}
}

// The day's digest waits up to a day before it is due: the day it is tried
// for starts then.
func TestNewsDigestIsTriedForADayAfterItIsDue(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id := e.livePublished(newsAirlab, fullHaber)
	e.mustAction("leader", id, "unpublish", "")
	if _, err := e.pool.Exec(context.Background(), `UPDATE news_notices SET done_at = $1, outcome = 'sent' WHERE kind <> 'restricted'`, newsNow); err != nil {
		t.Fatal(err)
	}
	var due time.Time
	if err := e.pool.QueryRow(context.Background(), `SELECT due_at FROM news_notices WHERE kind = 'restricted'`).Scan(&due); err != nil {
		t.Fatal(err)
	}
	svc := e.service(&keyedNotifier{fail: true})
	e.at(due.Sub(newsNow) + 23*time.Hour)
	if r, err := svc.NoticePass(context.Background()); err != nil || r.Retried != 1 || r.Failed != 0 {
		t.Fatalf("within its day: %+v %v", r, err)
	}
	e.at(due.Sub(newsNow) + 25*time.Hour)
	if r, err := svc.NoticePass(context.Background()); err != nil || r.Failed != 1 {
		t.Fatalf("after it: %+v %v", r, err)
	}
}

// Nothing left to tell ends a notice unsent; a refusal for good ends it as
// failed. Neither is tried again.
func TestNewsNoticeEndings(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	e.waits("Bir")
	e.at(16 * time.Minute)
	if r, err := e.service(&keyedNotifier{err: news.ErrNothingToTell}).NoticePass(context.Background()); err != nil || r.Unsent != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	e.waits("İki")
	e.at(40 * time.Minute)
	if r, err := e.service(&keyedNotifier{err: news.ErrNoticeRefused}).NoticePass(context.Background()); err != nil || r.Failed != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	if got := e.noticeOutcomes("approval_requested"); fmt.Sprint(got) != "[unsent failed]" {
		t.Fatalf("outcomes %v", got)
	}
}

// An approval that publishes at once is told as one notice; one for later as
// two, the second when it goes live.
func TestNewsApprovalIsToldOnce(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	person := "/person/" + e.people["leader"].String()
	now, later := e.waits("Şimdi"), e.waits("Sonra")
	e.approve("yk", now, "")
	e.approve("yk", later, `,"publishAt":"`+at(newsNow.Add(time.Hour))+`"`)
	told := func(id string) (out []string) {
		for _, n := range newsNoticesOf(t, e, id) {
			if strings.Contains(n, person) {
				out = append(out, n)
			}
		}
		return out
	}
	if got := told(now); fmt.Sprint(got) != "[decided"+person+"/approved]" {
		t.Errorf("at once: %v", got)
	}
	e.pass(2 * time.Hour)
	if got := told(later); len(got) != 2 || !strings.HasPrefix(got[1], "published") && !strings.HasPrefix(got[0], "published") {
		t.Errorf("for later: %v", got)
	}
}

// What a notice says is read when it goes: the title, the owner, and whether
// the version still waits.
func TestNoticeNewsReadsTheRecordAsItIs(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	store := news.NewPostgresStore(e.pool)
	id := uuid.MustParse(e.waits("Bir"))
	var version uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `SELECT pending_version_id FROM news WHERE id = $1`, id).Scan(&version); err != nil {
		t.Fatal(err)
	}
	gone := uuid.New()
	items := []news.NoticeItem{{NewsID: id, VersionID: &gone}, {NewsID: id, VersionID: &version}, {NewsID: id}, {NewsID: gone}}
	read := func() []*news.NoticeNews {
		t.Helper()
		out, err := store.NoticeNews(context.Background(), items)
		if err != nil || len(out) != 4 {
			t.Fatalf("%v %v", out, err)
		}
		return out
	}
	got := read()
	if got[0] != nil || got[3] != nil || got[2] == nil || got[1] == nil || got[1].Title != "Bir" || got[1].Kind != "haber" ||
		got[1].Waiting != news.StateInReview || got[1].OwnerID == nil || got[1].SubmittedBy == nil {
		t.Fatalf("%+v", got[1])
	}
	e.approve("yk", id.String(), "")
	if got := read(); got[1].Waiting != "" || !got[1].Live {
		t.Fatalf("decided, still waiting: %+v", got[1])
	}
	// Narrowed before the notice goes: it went out all the same.
	e.mustAction("yk", id.String(), "restrict", `{"expiresAt":"`+e.now().Add(48*time.Hour).UTC().Format(time.RFC3339)+`"}`)
	if got := read(); !got[1].Live {
		t.Fatalf("narrowed since: %+v", got[1])
	}
}

// An approval just before the version's time says it is approved, and the
// publication has a notice of its own: the first does not say it is out too,
// however late it goes.
func TestNewsApprovedBeforeItsTimeIsNotToldLiveTwice(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	id := e.waits("Bir")
	var version uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `SELECT pending_version_id FROM news WHERE id = $1`, id).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if r := e.approve("yk", id, `,"publishAt":"`+at(newsNow.Add(5*time.Minute))+`"`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	e.at(6 * time.Minute)
	if r, err := e.service(nil).Pass(context.Background()); err != nil || r.Published != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	notify := &fakeNotifier{}
	if r, err := e.service(notify).NoticePass(context.Background()); err != nil || r.Sent != 2 {
		t.Fatalf("%+v %v", r, err)
	}
	if notify.batches[0].Kind != news.NoticeDecided || notify.batches[1].Kind != news.NoticePublished {
		t.Fatalf("%+v", notify.batches)
	}
	got, err := news.NewPostgresStore(e.pool).NoticeNews(context.Background(), notify.batches[0].Items)
	if err != nil || len(got) != 1 || got[0] == nil || got[0].Live || *notify.batches[0].Items[0].VersionID != version {
		t.Fatalf("%+v %v", got, err)
	}
}

// hangingNotifier is a Notify that answers nothing until told to.
type hangingNotifier struct {
	asked  chan struct{}
	answer chan error
}

func (f *hangingNotifier) NewsNotice(ctx context.Context, _ string, _ news.NoticeBatch) error {
	f.asked <- struct{}{}
	select {
	case err := <-f.answer:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// While a notice hangs, a version whose time came goes out; the notice is
// tried again a minute after the try ended, not after it began.
func TestNewsGoesOutWhileANoticeHangs(t *testing.T) {
	t.Parallel()
	e := newNewsEnv(t, news.ModeOn)
	timed := e.waits("Saatli")
	if r := e.approve("yk", timed, `,"publishAt":"`+at(newsNow.Add(20*time.Minute))+`"`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if _, err := e.service(&keyedNotifier{}).NoticePass(context.Background()); err != nil {
		t.Fatal(err)
	}
	waiting := e.waits("Bekleyen")
	e.at(16 * time.Minute)
	notify := &hangingNotifier{asked: make(chan struct{}), answer: make(chan error)}
	svc := e.service(notify)
	done := make(chan news.NoticeReport, 1)
	go func() {
		r, err := svc.NoticePass(context.Background())
		if err != nil {
			t.Error(err)
		}
		done <- r
	}()
	<-notify.asked
	e.at(21 * time.Minute)
	if r, err := svc.Pass(context.Background()); err != nil || r.Published != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	if got := e.doc(timed)["publication"]; got != news.PublicationLive {
		t.Fatalf("publication %v", got)
	}
	var published time.Time
	if err := e.pool.QueryRow(context.Background(), `UPDATE news_notices SET done_at = $2, outcome = 'sent'
		WHERE news_id = $1 AND kind = 'published' RETURNING created_at`, timed, newsNow).Scan(&published); err != nil {
		t.Fatal(err)
	}
	notify.answer <- fmt.Errorf("notify down")
	if r := <-done; r != (news.NoticeReport{Retried: 1}) {
		t.Fatalf("%+v", r)
	}
	var next time.Time
	if err := e.pool.QueryRow(context.Background(), `SELECT next_attempt_at FROM news_notices
		WHERE news_id = $1 AND kind = 'approval_requested'`, waiting).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if next.Before(published.Add(time.Minute)) {
		t.Fatalf("next try %s, the last ended after %s", next, published)
	}
}
