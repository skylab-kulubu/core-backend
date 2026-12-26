package media

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
)

// ReadLinkTTL is how long a read link opens its Media.
const ReadLinkTTL = 5 * time.Minute

var (
	// ErrLinkForbidden refuses a read link to a caller that is neither a
	// product's service account with the media:attach role nor a privileged
	// admin.
	ErrLinkForbidden = fmt.Errorf("media: only a product's service account or an admin may ask for read links: %w", ErrForbidden)
	// ErrLinkSubjectInactive refuses a read link for a person who is not an
	// active account: unknown to core (for a product's link: and to the
	// identity directory, or disabled there), or erased or being erased.
	ErrLinkSubjectInactive = fmt.Errorf("media: the read link names no active account: %w", ErrInvalid)
	// ErrLinkSubjectUnavailable is a read link for a subject core has no row
	// for and cannot make one for right now: the identity directory
	// (Keycloak) cannot be reached or answers 5xx, or Sky numbers are
	// contended. No link is issued; the product retries later.
	ErrLinkSubjectUnavailable = errors.New("media: the read link's subject cannot be ensured right now")
	// ErrLinkSubjectLookupFailed is a read link for a subject core has no
	// row for, while the identity directory refuses core's lookup (a
	// permission core lacks) or answers something that is not a user: a
	// misconfiguration, which a retry does not mend.
	ErrLinkSubjectLookupFailed = errors.New("media: the identity directory refused the lookup of the read link's subject")
	// ErrLinkInvalid is a read link token core did not sign for this Media.
	ErrLinkInvalid = errors.New("media: the read link is not valid")
	// ErrLinkExpired is a read link past its five minutes.
	ErrLinkExpired = errors.New("media: the read link has expired")
)

// ReadLinkRequest is a read link request as its caller sent it.
type ReadLinkRequest struct {
	// OnBehalfOf is the person the link is for, as sent; nil when the
	// request names no one.
	OnBehalfOf *string
	// Malformed is a request that could not be read: not JSON, or an
	// onBehalfOf that is not a string.
	Malformed bool
}

// ReadLink is a link to a private Media's content that opens it for
// ReadLinkTTL.
type ReadLink struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// Content is a private Media's decrypted content as a read link opens it.
// The caller closes Body.
type Content struct {
	Name string
	Type string
	Size int64
	Body io.ReadCloser
}

// ReadLinkRecord is one read link in the access log: which Media, for which
// product and the person it acted for, when it was issued and until when it
// opens, and every time it was opened.
type ReadLinkRecord struct {
	ID         uuid.UUID
	MediaID    uuid.UUID
	Product    authz.Product
	OnBehalfOf uuid.UUID
	IssuedAt   time.Time
	ExpiresAt  time.Time
	Opens      []ReadLinkOpen
}

// ReadLinkOpen is one successful open of a read link: when, and the
// opener's address as the trusted proxies report it.
type ReadLinkOpen struct {
	LinkID   uuid.UUID
	OpenedAt time.Time
	ClientIP string
}

// AccessLog is the access log of private Media. A link is only handed out
// once its row is written, and content only once its open is.
type AccessLog interface {
	// RecordReadLink is ErrLinkSubjectInactive when the link names a person
	// who is not an active account.
	RecordReadLink(ctx context.Context, link ReadLinkRecord) error
	RecordReadLinkOpen(ctx context.Context, open ReadLinkOpen) error
}

// ReadLinkSubjects ensures the core row of a read link's subject, the
// person a product's read link is for, before the link is recorded.
type ReadLinkSubjects interface {
	// EnsureSubject leaves a subject core has a row for as they are (the
	// access log decides whether the row is active), and ensures a row
	// from the identity directory for a subject core has none for. It is
	// ErrLinkSubjectInactive, creating no row, for a subject the directory
	// does not know or has disabled, or whose account core has blocked
	// (erased or being erased). It is ErrLinkSubjectUnavailable when the
	// directory cannot be reached or the row cannot be made right now, and
	// ErrLinkSubjectLookupFailed when the directory refuses the lookup.
	EnsureSubject(ctx context.Context, id uuid.UUID) error
}

