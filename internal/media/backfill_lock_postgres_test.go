package media_test

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/sessionlock"
	"github.com/skylab-kulubu/core-backend/internal/testpostgres"
)

// replicaLock is one replica's lock, counting the times another held it.
type replicaLock struct {
	*sessionlock.Lock
	refused atomic.Int64
}

func newReplicaLock(pool *pgxpool.Pool) *replicaLock {
	return &replicaLock{Lock: sessionlock.New(pool, "core-backend backfill test")}
}

func (l *replicaLock) Hold(ctx context.Context) (bool, error) {
	held, err := l.Lock.Hold(ctx)
	if err == nil && !held {
		l.refused.Add(1)
	}
	return held, err
}

// replicaStore is the shared store as one replica reads it, counting its
// looks for pending records.
type replicaStore struct {
	*media.MemoryStore
	listed atomic.Int64
}

func (s *replicaStore) ListPendingServingPolicy(ctx context.Context, after uuid.UUID, limit int) ([]media.Media, error) {
	defer s.listed.Add(1)
	return s.MemoryStore.ListPendingServingPolicy(ctx, after, limit)
}

// slowBlob counts the metadata writes of each object; each waits for open.
type slowBlob struct {
	*media.MemoryBlob
	started chan struct{}
	open    chan struct{}
	mu      sync.Mutex
	writes  map[string]int
}

func (b *slowBlob) SetMetadata(ctx context.Context, key string, meta media.BlobMetadata) error {
	select {
	case b.started <- struct{}{}:
	default:
	}
	select {
	case <-b.open:
	case <-ctx.Done():
		return ctx.Err()
	}
	b.mu.Lock()
	b.writes[key]++
	b.mu.Unlock()
	return b.MemoryBlob.SetMetadata(ctx, key, meta)
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func startedBlob(t *testing.T, blob *slowBlob) {
	t.Helper()
	select {
	case <-blob.started:
	case <-time.After(20 * time.Second):
		t.Fatal("the first replica never started its pass")
	}
}

func lockedBackfill(t *testing.T) (*media.MemoryStore, *slowBlob, []string) {
	store, blobs := media.NewMemoryStore(), media.NewMemoryBlob()
	var keys []string
	for i := range 30 {
		keys = append(keys, legacyMedia(t, store, blobs, media.Media{
			Name: "page.html", Type: "text/html", Kind: media.KindFile, Key: "files/page-" + strconv.Itoa(i),
		}).Key)
	}
	return store, &slowBlob{MemoryBlob: blobs, started: make(chan struct{}, 1), open: make(chan struct{}), writes: map[string]int{}}, keys
}

// Two replicas start together. One makes the pass; the other does not look
// for work meanwhile, reports nothing, and finds nothing left when its turn
// comes: every object is written once.
func TestPostgresTwoReplicasMakeABackfillOnce(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	shared, blobs, keys := lockedBackfill(t)
	var reported backgroundErrors
	first, second := &replicaStore{MemoryStore: shared}, &replicaStore{MemoryStore: shared}
	secondLock := newReplicaLock(pool)

	media.MaintainServingPolicyBackfill(ctx, newReplicaLock(pool), first, blobs, time.Millisecond, reported.add)
	startedBlob(t, blobs)
	media.MaintainServingPolicyBackfill(ctx, secondLock, second, blobs, time.Millisecond, reported.add)
	waitUntil(t, "the second replica asked for the lock again", func() bool { return secondLock.refused.Load() >= 3 })
	if listed := second.listed.Load(); listed != 0 {
		t.Fatalf("the second replica looked for work %d times while the first made the pass", listed)
	}

	close(blobs.open)
	waitUntil(t, "the second replica got its turn", func() bool { return second.listed.Load() > 0 })
	blobs.mu.Lock()
	defer blobs.mu.Unlock()
	for _, key := range keys {
		if blobs.writes[key] != 1 {
			t.Errorf("%s written %d times, want once", key, blobs.writes[key])
		}
	}
	if errs := reported.list(); len(errs) != 0 {
		t.Errorf("reported %v", errs)
	}
}

// The replica that makes the pass stops half way: the one that skipped it
// finishes the work without a restart.
func TestPostgresTheOtherReplicaFinishesABackfillCutShort(t *testing.T) {
	pool := testpostgres.Start(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	firstCtx, stopFirst := context.WithCancel(ctx)
	defer stopFirst()
	store, blobs, keys := lockedBackfill(t)
	var reported backgroundErrors
	secondLock := newReplicaLock(pool)

	media.MaintainServingPolicyBackfill(firstCtx, newReplicaLock(pool), store, blobs, time.Millisecond, reported.add)
	startedBlob(t, blobs)
	media.MaintainServingPolicyBackfill(ctx, secondLock, store, blobs, time.Millisecond, reported.add)
	waitUntil(t, "the second replica was refused the lock", func() bool { return secondLock.refused.Load() > 0 })

	stopFirst()
	close(blobs.open)
	for _, key := range keys {
		waitUntil(t, key+" was rewritten", func() bool {
			got, _ := blobs.Metadata(key)
			return got.ContentType == "application/octet-stream"
		})
	}
	if errs := reported.list(); len(errs) != 0 {
		t.Errorf("reported %v", errs)
	}
}
