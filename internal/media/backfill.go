package media

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

const (
	coverColorBackfillBatchSize = 25
	backfillBatchSize           = 25
)

// BackfillCoverColors picks the cover colours of a batch of images stored
// without them. Each image decodes within the decode budget.
func BackfillCoverColors(ctx context.Context, store Store, blobs BlobStore, budget *DecodeBudget) (int, bool, error) {
	items, err := store.ListPendingCoverColors(ctx, coverColorBackfillBatchSize)
	if err != nil {
		return 0, false, err
	}
	for i, item := range items {
		data, err := blobs.Read(ctx, item.Key)
		if err != nil {
			return i, false, err
		}
		colors, err := coverColorsInSlot(ctx, budget, data, ExtractCoverColors)
		if err != nil {
			return i, false, err
		}
		if err := store.SetCoverColors(ctx, item.ID, colors); err != nil {
			return i, false, err
		}
	}
	return len(items), len(items) < coverColorBackfillBatchSize, nil
}

// coverColorsInSlot picks an image's cover colours within one decode
// slot, released however picking ends. A pick that panics picks none
// (cover colours are decoration) rather than keep the slot or stop the
// backfill goroutine, which nothing else recovers.
func coverColorsInSlot(ctx context.Context, budget *DecodeBudget, data []byte, pick func([]byte) []string) (colors []string, err error) {
	release, err := budget.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	defer func() {
		if recover() != nil {
			colors = []string{}
		}
	}()
	return pick(data), nil
}

// MaintainCoverColorBackfill runs BackfillCoverColors in the background until
// no image is without its cover colours. Its passes are made under lock
// (MaintainBackfill).
func MaintainCoverColorBackfill(ctx context.Context, lock BackfillLock, store Store, blobs BlobStore, budget *DecodeBudget, retryEvery time.Duration, onError func(error)) {
	MaintainBackfill(ctx, lock, func(ctx context.Context) (BackfillReport, error) {
		var report BackfillReport
		for {
			applied, done, err := BackfillCoverColors(ctx, store, blobs, budget)
			report.Applied += applied
			if err != nil || done {
				return report, err
			}
		}
	}, retryEvery, onError)
}

// BackfillReport counts one pass of a backfill.
type BackfillReport struct {
	Applied int
	Failed  int
}

// BackfillServingPolicy makes one pass over the media stored before the
// serving policy. Upload wrote those objects with the recorded type as their
// only metadata, so an object is rewritten in place only when the policy
// serves it differently; the record keeps its type and is only flagged. An
// object that is already gone has nothing left to serve and counts as done.
func BackfillServingPolicy(ctx context.Context, store Store, blobs BlobStore, onError func(error)) (BackfillReport, error) {
	return BackfillPass(ctx, "media", store.ListPendingServingPolicy,
		func(item Media) uuid.UUID { return item.ID },
		func(ctx context.Context, item Media) error { return applyServingPolicy(ctx, store, blobs, item) },
		onError)
}

// BackfillError is an item a backfill pass could not apply, named by kind
// and id.
type BackfillError struct {
	Kind string
	ID   uuid.UUID
	Err  error
}

func (e *BackfillError) Error() string { return fmt.Sprintf("%s %s: %v", e.Kind, e.ID, e.Err) }

func (e *BackfillError) Unwrap() error { return e.Err }

// BackfillPass walks every pending item once, by id in batches of 25, and
// applies each one. An item that fails is reported through onError as a
// *BackfillError and left pending for the next pass, so it never holds up
// the items after it. A cancelled ctx ends the pass with its error and the
// counts so far. apply must be idempotent: a pass cut short is run again.
func BackfillPass[T any](ctx context.Context, kind string, list func(ctx context.Context, after uuid.UUID, limit int) ([]T, error), id func(T) uuid.UUID, apply func(context.Context, T) error, onError func(error)) (BackfillReport, error) {
	var report BackfillReport
	after := uuid.Nil
	for {
		items, err := list(ctx, after, backfillBatchSize)
		if err != nil {
			return report, err
		}
		for _, item := range items {
			if err := ctx.Err(); err != nil {
				return report, err
			}
			if err := apply(ctx, item); err != nil {
				// Stopped meanwhile: the item did not fail, the pass ends.
				if ctxErr := ctx.Err(); ctxErr != nil {
					return report, ctxErr
				}
				report.Failed++
				if onError != nil {
					onError(&BackfillError{Kind: kind, ID: id(item), Err: err})
				}
				continue
			}
			report.Applied++
		}
		if len(items) < backfillBatchSize {
			return report, nil
		}
		after = id(items[len(items)-1])
	}
}

