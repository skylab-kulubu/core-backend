package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"slices"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
)

// TrackingResolvePath is where SkyNotify asks whom a send may track (hub
// ticket 16, skynotify-backend README "core sözleşmesi").
const TrackingResolvePath = "/v1/communication-preferences/tracking/resolve"

// TrackingResolveHandler serves POST
// /v1/communication-preferences/tracking/resolve. Only a service account
// holding commpref.TrackingResolveRole (SkyNotify's) may call it, an
// application permission: a person's token is refused whatever it carries.
// It needs no COMMUNICATION_PREFERENCE_KEY.
type TrackingResolveHandler struct {
	svc *commpref.Audience
}

// NewTrackingResolveHandler serves svc. A nil service answers 503.
func NewTrackingResolveHandler(svc *commpref.Audience) *TrackingResolveHandler {
	return &TrackingResolveHandler{svc: svc}
}

func trackingResolveError(c fiber.Ctx, err error) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	switch {
	case errors.Is(err, commpref.ErrDisabled):
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "tracking_resolve_unavailable")
	case errors.Is(err, commpref.ErrTeamsUnavailable):
		// The error names a status or what failed, never a person.
		obslog.Printf(c.Context(), log.Default(), "tracking resolve: %v", err)
		c.Set(fiber.HeaderRetryAfter, "30")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "tracking_resolve_directory_unavailable")
	case errors.Is(err, commpref.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "tracking_resolve_invalid")
	}
	obslog.Printf(c.Context(), log.Default(), "tracking resolve: %v", err)
	return problemCode(c, fiber.StatusInternalServerError, "Internal Server Error", "internal_error")
}

type trackingResolveBody struct {
	Subs *[]string `json:"subs" validate:"required" example:"5f7c2a8e-0000-4000-8000-000000000001"`
} //	@name	TrackingResolveRequest

type trackingResolveResult struct {
	Sub     string  `json:"sub" format:"uuid" example:"5f7c2a8e-0000-4000-8000-000000000001"`
	Allowed bool    `json:"allowed"`
	Reason  *string `json:"reason" enums:"inactive,tracking_off"`
} //	@name	TrackingResolveResult

// trackingResolveAnswer is POST
// /v1/communication-preferences/tracking/resolve's answer, for the document.
type trackingResolveAnswer struct {
	Results []trackingResolveResult `json:"results"`
} //	@name	TrackingResolveAnswer

// Resolve is POST /v1/communication-preferences/tracking/resolve
// {"subs": [≤1000 lower-case UUIDs, each once]} → {"results": [{"sub",
// "allowed", "reason": "inactive"|"tracking_off"|null}]}, every sub asked
// exactly once, in the order asked. Since B9 an objection and not being a
// Member no longer say no (preference_off and not_member are not answered).
//
//	@Summary		Takip uygunluğunu çöz
//	@Description	SkyNotify bir gönderimde kimin e-postasının izlenebileceğini (açılma, tıklama) sorar: sorulan her kişi bir kez, sorulan sırayla döner. allowed false ise reason inactive (hesap kapalı ya da siliniyor) ya da tracking_off (takip kapalı); allowed true ise reason null. Kayıtlı kişi olmamak ya da itiraz kaydı takibi engellemez. subs zorunlu; en çok 1000 küçük harfli UUID, her biri bir kez. COMMUNICATION_PREFERENCE_KEY gerekmez. Yetki: communication-preferences:read taşıyan servis hesabı (SkyNotify). İstemci (azp) başına dakikada 600 istek; aşılınca 429 tracking_resolve_rate_limited. Kişinin token'ı rolü taşısa da 403 alır.
//	@ID				resolveTracking
//	@Tags			Duyuru tercihleri
//	@Security		keycloakApp[communication-preferences:read]
//	@x-badges		[{"name":"Uygulama izni (yalnız servis hesabı)"}]
//	@Accept			json
//	@Produce		json
//	@Param			body	body		trackingResolveBody		true	"Sorulan kişilerin kimlikleri (Keycloak sub)"
//	@Success		200		{object}	trackingResolveAnswer
//	@Failure		400		{object}	openapi.Problem			"Gövde geçersiz: subs yok, 1000'den çok, tekrarlı ya da küçük harfli UUID değil (tracking_resolve_invalid)"
//	@Failure		401		{object}	openapi.Problem			"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem			"Servis hesabı değil (tracking_resolve_service_only) ya da communication-preferences:read yok (tracking_resolve_role_missing)"
//	@Failure		413		{object}	openapi.Problem			"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		429		{object}	openapi.Problem			"İstemci başına bütçe aşıldı (tracking_resolve_rate_limited; maxRequests, windowSeconds, retryAfterSeconds)"
//	@Failure		503		{object}	openapi.Problem			"Takip sorusu kurulu değil (tracking_resolve_unavailable) ya da kişi dizini cevap vermiyor (tracking_resolve_directory_unavailable)"
//	@Router			/communication-preferences/tracking/resolve [post]
func (h *TrackingResolveHandler) Resolve(c fiber.Ctx) error {
	ident, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
	if !ok {
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	}
	// A person's token is refused whatever it carries; a service account
	// needs the role.
	if !ident.ServiceAccount {
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "tracking_resolve_service_only")
	}
	if !slices.Contains(ident.Roles, commpref.TrackingResolveRole) {
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "tracking_resolve_role_missing")
	}
	if !h.svc.TrackingAvailable() {
		return trackingResolveError(c, commpref.ErrDisabled)
	}
	var body trackingResolveBody
	decoder := json.NewDecoder(bytes.NewReader(c.Body()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || body.Subs == nil {
		return trackingResolveError(c, commpref.ErrInvalid)
	}
	raw := *body.Subs
	if len(raw) > commpref.MaxTrackingSubjects {
		return trackingResolveError(c, commpref.ErrInvalid)
	}
	subjects := make([]uuid.UUID, 0, len(raw))
	for _, sub := range raw {
		// Keycloak subjects are lower-case hyphenated UUIDs; another
		// spelling is refused, not matched.
		parsed, err := uuid.Parse(sub)
		if err != nil || parsed.String() != sub {
			return trackingResolveError(c, commpref.ErrInvalid)
		}
		subjects = append(subjects, parsed)
	}
	decisions, err := h.svc.ResolveTracking(c.Context(), subjects)
	if err != nil {
		return trackingResolveError(c, err)
	}
	results := make([]trackingResolveResult, 0, len(decisions))
	counts := map[commpref.TrackingReason]int{}
	allowed := 0
	for _, d := range decisions {
		r := trackingResolveResult{Sub: d.Subject.String(), Allowed: d.Allowed}
		if d.Allowed {
			allowed++
		} else {
			reason := string(d.Reason)
			r.Reason = &reason
			counts[d.Reason]++
		}
		results = append(results, r)
	}
	// Counts only: never a subject.
	obslog.Printf(c.Context(), log.Default(), `{"event":"tracking_resolve","client":%q,"mode":%q,"asked":%d,"allowed":%d,"inactive":%d,"tracking_off":%d}`,
		ident.Client, h.svc.TrackingMode(), len(decisions), allowed,
		counts[commpref.TrackingInactive], counts[commpref.TrackingOff])
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(fiber.Map{"results": results})
}
