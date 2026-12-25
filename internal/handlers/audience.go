package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strconv"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
)

// AudienceHandler serves POST /v1/audiences/resolve: who a News send goes to
// (docs/news-audience.md). Only a service account holding
// commpref.AudienceRole (SkyNotify's) may call it.
type AudienceHandler struct {
	svc *commpref.Audience
}

// NewAudienceHandler serves svc. A nil or disabled service answers 503.
func NewAudienceHandler(svc *commpref.Audience) *AudienceHandler {
	return &AudienceHandler{svc: svc}
}

func audienceError(c fiber.Ctx, err error) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	switch {
	case errors.Is(err, commpref.ErrDisabled):
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "audience_unavailable")
	case errors.Is(err, commpref.ErrTeamsUnavailable), errors.Is(err, commpref.ErrAddressDirectoryUnavailable):
		// The error names a status or what failed, never a person.
		obslog.Printf(c.Context(), log.Default(), "news audience: %v", err)
		c.Set(fiber.HeaderRetryAfter, "30")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "audience_directory_unavailable")
	case errors.Is(err, commpref.ErrYearMembersUnavailable):
		obslog.Printf(c.Context(), log.Default(), "news audience: %v", err)
		c.Set(fiber.HeaderRetryAfter, "30")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "audience_year_members_unavailable")
	case errors.Is(err, commpref.ErrUnknownTeam):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "audience_team_unknown")
	case errors.Is(err, commpref.ErrVisibilityNotEnabled):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "audience_visibility_not_enabled")
	case errors.Is(err, commpref.ErrYearMembersOff):
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "audience_year_members_off")
	case errors.Is(err, commpref.ErrYearNotSet):
		return problemCode(c, fiber.StatusConflict, "Conflict", "audience_year_not_set")
	case errors.Is(err, commpref.ErrYearChanged):
		return problemCode(c, fiber.StatusConflict, "Conflict", "audience_year_changed")
	case errors.Is(err, commpref.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "audience_invalid")
	}
	obslog.Printf(c.Context(), log.Default(), "news audience: %v", err)
	return problemCode(c, fiber.StatusInternalServerError, "Internal Server Error", "internal_error")
}

type audienceBody struct {
	Type  string   `json:"type" validate:"required" enums:"members,teams,year_members" example:"teams"`
	Teams []string `json:"teams" example:"/UYELER/ARGE/WEBLAB"`
	// SeasonID is a pointer so that "" is refused, not read as none.
	SeasonID        *uuid.UUID `json:"seasonId" format:"uuid" swaggertype:"string"`
	NewsKind        string     `json:"newsKind" validate:"required" enums:"duyuru,haber" example:"duyuru"`
	Visibility      string     `json:"visibility" enums:"herkes,uyeler,ekipler" example:"herkes"`
	VisibilityTeams []string   `json:"visibilityTeams"`
} //	@name	AudienceResolveRequest

// audienceAnswer is POST /v1/audiences/resolve's answer, for the document:
// items and next are left out with countOnly; next is null on the last
// page; year is answered for year_members alone.
type audienceAnswer struct {
	Counts  commpref.AudienceCounts  `json:"counts"`
	Skipped commpref.AudienceSkipped `json:"skipped"`
	Items   []commpref.Recipient     `json:"items,omitempty"`
	Next    *string                  `json:"next,omitempty" format:"uuid"`
	Year    *commpref.AudienceYear   `json:"year,omitempty"`
} //	@name	AudienceResolveAnswer