// IssueReadLink gives a read link to a private Media once its malware scan,
// if its purpose needs one, found it clean (ScanRefusal otherwise):
//   - to the owning product's service account, for one of the product's
//     purposes, for the person it acts for (the reviewer): the product has
//     decided that person may open it;
//   - to a privileged admin, for a core purpose (a certificate asset), the
//     admin being the person the link is for.
//
// For a product, a person core has no row for yet (a reviewer who never
// signed in to core) gets one from the identity directory once the Media is
// known to be the product's (PrivateMedia.Subjects). An admin is signed in
// and acts for themselves: nothing is ensured for them.
//
// Core records every link before it hands it out.
func (s *service) IssueReadLink(ctx context.Context, p authz.Principal, id uuid.UUID, req ReadLinkRequest) (ReadLink, error) {
	if s.private == nil {
		return ReadLink{}, ErrPrivateMediaDisabled
	}
	switch {
	case s.authz.Allow(p, authz.Resource{Type: authz.TypeMediaReadLink}, authz.Create):
		if id == uuid.Nil || req.Malformed || req.OnBehalfOf == nil {
			return ReadLink{}, ErrInvalid
		}
		person, err := uuid.Parse(*req.OnBehalfOf)
		if err != nil || person == uuid.Nil {
			return ReadLink{}, ErrInvalid
		}
		m, err := s.linkableMedia(ctx, id, p.Product)
		if err != nil {
			return ReadLink{}, err
		}
		if err := m.openable(); err != nil {
			return ReadLink{}, err
		}
		if s.private.Subjects != nil {
			if err := s.private.Subjects.EnsureSubject(ctx, person); err != nil {
				return ReadLink{}, err
			}
		}
		return s.issueReadLink(ctx, m, p.Product, person)
	case s.authz.Allow(p, authz.Resource{Type: authz.TypeMediaReadLink}, authz.Read):
		// The admin is the person the link is for; naming anyone, even
		// no one ("" or null), is a malformed request.
		admin := lifecycle.ActorID(p.ID)
		if id == uuid.Nil || admin == nil || req.Malformed || req.OnBehalfOf != nil {
			return ReadLink{}, ErrInvalid
		}
		m, err := s.linkableMedia(ctx, id, authz.ProductCore)
		if err != nil {
			return ReadLink{}, err
		}
		if ownRecordOnly(m.Purpose) {
			return ReadLink{}, ErrNotFound
		}
		if err := m.openable(); err != nil {
			return ReadLink{}, err
		}
		return s.issueReadLink(ctx, m, authz.ProductCore, *admin)
	default:
		return ReadLink{}, ErrLinkForbidden
	}
}

// IssueCoreReadLink gives a read link to a current private Media of the
// core purpose once core's own decision (made by the caller, such as the
// team workspace) lets onBehalfOf open it: only once its malware scan
// found it clean (ScanRefusal otherwise). Any other Media, of another
// purpose too, is ErrNotFound. Core records the link before it hands it
// out, as core's for that person.
func (s *service) IssueCoreReadLink(ctx context.Context, id uuid.UUID, purpose string, onBehalfOf uuid.UUID) (ReadLink, error) {
	if s.private == nil {
		return ReadLink{}, ErrPrivateMediaDisabled
	}
	if id == uuid.Nil || onBehalfOf == uuid.Nil {
		return ReadLink{}, ErrInvalid
	}
	m, err := s.linkableMedia(ctx, id, authz.ProductCore)
	if err != nil {
		return ReadLink{}, err
	}
	if m.Purpose != purpose {
		return ReadLink{}, ErrNotFound
	}
	if err := m.openable(); err != nil {
		return ReadLink{}, err
	}
	return s.issueReadLink(ctx, m, authz.ProductCore, onBehalfOf)
}

// linkableMedia is a current private Media of a purpose the product owns.
// Any other Media is refused as one that does not exist.
func (s *service) linkableMedia(ctx context.Context, id uuid.UUID, product authz.Product) (Media, error) {
	m, err := s.media.Get(ctx, id)
	if err != nil {
		return Media{}, err
	}
	purpose, known := s.addresses.Catalogue.Lookup(m.Purpose)
	if m.Purpose == PurposeProblemReportImage || m.Visibility != VisibilityPrivate || m.Encryption == nil || !known || purpose.OwningProduct() != product {
		return Media{}, ErrNotFound
	}
	return m, nil
}

// issueReadLink records and signs a link to m, a Media linkableMedia gave
// the product.
func (s *service) issueReadLink(ctx context.Context, m Media, product authz.Product, onBehalfOf uuid.UUID) (ReadLink, error) {
	return s.issueReadLinkAt(ctx, m, product, onBehalfOf, "/v1/media/"+m.ID.String()+"/content")
}

func (s *service) issueReadLinkAt(ctx context.Context, m Media, product authz.Product, onBehalfOf uuid.UUID, path string) (ReadLink, error) {
	// Whole seconds, as the token carries the expiry.
	issued := s.private.now().UTC().Truncate(time.Second)
	record := ReadLinkRecord{
		ID: uuid.New(), MediaID: m.ID, Product: product, OnBehalfOf: onBehalfOf,
		IssuedAt: issued, ExpiresAt: issued.Add(ReadLinkTTL),
	}
	if err := s.private.AccessLog.RecordReadLink(ctx, record); err != nil {
		return ReadLink{}, err
	}
	token := signReadLink(s.private.LinkKey, readLinkClaims{linkID: record.ID, mediaID: m.ID, expires: record.ExpiresAt})
	return ReadLink{
		URL:       strings.TrimRight(s.private.LinkOrigin, "/") + path + "?token=" + token,
		ExpiresAt: record.ExpiresAt,
	}, nil
}

