package competition

import (
	"context"
	"encoding/base64"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/competition/audit"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/organizer"
)

// Page sizes of the public list.
const (
	DefaultPublicLimit = 20
	MaxPublicLimit     = 100
)

// PublicFilter picks a page of the published Competitions. Its zero value is
// the first page of all of them.
type PublicFilter struct {
	OwnerTeam string
	EventID   *uuid.UUID
	// Series is a public Series' slug; another's, or one archived, matches
	// none.
	Series string
	// Limit is DefaultPublicLimit unless positive, MaxPublicLimit at most.
	Limit int
	After PublicCursor
}

// PublicCursor is the place of a page's last Competition: when its version
// was published, and its slug. The zero cursor is the first page.
type PublicCursor struct {
	At   time.Time
	Slug string
}

// String is c as the next page's opaque token.
func (c PublicCursor) String() string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(c.At.UnixMicro(), 10) + "." + c.Slug))
}

// ParsePublicCursor reads a token String gave out, ErrInvalid for another.
func ParsePublicCursor(token string) (PublicCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return PublicCursor{}, ErrInvalid
	}
	micros, slug, _ := strings.Cut(string(raw), ".")
	n, err := strconv.ParseInt(micros, 10, 64)
	at := time.UnixMicro(n).UTC()
	// The database reads no year far beyond these.
	if err != nil || at.Year() < 2000 || at.Year() > 9999 || !validSlug(slug) {
		return PublicCursor{}, ErrInvalid
	}
	return PublicCursor{At: at, Slug: slug}, nil
}

// PublicEvent is the Competition's Event on the public pages.
type PublicEvent struct {
	Name     string     `json:"name" example:"AGC Hafta 1"`
	StartsAt *time.Time `json:"startsAt"`
}

// PublicTeam is the Event's Owner team on the public pages.
type PublicTeam struct {
	// Code is "" for an Event of no team.
	Code string `json:"code" example:"WEBLAB"`
	// DisplayName is organizer.Name: the club's name for its boards and for
	// no team.
	DisplayName string `json:"displayName" example:"WEBLAB · Web Geliştirme"`
}

// PublicCompetition is a Competition whose result anyone may see: its last
// version. Nothing here or in PublicRow names a person's account, Ticket or
// Entrant, says who published or why, or tells a score that is not published.
type PublicCompetition struct {
	Slug        string      `json:"slug" example:"agc-hafta-1-1f9c2e"`
	Name        string      `json:"name" example:"AGC Hafta 1"`
	Event       PublicEvent `json:"event"`
	OwnerTeam   PublicTeam  `json:"ownerTeam"`
	PublishedAt time.Time   `json:"publishedAt"`
	Version     int         `json:"version" example:"1"`
}

// PublicRow is a place in a public result.
type PublicRow struct {
	Rank int `json:"rank" example:"1"`
	// DisplayName is ResultRow's: the name of the moment of the publication
	// unless it was erased or hidden.
	DisplayName string         `json:"displayName" example:"Ayşe Işık"`
	Score       scoring.Points `json:"score" swaggertype:"number" example:"50.5"`
	// Awards are the names of the awards won, as they were published.
	Awards   []string `json:"awards"`
	TeamName string   `json:"teamName,omitempty"`
	// Members are the names of who was in the team, as DisplayName; absent
	// for a person.
	Members []string `json:"members,omitempty"`
	// Solved is how many of Items are solved; absent in a Competition that is
	// not scored by questions.
	Solved *int `json:"solved,omitempty" example:"3"`
	// PenaltyTime is what breaks a tie in it, in minutes, the less the
	// better; absent without one, and by rules that count it in seconds.
	PenaltyTime *int64 `json:"penaltyTime,omitempty" example:"135"`
	// PenaltySeconds is PenaltyTime by rules that count it in seconds.
	PenaltySeconds *int64 `json:"penaltySeconds,omitempty" example:"963"`
	// Items are the questions of the publication, the same ones in the same
	// order on every row that has them; absent with Solved, and on a row
	// whose name is gone.
	Items []PublicItem `json:"items,omitempty"`
}