// applyServingPolicy writes the item's serving metadata. The name it wrote
// was read before the write, so it reads the Media again afterwards and
// writes once more if the name changed meanwhile: an account erasure that
// stripped the name stays stripped.
func applyServingPolicy(ctx context.Context, store Store, blobs BlobStore, item Media) error {
	serving := ServingMetadataFor(item.Purpose, item.Type, item.Name)
	if serving != (BlobMetadata{ContentType: item.Type}) {
		if err := blobs.SetMetadata(ctx, item.Key, serving); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		now, err := store.GetIncludingDeleted(ctx, item.ID)
		if err != nil {
			return err
		}
		if now.Name != item.Name {
			if err := blobs.SetMetadata(ctx, item.Key, ServingMetadataFor(now.Purpose, now.Type, now.Name)); err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
		}
	}
	return store.SetServingPolicyApplied(ctx, item.ID)
}

// MaintainServingPolicyBackfill runs BackfillServingPolicy in the background
// until a pass leaves nothing failed. Its passes are made under lock
// (MaintainBackfill).
func MaintainServingPolicyBackfill(ctx context.Context, lock BackfillLock, store Store, blobs BlobStore, retryEvery time.Duration, onError func(error)) {
	MaintainBackfill(ctx, lock, func(ctx context.Context) (BackfillReport, error) {
		return BackfillServingPolicy(ctx, store, blobs, onError)
	}, retryEvery, onError)
}

// BackfillLock lets one replica at a time make a backfill's passes
// (sessionlock.Lock).
type BackfillLock interface {
	// Hold takes the lock if it is free, without waiting for its holder.
	Hold(ctx context.Context) (bool, error)
	Release()
}

// errHeldElsewhere ends a pass another replica is making: not a failure.
var errHeldElsewhere = errors.New("another replica is making the pass")

// MaintainBackfill runs pass in the background until one ends with nothing
// failed, waiting retryEvery after a pass that left failures or could not
// finish. Each pass is made under lock, if there is one: a replica that does
// not get it skips the pass and tries again after retryEvery. It does not
// give up, so the work is finished if the holder stops half way or runs a
// release that knows less of it; after a holder that finished, its own pass
// finds nothing to do.
func MaintainBackfill(ctx context.Context, lock BackfillLock, pass func(context.Context) (BackfillReport, error), retryEvery time.Duration, onError func(error)) {
	maintainBackfill(ctx, lock, pass, retryEvery, nil, onError)
}

// maintainBackfill is MaintainBackfill that, with a non-nil again, does not
// stop after a pass that leaves nothing failed: it waits for again and makes
// the passes once more.
func maintainBackfill(ctx context.Context, lock BackfillLock, pass func(context.Context) (BackfillReport, error), retryEvery time.Duration, again <-chan struct{}, onError func(error)) {
	go func() {
		for {
			report, err := passUnderLock(ctx, lock, pass)
			// Stopped: a pass the stop cut short is not a failure.
			if ctx.Err() != nil {
				return
			}
			if err == nil && report.Failed == 0 {
				if again == nil {
					return
				}
				select {
				case <-ctx.Done():
					return
				case <-again:
				}
				continue
			}
			if err != nil && !errors.Is(err, errHeldElsewhere) && onError != nil {
				onError(err)
			}
			timer := time.NewTimer(retryEvery)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
}

func passUnderLock(ctx context.Context, lock BackfillLock, pass func(context.Context) (BackfillReport, error)) (BackfillReport, error) {
	if lock != nil {
		held, err := lock.Hold(ctx)
		if err != nil {
			return BackfillReport{}, fmt.Errorf("lock: %w", err)
		}
		if !held {
			return BackfillReport{}, errHeldElsewhere
		}
		defer lock.Release()
	}
	return pass(ctx)
}
