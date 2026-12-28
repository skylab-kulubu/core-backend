package news

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/mail"
)

// Reading what came of the News's e-mails (docs/news-workflow.md
// "Measures"). SkyNotify deletes the opens and clicks 90 days after a mail;
// core keeps the last counts it answered. Every published News is asked
// about: a send made on SkyNotify's own screen is known there alone.

// The reading's times and limits.
const (
	// MeasureInterval is how often the worker looks for News due.
	MeasureInterval = 5 * time.Minute
	// A News is read every measureOftenEvery for measureOften after its
	// publication, and for as long as a mail of it is on its way or its opens
	// and clicks are counted; else every measureEvery, until measureFor.
	measureOften      = 48 * time.Hour
	measureOftenEvery = time.Hour
	measureEvery      = 24 * time.Hour
	measureFor        = 365 * 24 * time.Hour
	// measureBatch is how many News one pass reads at most.
	measureBatch = 200
)

// MailTotals reads what came of every e-mail of a News (mail.SkyNotify).
type MailTotals interface {
	NewsSendTotals(ctx context.Context, slug string) (mail.NewsSendTotals, error)
}

// MeasureReport is what one pass did.
type MeasureReport struct {
	Read int
	// Unanswered is why SkyNotify did not answer the last question, "" when it
	// did or none was due; the counts stay as they were.
	Unanswered string
	// NoRoute: it is from before the route.
	NoRoute bool
}

// unanswered reports a pass that ended with err, its question not answered.
func (r MeasureReport) unanswered(err error) MeasureReport {
	r.Unanswered = "no answer"
	var refused *mail.NewsSendError
	if errors.As(err, &refused) && refused.Status != 0 {
		r.Unanswered = fmt.Sprintf("status %d", refused.Status)
		r.NoRoute = refused.Status == http.StatusNotFound || refused.Status == http.StatusMethodNotAllowed
	}
	return r
}

// measureWatch is what the worker keeps between its passes: why SkyNotify did
// not answer, and until when it is not asked.
type measureWatch struct {
	unanswered string
	until      time.Time
}

// passed takes what the pass at now did and answers the line to log, "" while
// nothing changed. A SkyNotify without the route is asked again in an hour.
func (w *measureWatch) passed(r MeasureReport, now time.Time) string {
	if r.NoRoute {
		w.until = now.Add(measureOftenEvery)
	}
	if r.Unanswered == w.unanswered || r.Unanswered == "" && r.Read == 0 {
		return ""
	}
	w.unanswered = r.Unanswered
	if r.Unanswered == "" {
		return "SkyNotify answers again"
	}
	return "SkyNotify does not answer: " + r.Unanswered
}

// dueMeasure is a published News whose e-mails are to be read.
type dueMeasure struct {
	NewsID      uuid.UUID
	Slug        string
	PublishedAt time.Time
}

// measuresMail reports whether anything reads the e-mails' counts.
func (s *Service) measuresMail() bool { return s.Enabled() && s.mail != nil && s.mail.Totals != nil }

// MeasurePass reads the News due until none is left (or measureBatch). The
// first question SkyNotify does not answer ends it: the News keeps its
// counts and is asked about in an hour, the others in the next pass.
func (s *Service) MeasurePass(ctx context.Context) (MeasureReport, error) {
	var report MeasureReport
	if !s.measuresMail() {
		return report, nil
	}
	for i := 0; i < measureBatch && ctx.Err() == nil; i++ {
		now := s.now().UTC()
		due, err := s.store.claimMeasure(ctx, now)
		if errors.Is(err, ErrNotFound) {
			break
		}
		if err != nil {
			return report, err
		}
		totals, err := s.mail.Totals.NewsSendTotals(ctx, due.Slug)
		if err != nil {
			return report.unanswered(err), nil
		}
		next := now.Add(measureEvery)
		if now.Sub(due.PublishedAt) < measureOften || !totals.Settled ||
			totals.TrackingOpenUntil != nil && totals.TrackingOpenUntil.After(now) {
			next = now.Add(measureOftenEvery)
		}
		if err := s.store.keepEmailMeasure(ctx, due.NewsID, emailMeasure(totals, now), totals.TrackingOpenUntil, next); err != nil {
			return report, err
		}
		report.Read++
	}
	return report, nil
}

// RunMeasures runs MeasurePass every MeasureInterval until ctx is cancelled;
// the channel closes once it has stopped. Without the News e-mails
// (NEWS_MAIL) it does nothing.
func (s *Service) RunMeasures(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		if !s.measuresMail() {
			return
		}
		ticker := time.NewTicker(MeasureInterval)
		defer ticker.Stop()
		var watch measureWatch
		for {
			if now := s.now(); !now.Before(watch.until) {
				report, err := s.MeasurePass(ctx)
				if ctx.Err() != nil {
					return
				}
				if err != nil {
					s.logf("news measures: %v", err)
				}
				if line := watch.passed(report, now); line != "" {
					s.logf("news measures: %s", line)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}