// PublicItem is whether an Entrant solved a question. That one was tried and
// not solved, how often, when, and what it gave have no field here.
type PublicItem struct {
	Key    string `json:"key" example:"A"`
	Solved bool   `json:"solved" example:"true"`
}

// PublicResult is a published Competition with its rows, in the result's
// order.
type PublicResult struct {
	PublicCompetition
	Rows []PublicRow `json:"rows"`
}

// PublicPage is a page of the published Competitions, the latest published
// first.
type PublicPage struct {
	Items []PublicCompetition `json:"items"`
	// NextCursor is the next page's cursor, null on the last one.
	NextCursor *string `json:"nextCursor"`
}

func publicRow(r ResultRow) PublicRow {
	awards := make([]string, len(r.Awards))
	for i, a := range r.Awards {
		awards[i] = a.Title
	}
	var members []string
	for _, m := range r.Members {
		members = append(members, publicName(m.DisplayName, m.NameState, m.NameHiddenInSeries))
	}
	out := PublicRow{Rank: r.Rank, DisplayName: publicName(r.DisplayName, r.NameState, r.NameHiddenInSeries), Score: r.Score, Awards: awards, TeamName: r.TeamName, Members: members}
	out.addQuestions(r)
	return out
}

// addQuestions fills what the row has in a Competition scored by questions.
// Which ones were solved goes with the name, hidden in the Series included:
// whoever alone solved a question is known by it. What the judges gave on a
// criterion is not there: the score is what is published of it.
func (p *PublicRow) addQuestions(r ResultRow) {
	if r.Items == nil || slices.ContainsFunc(r.Items, func(i scoring.ItemResult) bool { return i.Judges != nil }) {
		return
	}
	p.Solved, p.PenaltyTime, p.PenaltySeconds = new(0), r.PenaltyTime, r.PenaltySeconds
	named := r.NameState == NameShown && !r.NameHiddenInSeries
	for _, item := range r.Items {
		if item.Solved {
			*p.Solved++
		}
		if named {
			p.Items = append(p.Items, PublicItem{Key: item.Key, Solved: item.Solved})
		}
	}
}

func publicTeam(code string) PublicTeam {
	return PublicTeam{Code: code, DisplayName: organizer.Name(code)}
}

// PublicStore reads what the public pages may show: a Competition with a
// published version, publicResults on, neither archived nor cancelled, of a
// published Event that is not archived. The others do not exist here.
type PublicStore interface {
	// PublicCompetitions are at most f.Limit of them after f.After, the
	// latest published first.
	PublicCompetitions(ctx context.Context, f PublicFilter) ([]PublicCompetition, error)
	// PublicResult is the one with that slug, ErrNotFound without one.
	PublicResult(ctx context.Context, slug string) (PublicResult, error)
	PublicSeriesStore
	PublicTableStore
}

// Public serves the public pages from memory: an answer is read from the
// store once, and again when its time is up or something it shows changed
// (Watch, Forget).
type Public struct {
	store PublicStore
	cache *publicCache
	// tables are the Competitions' tables (visibleTable), by who asks, a live
	// one for its own, shorter time. A write to the ledger does not drop them:
	// they are computed once in that time however many scores come in, and how
	// fast a frozen one is answered does not tell that something was written.
	tables *publicCache
}

// DefaultLiveTTL is how long a live table is kept.
const DefaultLiveTTL = 10 * time.Second

// PublicOption configures Public.
type PublicOption func(*Public)

// WithLiveTTL keeps a live table for ttl at most.
func WithLiveTTL(ttl time.Duration) PublicOption {
	return func(p *Public) { p.tables.ttl = ttl }
}

// NewPublic keeps an answer for ttl at most, a live table for DefaultLiveTTL.
func NewPublic(store PublicStore, ttl time.Duration, options ...PublicOption) *Public {
	p := &Public{store: store, cache: newPublicCache(ttl, publicCacheSize), tables: newPublicCache(DefaultLiveTTL, tableCacheSize)}
	for _, option := range options {
		option(p)
	}
	return p
}

