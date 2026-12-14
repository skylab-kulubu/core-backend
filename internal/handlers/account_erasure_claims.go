package handlers

import (
	"context"
	"errors"
	"log"
	"slices"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/account"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/erasure"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
)

// AccountErasureClaimPath is where a service reads back the person of an
// erasure event it received (docs/account-erasure-command.md §12).
const AccountErasureClaimPath = "/v1/account-erasures/:requestId"

// AccountErasureClaimsPerClientMinute is each service client's budget on the
// claim check: one call per event delivery, so 60 a minute is far above what
// a deletion needs.
const AccountErasureClaimsPerClientMinute = 60

// AccountErasureClaimSource answers the claim check (account.ErasureClaims).
type AccountErasureClaimSource interface {
	Claim(ctx context.Context, requestID uuid.UUID, service erasure.Service) (account.ErasureClaim, error)
}

// AccountErasureClaimHandler serves GET /v1/account-erasures/{request_id}.
// Only the service account of a registry service that keeps data under the
// person's addresses (erasure.Service.ClientID), holding
// account.ErasureClaimRole, may call it: an application permission. A
// person's token is refused whatever it carries.
type AccountErasureClaimHandler struct {
	claims AccountErasureClaimSource
}

// NewAccountErasureClaimHandler serves claims. A nil source answers 503.
func NewAccountErasureClaimHandler(claims AccountErasureClaimSource) *AccountErasureClaimHandler {
	return &AccountErasureClaimHandler{claims: claims}
}

// accountErasureClaimAnswer is GET /v1/account-erasures/{request_id}'s
// answer, for the document. The examples are no one's.
type accountErasureClaimAnswer struct {
	RequestID string   `json:"request_id" format:"uuid" example:"0193f1a2-7c4e-7d10-8000-000000000001"`
	SubjectID string   `json:"subject_id" format:"uuid" example:"5f7c2a8e-0000-4000-8000-000000000001"`
	Emails    []string `json:"emails" example:"ad.soyad@std.example.test"`
} //	@name	AccountErasureClaim

func accountErasureClaimRefused(c fiber.Ctx) error {
	return problemCode(c, fiber.StatusForbidden, "Forbidden", "erasure_forbidden")
}

func accountErasureAddressesUnavailable(c fiber.Ctx) error {
	c.Set(fiber.HeaderRetryAfter, "30")
	return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "erasure_addresses_unavailable")
}

// Get is GET /v1/account-erasures/{request_id} → {"request_id",
// "subject_id", "emails": [0..3]}: the person of an erasure event and their
// addresses, read afresh, while the request is live for the caller.
//
//	@Summary		Silme olayındaki kişiyi ve adreslerini oku
//	@Description	Hesap silme olayı (core.account.erasure_requested) adres taşımaz; kişinin e-posta adreslerine bağlı veri tutan servis, olayı alınca kişiyi ve adreslerini buradan okur. Adresler her çağrıda Keycloak'tan ve core'un kaydından yeniden okunur; servis onları hiçbir yere yazmaz, günlüğe geçirmez. İstek canlıysa 200 döner: core bu istek için silme olayını yayımlamış, istek bitmemiş ve çağıran servisin adımı onaylanmamıştır. Değilse 410 erasure_not_live döner; servisin yapacak işi yoktur. Yetki: account-erasures:read taşıyan servis hesabı; yalnız SkyNotify'ın (skynotify-backend) ve Forms'un (forms) servis hesapları. Başka bir istemci ya da rolsüz servis hesabı 403 erasure_forbidden alır. İstemci (azp) başına dakikada 60 istek; aşılınca 429 erasure_rate_limited. Hata gövdeleri istekten değer yansıtmaz. Kişinin token'ı rolü taşısa da 403 alır.
//	@ID				readAccountErasure
//	@Tags			Hesap silme
//	@Security		keycloakApp[account-erasures:read]
//	@x-badges		[{"name":"Uygulama izni (yalnız servis hesabı)"}]
//	@Produce		json
//	@Param			requestId	path		string	true	"Silme isteğinin kimliği (olaydaki request_id)"	format(uuid)
//	@Success		200			{object}	accountErasureClaimAnswer
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Servis hesabı değil, account-erasures:read yok ya da istemci SkyNotify'ın ya da Forms'un değil (erasure_forbidden)"
//	@Failure		404			{object}	openapi.Problem	"Bu kimlikte silme isteği yok (erasure_not_found)"
//	@Failure		410			{object}	openapi.Problem	"İstek canlı değil: olay yayımlanmamış, istek bitmiş ya da servisin adımı onaylanmış (erasure_not_live)"
//	@Failure		429			{object}	openapi.Problem	"İstemci başına bütçe aşıldı (erasure_rate_limited; maxRequests, windowSeconds, retryAfterSeconds)"
//	@Failure		503			{object}	openapi.Problem	"Adresler şu an okunamıyor; Retry-After: 30 (erasure_addresses_unavailable)"
//	@Router			/account-erasures/{requestId} [get]
func (h *AccountErasureClaimHandler) Get(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	ident, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
	if !ok {
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	}
	// A person's token is refused whatever it carries; a service account
	// needs the role and must be a registry service's own.
	if !ident.ServiceAccount || !slices.Contains(ident.Roles, account.ErasureClaimRole) {
		return accountErasureClaimRefused(c)
	}
	service, ok := erasure.ServiceForClient(ident.Client)
	if !ok {
		return accountErasureClaimRefused(c)
	}
	// A request id is a lower-case hyphenated UUID; another spelling names
	// no request.
	raw := c.Params("requestId")
	requestID, err := uuid.Parse(raw)
	if err != nil || requestID.String() != raw {
		return problemCode(c, fiber.StatusNotFound, "Not Found", "erasure_not_found")
	}
	if h.claims == nil {
		return accountErasureAddressesUnavailable(c)
	}
	claim, err := h.claims.Claim(c.Context(), requestID, service)
	outcome := "live"
	switch {
	case err == nil:
	case errors.Is(err, account.ErrErasureNotFound):
		outcome = "not_found"
	case errors.Is(err, account.ErrErasureNotLive):
		outcome = "not_live"
	case errors.Is(err, account.ErrErasureAddressesUnavailable):
		outcome = "addresses_unavailable"
	default:
		outcome = "error"
	}
	// The request id, the caller and the outcome: never the subject or an
	// address. The error names what failed, never a person.
	if err != nil && (outcome == "addresses_unavailable" || outcome == "error") {
		obslog.Printf(c.Context(), log.Default(), "account erasure claim check request_id=%s client=%s: %v", requestID, ident.Client, err)
	}
	obslog.Printf(c.Context(), log.Default(), `{"event":"account_erasure_claim_check","client":%q,"service":%q,"outcome":%q}`,
		ident.Client, service.Name, outcome)
	switch outcome {
	case "not_found":
		return problemCode(c, fiber.StatusNotFound, "Not Found", "erasure_not_found")
	case "not_live":
		return problemCode(c, fiber.StatusGone, "Gone", "erasure_not_live")
	case "addresses_unavailable":
		return accountErasureAddressesUnavailable(c)
	case "error":
		return problem(c, fiber.StatusInternalServerError, "Internal Server Error")
	}
	return c.JSON(fiber.Map{
		"request_id": claim.RequestID.String(),
		"subject_id": claim.SubjectID.String(),
		"emails":     claim.Emails,
	})
}
