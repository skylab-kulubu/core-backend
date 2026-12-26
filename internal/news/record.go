package news

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// PublishedMedia is a Media of a live version as the publisher writes it:
// its public address, or none while there is none to give (a file still
// being scanned, one the scan rejected, a Media archived or purged).
type PublishedMedia struct {
	ID    uuid.UUID
	Image bool
	// URL is an image's page-size address, a file's address once its scan
	// found it clean; empty otherwise.
	URL string
	// Type and Size are a file's media type and length.
	Type string
	Size int64
	// Scanning: a file still waiting for its malware scan (the publisher
	// writes the record without it and looks again later). Rejected: the
	// scan rejected it (never written).
	Scanning bool
	Rejected bool
}

// MediaAddresses answers the addresses of the Media a live version names
// (core's MediaLookup): whoever uploaded them, since the version links
// them and YK approved it.
type MediaAddresses interface {
	Published(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]PublishedMedia, error)
}

// Published answers MediaAddresses.
func (l MediaLookup) Published(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]PublishedMedia, error) {
	out := map[uuid.UUID]PublishedMedia{}
	if len(ids) == 0 {
		return out, nil
	}
	found, err := l.Media.GetMany(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, m := range found {
		if m.Purpose != media.PurposeNewsImage && m.Purpose != media.PurposeNewsFile {
			continue
		}
		ref := PublishedMedia{ID: m.ID, Image: m.Purpose == media.PurposeNewsImage, Type: m.Type, Size: m.Size,
			Scanning: m.Status == media.StatusScanning, Rejected: m.Status == media.StatusRejected}
		gone := m.DeletedAt != nil || m.BlobPurgeStartedAt != nil || m.BlobPurgedAt != nil
		switch {
		case gone || ref.Rejected || ref.Scanning || !m.Servable() || m.Key == "":
		case ref.Image:
			if page, ok := l.Addresses.LinkedSizes(media.LinkedImageOf(m))[media.SizePage]; ok {
				ref.URL = page.URL
			}
		default:
			ref.URL = l.Addresses.Object(m.Key)
		}
		out[m.ID] = ref
	}
	return out, nil
}

// The audience every record says today (spec §4.2, ADR-0067: a
// News is public until private records come).
const AudienceEveryone = "herkes"

// record is what the publisher writes for a News's live version to
// inscribed's news collection (spec §4.2): the whole data, its canonical
// JSON and that JSON's digest.
type record struct {
	Slug string
	// JSON is the data with its keys sorted, no field without a value:
	// what inscribed stores (it drops a null field) and hands back.
	JSON   []byte
	Digest string
	// Shared is where the News's shared short link goes; empty without a page.
	Shared string
	// Waiting are the attachments left out while their malware scan runs.
	Waiting int
}

// record builds the record of n's live version v (spec §4.2): the version
// as its readers get it (Terms, project), its Media by their public
// addresses (a cover, a photo, a file without one is left out), the byline
// and the Teams as Keycloak names them now, the canonical address, core's
// id and version number. No workflow field and no person: who wrote,
// submitted or approved it stays in core (ADR 0099).
func (s *Service) record(ctx context.Context, n News, v Version) (record, error) {
	c := s.callerOf(systemPrincipal)
	p, err := s.project(ctx, c, n, v)
	if err != nil {
		return record{}, err
	}
	refs := map[uuid.UUID]PublishedMedia{}
	if s.addresses != nil {
		ids := mediaIDs(v.Terms())
		if refs, err = s.addresses.Published(ctx, ids); err != nil {
			return record{}, err
		}
	}
	owner, err := s.ownerOf(ctx, c, n)
	if err != nil {
		return record{}, err
	}
	out := record{Slug: p.Slug, Shared: s.sharedTarget(owner, n, v)}
	data := map[string]any{
		"title": p.Title, "body": p.Body, "kind": p.Kind, "author": p.Author, "audience": AudienceEveryone,
		"featured": p.FeaturedUntil != nil, "coreId": p.NewsID.String(), "coreVersion": p.VersionNumber,
	}
	put := func(key, value string) {
		if value != "" {
			data[key] = value
		}
	}
	date := func(key string, t *time.Time) {
		if t != nil {
			data[key] = t.UTC().Truncate(time.Second).Format(time.RFC3339)
		}
	}
	put("summary", p.Summary)
	if p.Cover != nil {
		if ref := refs[p.Cover.MediaID]; ref.Image && ref.URL != "" {
			data["heroImage"] = ref.URL
			put("heroAlt", p.Cover.Alt)
		}
	}
	var gallery []map[string]any
	for _, g := range p.Gallery {
		ref := refs[g.MediaID]
		if !ref.Image || ref.URL == "" {
			continue
		}
		item := map[string]any{"url": ref.URL}
		if g.Alt != "" {
			item["alt"] = g.Alt
		}
		if g.Caption != "" {
			item["caption"] = g.Caption
		}
		gallery = append(gallery, item)
	}
	if len(gallery) > 0 {
		data["gallery"] = gallery
	}
	var attachments []map[string]any
	for _, a := range p.Attachments {
		ref := refs[a.MediaID]
		if ref.Scanning {
			out.Waiting++
		}
		if ref.Image || ref.URL == "" {
			continue
		}
		item := map[string]any{"url": ref.URL, "label": a.Label, "sizeBytes": ref.Size}
		if ref.Type != "" {
			item["type"] = ref.Type
		}
		attachments = append(attachments, item)
	}
	if len(attachments) > 0 {
		data["attachments"] = attachments
	}
	var links []map[string]any
	for _, l := range p.Links {
		item := map[string]any{"href": l.URL}
		if l.Label != "" {
			item["label"] = l.Label
		}
		links = append(links, item)
	}
	if len(links) > 0 {
		data["links"] = links
	}
	if p.CTA != nil && p.CTA.Href != "" {
		cta := map[string]any{"href": p.CTA.Href}
		if p.CTA.Label != "" {
			cta["label"] = p.CTA.Label
		}
		data["cta"] = cta
	}
	if len(p.Tags) > 0 {
		data["tags"] = p.Tags
	}
	if p.FeaturedUntil != nil {
		date("featuredUntil", p.FeaturedUntil)
	}
	date("publishedAt", p.PublishAt)
	date("expiresAt", p.ExpiresAt)
	put("ownerTeam", p.OwnerTeam)
	put("ownerTeamName", p.OwnerTeamName)
	if len(p.RelatedTeams) > 0 {
		data["relatedTeams"] = p.RelatedTeams
	}
	if p.EventID != nil {
		data["eventId"] = p.EventID.String()
	}
	if p.SeasonID != nil {
		data["seasonId"] = p.SeasonID.String()
		put("seasonName", p.SeasonName)
	}
	if p.FormURL != nil {
		put("formUrl", *p.FormURL)
	}
	surfaces := make([]string, 0, len(p.Surfaces))
	for _, x := range p.Surfaces {
		surfaces = append(surfaces, x.Key)
	}
	data["surfaces"] = surfaces
	put("canonicalUrl", p.CanonicalURL)
	if p.SEO != nil {
		put("metaTitle", p.SEO.MetaTitle)
		put("metaDescription", p.SEO.MetaDescription)
		if p.SEO.OGImageMediaID != nil {
			if ref := refs[*p.SEO.OGImageMediaID]; ref.Image && ref.URL != "" {
				data["ogImage"] = ref.URL
			}
		}
	}
	put("credits", p.Credits)
	if out.JSON, err = canonicalJSON(data); err != nil {
		return record{}, err
	}
	out.Digest = digestOf(out.JSON)
	return out, nil
}

// systemPrincipal is the publisher's: no person (its caller reads the
// Teams and nothing else).
var systemPrincipal = authz.Principal{}

// canonicalJSON is v as JSON with every object's keys sorted, numbers as
// written and no HTML escaping: the same text for the same data, whichever
// side wrote it.
func canonicalJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// canonicalOf reads raw (inscribed's data) and writes it again
// canonically: a null field left out, as inscribed itself does.
func canonicalOf(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return canonicalJSON(dropNulls(v))
}

func dropNulls(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, item := range x {
			if item == nil {
				delete(x, k)
				continue
			}
			x[k] = dropNulls(item)
		}
	case []any:
		for i := range x {
			x[i] = dropNulls(x[i])
		}
	}
	return v
}

// digestOf is the SHA-256 of a canonical JSON, in hex.
func digestOf(canonical []byte) string {
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

// dataDigest is the digest of inscribed's data: "" when it does not read.
func dataDigest(raw []byte) string {
	canonical, err := canonicalOf(raw)
	if err != nil {
		return ""
	}
	return digestOf(canonical)
}