// Resolve is POST /v1/audiences/resolve[?withoutAccount=true][&countOnly=true][&after=<next>][&limit=1..500].
//
//	@Summary		Haber gönderiminin alıcılarını çöz
//	@Description	SkyNotify bir Haber gönderiminin kime gideceğini sorar (docs/news-audience.md): type=members kayıtlı herkes, aidat ödesin ödemesin (teams boş), type=year_members bugünün üyelik yılının üyeleri, type=teams adı geçen ekipler (Group yolu ya da kimliği, en çok 32) ve onları izleyenler. newsKind duyuru ya da haber; visibility kaydın kime açık olduğu (boşsa herkes; uyeler ve ekipler yalnız NEWS_AUDIENCE_PRIVATE_VISIBILITY açıkken, ekipler visibilityTeams ister). withoutAccount=true, members ve year_members kitlesine bugünün üyelik yılının henüz hesabı olmayan üyelerini kayıtlarındaki adresle katar: bu alıcılarda userId ve unsubscribeUrl yoktur, kapatma bağlantısını soran verir; sayıları counts.withoutAccount. Adresi bir hesabın doğrulanmış adresi olan üye hesabıyla alır. Alan yoksa hesabı olmayan kimse dönmez. Alıcılar sayfa sayfa gelir: after=next ile next null olana dek sorulur. Her alıcıda Primary e-posta, ad, girdiği kategoriler, neden satırı ve abonelikten çıkış bağlantısı; counts bütün kitlenin sayıları, skipped dışarıda kalanlar nedenleriyle. countOnly=true yalnız sayıları verir (items ve next yok). year_members yılını seasonId ile söyler; yalnız sayı sorulurken boş bırakılabilir ve cevap bugünün yılını year ile verir. O yıl artık bugünün yılı değilse 409 audience_year_changed, bugün hiçbir üyelik yılında değilse 409 audience_year_not_set: başka kitle dönmez. skipped.noAccount postanın ulaşmadığı hesabı olmayan üyelerdir: withoutAccount istenmediyse year_members için o yılınkilerin hepsi, istendiyse yalnız kaydında artık adres olmayanlar. Yetki: audience:read taşıyan servis hesabı (SkyNotify). İstemci (azp) başına dakikada 600 istek; aşılınca 429 audience_resolve_rate_limited (Retry-After). Kişinin token'ı rolü taşısa da 403 alır.
//	@ID				resolveAudience
//	@Tags			Duyuru alıcıları
//	@Security		keycloakApp[audience:read]
//	@x-badges		[{"name":"Uygulama izni (yalnız servis hesabı)"}]
//	@Accept			json
//	@Produce		json
//	@Param			countOnly	query		bool			false	"Yalnız sayılar"	default(false)
//	@Param			withoutAccount	query	bool			false	"Bugünün üyelik yılının hesabı olmayan üyeleri de"	default(false)
//	@Param			after		query		string			false	"Önceki sayfanın next'i"	format(uuid)
//	@Param			limit		query		int				false	"Sayfa boyu, 1–500"	minimum(1)	maximum(500)	default(500)
//	@Param			body		body		audienceBody	true	"Kitle: tür, ekipler, üyelik yılı, haber türü, görünürlük"
//	@Success		200			{object}	audienceAnswer
//	@Failure		400			{object}	openapi.Problem	"Gövde ya da sorgu geçersiz (audience_invalid), ekip bilinmiyor (audience_team_unknown), uyeler/ekipler görünürlüğü kapalı (audience_visibility_not_enabled)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Servis hesabı değil (audience_service_only) ya da audience:read yok (audience_role_missing)"
//	@Failure		409			{object}	openapi.Problem	"Bugün hiçbir üyelik yılında değil (audience_year_not_set) ya da seasonId bugünün yılı değil (audience_year_changed)"
//	@Failure		413			{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"İstemci başına bütçe aşıldı (audience_resolve_rate_limited; retryAfterSeconds)"
//	@Failure		503			{object}	openapi.Problem	"Duyuru tercihleri kapalı (audience_unavailable), üyelik yılı kapalı (audience_year_members_off), üyelik kayıtları okunamıyor (audience_year_members_unavailable; Retry-After 30) ya da kişi dizini cevap vermiyor (audience_directory_unavailable; Retry-After 30)"
//	@Router			/audiences/resolve [post]
func (h *AudienceHandler) Resolve(c fiber.Ctx) error {
	ident, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
	if !ok {
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	}
	// A person's token is refused whatever it carries; a service account
	// needs the role.
	if !ident.ServiceAccount {
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "audience_service_only")
	}
	if !slices.Contains(ident.Roles, commpref.AudienceRole) {
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "audience_role_missing")
	}
	if !h.svc.Enabled() {
		return audienceError(c, commpref.ErrDisabled)
	}
	var body audienceBody
	decoder := json.NewDecoder(bytes.NewReader(c.Body()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return audienceError(c, commpref.ErrInvalid)
	}
	var countOnly, withoutAccount bool
	for name, asked := range map[string]*bool{"countOnly": &countOnly, "withoutAccount": &withoutAccount} {
		switch c.Query(name) {
		case "", "false":
		case "true":
			*asked = true
		default:
			return audienceError(c, commpref.ErrInvalid)
		}
	}
	after := uuid.Nil
	if raw := c.Query("after"); raw != "" {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			return audienceError(c, commpref.ErrInvalid)
		}
		after = parsed
	}
	limit := commpref.MaxAudiencePage
	if raw := c.Query("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > commpref.MaxAudiencePage {
			return audienceError(c, commpref.ErrInvalid)
		}
		limit = parsed
	}
	req := commpref.AudienceRequest{
		Type:            commpref.AudienceType(body.Type),
		Teams:           body.Teams,
		Kind:            commpref.Kind(body.NewsKind),
		Visibility:      commpref.Visibility(body.Visibility),
		VisibilityTeams: body.VisibilityTeams,
		WithoutAccount:  withoutAccount,
	}
	if body.SeasonID != nil {
		if req.SeasonID = *body.SeasonID; req.SeasonID == uuid.Nil {
			return audienceError(c, commpref.ErrInvalid)
		}
	}
	page, err := h.svc.Resolve(c.Context(), req, after, limit, countOnly)
	if err != nil {
		return audienceError(c, err)
	}
	// Counts only: the answer carries addresses and names, the log never.
	s := page.Skipped
	obslog.Printf(c.Context(), log.Default(), `{"event":"news_audience","client":%q,"type":%q,"teams":%d,"kind":%q,"visibility":%q,"count_only":%t,"page":%d,"total":%d,"members":%d,"followers":%d,"without_account":%d,"not_member":%d,"not_visible":%d,"disabled":%d,"no_email":%d,"unverified":%d,"opted_out":%d,"duplicate_email":%d,"no_account":%d}`,
		ident.Client, body.Type, len(body.Teams), body.NewsKind, body.Visibility, countOnly, len(page.Items),
		page.Counts.Total, page.Counts.Members, page.Counts.Followers, page.Counts.WithoutAccount,
		s.NotMember, s.NotVisible, s.Disabled, s.NoEmail, s.Unverified, s.OptedOut, s.DuplicateEmail, s.NoAccount)
	c.Set(fiber.HeaderCacheControl, "no-store")
	answer := fiber.Map{"counts": page.Counts, "skipped": page.Skipped}
	if page.Year != nil {
		answer["year"] = page.Year
	}
	if !countOnly {
		items := page.Items
		if items == nil {
			items = []commpref.Recipient{}
		}
		answer["items"] = items
		answer["next"] = nil
		if page.Next != uuid.Nil {
			answer["next"] = page.Next.String()
		}
	}
	return c.JSON(answer)
}