// List is a page of the public results.
func (p *Public) List(ctx context.Context, f PublicFilter) (PublicPage, error) {
	page := PublicPage{Items: []PublicCompetition{}}
	if !dbText(f.OwnerTeam) || f.Series != "" && !validSlug(f.Series) {
		return page, nil
	}
	if f.Limit < 1 {
		f.Limit = DefaultPublicLimit
	}
	limit := min(f.Limit, MaxPublicLimit)
	eventID := uuid.Nil
	if f.EventID != nil {
		eventID = *f.EventID
	}
	key := fmt.Sprintf("list %d %s %d %s %s %q", limit, eventID, f.After.At.UnixMicro(), f.After.Slug, f.Series, f.OwnerTeam)
	return cached(p.cache, key, func() (PublicPage, error) {
		f.Limit = limit + 1
		items, err := p.store.PublicCompetitions(ctx, f)
		if err != nil {
			return PublicPage{}, err
		}
		if len(items) > limit {
			items = items[:limit]
			next := PublicCursor{At: items[limit-1].PublishedAt, Slug: items[limit-1].Slug}.String()
			page.NextCursor = &next
		}
		page.Items = append(page.Items, items...)
		return page, nil
	})
}

// Result is the public result with that slug, ErrNotFound for one that may
// not be shown and for none alike.
func (p *Public) Result(ctx context.Context, slug string) (PublicResult, error) {
	if !validSlug(slug) {
		return PublicResult{}, ErrNotFound
	}
	return cached(p.cache, "result "+slug, func() (PublicResult, error) { return p.store.PublicResult(ctx, slug) })
}

// Forget drops every kept answer, one being read now included; on nil it
// does nothing. Whatever changes a public answer is rare next to its reads,
// so nothing is picked out.
func (p *Public) Forget() {
	if p != nil {
		p.cache.clear()
		p.tables.clear()
	}
}

// Watch is store with every write that changes a public answer followed by
// Forget; store itself on nil.
func (p *Public) Watch(store Store) Store {
	if p == nil {
		return store
	}
	return watchedStore{Store: store, public: p}
}

// watchedStore forgets after a refused write too: it may have been written
// before it failed.
type watchedStore struct {
	Store
	public *Public
}

func (s watchedStore) Update(ctx context.Context, id uuid.UUID, in UpdateInput, by audit.Actor) (Competition, error) {
	defer s.public.Forget()
	return s.Store.Update(ctx, id, in, by)
}

func (s watchedStore) Transition(ctx context.Context, id uuid.UUID, from []Status, to Status, reason string, by audit.Actor) (Competition, error) {
	defer s.public.Forget()
	return s.Store.Transition(ctx, id, from, to, reason, by)
}

// ChangeStage forgets for who sees the table alone: a rescore, like a score,
// shows when the kept table's time is up.
func (s watchedStore) ChangeStage(ctx context.Context, competitionID, stageID uuid.UUID, by audit.Actor, change StageChange) error {
	shown := false
	defer func() {
		if shown {
			s.public.Forget()
		}
	}()
	return s.Store.ChangeStage(ctx, competitionID, stageID, by, func(c Competition, stage *Stage, ledger stageLedger) ([]audit.Data, error) {
		rows, err := change(c, stage, ledger)
		shown = anyRow(rows, shows)
		return rows, err
	})
}

// ChangeStages forgets for all of them: which Stage's table is shown goes with
// who advanced.
func (s watchedStore) ChangeStages(ctx context.Context, competitionID uuid.UUID, by audit.Actor, change StagesChange) error {
	defer s.public.Forget()
	return s.Store.ChangeStages(ctx, competitionID, by, change)
}

func (s watchedStore) Archive(ctx context.Context, id uuid.UUID, by audit.Actor) error {
	defer s.public.Forget()
	return s.Store.Archive(ctx, id, by)
}

func (s watchedStore) Restore(ctx context.Context, id uuid.UUID, by audit.Actor) error {
	defer s.public.Forget()
	return s.Store.Restore(ctx, id, by)
}

func (s watchedStore) Publish(ctx context.Context, p Publication) (Result, error) {
	defer s.public.Forget()
	return s.Store.Publish(ctx, p)
}

