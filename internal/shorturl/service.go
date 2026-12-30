package shorturl

import (
	"context"
	"crypto/rand"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
)

type Service interface {
	Redirect(ctx context.Context, alias string, hit Hit) (URL, error)
	Lookup(ctx context.Context, alias string) (URL, error)
	Create(ctx context.Context, p authz.Principal, target, alias string) (URL, error)
	ListMine(ctx context.Context, p authz.Principal) ([]URL, error)
	ListMineLifecycle(ctx context.Context, p authz.Principal, visibility lifecycle.Visibility) ([]URL, error)
	ListAll(ctx context.Context, p authz.Principal) ([]URL, error)
	ListAllLifecycle(ctx context.Context, p authz.Principal, visibility lifecycle.Visibility) ([]URL, error)
	ListHits(ctx context.Context, p authz.Principal, id uuid.UUID) ([]Hit, error)
	LinkStats(ctx context.Context, p authz.Principal, id uuid.UUID, days int) (LinkStats, error)
	Update(ctx context.Context, p authz.Principal, id uuid.UUID, target, alias string) (URL, error)
	Delete(ctx context.Context, p authz.Principal, id uuid.UUID) error
	Restore(ctx context.Context, p authz.Principal, id uuid.UUID) (URL, error)
	Availability(ctx context.Context, p authz.Principal, alias string) (Availability, error)
	FormLink(ctx context.Context, p authz.Principal, formID uuid.UUID) (URL, error)
	EnsureFormLink(ctx context.Context, p authz.Principal, formID uuid.UUID, in FormLinkInput) (URL, error)
	RenameFormLink(ctx context.Context, p authz.Principal, formID uuid.UUID, alias, suggestion string) (URL, error)
	FormStats(ctx context.Context, p authz.Principal, formID uuid.UUID) (Stats, error)
	SyncEventForms(ctx context.Context, eventID uuid.UUID, forms []EventForm) error
	NewsLink(ctx context.Context, newsID uuid.UUID) (URL, error)
	OpenNewsLink(ctx context.Context, p authz.Principal, in NewsLinkInput) (link URL, opened bool, err error)
	// Prometheus is the service's metrics for /v1/metrics.
	Prometheus() string
}

type service struct {
	store Store
	authz authz.Authorizer
	pages NewsPages
	lost  lostClicks
}

func NewService(store Store, az authz.Authorizer, options ...Option) Service {
	s := &service{store: store, authz: az}
	for _, option := range options {
		option(s)
	}
	return s
}

var aliasPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// Lookup resolves an alias, including one the link was renamed away from: a
// retired alias stays reserved for its link and keeps pointing at it, so a
// printed QR code or an old post survives a rename.
func (s *service) Lookup(ctx context.Context, alias string) (URL, error) {
	u, err := s.store.GetByAlias(ctx, alias)
	if errors.Is(err, ErrNotFound) {
		return s.store.GetByRetiredAlias(ctx, alias)
	}
	return u, err
}

func (s *service) Redirect(ctx context.Context, alias string, hit Hit) (URL, error) {
	u, err := s.Lookup(ctx, alias)
	if errors.Is(err, ErrNotFound) {
		// Only a miss asks again; a failed check keeps the plain 404.
		if disabled, derr := s.store.AliasDisabled(ctx, alias); derr == nil && disabled {
			return URL{}, ErrGone
		}
	}
	if err != nil {
		return URL{}, err
	}
	if hit.CreatedAt.IsZero() {
		hit.CreatedAt = time.Now().UTC()
	}
	hit.URLID = u.ID
	hit.Alias = u.Alias
	recorded, err := s.store.RecordHit(ctx, u.ID, hit)
	if err != nil {
		// The person's hop goes on without its click.
		s.lost.add(err)
		return u, nil
	}
	return recorded, nil
}

func (s *service) ListHits(ctx context.Context, p authz.Principal, id uuid.UUID) ([]Hit, error) {
	if _, err := s.store.Get(ctx, id); err != nil {
		return nil, err
	}
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeURL}, authz.Read) {
		return nil, ErrForbidden
	}
	return s.store.ListHits(ctx, id, time.Now().UTC().Add(-HitListWindow))
}

