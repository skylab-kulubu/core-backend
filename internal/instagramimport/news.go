package instagramimport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// The plan's News (ticket 19): the posts the reviewer made a haber or a
// duyuru. Each is written through the News service (news.Service.Import)
// as the importing person, who holds news:manage and news:approve: created
// with the plan's id, submitted and approved at once, live in core with
// the post's date, and written to inscribed by core's publisher. They go
// one at a time, the oldest first, each live in inscribed before the next
// is approved: inscribed lists them by when it got them (sky-app's
// createdAt order), so the order there is the posts' order.

// NewsID is the id of the News made of the post with key.
func NewsID(key string) uuid.UUID {
	return uuid.NewSHA1(Namespace, []byte("news:"+key))
}

// NewsRow is one News of the plan.
type NewsRow struct {
	ID        uuid.UUID
	Key       string
	Kind      string
	PublishAt time.Time
	// ExpiresAt is a duyuru's end as the post said it; nil: none (a haber
	// never has one).
	ExpiresAt    *time.Time
	Title        string
	Summary      string
	Body         string
	Tags         []string
	RelatedTeams []string
	Surfaces     []string
	Cover        *Image
	CoverAlt     string
	Gallery      []Image
	// GalleryAlts are the gallery images' alternative texts (the plan's
	// alt, "" when it has none), one per Gallery image.
	GalleryAlts []string
}

// Images are the row's cover (if any) and gallery images, in order.
func (r NewsRow) Images() []Image {
	var out []Image
	if r.Cover != nil {
		out = append(out, *r.Cover)
	}
	return append(out, r.Gallery...)
}

// NewsPlan is the plan's News checked: the rows to import, the images
// withheld (a person in focus without consent) and the rows left out
// (each "id: why"; never its text).
type NewsPlan struct {
	Rows     []NewsRow
	Withheld int
	Skipped  []string
}

type rawNews struct {
	ID           string         `json:"id"`
	Key          string         `json:"key"`
	Kind         string         `json:"kind"`
	OwnerTeam    string         `json:"ownerTeam"`
	PublishAt    string         `json:"publishAt"`
	ExpiresAt    *string        `json:"expiresAt"`
	Title        string         `json:"title"`
	Summary      string         `json:"summary"`
	Body         string         `json:"body"`
	Tags         []string       `json:"tags"`
	RelatedTeams []string       `json:"relatedTeams"`
	Surfaces     []string       `json:"surfaces"`
	Cover        *rawNewsImage  `json:"cover"`
	Gallery      []rawNewsImage `json:"gallery"`
}

type rawNewsImage struct {
	rawImage
	Alt string `json:"alt"`
}

// ReadNews checks the plan's News rows. A row that is wrong refuses the
// plan (ErrPlan, each problem by its place and id); a row whose cover has
// no alternative text of its own (empty, the title, the file's name) is
// left out and reported, as is an image with a person in focus and no
// consent (withheld; the News goes without it).
func ReadNews(plan Plan, now time.Time) (NewsPlan, error) {
	var out NewsPlan
	var problems []string
	seen := map[uuid.UUID]bool{}
	for i, raw := range plan.News {
		var r rawNews
		if err := json.Unmarshal(raw, &r); err != nil {
			problems = append(problems, fmt.Sprintf("news %d: not a News row", i+1))
			continue
		}
		row, withheld, skip, bad := checkNews(r, now)
		for _, b := range bad {
			problems = append(problems, fmt.Sprintf("news %d (%s): %s", i+1, r.ID, b))
		}
		if len(bad) > 0 {
			continue
		}
		if seen[row.ID] {
			problems = append(problems, fmt.Sprintf("news %d (%s): the id is repeated", i+1, r.ID))
			continue
		}
		seen[row.ID] = true
		out.Withheld += withheld
		if skip != "" {
			out.Skipped = append(out.Skipped, row.ID.String()+": "+skip)
			continue
		}
		out.Rows = append(out.Rows, row)
	}
	if len(problems) > 0 {
		return NewsPlan{}, fmt.Errorf("%w (%d problems):\n  %s", ErrPlan, len(problems), strings.Join(problems, "\n  "))
	}
	// The oldest first: the order they reach inscribed in.
	sort.SliceStable(out.Rows, func(i, j int) bool {
		if !out.Rows[i].PublishAt.Equal(out.Rows[j].PublishAt) {
			return out.Rows[i].PublishAt.Before(out.Rows[j].PublishAt)
		}
		return out.Rows[i].ID.String() < out.Rows[j].ID.String()
	})
	return out, nil
}

