package media

import (
	"context"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// ProblemReportImages is for the report service only. Its caller checks
// the current person's access to the report at both issue and open.
type ProblemReportImages interface {
	IssueProblemReportImageLink(ctx context.Context, reportID, mediaID, personID uuid.UUID) (ReadLink, error)
	OpenProblemReportImage(ctx context.Context, reportID, mediaID, personID uuid.UUID, token, clientIP string) (Content, error)
}

// The ordinary signed token identifies a media item and an access log row.
// A report image also requires the same authenticated person as that row.
type reportLinkLog interface {
	problemReportLinkFor(ctx context.Context, linkID, mediaID, personID uuid.UUID) (bool, error)
}

func (s *PostgresStore) problemReportLinkFor(ctx context.Context, linkID, mediaID, personID uuid.UUID) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM media_read_links WHERE id=$1 AND media_id=$2
			AND product='core' AND on_behalf_of=$3 AND expires_at > now()
	)`, linkID, mediaID, personID).Scan(&ok)
	return ok, err
}

func (s *MemoryStore) problemReportLinkFor(_ context.Context, linkID, mediaID, personID uuid.UUID) (bool, error) {
	for _, link := range s.ReadLinkLog(mediaID) {
		if link.ID == linkID && link.Product == authz.ProductCore && link.OnBehalfOf == personID {
			return true, nil
		}
	}
	return false, nil
}

func (s *service) reportLog() (reportLinkLog, error) {
	if !s.reportSourcesEnabled() || s.private == nil || s.private.Storage == nil || len(s.private.LinkKey) != 32 || s.private.LinkOrigin == "" ||
		!configuredReportDependency(s.private.Storage.keys) || !configuredReportDependency(s.private.Storage.blobs) {
		return nil, ErrPrivateMediaDisabled
	}
	log, ok := s.private.AccessLog.(reportLinkLog)
	if !ok || !configuredReportDependency(log) {
		return nil, ErrPrivateMediaDisabled
	}
	if !configuredReportDependency(s.scans) {
		return nil, ErrPurposeNeedsScanner
	}
	return log, nil
}

// Check the live attachment again at open, even if the token has time left.
func (s *service) reportImage(ctx context.Context, reportID, mediaID uuid.UUID) (Media, error) {
	m, err := s.media.Get(ctx, mediaID)
	if err != nil {
		return Media{}, err
	}
	if !cleanReportImage(m) || m.Status != StatusAttached || !m.Linkable(s.private.now()) {
		return Media{}, ErrNotFound
	}
	_, err = s.media.FindAttachment(ctx, Attachment{MediaID: mediaID,
		Owner: Owner{Service: authz.ProductCore, Type: "problem_report", ID: reportID.String()}, Role: RoleProblemReportImage})
	if err != nil {
		return Media{}, err
	}
	return m, nil
}

func (s *service) IssueProblemReportImageLink(ctx context.Context, reportID, mediaID, personID uuid.UUID) (ReadLink, error) {
	if reportID == uuid.Nil || mediaID == uuid.Nil || personID == uuid.Nil {
		return ReadLink{}, ErrNotFound
	}
	if !s.ProblemReportImagesEnabled() {
		return ReadLink{}, ErrPrivateMediaDisabled
	}
	m, err := s.reportImage(ctx, reportID, mediaID)
	if err != nil {
		return ReadLink{}, err
	}
	path := "/v1/problem-reports/" + reportID.String() + "/images/" + mediaID.String() + "/content"
	return s.issueReadLinkAt(ctx, m, authz.ProductCore, personID, path)
}

func (s *service) OpenProblemReportImage(ctx context.Context, reportID, mediaID, personID uuid.UUID, token, clientIP string) (Content, error) {
	if reportID == uuid.Nil || mediaID == uuid.Nil || personID == uuid.Nil {
		return Content{}, ErrNotFound
	}
	log, err := s.reportLog()
	if err != nil {
		return Content{}, ErrPrivateMediaDisabled
	}
	claims, err := s.contentClaims(mediaID, token)
	if err != nil {
		return Content{}, err
	}
	ok, err := log.problemReportLinkFor(ctx, claims.linkID, mediaID, personID)
	if err != nil {
		return Content{}, err
	}
	if !ok {
		return Content{}, ErrLinkInvalid
	}
	m, err := s.reportImage(ctx, reportID, mediaID)
	if err != nil {
		return Content{}, err
	}
	return s.openLoggedContent(ctx, m, claims, clientIP)
}
