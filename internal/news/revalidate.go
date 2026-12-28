package news

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/core-backend/internal/outbox"
)

// Site revalidation (docs/news-workflow.md "Site revalidation"): once
// inscribed has a News's new state, core tells the sites of its surfaces,
// so that they drop the page they cached. The message is owed in the job's
// own transaction (news_revalidations) and sent by a worker of its own: a
// site that does not answer never delays a publication.

// The revalidation's times and limits.
const (
	// RevalidateInterval is how often the worker looks for due messages.
	RevalidateInterval = 10 * time.Second
	// revalidateTimeout is how long a site has to answer.
	revalidateTimeout = 5 * time.Second
	// revalidateLease is how long a core holds a message it took.
	revalidateLease = time.Minute
	// revalidateBatch is how many messages one pass takes at most.
	revalidateBatch = 100
	// RevalidateSecretEnvPrefix begins the name of a surface's signing
	// secret (RevalidateSecretEnv).
	RevalidateSecretEnvPrefix = "NEWS_REVALIDATE_SECRET_"
)

// What a message says happened to the News on the surface.
const (
	RevalidatePublished = "published"
	RevalidateRemoved   = "removed"
)

// revalidateRetryAfter is the pause before a message is sent again after
// attempts tries, false when core gives up on it: the site's own cache time
// refreshes the page then. A change is tried three times. A News taken off a
// surface is still being read there, so its message is tried five times over
// an hour, past a site's deploy or short outage.
func revalidateRetryAfter(what string, attempts int) (time.Duration, bool) {
	pauses := []time.Duration{time.Minute, 2 * time.Minute}
	if what == RevalidateRemoved {
		pauses = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 40 * time.Minute}
	}
	if attempts > len(pauses) {
		return 0, false
	}
	return pauses[max(attempts, 1)-1], true
}

// RevalidateSecretEnv is the variable holding the secret core signs the
// messages to surface key with: ana-site's is
// NEWS_REVALIDATE_SECRET_ANA_SITE.
func RevalidateSecretEnv(key string) string {
	return RevalidateSecretEnvPrefix + strings.ToUpper(strings.ReplaceAll(key, "-", "_"))
}

// RevalidateHook is where a surface's messages go and what signs them.
type RevalidateHook struct {
	URL    string
	Secret []byte
}

// RevalidateHooksFromEnv are the hooks of the surfaces that have a
// revalidateUrl and a secret; missing names the variables of those without
// one (their sites are not told). A secret is "whsec_" and 24 to 64 bytes
// in base64 (Standard Webhooks); anything else is an error that names the
// variable, never its value.
func (s Surfaces) RevalidateHooksFromEnv(getenv func(string) string) (hooks map[string]RevalidateHook, missing []string, err error) {
	hooks = map[string]RevalidateHook{}
	for _, x := range s {
		if x.RevalidateURL == "" {
			continue
		}
		name := RevalidateSecretEnv(x.Key)
		raw := strings.TrimSpace(getenv(name))
		if raw == "" {
			missing = append(missing, name)
			continue
		}
		secret, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(raw, "whsec_"))
		if err != nil || len(secret) < 24 || len(secret) > 64 {
			return nil, nil, fmt.Errorf("%s: want whsec_ and 24 to 64 bytes in base64", name)
		}
		hooks[x.Key] = RevalidateHook{URL: x.RevalidateURL, Secret: secret}
	}
	return hooks, missing, nil
}

// revalidation is a news_revalidations row: what a site is owed. Its ID is
// the message's, the same on every attempt.
type revalidation struct {
	ID       uuid.UUID
	Surface  string
	Slug     string
	Kind     string
	Event    string
	Attempts int
}

// revalidateBody is what a site gets.
type revalidateBody struct {
	Surface string `json:"surface"`
	Slug    string `json:"slug"`
	Kind    string `json:"kind"`
	Event   string `json:"event"`
	// Path is the News's page under the site's root, as the register's
	// paths make it; none for a surface without News pages.
	Path string `json:"path,omitempty"`
}

