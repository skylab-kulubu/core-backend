package handlers

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/account"
	"github.com/skylab-kulubu/core-backend/internal/authn"
)

type AccountDeletionService interface {
	Begin(context.Context, uuid.UUID, string) (account.SelfDeletionView, error)
	// Replay returns the outcome of a key already accepted for the subject,
	// or account.ErrSelfDeletionNotAccepted.
	Replay(context.Context, uuid.UUID, string) (account.SelfDeletionView, error)
	Status(context.Context, string) (account.SelfDeletionView, error)
	Retry(context.Context, string) (account.SelfDeletionView, error)
}

type AccountDeletionHandler struct {
	service     AccountDeletionService
	parseToken  func(string, string) (authn.Identity, error)
	parseSudo   func(context.Context, string, string) (authn.Identity, error)
	parseBearer func(string) (authn.Identity, error)
}

// NewAccountDeletionHandler takes one verifier per re-authentication proof:
// parseToken checks the bearer with a fresh ID token (`X-Account-Reauth-Token`)
// and parseSudo checks it with a sky-account Sudo mode token (`X-Sky-Sudo`).
// parseBearer checks the bearer alone, with the sudo path's local rules, so
// that a replay of an already accepted key can be answered without asking
// the realm about a proof whose session the deletion has closed. A nil
// parseSudo refuses every sudo proof; a nil parseSudo or parseBearer turns
// the replay off.
func NewAccountDeletionHandler(service AccountDeletionService, parseToken func(string, string) (authn.Identity, error), parseSudo func(context.Context, string, string) (authn.Identity, error), parseBearer func(string) (authn.Identity, error)) *AccountDeletionHandler {
	return &AccountDeletionHandler{service: service, parseToken: parseToken, parseSudo: parseSudo, parseBearer: parseBearer}
}

type accountDeletionResponse struct {
	Receipt          string                     `json:"receipt,omitempty"`
	Status           account.SelfDeletionStatus `json:"status"`
	Partial          bool                       `json:"partial"`
	PlatformBlocked  bool                       `json:"platformBlocked"`
	RequestedAt      time.Time                  `json:"requestedAt"`
	UpdatedAt        time.Time                  `json:"updatedAt"`
	CompletedAt      *time.Time                 `json:"completedAt"`
	ReceiptExpiresAt time.Time                  `json:"receiptExpiresAt"`
	// true while an operator carries out a service's step by hand
	// (docs/account-self-delete.md): the person's retry cannot help.
	AwaitingManualStep bool `json:"awaitingManualStep"`
} //	@name	AccountDeletion

func deletionResponse(view account.SelfDeletionView, includeReceipt bool) accountDeletionResponse {
	receipt := ""
	if includeReceipt {
		receipt = view.Receipt
	}
	return accountDeletionResponse{
		Receipt: receipt, Status: view.Status, Partial: view.Partial,
		PlatformBlocked: view.PlatformBlocked, RequestedAt: view.RequestedAt,
		UpdatedAt: view.UpdatedAt, CompletedAt: view.CompletedAt,
		ReceiptExpiresAt:   view.ReceiptExpiresAt,
		AwaitingManualStep: view.AwaitingManualStep,
	}
}