func utcTime(raw string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil || !strings.HasSuffix(raw, "Z") {
		return time.Time{}, false
	}
	return t.UTC(), true
}

// checkNews checks one row: the row, how many of its images are withheld,
// why it is left out ("" when it is not) and what is wrong with it.
func checkNews(r rawNews, now time.Time) (NewsRow, int, string, []string) {
	var bad []string
	row := NewsRow{Key: r.Key, Kind: r.Kind, Body: strings.TrimSpace(r.Body), Summary: strings.TrimSpace(r.Summary)}
	if !keyPattern.MatchString(r.Key) {
		bad = append(bad, "key is not 64 lowercase hex digits")
	} else if id, err := uuid.Parse(r.ID); err != nil || id != NewsID(r.Key) {
		bad = append(bad, "id is not uuid5(namespace, \"news:\" + key)")
	} else {
		row.ID = id
	}
	if r.Kind != news.KindHaber && r.Kind != news.KindDuyuru {
		bad = append(bad, "kind is not haber or duyuru")
	}
	if r.OwnerTeam != "" {
		bad = append(bad, "ownerTeam is not \"\" (the club's)")
	}
	row.Title = strings.Join(strings.Fields(r.Title), " ")
	switch n := utf8.RuneCountInString(row.Title); {
	case !utf8.ValidString(r.Title) || n == 0:
		bad = append(bad, "title is empty")
	case n > news.MaxTitle:
		bad = append(bad, fmt.Sprintf("title is longer than %d characters", news.MaxTitle))
	}
	switch n := utf8.RuneCountInString(row.Summary); {
	case !utf8.ValidString(r.Summary) || n == 0:
		bad = append(bad, "summary is empty")
	case n > news.MaxSummary:
		bad = append(bad, fmt.Sprintf("summary is longer than %d characters", news.MaxSummary))
	}
	if row.Body == "" || !utf8.ValidString(r.Body) {
		bad = append(bad, "body is empty")
	}
	if len(r.Tags) > news.MaxTags {
		bad = append(bad, fmt.Sprintf("more than %d tags", news.MaxTags))
	}
	row.Tags = slices.Clone(r.Tags)
	if len(r.Surfaces) == 0 {
		bad = append(bad, "surfaces is empty")
	}
	row.Surfaces = slices.Clone(r.Surfaces)
	if publish, ok := utcTime(r.PublishAt); !ok {
		bad = append(bad, "publishAt is not a UTC time (2023-03-12T16:00:00Z)")
	} else if !publish.Before(now) {
		bad = append(bad, "publishAt is not in the past")
	} else {
		row.PublishAt = publish
	}
	if r.ExpiresAt != nil {
		end, ok := utcTime(*r.ExpiresAt)
		switch {
		case !ok:
			bad = append(bad, "expiresAt is not a UTC time or null")
		case r.Kind != news.KindDuyuru:
			bad = append(bad, "expiresAt on a haber (only a duyuru ends)")
		case !row.PublishAt.IsZero() && !end.After(row.PublishAt):
			bad = append(bad, "expiresAt is not after publishAt")
		default:
			row.ExpiresAt = &end
		}
	}
	for _, code := range r.RelatedTeams {
		switch {
		case !teamPattern.MatchString(code):
			bad = append(bad, fmt.Sprintf("related team %q is not a Team code", code))
		case privilegedTeams[code]:
			bad = append(bad, fmt.Sprintf("related team %s is a Privileged root", code))
		case containsFold(row.RelatedTeams, code):
		default:
			row.RelatedTeams = append(row.RelatedTeams, code)
		}
	}
	withheld := 0
	image := func(where string, r rawImage) (Image, bool) {
		if r.PersonFocus && !r.ConsentConfirmed {
			withheld++
			return Image{}, false
		}
		img, problem := checkImage(r)
		if problem != "" {
			bad = append(bad, where+": "+problem)
			return Image{}, false
		}
		return img, true
	}
	skip := ""
	if r.Cover != nil {
		if img, ok := image("cover", r.Cover.rawImage); ok {
			alt := strings.Join(strings.Fields(r.Cover.Alt), " ")
			base := strings.ToLower(img.File[strings.LastIndex(img.File, "/")+1:])
			stem := base
			if dot := strings.LastIndex(stem, "."); dot > 0 {
				stem = stem[:dot]
			}
			switch {
			case alt == "":
				skip = "the cover has no alternative text"
			case strings.EqualFold(alt, row.Title) || strings.EqualFold(alt, base) || strings.EqualFold(alt, stem):
				skip = "the cover's alternative text is the title or the file's name"
			case utf8.RuneCountInString(alt) > news.MaxAlt:
				bad = append(bad, fmt.Sprintf("cover: alt is longer than %d characters", news.MaxAlt))
			default:
				row.Cover, row.CoverAlt = &img, alt
			}
		}
	}
	names := map[string]bool{}
	if row.Cover != nil {
		names[row.Cover.Name] = true
	}
	for i, g := range r.Gallery {
		img, ok := image(fmt.Sprintf("gallery %d", i+1), g.rawImage)
		if !ok {
			continue
		}
		if names[img.Name] {
			bad = append(bad, fmt.Sprintf("gallery %d: the image is repeated", i+1))
			continue
		}
		alt := strings.Join(strings.Fields(g.Alt), " ")
		if utf8.RuneCountInString(alt) > news.MaxAlt {
			bad = append(bad, fmt.Sprintf("gallery %d: alt is longer than %d characters", i+1, news.MaxAlt))
			continue
		}
		names[img.Name] = true
		row.Gallery = append(row.Gallery, img)
		row.GalleryAlts = append(row.GalleryAlts, alt)
	}
	if len(row.Gallery) > news.MaxGallery {
		bad = append(bad, fmt.Sprintf("more than %d gallery images", news.MaxGallery))
	}
	return row, withheld, skip, bad
}