// signRevalidation is the webhook-signature of a body (Standard Webhooks):
// v1 and the HMAC-SHA256 of "id.timestamp.body" in base64.
func signRevalidation(secret []byte, id, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(id + "." + timestamp + "."))
	mac.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// changesReaders reports whether a job's outcome gave a site's readers
// something else than before.
func changesReaders(outcome string) bool {
	switch outcome {
	case OutcomeWritten, OutcomeLostResponse, OutcomeDrift, OutcomeRecreated, OutcomeArchived, OutcomeMissing:
		return true
	}
	return false
}

// revalidateKeys are the surfaces with a hook.
func (s *Service) revalidateKeys() []string {
	keys := make([]string, 0, len(s.revalidate))
	for key := range s.revalidate {
		keys = append(keys, key)
	}
	return keys
}

// RevalidateReport is what one pass did.
type RevalidateReport struct{ Sent, Retried, GaveUp int }

// RevalidatePass sends the due messages until none is left (or
// revalidateBatch). A site that fails one is not asked again in the pass:
// it does not hold up the others.
func (s *Service) RevalidatePass(ctx context.Context) (RevalidateReport, error) {
	var report RevalidateReport
	if !s.PublisherOn() {
		return report, nil
	}
	var skip []string
	for i := 0; i < revalidateBatch && ctx.Err() == nil; i++ {
		now := s.now().UTC()
		r, err := s.store.claimRevalidation(ctx, now, now.Add(revalidateLease), skip)
		if errors.Is(err, ErrNotFound) {
			break
		}
		if err != nil {
			return report, err
		}
		hook, ok := s.revalidate[r.Surface]
		if !ok {
			// The surface has no hook any more.
			if err := s.store.dropRevalidation(ctx, r.ID); err != nil {
				return report, err
			}
			continue
		}
		problem := s.sendRevalidation(ctx, hook, r)
		if ctx.Err() != nil {
			// Stopping: the message goes back as it was.
			return report, s.store.releaseRevalidation(context.WithoutCancel(ctx), r.ID)
		}
		if problem == "" {
			report.Sent++
			if err := s.store.dropRevalidation(ctx, r.ID); err != nil {
				return report, err
			}
			continue
		}
		skip = append(skip, r.Surface)
		pause, again := revalidateRetryAfter(r.Event, r.Attempts)
		if !again {
			report.GaveUp++
			outbox.GaveUp(outbox.NewsRevalidations, outbox.Expired, 1)
			s.logf("news revalidation: gave up on telling %s about %s after %d attempts (%s)", r.Surface, r.Slug, r.Attempts, problem)
			if err := s.store.dropRevalidation(ctx, r.ID); err != nil {
				return report, err
			}
			continue
		}
		report.Retried++
		if err := s.store.retryRevalidation(ctx, r.ID, now.Add(pause)); err != nil {
			return report, err
		}
	}
	s.metrics.revalidated(report)
	return report, nil
}

// sendRevalidation posts r to its site: "" once the site took it (2xx),
// else a word for the log. Neither names the hook's address or secret. A
// redirect is not followed: it would take the signed message elsewhere.
func (s *Service) sendRevalidation(ctx context.Context, hook RevalidateHook, r revalidation) string {
	out := revalidateBody{Surface: r.Surface, Slug: r.Slug, Kind: r.Kind, Event: r.Event}
	if surface, ok := s.surfaces.Get(r.Surface); ok {
		out.Path = strings.Replace(surface.Paths[r.Kind], "{slug}", r.Slug, 1)
	}
	body, err := json.Marshal(out)
	if err != nil {
		return "unreadable message"
	}
	ctx, cancel := context.WithTimeout(ctx, revalidateTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hook.URL, bytes.NewReader(body))
	if err != nil {
		return "unreadable address"
	}
	id, timestamp := r.ID.String(), strconv.FormatInt(s.now().Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "skylab-core")
	req.Header.Set("webhook-id", id)
	req.Header.Set("webhook-timestamp", timestamp)
	req.Header.Set("webhook-signature", signRevalidation(hook.Secret, id, timestamp, body))
	resp, err := revalidateClient.Do(req)
	if err != nil {
		return "no answer"
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "status " + strconv.Itoa(resp.StatusCode)
	}
	return ""
}

var revalidateClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// RunRevalidations runs RevalidatePass every RevalidateInterval until ctx
// is cancelled; the channel closes once it has stopped. Without a publisher
// it does nothing.
func (s *Service) RunRevalidations(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		if !s.PublisherOn() {
			return
		}
		ticker := time.NewTicker(RevalidateInterval)
		defer ticker.Stop()
		for {
			if _, err := s.RevalidatePass(ctx); err != nil && ctx.Err() == nil {
				s.logf("news revalidation: %v", err)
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

// oweRevalidations writes, in the finished job's transaction, a message for
// each surface with a hook (keys) the News has ever been published on: a
// surface it left must drop its page too. live is the version readers get
// now, nil when the News was taken off. A message still waiting for the
// same News and surface is replaced: the site only needs the latest.
func oweRevalidations(ctx context.Context, tx pgx.Tx, newsID uuid.UUID, slug string, live *uuid.UUID, keys []string, now time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO news_revalidations (id, news_id, surface, slug, kind, event, created_at, next_attempt_at)
		SELECT gen_random_uuid(), n.id, s.key, $2, n.kind,
			CASE WHEN s.key = ANY(COALESCE(l.approved_surfaces, l.surfaces)) THEN 'published' ELSE 'removed' END, $5, $5
		FROM news n
		LEFT JOIN news_versions l ON l.id = $3
		CROSS JOIN LATERAL (SELECT DISTINCT unnest(COALESCE(v.approved_surfaces, v.surfaces)) AS key
			FROM news_versions v WHERE v.news_id = n.id AND v.published_at IS NOT NULL) s
		WHERE n.id = $1 AND s.key = ANY($4::text[])
		ON CONFLICT (news_id, surface) DO UPDATE SET id = EXCLUDED.id, slug = EXCLUDED.slug, event = EXCLUDED.event,
			created_at = EXCLUDED.created_at, attempts = 0, next_attempt_at = EXCLUDED.next_attempt_at, claimed_until = NULL`,
		newsID, slug, live, keys, now)
	return err
}

// claimRevalidation takes the message due longest, no other core sending
// it, the surfaces of skip aside; its attempts are counted. ErrNotFound:
// none is due.
func (s *PostgresStore) claimRevalidation(ctx context.Context, now, lease time.Time, skip []string) (revalidation, error) {
	if skip == nil {
		skip = []string{}
	}
	var r revalidation
	err := s.pool.QueryRow(ctx, `WITH due AS (
			SELECT id FROM news_revalidations
			WHERE next_attempt_at <= $1 AND (claimed_until IS NULL OR claimed_until <= $1) AND NOT surface = ANY($3::text[])
			ORDER BY next_attempt_at, id LIMIT 1 FOR UPDATE SKIP LOCKED
		)
		UPDATE news_revalidations r SET claimed_until = $2, attempts = r.attempts + 1 FROM due WHERE r.id = due.id
		RETURNING r.id, r.surface, r.slug, r.kind, r.event, r.attempts`, now, lease, skip).
		Scan(&r.ID, &r.Surface, &r.Slug, &r.Kind, &r.Event, &r.Attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return revalidation{}, ErrNotFound
	}
	return r, err
}

// dropRevalidation deletes a message that was sent or given up on. One
// replaced meanwhile has another id and stays.
func (s *PostgresStore) dropRevalidation(ctx context.Context, id uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM news_revalidations WHERE id = $1`, id)
	return err
}

func (s *PostgresStore) retryRevalidation(ctx context.Context, id uuid.UUID, next time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE news_revalidations SET claimed_until = NULL, next_attempt_at = $2 WHERE id = $1`, id, next)
	return err
}

// releaseRevalidation gives a message back without counting the attempt
// (the core is stopping).
func (s *PostgresStore) releaseRevalidation(ctx context.Context, id uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `UPDATE news_revalidations SET claimed_until = NULL, attempts = greatest(attempts - 1, 0) WHERE id = $1`, id)
	return err
}