// Begin is POST /v1/account-deletion-requests/self: the signed-in person
// deletes their own account from Account Center.
//
//	@Summary		Kendi hesabını sil
//	@Description	Kişi Hesap Merkezi'nden kendi hesabını siler: hesap hemen bütün platformda kapanır, servislerdeki veriler sırayla silinir. Bu rota genel token adımından önce kayıtlıdır ve kimliği kendisi doğrular: Authorization'da Hesap Merkezi istemcisinin (account-center) Bearer access token'ı ve yeni kimlik kanıtı, ya X-Sky-Sudo (Hesap Merkezi'nin Sudo kipi token'ı, Keycloak'a sorulur) ya da X-Account-Reauth-Token (son 5 dakikada giriş yapılmış, yalnız account-center'a kesilmiş ID token); ikisi gelirse X-Sky-Sudo karar verir. Belge sayfasının (api-docs) token'ı kabul edilmez. Idempotency-Key zorunlu: 32 rastgele bayt, dolgusuz base64url (43 karakter); aynı anahtarın tekrarı aynı sonucu ve makbuzu döner. Kabul edilmiş bir anahtarın X-Sky-Sudo'lu tekrarı Sudo kanıtına bakılmadan saklı sonucu döner (silme, kanıtın bağlı olduğu oturumu kapatır). Gövde boş olmalı. Yanıttaki receipt yalnız burada verilir: durum ve yeniden deneme rotaları Authorization: DeletionReceipt <receipt> ile çağrılır. 202 silme sürüyor; 200 tamamlandı ya da elle müdahale bekliyor. Yanıt saklanmaz (no-store).
//	@ID				deleteOwnAccount
//	@Tags			Hesap silme
//	@Security
//	@Produce		json
//	@Param			Authorization			header		string			true	"Bearer <account-center access token>"
//	@Param			X-Sky-Sudo				header		string			false	"Sudo kipi token'ı (X-Account-Reauth-Token yerine)"
//	@Param			X-Account-Reauth-Token	header		string			false	"Taze ID token (X-Sky-Sudo yoksa zorunlu)"
//	@Param			Idempotency-Key			header		string			true	"32 bayt, dolgusuz base64url (43 karakter)"
//	@Success		200						{object}	accountDeletionResponse	"Silme tamamlandı ya da elle müdahale bekliyor"
//	@Success		202						{object}	accountDeletionResponse	"Silme sürüyor"
//	@Failure		400						{object}	openapi.Problem	"Gövde boş değil (invalid_request) ya da Idempotency-Key geçersiz (invalid_idempotency_key)"
//	@Failure		401						{object}	openapi.Problem	"Bearer ya da yeni kimlik kanıtı geçersiz (invalid_end_user_token, WWW-Authenticate)"
//	@Failure		409						{object}	openapi.Problem	"Anahtar başka bir istekle kullanılmış (idempotency_conflict)"
//	@Failure		413						{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503						{object}	openapi.Problem	"Silme kapalı, şu an yapılamıyor ya da Keycloak Sudo kanıtını doğrulayamadı (account_deletion_unavailable, Retry-After)"
//	@Router			/account-deletion-requests/self [post]
func (h *AccountDeletionHandler) Begin(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	if view, replayed, err := h.replayAccepted(c); err != nil {
		return accountDeletionError(c, err)
	} else if replayed {
		return c.Status(accountDeletionHTTPStatus(view)).JSON(deletionResponse(view, true))
	}
	identity, err := h.endUserIdentity(c)
	if errors.Is(err, authn.ErrIntrospectionUnavailable) {
		// The realm could not say whether the sudo proof is good. That is not
		// a refusal: the person's proof may be fine, so they try again.
		c.Set(fiber.HeaderRetryAfter, "1")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "account_deletion_unavailable")
	}
	if err != nil {
		c.Set(fiber.HeaderWWWAuthenticate, `Bearer error="invalid_token"`)
		return problemCode(c, fiber.StatusUnauthorized, "Unauthorized", "invalid_end_user_token")
	}
	if bodyLen(c) != 0 {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "invalid_request")
	}
	view, err := h.service.Begin(c.Context(), identity.ID, c.Get("Idempotency-Key"))
	if err != nil {
		return accountDeletionError(c, err)
	}
	return c.Status(accountDeletionHTTPStatus(view)).JSON(deletionResponse(view, true))
}