func (s *service) Create(ctx context.Context, p authz.Principal, target, alias string) (URL, error) {
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeURL}, authz.Create) {
		return URL{}, ErrForbidden
	}
	target, err := normalizeTarget(target)
	if err != nil {
		return URL{}, err
	}
	alias, err = s.ensureAlias(ctx, alias)
	if err != nil {
		return URL{}, err
	}
	uid, err := uuid.Parse(p.ID)
	var createdBy *uuid.UUID
	if err == nil {
		createdBy = &uid
	}
	news, err := s.newsAt(ctx, target)
	if err != nil {
		return URL{}, err
	}
	return s.store.Create(ctx, URL{Alias: alias, URL: target, CreatedBy: createdBy, PageNewsID: news})
}

func (s *service) ListMine(ctx context.Context, p authz.Principal) ([]URL, error) {
	return s.ListMineLifecycle(ctx, p, lifecycle.CurrentOnly)
}

func (s *service) ListMineLifecycle(ctx context.Context, p authz.Principal, visibility lifecycle.Visibility) ([]URL, error) {
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeURL}, authz.ReadMe) {
		return nil, ErrForbidden
	}
	uid, err := uuid.Parse(p.ID)
	if err != nil {
		return nil, &InvalidError{Reason: ReasonSubjectInvalid}
	}
	return s.store.ListByCreatorLifecycle(ctx, uid, visibility)
}

func (s *service) ListAll(ctx context.Context, p authz.Principal) ([]URL, error) {
	return s.ListAllLifecycle(ctx, p, lifecycle.CurrentOnly)
}

func (s *service) ListAllLifecycle(ctx context.Context, p authz.Principal, visibility lifecycle.Visibility) ([]URL, error) {
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeURL}, authz.Read) {
		return nil, ErrForbidden
	}
	return s.store.ListLifecycle(ctx, visibility)
}

func (s *service) Update(ctx context.Context, p authz.Principal, id uuid.UUID, target, alias string) (URL, error) {
	existing, err := s.store.Get(ctx, id)
	if err != nil {
		return URL{}, err
	}
	owner := ""
	if existing.CreatedBy != nil {
		owner = existing.CreatedBy.String()
	}
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeURL, OwnerID: owner}, authz.Update) {
		return URL{}, ErrForbidden
	}
	renamed := alias != "" && alias != existing.Alias
	if existing.managed() && (renamed || target != "") {
		return URL{}, ErrManaged
	}
	if target != "" {
		// A rename sends the target it already has: a link made before targets
		// were checked keeps its own.
		if target != existing.URL {
			if target, err = normalizeTarget(target); err != nil {
				return URL{}, err
			}
		}
		existing.URL = target
		if existing.PageNewsID, err = s.newsAt(ctx, target); err != nil {
			return URL{}, err
		}
	}
	if renamed {
		if err := validateAlias(alias); err != nil {
			return URL{}, err
		}
		taken, err := s.store.AliasTaken(ctx, alias, existing.ID)
		if err != nil {
			return URL{}, err
		}
		if taken {
			return URL{}, ErrConflict
		}
		existing.Alias = alias
	}
	return s.store.Update(ctx, existing)
}

func (s *service) Delete(ctx context.Context, p authz.Principal, id uuid.UUID) error {
	existing, err := s.store.GetIncludingDisabled(ctx, id)
	if err != nil {
		return err
	}
	owner := ""
	if existing.CreatedBy != nil {
		owner = existing.CreatedBy.String()
	}
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeURL, OwnerID: owner}, authz.Delete) {
		return ErrForbidden
	}
	if !s.mayDisableOrRestore(p, existing) {
		return ErrManaged
	}
	return s.store.Disable(ctx, id, lifecycle.ActorID(p.ID))
}