func (s watchedStore) HideName(ctx context.Context, in NameHiding) error {
	defer s.public.Forget()
	return s.Store.HideName(ctx, in)
}

func (s watchedStore) HideMemberName(ctx context.Context, in NameHiding, ticketID uuid.UUID) error {
	defer s.public.Forget()
	return s.Store.HideMemberName(ctx, in, ticketID)
}

func (s watchedStore) SetSeriesNameHidden(ctx context.Context, in SeriesNameChange) error {
	defer s.public.Forget()
	return s.Store.SetSeriesNameHidden(ctx, in)
}

func (s watchedStore) UpdateSeries(ctx context.Context, id uuid.UUID, in SeriesInput, by audit.Actor) (Series, error) {
	defer s.public.Forget()
	return s.Store.UpdateSeries(ctx, id, in, by)
}

func (s watchedStore) SetSeriesPeriods(ctx context.Context, id uuid.UUID, periods []SeriesPeriod, basedOn *time.Time, by audit.Actor) (Series, error) {
	defer s.public.Forget()
	return s.Store.SetSeriesPeriods(ctx, id, periods, basedOn, by)
}

func (s watchedStore) ArchiveSeries(ctx context.Context, id uuid.UUID, by audit.Actor) error {
	defer s.public.Forget()
	return s.Store.ArchiveSeries(ctx, id, by)
}

func (s watchedStore) RestoreSeries(ctx context.Context, id uuid.UUID, by audit.Actor) error {
	defer s.public.Forget()
	return s.Store.RestoreSeries(ctx, id, by)
}

func (s watchedStore) SetSeries(ctx context.Context, competitionID uuid.UUID, from, seriesID *uuid.UUID, by audit.Actor) (Competition, error) {
	defer s.public.Forget()
	return s.Store.SetSeries(ctx, competitionID, from, seriesID, by)
}

// dbText reports whether the database can read raw as text: a code it cannot
// is no Team's.
func dbText(raw string) bool { return utf8.ValidString(raw) && !strings.ContainsRune(raw, 0) }

// MaxSlugLength bounds a slug an organizer gives.
const MaxSlugLength = 100

var slugShape = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func validSlug(slug string) bool { return len(slug) <= MaxSlugLength && slugShape.MatchString(slug) }

var plainLetters = strings.NewReplacer("ç", "c", "Ç", "c", "ğ", "g", "Ğ", "g", "ı", "i", "I", "i", "İ", "i",
	"ö", "o", "Ö", "o", "ş", "s", "Ş", "s", "ü", "u", "Ü", "u", "â", "a", "Â", "a", "î", "i", "Î", "i", "û", "u", "Û", "u")

// slugBase is what the database's competition_new_slug puts before the six
// random characters.
func slugBase(name string) string { return plainSlug(name, "yarisma") }

// plainSlug is name in a slug's letters, 48 at most; fallback when none is
// left.
func plainSlug(name, fallback string) string {
	words := strings.FieldsFunc(strings.ToLower(plainLetters.Replace(name)), func(r rune) bool {
		return r > unicode.MaxASCII || !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	base := strings.Join(words, "-")
	base = strings.Trim(base[:min(len(base), 48)], "-")
	if base == "" {
		base = fallback
	}
	return base
}

// randomSlug is base with six random characters.
func randomSlug(base string) string { return base + "-" + uuid.NewString()[:6] }

var slugEnd = regexp.MustCompile(`^-[0-9a-f]{6}$`)

// madeSlug reports whether slug is one core made of that name, not one an
// organizer gave.
func madeSlug(slug, name string) bool {
	end, ok := strings.CutPrefix(slug, slugBase(name))
	return ok && slugEnd.MatchString(end)
}

// outdatesSlug reports whether the edit renames c and leaves the address core
// made of its old name: a new one is made then, until anyone could open the
// address (a table for everyone, a published result), for it may be printed
// or shared by then.
func (in UpdateInput) outdatesSlug(c Competition) bool {
	return in.Slug == nil && in.Name != nil && madeSlug(c.Slug, c.Name) && !madeSlug(c.Slug, *in.Name)
}
