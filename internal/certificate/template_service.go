package certificate

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// ListTemplates lists the team and club templates p may read; with
// filter.EventID, that Event's Event template alone (an Event template is
// never among the others: docs/certificate-event-templates.md).
func (s *service) ListTemplates(ctx context.Context, p authz.Principal, filter TemplateFilter) ([]Template, error) {
	if s.templates == nil {
		return nil, notSetUp(CodeTemplatesUnavailable)
	}
	if filter.EventID != nil {
		ev, err := s.templateEvent(ctx, p, *filter.EventID)
		if err != nil {
			return nil, err
		}
		if !s.canReadEventTemplates(p, ev) {
			return nil, ErrForbidden
		}
		return s.templates.ListTemplates(ctx, TemplateFilter{EventID: &ev.ID})
	}
	all, err := s.templates.ListTemplates(ctx, TemplateFilter{})
	if err != nil {
		return nil, err
	}
	out := make([]Template, 0, len(all))
	for _, item := range all {
		if s.authz.Allow(p, authz.Resource{Type: authz.TypeCertificateTemplate, OwnerTeam: item.OwnerTeam}, authz.Read) {
			out = append(out, item)
		}
	}
	return out, nil
}

func (s *service) GetTemplate(ctx context.Context, p authz.Principal, id uuid.UUID) (Template, error) {
	if s.templates == nil {
		return Template{}, notSetUp(CodeTemplatesUnavailable)
	}
	item, err := s.templates.GetTemplate(ctx, id)
	if err != nil {
		return Template{}, err
	}
	if err := s.allowTemplate(ctx, p, item, authz.Read); err != nil {
		return Template{}, err
	}
	return item, nil
}

func (s *service) CreateTemplate(ctx context.Context, p authz.Principal, in TemplateDraft) (Template, error) {
	if s.templates == nil {
		return Template{}, notSetUp(CodeTemplatesUnavailable)
	}
	if err := checkTemplateDraft(in); err != nil {
		return Template{}, err
	}
	team, err := s.ownerTeam(in.OwnerTeam)
	if err != nil {
		return Template{}, err
	}
	in.OwnerTeam = team
	if !s.authz.Allow(p, authz.Resource{Type: authz.TypeCertificateTemplate, OwnerTeam: in.OwnerTeam}, authz.Create) {
		return Template{}, ErrForbidden
	}
	if err := s.checkLayoutMedia(ctx, &p, in.Layout, Layout{}, Layout{}, in.OwnerTeam); err != nil {
		return Template{}, err
	}
	item := Template{
		ID: uuid.New(), Name: strings.TrimSpace(in.Name), OwnerTeam: normalizeTeam(in.OwnerTeam),
		SourceKind: in.SourceKind, SourceRef: strings.TrimSpace(in.SourceRef), SourceEditURL: strings.TrimSpace(in.SourceEditURL),
		DraftLayout: in.Layout, CreatedBy: principalUUIDPtr(p),
	}
	return s.templates.CreateTemplate(ctx, item)
}

func (s *service) UpdateTemplate(ctx context.Context, p authz.Principal, id uuid.UUID, in TemplateDraft) (Template, error) {
	if s.templates == nil {
		return Template{}, notSetUp(CodeTemplatesUnavailable)
	}
	if err := checkTemplateDraft(in); err != nil {
		return Template{}, err
	}
	existing, err := s.templates.GetTemplate(ctx, id)
	if err != nil {
		return Template{}, err
	}
	if err := s.allowTemplate(ctx, p, existing, authz.Update); err != nil {
		return Template{}, err
	}
	// An Event template's Owner team is its Event's: the body's is ignored.
	if existing.EventID == nil {
		// A new Owner team follows the rule; the stored one is kept as it
		// is, whatever the rule says of it now.
		if normalizeTeam(in.OwnerTeam) != normalizeTeam(existing.OwnerTeam) {
			team, err := s.ownerTeam(in.OwnerTeam)
			if err != nil {
				return Template{}, err
			}
			in.OwnerTeam = team
		}
		if !s.authz.Allow(p, templateResource(in.OwnerTeam), authz.Update) {
			return Template{}, ErrForbidden
		}
		existing.OwnerTeam = normalizeTeam(in.OwnerTeam)
	}
	if err := s.checkLayoutMedia(ctx, &p, in.Layout, existing.DraftLayout, existing.DraftLayout, existing.OwnerTeam); err != nil {
		return Template{}, err
	}
	existing.Name = strings.TrimSpace(in.Name)
	existing.SourceKind = in.SourceKind
	existing.SourceRef = strings.TrimSpace(in.SourceRef)
	existing.SourceEditURL = strings.TrimSpace(in.SourceEditURL)
	existing.DraftLayout = in.Layout
	return s.templates.UpdateTemplate(ctx, existing)
}