// CheckNewsFiles reads every image of the News rows and puts each through
// the news_image upload's checks and re-encoding (nothing stored), as
// CheckFiles does the Events': the first wrong file stops it.
func (p *Package) CheckNewsFiles(plan NewsPlan) (images int, total int64, err error) {
	for _, r := range plan.Rows {
		for _, img := range r.Images() {
			data, err := p.Read(img)
			if err == nil {
				if err = media.CheckForPurpose(media.PurposeNewsImage, data); err != nil {
					err = fmt.Errorf("%s: %w", img.File, err)
				}
			}
			if err != nil {
				return images, total, fmt.Errorf("news %s: %w", r.ID, err)
			}
			images++
			total += int64(len(data))
		}
	}
	return images, total, nil
}

// NewsService is what the import asks of the News service.
type NewsService interface {
	ImportState(ctx context.Context, id uuid.UUID) (news.ImportState, error)
	CheckImport(ctx context.Context, p authz.Principal, in news.ImportInput) error
	Import(ctx context.Context, p authz.Principal, in news.ImportInput) (news.View, error)
}

// NewsImport writes the plan's News.
type NewsImport struct {
	News NewsService
	// Upload uploads the images (news_image); a dry run never calls it.
	Upload *Uploader
	// Actor is the importing person, as Keycloak reads them now
	// (identity's PrincipalFor): their rights decide.
	Actor authz.Principal
	// Plan is the plan's SHA-256 (the audit rows' note).
	Plan string
	// TeamID is a related Team's Keycloak Group id by its code; found
	// false for a code that is not a Team of the realm. Nil (no Keycloak):
	// every related Team is left out.
	TeamID func(ctx context.Context, code string) (uuid.UUID, bool, error)
	// Since leaves out the News published before it; zero leaves out none.
	Since time.Time
	// Published waits until the publisher wrote the News to inscribed; a
	// dry run never calls it.
	Published func(ctx context.Context, id uuid.UUID) error
	// Logf hears one line per News written: its id and counts.
	Logf func(format string, args ...any)
}

// NewsReport counts what a run did, or a dry run would do.
type NewsReport struct {
	Plan, BeforeSince int
	// Create: not in core yet. Finish: a draft or a version waiting left
	// by a run cut off. Waiting: live in core, not yet in inscribed. Done:
	// live in core and in inscribed. Archived: archived or in the trash
	// since, Unpublished: taken off the readers' surfaces since; both left
	// as they are, and LeftOut names them ("id: why"): they are not on
	// the readers' surfaces.
	Create, Finish, Waiting, Done, Archived, Unpublished int
	LeftOut                                              []string
	// Published: written to inscribed during this run.
	Published int
	// Images: to upload (a dry run) or uploaded.
	Images int
	// RelatedTeams: related Teams to write; RelatedUnknown those left out
	// (not a Team of the realm; UnknownCodes their codes); TooManyTeams
	// the News that named more than news.MaxRelatedTeams, written with
	// none (the whole club's).
	RelatedTeams, RelatedUnknown, TooManyTeams int
	UnknownCodes                               []string
	// OutOfOrder: News to create older than one already imported: they
	// reach inscribed after it, out of the posts' order.
	OutOfOrder int
	Kinds      map[string]int
}

