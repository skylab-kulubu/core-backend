package news

import (
	"context"
	"errors"
	"fmt"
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
	// measureOften is how long after its publication a News is read every
	// measureOftenEvery; until measureFor it is read every measureEvery.
	measureOften      = 48 * time.Hour
	measureOftenEvery = time.Hour
	measureEvery      = 24 * time.Hour
	measureFor        = 90 * 24 * time.Hour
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
	// Unanswered: SkyNotify did not answer; the counts stay as they were.
	Unanswered int
}

func (r MeasureReport) String() string {
	return fmt.Sprintf("read %d, unanswered %d", r.Read, r.Unanswered)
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
			report.Unanswered++
			break
		}
		next := now.Add(measureEvery)
		if now.Sub(due.PublishedAt) < measureOften {
			next = now.Add(measureOftenEvery)
		}
		if err := s.store.keepEmailMeasure(ctx, due.NewsID, emailMeasure(totals, now), next); err != nil {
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
		for {
			report, err := s.MeasurePass(ctx)
			if err != nil && ctx.Err() == nil {
				s.logf("news measures: %v", err)
			}
			if report != (MeasureReport{}) {
				s.logf("news measures: %s", report)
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