// checkLayoutMedia checks each Media the layout links that the previous
// draft did not: a certificate asset, or a legacy Media, for a background or
// an image (a certificate font's file, or a font upload, is
// asset_type_unsupported there); an element's font a certificate font of
// ownerTeam or the club, unless keptFonts (the draft before, or the layout
// a copy starts from) has it already (checkLayoutFonts).
//
// A layout p sent links only an asset p may use (mayUseAsset: p uploaded
// it, or p may read a template that links it); any other is refused as if
// it did not exist. A nil p is a layout core chose (the published template
// an Event template copies), whose Media are linked as they are.
func (s *service) checkLayoutMedia(ctx context.Context, p *authz.Principal, layout, previous, keptFonts Layout, ownerTeam string) error {
	if err := s.checkLayoutFonts(ctx, layout, keptFonts, ownerTeam); err != nil {
		return err
	}
	linked := make(map[uuid.UUID]bool)
	for _, id := range layoutLinkedIDs(previous) {
		linked[id] = true
	}
	if err := s.checkDrawnMedia(ctx, layout, linked); err != nil {
		return err
	}
	if s.media == nil {
		return nil
	}
	fonts := layoutFontIDs(layout)
	for _, id := range layoutLinkedIDs(layout) {
		if linked[id] {
			continue
		}
		role := media.RoleCertificateAsset
		if slices.Contains(fonts, id) {
			role = media.RoleCertificateFont
		}
		if err := s.media.CheckLink(ctx, id, role); err != nil {
			return err
		}
		if p != nil && role == media.RoleCertificateAsset {
			if err := s.checkAssetOwner(ctx, *p, id); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkAssetOwner refuses an asset p may not use, as a Media link refuses
// one that does not exist: a layout does not link another person's private
// asset, which would then answer p through the template.
func (s *service) checkAssetOwner(ctx context.Context, p authz.Principal, id uuid.UUID) error {
	origins, ok := s.assets.(assetOrigins)
	if !ok {
		return nil
	}
	refused := &media.LinkRefusal{Err: media.ErrNotLinkable, MediaID: id, Role: media.RoleCertificateAsset}
	origin, err := origins.AssetOrigin(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return refused
	}
	if err != nil {
		return err
	}
	allowed, err := s.mayUseAsset(ctx, p, id, origin, authz.Read)
	if err != nil {
		return err
	}
	if !allowed {
		return refused
	}
	return nil
}

// checkDrawnMedia refuses a background, its original or an image element
// that is a certificate_font Media (a font's checked file, or an upload no
// one checked): asset_type_unsupported when the draft is saved, not when it
// prints. A Media linked before (linked) is not read again.
func (s *service) checkDrawnMedia(ctx context.Context, layout Layout, linked map[uuid.UUID]bool) error {
	origins, ok := s.assets.(assetOrigins)
	if !ok {
		return nil
	}
	var drawn []uuid.UUID
	for _, id := range []*uuid.UUID{layout.BackgroundMediaID, layout.BackgroundOriginalMediaID} {
		if id != nil {
			drawn = append(drawn, *id)
		}
	}
	for _, el := range layout.Elements {
		if el.MediaID != nil {
			drawn = append(drawn, *el.MediaID)
		}
	}
	for _, id := range drawn {
		if linked[id] {
			continue
		}
		origin, err := origins.AssetOrigin(ctx, id)
		if errors.Is(err, ErrNotFound) {
			// The link check says what is wrong with it.
			continue
		}
		if err != nil {
			return err
		}
		if origin.Purpose == media.PurposeCertificateFont {
			return invalid(CodeAssetTypeUnsupported)
		}
	}
	return nil
}

func (s *service) PublishTemplate(ctx context.Context, p authz.Principal, id uuid.UUID) (TemplateVersion, error) {
	item, err := s.GetTemplate(ctx, p, id)
	if err != nil {
		return TemplateVersion{}, err
	}
	if err := s.allowTemplate(ctx, p, item, authz.Update); err != nil {
		return TemplateVersion{}, err
	}
	if err := ValidateLayout(item.DraftLayout); err != nil {
		return TemplateVersion{}, err
	}
	if s.render == nil {
		return TemplateVersion{}, rendererUnavailable(nil)
	}
	sample := PreviewData{
		RecipientName: "Örnek Katılımcı",
		EventName:     "SKY LAB Etkinliği",
		OwnerTeam:     item.OwnerTeam,
		Serial:        "ÖRNEK-2026",
		EventDates:    "19.09.2026 – 20.09.2026",
		IssueDate:     time.Now().Format("02.01.2006"),
	}.withAwardSamples()
	versionID := uuid.New()
	manifest, err := s.snapshotVersionAssets(ctx, versionID, item.DraftLayout)
	if err != nil {
		return TemplateVersion{}, err
	}
	published, err := s.createVersion(ctx, p, item, sample, TemplateVersion{
		ID: versionID, TemplateID: item.ID, Layout: item.DraftLayout, AssetManifest: manifest, AssetServingPolicyApplied: true,
	})
	if err != nil && s.versionNotStored(ctx, versionID) {
		// The private copies are this attempt's own; nothing refers to them.
		s.discardPrivateCopies(ctx, privateCopyKeys(manifest))
	}
	if err != nil || item.EventID == nil {
		return published, err
	}
	// An Event template serves its Event once published. A binding that
	// fails leaves the version; publishing again binds it.
	if err := s.bindEventTemplate(ctx, p, item); err != nil {
		return TemplateVersion{}, err
	}
	return published, nil
}

// versionNotStored reports whether the version is provably absent. A store
// that answered an error may still have committed it (the answer was lost):
// its copies are then in use, and only an ErrNotFound lets them go.
func (s *service) versionNotStored(ctx context.Context, versionID uuid.UUID) bool {
	_, err := s.templates.GetVersion(context.WithoutCancel(ctx), versionID)
	return errors.Is(err, ErrNotFound)
}

func (s *service) createVersion(ctx context.Context, p authz.Principal, item Template, sample PreviewData, version TemplateVersion) (TemplateVersion, error) {
	if preview, err := s.renderLayoutPDF(ctx, item.DraftLayout, sample, s.verifyURL(sample.Serial), s.assetsForVersion(version)); err != nil || len(preview) == 0 {
		if err != nil {
			return TemplateVersion{}, err
		}
		return TemplateVersion{}, invalid(CodeRenderFailed)
	}
	checksum, err := LayoutChecksum(item.DraftLayout)
	if err != nil {
		return TemplateVersion{}, err
	}
	version.Checksum = checksum
	version.PublishedBy = principalUUIDPtr(p)
	return s.templates.CreateVersion(ctx, version)
}

func (s *service) PreviewTemplate(ctx context.Context, p authz.Principal, id uuid.UUID, sample PreviewData) ([]byte, error) {
	item, err := s.GetTemplate(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if s.render == nil {
		return nil, rendererUnavailable(nil)
	}
	if sample.RecipientName == "" {
		sample.RecipientName = "Ada Lovelace"
	}
	if sample.EventName == "" {
		sample.EventName = "SKY LAB Etkinliği"
	}
	if sample.OwnerTeam == "" {
		sample.OwnerTeam = item.OwnerTeam
	}
	if sample.Serial == "" {
		sample.Serial = "ÖRNEK-2026"
	}
	if sample.IssueDate == "" {
		sample.IssueDate = time.Now().Format("02.01.2006")
	}
	sample = sample.withAwardSamples()
	return s.renderLayoutPDF(ctx, item.DraftLayout, sample, s.verifyURL(sample.Serial), s.decrypted(s.assets))
}

func (s *service) PreviewEvent(ctx context.Context, p authz.Principal, eventID uuid.UUID) ([]byte, error) {
	ev, err := s.visibleEvent(ctx, p, eventID)
	if err != nil {
		return nil, err
	}
	if !s.canReadEventTemplates(p, ev) {
		return nil, ErrForbidden
	}
	if s.render == nil {
		return nil, rendererUnavailable(nil)
	}
	resolved, err := s.resolveForEvent(ctx, ev)
	if err != nil {
		return nil, err
	}
	sample := PreviewData{
		RecipientName: "Örnek Katılımcı",
		EventName:     ev.Name,
		EventDates:    eventDates(ev),
		IssueDate:     time.Now().Format("02.01.2006"),
		OwnerTeam:     ev.OwnerTeam,
		Serial:        "ÖRNEK-2026",
	}
	return s.renderLayoutPDF(ctx, resolved.Version.Layout, sample, s.verifyURL(sample.Serial), s.assetsForVersion(resolved.Version))
}

func (s *service) ResolveTemplate(ctx context.Context, p authz.Principal, eventID uuid.UUID) (ResolvedTemplate, error) {
	ev, err := s.visibleEvent(ctx, p, eventID)
	if err != nil {
		return ResolvedTemplate{}, err
	}
	if !s.canReadEventTemplates(p, ev) {
		return ResolvedTemplate{}, ErrForbidden
	}
	resolved, err := s.resolveForEvent(ctx, ev)
	if err != nil {
		return ResolvedTemplate{}, err
	}
	return s.projectResolution(p, ev, resolved), nil
}

// projectResolution is resolved in full to who may read its template (an
// Event template: who may read ev's), else its names and version only.
func (s *service) projectResolution(p authz.Principal, ev event.Event, resolved ResolvedTemplate) ResolvedTemplate {
	full := s.authz.Allow(p, templateResource(resolved.Template.OwnerTeam), authz.Read)
	if resolved.Template.EventID != nil && *resolved.Template.EventID == ev.ID {
		full = s.canReadEventTemplates(p, ev)
	}
	if full {
		return resolved
	}
	resolved.Template = Template{
		ID:         resolved.Template.ID,
		Name:       resolved.Template.Name,
		OwnerTeam:  resolved.Template.OwnerTeam,
		EventID:    resolved.Template.EventID,
		SourceKind: resolved.Template.SourceKind,
		System:     resolved.Template.System,
	}
	resolved.Version = TemplateVersion{
		ID:          resolved.Version.ID,
		TemplateID:  resolved.Version.TemplateID,
		Version:     resolved.Version.Version,
		Checksum:    resolved.Version.Checksum,
		PublishedAt: resolved.Version.PublishedAt,
	}
	return resolved
}

func (s *service) ListBindings(ctx context.Context, p authz.Principal) ([]Binding, error) {
	if s.templates == nil {
		return nil, notSetUp(CodeTemplatesUnavailable)
	}
	bindings, err := s.templates.ListBindings(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Binding, 0, len(bindings))
	for _, binding := range bindings {
		owner, _, ev, err := s.bindingScope(ctx, p, binding.Scope, binding.ScopeKey)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if s.canAssign(p, owner, ev) {
			out = append(out, binding)
		}
	}
	return out, nil
}

func (s *service) resolveForEvent(ctx context.Context, ev event.Event) (ResolvedTemplate, error) {
	return s.resolve(ctx, eventCandidates(ev), nil)
}

// templateCandidate is one binding a certificate's template is looked for
// in, and the source it is then named as.
type templateCandidate struct{ scope, key, source string }

func eventCandidates(ev event.Event) []templateCandidate {
	return []templateCandidate{
		{ScopeEvent, ev.ID.String(), SourceEvent},
		{ScopeOwnerTeam, normalizeTeam(ev.OwnerTeam), SourceOwnerTeam},
		{ScopeClub, "SKY_LAB", SourceClubDefault},
	}
}

// resolve is the published template of the first candidate that is bound
// and, when serves is not nil, whose layout serves; ErrNotFound for none.
func (s *service) resolve(ctx context.Context, candidates []templateCandidate, serves func(Layout) bool) (ResolvedTemplate, error) {
	if s.templates == nil {
		return ResolvedTemplate{}, ErrInvalid
	}
	for _, candidate := range candidates {
		if candidate.scope == ScopeOwnerTeam && candidate.key == "" {
			continue
		}
		binding, err := s.templates.GetBinding(ctx, candidate.scope, candidate.key)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return ResolvedTemplate{}, err
		}
		item, err := s.templates.GetTemplate(ctx, binding.TemplateID)
		if err != nil {
			return ResolvedTemplate{}, err
		}
		version, err := s.templates.LatestVersion(ctx, item.ID)
		if err != nil {
			return ResolvedTemplate{}, err
		}
		if serves != nil && !serves(version.Layout) {
			continue
		}
		return ResolvedTemplate{Template: item, Version: version, Source: candidate.source}, nil
	}
	return ResolvedTemplate{}, ErrNotFound
}

func (s *service) SetBinding(ctx context.Context, p authz.Principal, in Binding) (Binding, error) {
	if s.templates == nil {
		return Binding{}, notSetUp(CodeTemplatesUnavailable)
	}
	if in.TemplateID == uuid.Nil {
		return Binding{}, invalid(CodeTemplateIDRequired)
	}
	if !validScope(in.Scope) {
		return Binding{}, invalid(CodeBindingScopeInvalid)
	}
	item, err := s.templates.GetTemplate(ctx, in.TemplateID)
	if err != nil {
		return Binding{}, err
	}
	if in.Scope == ScopeOwnerTeam {
		// A new team's key follows the Owner team rule; a team that has a
		// binding already keeps it, whatever the rule says of it now.
		_, err := s.templates.GetBinding(ctx, in.Scope, normalizeTeam(in.ScopeKey))
		switch {
		case errors.Is(err, ErrNotFound):
			team, err := s.ownerTeam(in.ScopeKey)
			if err != nil {
				return Binding{}, err
			}
			if team == "" {
				return Binding{}, invalid(CodeBindingScopeKeyInvalid)
			}
			in.ScopeKey = team
		case err != nil:
			return Binding{}, err
		}
	}
	owner, key, ev, err := s.bindingScope(ctx, p, in.Scope, in.ScopeKey)
	if errors.Is(err, ErrInvalid) {
		return Binding{}, invalid(CodeBindingScopeKeyInvalid)
	}
	if err != nil {
		return Binding{}, err
	}
	switch {
	case item.EventID != nil:
		// An Event template serves its own Event only.
		if in.Scope != ScopeEvent || key != item.EventID.String() {
			return Binding{}, invalid(CodeTemplateEventScoped)
		}
	case item.OwnerTeam != "" && normalizeTeam(item.OwnerTeam) != normalizeTeam(owner):
		// An Event's binding may also take a template of one of its
		// Co-organizer teams shown outside the panel (co_organizer, never a
		// helper; docs/co-organizers.md), for who may read that team's
		// templates; any other team's stays refused as before.
		if ev == nil || !coOrganizerTeamOf(*ev, item.OwnerTeam) {
			return Binding{}, invalid(CodeTemplateBindingInvalid)
		}
		if !s.authz.Allow(p, templateResource(item.OwnerTeam), authz.Read) {
			return Binding{}, ErrForbidden
		}
	}
	if !s.canAssign(p, owner, ev) {
		return Binding{}, ErrForbidden
	}
	version, err := s.templates.LatestVersion(ctx, item.ID)
	if err != nil {
		return Binding{}, err
	}
	if (in.Scope == ScopeCompetition || in.Scope == ScopeAward) && !version.Layout.printsAward() {
		return Binding{}, invalid(CodeTemplateAwardMissing)
	}
	in.ID = uuid.New()
	in.ScopeKey = key
	in.UpdatedBy = principalUUIDPtr(p)
	return s.templates.SetBinding(ctx, in)
}

func (s *service) ClearBinding(ctx context.Context, p authz.Principal, scope, scopeKey string) error {
	if s.templates == nil {
		return notSetUp(CodeTemplatesUnavailable)
	}
	if !validScope(scope) || scope == ScopeClub {
		return invalid(CodeBindingScopeInvalid)
	}
	owner, key, ev, err := s.bindingScope(ctx, p, scope, scopeKey)
	if errors.Is(err, ErrInvalid) {
		return invalid(CodeBindingScopeKeyInvalid)
	}
	if err != nil {
		return err
	}
	if !s.canAssign(p, owner, ev) {
		return ErrForbidden
	}
	return s.templates.DeleteBinding(ctx, scope, key)
}

// canAssign is whether p may set or clear a binding of owner's scope: the
// template rule's Assign, and for an Event's binding (ev) who may edit the
// Event too.
func (s *service) canAssign(p authz.Principal, owner string, ev *event.Event) bool {
	if ev != nil {
		return s.canEditEvent(p, *ev) || s.authz.Allow(p, eventResource(*ev, authz.TypeCertificateTemplate), authz.Assign)
	}
	return s.authz.Allow(p, templateResource(owner), authz.Assign)
}

// bindingScope is the Owner team and the stored key of a binding's scope,
// and for an Event scope its Event. An Event scope names a current Event p
// may see: a draft p may not see is ErrNotFound, like its other certificate
// paths.
func (s *service) bindingScope(ctx context.Context, p authz.Principal, scope, key string) (string, string, *event.Event, error) {
	switch scope {
	case ScopeClub:
		return "", "SKY_LAB", nil, nil
	case ScopeOwnerTeam:
		team := normalizeTeam(key)
		if team == "" {
			return "", "", nil, ErrInvalid
		}
		return team, team, nil, nil
	case ScopeEvent:
		id, err := uuid.Parse(key)
		if err != nil {
			return "", "", nil, ErrInvalid
		}
		ev, err := s.visibleEvent(ctx, p, id)
		if err != nil {
			return "", "", nil, err
		}
		return ev.OwnerTeam, id.String(), &ev, nil
	case ScopeCompetition, ScopeAward:
		// The rule of the Competition's Event.
		id, err := uuid.Parse(key)
		if err != nil || s.awards == nil {
			return "", "", nil, ErrInvalid
		}
		competitionID := id
		if scope == ScopeAward {
			if competitionID, err = s.awards.CompetitionOfAward(ctx, id); err != nil {
				return "", "", nil, err
			}
		}
		_, ev, err := s.awardCompetition(ctx, p, competitionID)
		if err != nil {
			return "", "", nil, err
		}
		return ev.OwnerTeam, id.String(), &ev, nil
	default:
		return "", "", nil, ErrInvalid
	}
}

// checkTemplateDraft is nil for a draft that may be saved, else an
// InvalidError that says what to change.
func checkTemplateDraft(in TemplateDraft) error {
	if strings.TrimSpace(in.Name) == "" || len(strings.TrimSpace(in.Name)) > 160 {
		return invalid(CodeTemplateNameInvalid)
	}
	switch in.SourceKind {
	case "upload", "canva", "figma", "sky":
	default:
		return invalid(CodeTemplateSourceInvalid)
	}
	if len(in.SourceRef) > 500 || len(in.SourceEditURL) > 2000 {
		return invalid(CodeTemplateSourceInvalid)
	}
	if strings.TrimSpace(in.SourceEditURL) != "" {
		parsed, err := url.ParseRequestURI(strings.TrimSpace(in.SourceEditURL))
		if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
			return invalid(CodeTemplateSourceInvalid)
		}
	}
	return ValidateLayout(in.Layout)
}

func validScope(scope string) bool {
	switch scope {
	case ScopeClub, ScopeOwnerTeam, ScopeEvent, ScopeCompetition, ScopeAward:
		return true
	}
	return false
}

func principalUUID(p authz.Principal) uuid.UUID {
	id, _ := uuid.Parse(p.ID)
	return id
}

func principalUUIDPtr(p authz.Principal) *uuid.UUID {
	id, err := uuid.Parse(p.ID)
	if err != nil {
		return nil
	}
	return &id
}

// ownerTeam checks a new Owner team (a template's, a team binding's key, a
// font's) by the Owner team rule (s.ownerTeams; none stores it as given)
// and answers it as stored: upper case, "" for the club's. A refusal is
// *ownerteam.Error (400 owner_team_invalid), a Group tree that cannot be
// read ownerteam.ErrUnavailable (503 directory_unavailable).
func (s *service) ownerTeam(team string) (string, error) {
	checked, err := s.ownerTeams.Check(team)
	if err != nil {
		return "", err
	}
	return normalizeTeam(checked), nil
}

func normalizeTeam(team string) string {
	return strings.ToUpper(strings.TrimSpace(team))
}