// Status is GET /v1/account-deletion-requests/status: where the deletion
// the receipt names stands.
//
//	@Summary		Hesap silmenin durumunu getir
//	@Description	Makbuzun (receipt) adlandırdığı silmenin durumu; makbuz tekrar verilmez. Bu rota genel token adımından önce kayıtlıdır: kimlik, silme isteğinin yanıtındaki makbuzdur (Authorization: DeletionReceipt <receipt>), hesap silindikten sonra da çalışır. Geçersiz, süresi dolmuş ya da bilinmeyen makbuz 404. Yanıt saklanmaz (no-store).
//	@ID				getAccountDeletionStatus
//	@Tags			Hesap silme
//	@Security
//	@Produce		json
//	@Param			Authorization	header		string					true	"DeletionReceipt <receipt>"
//	@Success		200				{object}	accountDeletionResponse
//	@Failure		404				{object}	openapi.Problem	"Makbuz yok, geçersiz ya da süresi dolmuş (account_deletion_receipt_not_found)"
//	@Router			/account-deletion-requests/status [get]
func (h *AccountDeletionHandler) Status(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	receipt, ok := deletionReceipt(c.Get(fiber.HeaderAuthorization))
	if !ok {
		return problemCode(c, fiber.StatusNotFound, "Not Found", "account_deletion_receipt_not_found")
	}
	view, err := h.service.Status(c.Context(), receipt)
	if err != nil {
		return accountDeletionError(c, err)
	}
	return c.Status(fiber.StatusOK).JSON(deletionResponse(view, false))
}

// Retry is POST /v1/account-deletion-requests/status/retry: the person
// asks the deletion the receipt names to try its failed steps again.
//
//	@Summary		Hesap silmeyi yeniden dene
//	@Description	Makbuzun adlandırdığı silmenin kalan adımlarını yeniden dener; hesabın platformda kapanması henüz doğrulanmadıysa önce onu yapar. Bu rota genel token adımından önce kayıtlıdır: kimlik makbuzdur (Authorization: DeletionReceipt <receipt>). Gövde boş olmalı. 202 silme sürüyor; 200 tamamlandı ya da elle müdahale bekliyor (awaitingManualStep true ise yeniden denemek işe yaramaz). Yanıt saklanmaz (no-store).
//	@ID				retryAccountDeletion
//	@Tags			Hesap silme
//	@Security
//	@Produce		json
//	@Param			Authorization	header		string					true	"DeletionReceipt <receipt>"
//	@Success		200				{object}	accountDeletionResponse	"Silme tamamlandı ya da elle müdahale bekliyor"
//	@Success		202				{object}	accountDeletionResponse	"Silme sürüyor"
//	@Failure		400				{object}	openapi.Problem	"Gövde boş değil (invalid_request)"
//	@Failure		404				{object}	openapi.Problem	"Makbuz yok, geçersiz ya da süresi dolmuş (account_deletion_receipt_not_found)"
//	@Failure		413				{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503				{object}	openapi.Problem	"Silme kapalı ya da şu an yapılamıyor (account_deletion_unavailable, Retry-After)"
//	@Router			/account-deletion-requests/status/retry [post]
func (h *AccountDeletionHandler) Retry(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	if bodyLen(c) != 0 {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "invalid_request")
	}
	receipt, ok := deletionReceipt(c.Get(fiber.HeaderAuthorization))
	if !ok {
		return problemCode(c, fiber.StatusNotFound, "Not Found", "account_deletion_receipt_not_found")
	}
	view, err := h.service.Retry(c.Context(), receipt)
	if err != nil {
		return accountDeletionError(c, err)
	}
	return c.Status(accountDeletionHTTPStatus(view)).JSON(deletionResponse(view, false))
}