// OpenContent checks a read link's token and opens the private Media's
// decrypted content. The open is written to the access log with the
// opener's address before any byte is returned.
func (s *service) OpenContent(ctx context.Context, id uuid.UUID, token, clientIP string) (Content, error) {
	claims, err := s.contentClaims(id, token)
	if err != nil {
		return Content{}, err
	}
	m, err := s.media.Get(ctx, id)
	if err != nil {
		return Content{}, err
	}
	if m.Purpose == PurposeProblemReportImage {
		return Content{}, ErrNotFound
	}
	return s.openLoggedContent(ctx, m, claims, clientIP)
}

func (s *service) contentClaims(id uuid.UUID, token string) (readLinkClaims, error) {
	if s.private == nil {
		return readLinkClaims{}, ErrPrivateMediaDisabled
	}
	now := s.private.now().UTC()
	claims, err := verifyReadLink(s.private.LinkKey, token)
	if err != nil {
		return readLinkClaims{}, err
	}
	if claims.mediaID != id {
		return readLinkClaims{}, ErrLinkInvalid
	}
	if !now.Before(claims.expires) {
		return readLinkClaims{}, ErrLinkExpired
	}
	return claims, nil
}

func (s *service) openLoggedContent(ctx context.Context, m Media, claims readLinkClaims, clientIP string) (Content, error) {
	now := s.private.now().UTC()
	sealed, ok := m.Sealed()
	if !ok {
		return Content{}, ErrNotFound
	}
	if err := m.openable(); err != nil {
		return Content{}, err
	}
	body, err := s.private.Storage.Open(ctx, sealed)
	if err != nil {
		return Content{}, err
	}
	if err := s.private.AccessLog.RecordReadLinkOpen(ctx, ReadLinkOpen{LinkID: claims.linkID, OpenedAt: now, ClientIP: clientIP}); err != nil {
		body.Close()
		return Content{}, err
	}
	return Content{Name: m.Name, Type: m.Type, Size: m.Size, Body: body}, nil
}

// The read link token is two unpadded base64url parts joined by a dot:
//
//	claims     format version 0x01 | disposition 0x01 (attachment) | link id (16) | Media id (16) | expiry, Unix seconds, int64 big endian
//	signature  HMAC-SHA256 under MEDIA_LINK_SIGNING_KEY of readLinkDomain followed by the claims
//
// The domain keeps the key from signing anything but a read link, and the
// link id ties every open to the access log row of its link.
const (
	readLinkDomain      = "skylab-core-media-read-link:v1\x00"
	readLinkVersion     = 1
	dispositionDownload = 1
	readLinkClaimsSize  = 2 + 16 + 16 + 8
)

type readLinkClaims struct {
	linkID  uuid.UUID
	mediaID uuid.UUID
	expires time.Time
}

func signReadLink(key []byte, c readLinkClaims) string {
	claims := make([]byte, 0, readLinkClaimsSize)
	claims = append(claims, readLinkVersion, dispositionDownload)
	claims = append(claims, c.linkID[:]...)
	claims = append(claims, c.mediaID[:]...)
	claims = binary.BigEndian.AppendUint64(claims, uint64(c.expires.Unix()))
	return base64.RawURLEncoding.EncodeToString(claims) + "." + base64.RawURLEncoding.EncodeToString(readLinkMAC(key, claims))
}

func readLinkMAC(key, claims []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(readLinkDomain))
	mac.Write(claims)
	return mac.Sum(nil)
}

func verifyReadLink(key []byte, token string) (readLinkClaims, error) {
	encodedClaims, encodedMAC, ok := strings.Cut(token, ".")
	if !ok {
		return readLinkClaims{}, ErrLinkInvalid
	}
	claims, err := base64.RawURLEncoding.DecodeString(encodedClaims)
	if err != nil || len(claims) != readLinkClaimsSize {
		return readLinkClaims{}, ErrLinkInvalid
	}
	mac, err := base64.RawURLEncoding.DecodeString(encodedMAC)
	if err != nil || !hmac.Equal(mac, readLinkMAC(key, claims)) {
		return readLinkClaims{}, ErrLinkInvalid
	}
	if claims[0] != readLinkVersion || claims[1] != dispositionDownload {
		return readLinkClaims{}, ErrLinkInvalid
	}
	var c readLinkClaims
	copy(c.linkID[:], claims[2:18])
	copy(c.mediaID[:], claims[18:34])
	c.expires = time.Unix(int64(binary.BigEndian.Uint64(claims[34:])), 0).UTC()
	return c, nil
}

// now is the clock read links are issued and checked by.
func (p *PrivateMedia) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}
