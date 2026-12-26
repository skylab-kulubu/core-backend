package news

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/smallgroup"
)

// What came of a News (docs/news-workflow.md "Measures"), for whoever reads
// it. Counts only, of no person; of a group of fewer than smallgroup.Min
// people nothing but how many the News went to. In a larger group a count may
// be small (six openers of 41).

// Measures are the measures of a News. A section is null while it has no
// source or was never read; in it, null with smallGroup false is not known,
// null with smallGroup true is fewer than ten, and 0 is really none.
type Measures struct {
	NewsID uuid.UUID `json:"newsId"`
	// Email is what came of its e-mails.
	Email *EmailMeasure `json:"email"`
	// Links are the clicks on its short links; null: none goes to it.
	Links *LinkMeasure `json:"links"`
	// Views and Conversion have no source yet: null.
	Views      any `json:"views" swaggertype:"object"`
	Conversion any `json:"conversion" swaggertype:"object"`
}

// ListedMeasures are the measures of one of several News: Measures without
// the breakdowns.
type ListedMeasures struct {
	NewsID     uuid.UUID     `json:"newsId"`
	Email      *EmailMeasure `json:"email"`
	Links      *LinkTotals   `json:"links"`
	Views      any           `json:"views" swaggertype:"object"`
	Conversion any           `json:"conversion" swaggertype:"object"`
}

// MeasuresPage are the measures of several News, in the order asked for.
type MeasuresPage struct {
	Items []ListedMeasures `json:"items"`
}

// EmailMeasure is what came of every e-mail of a News, from here and from
// SkyNotify's own screen, each address counted once.
type EmailMeasure struct {
	// Sends 0: the News was never e-mailed.
	Sends      int64 `json:"sends"`
	Recipients int64 `json:"recipients"`
	Sent       int64 `json:"sent"`
	// Undelivered null: not known.
	Undelivered *int64 `json:"undelivered"`
	// Tracked are the recipients whose opens and clicks are counted; Openers
	// and Clickers those of them who did.
	Tracked  *int64 `json:"tracked"`
	Openers  *int64 `json:"openers"`
	Clickers *int64 `json:"clickers"`
	// SmallGroup: fewer than ten are tracked, so what they did is not given.
	SmallGroup bool      `json:"smallGroup"`
	ReadAt     time.Time `json:"readAt"`
}

// emailMeasure is what is kept of SkyNotify's answer: of fewer than ten
// tracked recipients nothing but that they are few.
func emailMeasure(t mail.NewsSendTotals, now time.Time) EmailMeasure {
	m := EmailMeasure{Sends: t.Sends, Recipients: t.Recipients, Sent: t.Sent, Undelivered: t.Undelivered, ReadAt: now}
	switch {
	case t.Tracked == nil, *t.Tracked == 0:
		// Nobody's opens and clicks are counted, or no longer: not known,
		// rather than a small group.
	case smallgroup.Few(*t.Tracked):
		m.SmallGroup = true
	default:
		m.Tracked, m.Openers, m.Clickers = t.Tracked, t.Openers, t.Clickers
	}
	return m
}

// Measures answers GET /v1/news/measures: the asked News the caller may
// read, once each; the others are left out without a word.
func (s *Service) Measures(ctx context.Context, p authz.Principal, ids []uuid.UUID) (MeasuresPage, error) {
	c := s.callerOf(p)
	if !c.person {
		return MeasuresPage{}, ErrForbidden
	}
	if len(ids) == 0 || len(ids) > MaxPage {
		return MeasuresPage{}, fieldProblem(400, "invalid_query", "ids", "ids are 1 to 100 News ids, separated by commas")
	}
	found, err := s.store.records(ctx, ids)
	if err != nil {
		return MeasuresPage{}, err
	}
	read := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		n, ok := found[id]
		if !ok {
			continue
		}
		// Asked for again, it is answered once.
		delete(found, id)
		a, err := c.newsAccess(ctx, n)
		if err != nil {
			return MeasuresPage{}, err
		}
		if a.Read {
			read = append(read, id)
		}
	}
	measures, err := s.measures(ctx, read)
	if err != nil {
		return MeasuresPage{}, err
	}
	page := MeasuresPage{Items: make([]ListedMeasures, len(measures))}
	for i, m := range measures {
		page.Items[i] = ListedMeasures{NewsID: m.NewsID, Email: m.Email}
		if m.Links != nil {
			page.Items[i].Links = &m.Links.LinkTotals
		}
	}
	return page, nil
}

// MeasuresOf answers GET /v1/news/{id}/measures.
func (s *Service) MeasuresOf(ctx context.Context, p authz.Principal, id uuid.UUID) (Measures, error) {
	if _, _, err := s.read(ctx, s.callerOf(p), id); err != nil {
		return Measures{}, err
	}
	items, err := s.measures(ctx, []uuid.UUID{id})
	if err != nil {
		return Measures{}, err
	}
	return items[0], nil
}

// measures are the measures of ids, in their order.
func (s *Service) measures(ctx context.Context, ids []uuid.UUID) ([]Measures, error) {
	emails, err := s.store.emailMeasures(ctx, ids)
	if err != nil {
		return nil, err
	}
	links, err := s.store.linkMeasures(ctx, ids, clubDay(s.now()))
	if err != nil {
		return nil, err
	}
	out := make([]Measures, len(ids))
	for i, id := range ids {
		out[i] = Measures{NewsID: id, Email: emails[id], Links: links[id]}
	}
	return out, nil
}