// replayAccepted answers a sudo-path retry of an idempotency key Core already
// accepted for the bearer's subject, before the sudo proof is checked. The
// deletion saga closes the Keycloak session that proof is bound to, so the
// realm calls it inactive while Account Center may still be retrying a lost
// answer. Only a request shaped exactly like the sudo intake qualifies - a
// verified Account Center bearer, one well-formed `X-Sky-Sudo`, an empty
// body - and it can only read the stored outcome: a key Core never accepted
// for this subject falls through to the proof, and the ID-token path never
// replays. replayed=false with a nil error means "not a replay".
func (h *AccountDeletionHandler) replayAccepted(c fiber.Ctx) (account.SelfDeletionView, bool, error) {
	if h == nil || h.service == nil || h.parseSudo == nil || h.parseBearer == nil {
		return account.SelfDeletionView{}, false, nil
	}
	if !singleCredential(c.Get("X-Sky-Sudo")) || bodyLen(c) != 0 {
		return account.SelfDeletionView{}, false, nil
	}
	token, ok := authorizationCredential(c.Get(fiber.HeaderAuthorization), "Bearer")
	if !ok {
		return account.SelfDeletionView{}, false, nil
	}
	identity, err := h.parseBearer(token)
	if err != nil {
		return account.SelfDeletionView{}, false, nil
	}
	view, err := h.service.Replay(c.Context(), identity.ID, c.Get("Idempotency-Key"))
	if errors.Is(err, account.ErrSelfDeletionNotAccepted) {
		return account.SelfDeletionView{}, false, nil
	}
	if err != nil {
		return account.SelfDeletionView{}, false, err
	}
	return view, true, nil
}

func (h *AccountDeletionHandler) endUserIdentity(c fiber.Ctx) (authn.Identity, error) {
	if h == nil || h.service == nil || h.parseToken == nil {
		return authn.Identity{}, authn.ErrInvalidToken
	}
	token, ok := authorizationCredential(c.Get(fiber.HeaderAuthorization), "Bearer")
	if !ok {
		return authn.Identity{}, authn.ErrInvalidToken
	}
	// Account Center may send both proofs while it moves from the ID token to
	// Sudo mode. The sudo token then decides alone: it is the proof the person
	// just made, and a refused sudo token is not rescued by the other header.
	if sudoToken := c.Get("X-Sky-Sudo"); sudoToken != "" {
		if !singleCredential(sudoToken) || h.parseSudo == nil {
			return authn.Identity{}, authn.ErrInvalidToken
		}
		return h.parseSudo(c.Context(), token, sudoToken)
	}
	reauthenticationToken := c.Get("X-Account-Reauth-Token")
	if !singleCredential(reauthenticationToken) {
		return authn.Identity{}, authn.ErrInvalidToken
	}
	return h.parseToken(token, reauthenticationToken)
}

// singleCredential reports whether a header carries exactly one non-empty
// token with nothing around it.
func singleCredential(value string) bool {
	return value != "" && strings.TrimSpace(value) == value && !strings.ContainsAny(value, " \t\r\n,")
}

func deletionReceipt(header string) (string, bool) {
	return authorizationCredential(header, "DeletionReceipt")
}

func authorizationCredential(header, scheme string) (string, bool) {
	prefix := scheme + " "
	if !strings.HasPrefix(header, prefix) {
		return "", false
	}
	credential := strings.TrimPrefix(header, prefix)
	if !singleCredential(credential) {
		return "", false
	}
	return credential, true
}

func accountDeletionHTTPStatus(view account.SelfDeletionView) int {
	if view.Status == account.SelfDeletionCompleted || view.Status == account.SelfDeletionManualIntervention {
		return fiber.StatusOK
	}
	return fiber.StatusAccepted
}

func accountDeletionError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, account.ErrSelfDeletionInvalidIdempotencyKey):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "invalid_idempotency_key")
	case errors.Is(err, account.ErrSelfDeletionIdempotencyConflict):
		return problemCode(c, fiber.StatusConflict, "Conflict", "idempotency_conflict")
	case errors.Is(err, account.ErrSelfDeletionReceiptNotFound):
		return problemCode(c, fiber.StatusNotFound, "Not Found", "account_deletion_receipt_not_found")
	case errors.Is(err, account.ErrSelfDeletionDisabled), errors.Is(err, account.ErrSelfDeletionUnavailable):
		c.Set(fiber.HeaderRetryAfter, "1")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "account_deletion_unavailable")
	default:
		return err
	}
}