// ErrNewsImport stops a run on a News core refuses (a problem code, the
// person's rights, an id taken): the same run again would be refused too,
// so it is a plan error (the command's exit 2). The message names the News
// and the problem code, never its text. Any other failure (the database,
// Keycloak) stops the run as an error the same run goes on from.
var ErrNewsImport = fmt.Errorf("%w: news refused", ErrPlan)

// newsError is err of the News id as the run stops with it.
func newsError(id uuid.UUID, err error) error {
	var p *news.ProblemError
	if errors.As(err, &p) || errors.Is(err, news.ErrImportRights) || errors.Is(err, news.ErrNotImported) {
		return fmt.Errorf("%w: news %s: %s", ErrNewsImport, id, problemText(err))
	}
	return fmt.Errorf("news %s: %w", id, err)
}

// Run imports the rows the oldest first, or with apply false only counts
// and checks them (news.Service.CheckImport) and writes nothing. The first
// error stops it; the same run again goes on from there.
func (im *NewsImport) Run(ctx context.Context, plan NewsPlan, apply bool) (NewsReport, error) {
	r := NewsReport{Plan: len(plan.Rows), Kinds: map[string]int{}}
	if apply && (im.Upload == nil || im.Published == nil) {
		return r, errors.New("instagram import: no uploader or publisher wait to apply with")
	}
	var rows []NewsRow
	for _, row := range plan.Rows {
		if !im.Since.IsZero() && row.PublishAt.Before(im.Since) {
			r.BeforeSince++
			continue
		}
		rows = append(rows, row)
	}
	teams, err := im.relatedTeams(ctx, rows, &r)
	if err != nil {
		return r, err
	}
	states := make([]news.ImportState, len(rows))
	lastFound := -1
	for i, row := range rows {
		st, err := im.News.ImportState(ctx, row.ID)
		if err != nil {
			return r, fmt.Errorf("news %s: read: %w", row.ID, err)
		}
		if st.Found && !st.Imported {
			return r, fmt.Errorf("%w: news %s: the id names a News that was not imported", ErrPlan, row.ID)
		}
		states[i] = st
		if st.Found {
			lastFound = i
		}
	}
	for i, row := range rows {
		st := states[i]
		in := news.ImportInput{ID: row.ID, Kind: row.Kind, Plan: im.Plan, Content: content(row, teams[row.ID])}
		switch {
		case !st.Found:
			r.Create++
			r.Kinds[row.Kind]++
			r.Images += len(row.Images())
			r.RelatedTeams += len(teams[row.ID])
			if i < lastFound {
				r.OutOfOrder++
			}
			if !apply {
				if err := im.News.CheckImport(ctx, im.Actor, in); err != nil {
					return r, newsError(row.ID, err)
				}
				continue
			}
			if err := im.create(ctx, row, in); err != nil {
				return r, err
			}
			if err := im.publish(ctx, row.ID, &r); err != nil {
				return r, err
			}
		case st.Archived || st.Trashed:
			r.Archived++
			r.LeftOut = append(r.LeftOut, row.ID.String()+": archived")
		case st.Off:
			// Unpublished since (YK took it off): left as it is, and not
			// waited for in inscribed (the publisher archived it there).
			r.Unpublished++
			r.LeftOut = append(r.LeftOut, row.ID.String()+": unpublished")
		case st.Waiting:
			r.Finish++
			if apply {
				if _, err := im.News.Import(ctx, im.Actor, in); err != nil {
					return r, newsError(row.ID, err)
				}
				im.logf("news %s finished: approved", row.ID)
				if err := im.publish(ctx, row.ID, &r); err != nil {
					return r, err
				}
			}
		case st.Live && !st.InscribedLive:
			r.Waiting++
			if apply {
				if err := im.publish(ctx, row.ID, &r); err != nil {
					return r, err
				}
			}
		default:
			r.Done++
		}
	}
	return r, nil
}

