package instagramimport

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

const (
	// UploadLimit uploads at most in any UploadWindow: the import's own
	// pace (ticket 03), below the panel's per-person limit (100 in 10
	// minutes, docs/media-lifecycle.md) so a run takes no more than a person
	// could. The command does not go through that limiter (it is the HTTP
	// routes', kept in each server process): the pace spares core's CPU,
	// which re-encodes each image, and the bucket.
	UploadLimit  = 90
	UploadWindow = 10 * time.Minute
)

// Pacer keeps the uploads to Limit in any Window: before an upload that
// would make Limit+1 within Window it waits until the oldest one leaves the
// window. Now and Sleep are the clock (a test injects them).
type Pacer struct {
	Limit  int
	Window time.Duration
	Now    func() time.Time
	// Sleep waits d or until ctx ends.
	Sleep func(ctx context.Context, d time.Duration) error
	// Waited hears of each wait before it starts (the command prints it).
	Waited func(d time.Duration)

	recent []time.Time
}

// NewPacer is the import's Pacer: UploadLimit in UploadWindow, the real clock.
func NewPacer() *Pacer {
	return &Pacer{Limit: UploadLimit, Window: UploadWindow, Now: time.Now, Sleep: sleep}
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Wait waits, if it must, until one more upload stays within the limit, and
// counts that upload as made now.
func (p *Pacer) Wait(ctx context.Context) error {
	now := p.Now()
	p.drop(now)
	if len(p.recent) >= p.Limit {
		d := p.recent[0].Add(p.Window).Sub(now)
		if p.Waited != nil {
			p.Waited(d)
		}
		if err := p.Sleep(ctx, d); err != nil {
			return err
		}
		now = p.Now()
		p.drop(now)
	}
	p.recent = append(p.recent, now)
	return nil
}

// Reserve waits, if it must, until n more uploads fit in the window
// without waiting (at most Limit), and counts none of them: an Event's
// images then go up one after the other, its draft not left waiting
// halfway. The uploads are counted by Wait as they are made.
func (p *Pacer) Reserve(ctx context.Context, n int) error {
	n = min(n, p.Limit)
	for {
		now := p.Now()
		p.drop(now)
		over := len(p.recent) + n - p.Limit
		if over <= 0 {
			return nil
		}
		d := p.recent[over-1].Add(p.Window).Sub(now)
		if p.Waited != nil {
			p.Waited(d)
		}
		if err := p.Sleep(ctx, d); err != nil {
			return err
		}
	}
}

// drop forgets the uploads that left the window by now.
func (p *Pacer) drop(now time.Time) {
	i := 0
	for i < len(p.recent) && !now.Before(p.recent[i].Add(p.Window)) {
		i++
	}
	p.recent = p.recent[i:]
}

// MediaUploader is the Media service's single-step upload.
type MediaUploader interface {
	UploadForPurpose(ctx context.Context, p authz.Principal, purposeName string, file media.UploadedFile) (media.Media, error)
}

// Uploader uploads the package's images as Media of the importing person:
// each read and checked against the plan again right before it goes
// (Package.Read), paced (Pacer), and stored through the Media service's
// single-step upload, so it is re-encoded (EXIF and location dropped) and
// sized as a panel upload is. It calls the service directly, not the HTTP
// route: the route's per-person limiter does not count these uploads. The
// News import (ticket 19) uploads its news_image through it too.
type Uploader struct {
	Media   MediaUploader
	Package *Package
	Pacer   *Pacer
	Actor   authz.Principal
	// Uploaded counts the uploads made.
	Uploaded int
}

// Reserve makes room for n uploads in a row (Pacer.Reserve).
func (u *Uploader) Reserve(ctx context.Context, n int) error {
	return u.Pacer.Reserve(ctx, n)
}

// Upload stores img as a Media of purpose and answers its id.
func (u *Uploader) Upload(ctx context.Context, purpose string, img Image) (uuid.UUID, error) {
	data, err := u.Package.Read(img)
	if err != nil {
		return uuid.Nil, err
	}
	if err := u.Pacer.Wait(ctx); err != nil {
		return uuid.Nil, err
	}
	m, err := u.Media.UploadForPurpose(ctx, u.Actor, purpose, media.UploadedFile{Name: img.Name, ContentType: img.ContentType, Data: data})
	if err != nil {
		return uuid.Nil, fmt.Errorf("%s upload of %s: %w", purpose, img.File, err)
	}
	u.Uploaded++
	return m.ID, nil
}