func (s *service) Restore(ctx context.Context, p authz.Principal, id uuid.UUID) (URL, error) {
	existing, err := s.store.GetIncludingDisabled(ctx, id)
	if err != nil {
		return URL{}, err
	}
	owner := ""
	if existing.CreatedBy != nil {
		owner = existing.CreatedBy.String()
	}
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeURL, OwnerID: owner}, authz.Delete) {
		return URL{}, ErrForbidden
	}
	if !s.mayDisableOrRestore(p, existing) {
		return URL{}, ErrManaged
	}
	if err := s.store.Restore(ctx, id); err != nil {
		return URL{}, err
	}
	return s.store.Get(ctx, id)
}

// mayDisableOrRestore reports whether p may delete (disable) or restore the
// link through the generic URL endpoints, past the owner check. A form's, an
// event's (it carries its form) or a News's link takes the decision on a
// link one did not create: the url.moderateWrite decision, which a Privileged
// reader (DK) never holds, though it reads every link. Its creator manages
// it in Forms or on the Event; a News's follows its page. A personal link
// needs nothing more.
func (s *service) mayDisableOrRestore(p authz.Principal, u URL) bool {
	return !u.managed() || s.authz.Allow(p, authz.Resource{Type: authz.TypeURL}, authz.Delete)
}

func (s *service) ensureAlias(ctx context.Context, alias string) (string, error) {
	if strings.TrimSpace(alias) == "" {
		for range 8 {
			cand, err := randomAlias()
			if err != nil {
				return "", err
			}
			taken, err := s.store.AliasTaken(ctx, cand, uuid.Nil)
			if err != nil {
				return "", err
			}
			if !taken {
				return cand, nil
			}
		}
		return "", ErrConflict
	}
	if err := validateAlias(alias); err != nil {
		return "", err
	}
	taken, err := s.store.AliasTaken(ctx, alias, uuid.Nil)
	if err != nil {
		return "", err
	}
	if taken {
		return "", ErrConflict
	}
	return alias, nil
}

func validateAlias(alias string) error {
	if reservedAlias(alias) {
		return &InvalidError{Reason: ReasonAliasReserved}
	}
	if !aliasPattern.MatchString(alias) {
		return &InvalidError{Reason: ReasonAliasInvalid}
	}
	return nil
}

// reservedAlias names the first path segments skyl.app already routes
// elsewhere; "c" is the certificate page, so skyl.app/c/ig would never reach
// a link called c.
func reservedAlias(alias string) bool {
	switch strings.ToLower(alias) {
	case "v1", "health", "go", "urls", "api", "docs", "c":
		return true
	}
	return false
}

var schemePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)

// escapePattern finds an escape (%20), or a % that starts none.
var escapePattern = regexp.MustCompile(`%([0-9A-Fa-f]{2})?`)

// normalizeTarget is the web address a link goes to: as it was written, with
// https:// in front when it names no scheme. A code printed for "etkinlik
// formu" or mailto:… would open nothing, so only an http(s) address with a
// host is taken: a name with a dot in it, an address, or localhost (a
// developer's own Forms). A % that starts no escape (…/100%) is taken as a
// browser takes it, though url.Parse refuses it.
func normalizeTarget(raw string) (string, error) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return "", &InvalidError{Reason: ReasonURLRequired}
	}
	scheme := schemePattern.FindString(target)
	if scheme == "" {
		target = "https://" + target
	} else {
		target = strings.ToLower(scheme) + target[len(scheme):]
	}
	u, err := url.Parse(escapePattern.ReplaceAllStringFunc(target, func(escape string) string {
		if escape == "%" {
			return "%25"
		}
		return escape
	}))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !linkHost(u.Hostname()) {
		return "", &InvalidError{Reason: ReasonURLInvalid}
	}
	// "ad@site.com" and "mailto:ad@site.com" read as a user at a host.
	if scheme == "" && u.User != nil {
		return "", &InvalidError{Reason: ReasonURLInvalid}
	}
	return target, nil
}

func linkHost(host string) bool {
	if strings.Contains(host, "%") {
		return false
	}
	return strings.Contains(strings.Trim(host, "."), ".") || strings.Contains(host, ":") || strings.EqualFold(host, "localhost")
}

func randomAlias() (string, error) {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	out := make([]byte, 8)
	for i, b := range buf {
		out[i] = alphabet[int(b)%len(alphabet)]
	}
	return string(out), nil
}