// relatedTeams reads the related Teams' ids: a code that is not a Team of
// the realm is left out (reported), and a News naming more Teams than a
// version takes gets none (it speaks to the whole club).
func (im *NewsImport) relatedTeams(ctx context.Context, rows []NewsRow, r *NewsReport) (map[uuid.UUID][]uuid.UUID, error) {
	out := map[uuid.UUID][]uuid.UUID{}
	known := map[string]uuid.UUID{}
	for _, row := range rows {
		if len(row.RelatedTeams) > news.MaxRelatedTeams {
			r.TooManyTeams++
			continue
		}
		for _, code := range row.RelatedTeams {
			code = strings.ToUpper(code)
			id, ok := known[code]
			if !ok && !slices.Contains(r.UnknownCodes, code) {
				if im.TeamID != nil {
					found, isTeam, err := im.TeamID(ctx, code)
					if err != nil {
						return nil, fmt.Errorf("related team %s: %w", code, err)
					}
					if isTeam {
						id, ok = found, true
						known[code] = id
					}
				}
				if !ok {
					r.UnknownCodes = append(r.UnknownCodes, code)
				}
			}
			if !ok {
				r.RelatedUnknown++
				continue
			}
			out[row.ID] = append(out[row.ID], id)
		}
	}
	return out, nil
}

// content is the version the row makes; its Media ids are set once
// uploaded (create).
func content(row NewsRow, teams []uuid.UUID) news.Content {
	publish := row.PublishAt
	c := news.Content{
		Title: row.Title, Summary: row.Summary, Body: row.Body, Tags: slices.Clone(row.Tags),
		Surfaces: slices.Clone(row.Surfaces), PublishAt: &publish, RelatedTeamIDs: teams,
	}
	if c.Tags == nil {
		c.Tags = []string{}
	}
	if row.ExpiresAt != nil {
		end := *row.ExpiresAt
		c.ExpiresAt = &end
	}
	if row.Cover != nil {
		// The dry run checks the alternative text on a cover of no Media
		// yet (news.Service.CheckImport leaves the Media out).
		c.Cover = &news.Cover{Alt: row.CoverAlt}
	}
	return c
}

// create uploads the row's images, the cover first, and imports it.
func (im *NewsImport) create(ctx context.Context, row NewsRow, in news.ImportInput) error {
	if row.Cover != nil {
		id, err := im.Upload.Upload(ctx, media.PurposeNewsImage, *row.Cover)
		if err != nil {
			return fmt.Errorf("news %s: cover: %w", row.ID, err)
		}
		in.Content.Cover = &news.Cover{MediaID: id, Alt: row.CoverAlt}
	}
	for i, img := range row.Gallery {
		id, err := im.Upload.Upload(ctx, media.PurposeNewsImage, img)
		if err != nil {
			return fmt.Errorf("news %s: gallery: %w", row.ID, err)
		}
		alt := ""
		if i < len(row.GalleryAlts) {
			alt = row.GalleryAlts[i]
		}
		in.Content.Gallery = append(in.Content.Gallery, news.GalleryImage{MediaID: id, Alt: alt})
	}
	if _, err := im.News.Import(ctx, im.Actor, in); err != nil {
		return newsError(row.ID, err)
	}
	cover := 0
	if row.Cover != nil {
		cover = 1
	}
	im.logf("news %s created: %s, cover %d, gallery %d, related teams %d", row.ID, row.Kind, cover, len(row.Gallery),
		len(in.Content.RelatedTeamIDs))
	return nil
}

// publish waits until the publisher wrote id to inscribed.
func (im *NewsImport) publish(ctx context.Context, id uuid.UUID, r *NewsReport) error {
	if err := im.Published(ctx, id); err != nil {
		return err
	}
	r.Published++
	im.logf("news %s live in inscribed", id)
	return nil
}

func (im *NewsImport) logf(format string, args ...any) {
	if im.Logf != nil {
		im.Logf(format, args...)
	}
}

// problemText is a News refusal as the command prints it: the problem
// code, the field and core's own words (never the News's text).
func problemText(err error) string {
	var p *news.ProblemError
	if errors.As(err, &p) {
		if p.Field != "" {
			return fmt.Sprintf("%s (%s: %s)", p.Code, p.Field, p.Detail)
		}
		return fmt.Sprintf("%s (%s)", p.Code, p.Detail)
	}
	return err.Error()
}
