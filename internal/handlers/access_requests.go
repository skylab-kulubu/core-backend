package handlers

import (
	"context"
	"errors"
	"net/http"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/accessrequest"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// AccessRequests are the requests to join a Team (docs/access-requests.md).
type AccessRequests interface {
	Targets(ctx context.Context, p authz.Principal) ([]accessrequest.Target, error)
	Create(ctx context.Context, p authz.Principal, groupID, justification string) (accessrequest.Mine, error)
	ListMine(ctx context.Context, p authz.Principal) ([]accessrequest.Mine, error)
	Cancel(ctx context.Context, p authz.Principal, id uuid.UUID) error

	List(ctx context.Context, p authz.Principal) ([]accessrequest.Item, error)
	Approve(ctx context.Context, p authz.Principal, id uuid.UUID) (accessrequest.Decided, error)
	Deny(ctx context.Context, p authz.Principal, id uuid.UUID) (accessrequest.Decided, error)
}

// AccessRequestsHandler serves the routes of those who ask and of those who
// decide.
type AccessRequestsHandler struct {
	svc AccessRequests
}

func NewAccessRequestsHandler(svc AccessRequests) *AccessRequestsHandler {
	return &AccessRequestsHandler{svc: svc}
}

// Targets answers GET /v1/access-requests/targets.
//
//	@Summary		Katılma isteği gönderilebilecek ekipler
//	@Description	Herkese açık listelenen ekipler ve alt ekipleri, yol sırasıyla; korumalı olanlar gelmez. state kişinin o ekipteki durumudur: member (ekipte ya da alt ekibinde, ya da Lideri), pending (bekleyen isteği var), requestable. Reddedilen ekipte requestableFrom, yeniden istenebilecek andır.
//	@ID				listAccessRequestTargets
//	@Tags			Hesabım
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}		accessrequest.Target
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Token bir kişinin değil ya da hesap etkin değil"
//	@Failure		404	{object}	openapi.Problem	"ACCESS_REQUESTS kapalı"
//	@Failure		503	{object}	openapi.Problem	"Ekipler şu an okunamadı (access_request_unavailable, protection_unverified; Retry-After)"
//	@Router			/access-requests/targets [get]
func (h *AccessRequestsHandler) Targets(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return accessRequestError(c, err)
	}
	out, err := h.svc.Targets(c.Context(), p)
	if err != nil {
		return accessRequestError(c, err)
	}
	return c.JSON(out)
}

type accessRequestBody struct {
	GroupID string `json:"groupId" validate:"required" format:"uuid"`
	// Justification is plain text for those who decide.
	Justification string `json:"justification,omitempty" maxLength:"500"`
} //	@name	NewAccessRequest

// Create answers POST /v1/users/me/access-requests.
//
//	@Summary		Bir ekibe katılma isteği gönder
//	@Description	İstek 14 gün, expiresAt gününün sonuna kadar (İstanbul) bekler. Ekibin üyeliğini değiştirebilen biri onaylar ya da reddeder. justification isteğe bağlı düz metindir, en çok 500 karakter; yalnız karar verebilenler görür ve istek bitince silinir. Hedef, GET /access-requests/targets listesindeki bir ekiptir.
//	@Description	Sınırlar: kişi başına aynı anda 3 bekleyen istek, 24 saatte 5 istek; reddedilen ekibe 30 gün sonra yeniden istenebilir.
//	@ID				createMyAccessRequest
//	@Tags			Hesabım
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		NewAccessRequest	true	"Ekip ve isteğe bağlı gerekçe"
//	@Success		201		{object}	accessrequest.Mine
//	@Failure		400		{object}	openapi.Problem	"Gövde geçersiz (invalid_body), ekip istenemez (access_request_target) ya da gerekçe uzun ya da düz metin değil (access_request_justification)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Token bir kişinin değil ya da hesap etkin değil"
//	@Failure		404		{object}	openapi.Problem	"ACCESS_REQUESTS kapalı"
//	@Failure		409		{object}	openapi.Problem	"Kişi zaten ekipte (access_request_member) ya da bu ekibe bekleyen isteği var (access_request_open)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429		{object}	openapi.Problem	"3 istek zaten bekliyor (access_request_limit), 24 saatte 5 istek doldu (access_request_rate) ya da ekip isteği son 30 günde reddetti (access_request_cooldown)"
//	@Failure		503		{object}	openapi.Problem	"Ekipler ya da hesap şu an okunamadı (access_request_unavailable, protection_unverified; Retry-After)"
//	@Router			/users/me/access-requests [post]
func (h *AccessRequestsHandler) Create(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return accessRequestError(c, err)
	}
	var body accessRequestBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	out, err := h.svc.Create(c.Context(), p, body.GroupID, body.Justification)
	if err != nil {
		return accessRequestError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(out)
}

// Mine answers GET /v1/users/me/access-requests.
//
//	@Summary		Ekiplere katılma isteklerim
//	@Description	Bekleyen istekler ve son 90 günde bitenler, yeniden eskiye. Ekip silinmiş ya da korumalı olmuşsa bekleyen istek okunurken geçersiz olur (void). Karar verenin adı gelmez.
//	@ID				listMyAccessRequests
//	@Tags			Hesabım
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}		accessrequest.Mine
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Token bir kişinin değil"
//	@Failure		404	{object}	openapi.Problem	"ACCESS_REQUESTS kapalı"
//	@Failure		503	{object}	openapi.Problem	"Ekipler şu an okunamadı (access_request_unavailable, protection_unverified; Retry-After)"
//	@Router			/users/me/access-requests [get]
func (h *AccessRequestsHandler) Mine(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return accessRequestError(c, err)
	}
	out, err := h.svc.ListMine(c.Context(), p)
	if err != nil {
		return accessRequestError(c, err)
	}
	return c.JSON(out)
}

// Cancel answers DELETE /v1/users/me/access-requests/{id}.
//
//	@Summary		Katılma isteğimi geri çek
//	@Description	Bekleyen isteği bitirir ve gerekçesini siler. Zaten geri çekilmiş istek için de 204. Başkasının isteği, hiç yokmuş gibi 404.
//	@ID				cancelMyAccessRequest
//	@Tags			Hesabım
//	@Security		keycloak
//	@Param			id	path	string	true	"İstek kimliği"	format(uuid)
//	@Success		204	"Geri çekildi"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id, param)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Token bir kişinin değil"
//	@Failure		404	{object}	openapi.Problem	"Kişinin böyle bir isteği yok ya da ACCESS_REQUESTS kapalı"
//	@Failure		409	{object}	openapi.Problem	"İstek başka biçimde bitmiş (access_request_closed)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/users/me/access-requests/{id} [delete]
func (h *AccessRequestsHandler) Cancel(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return accessRequestError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	if err := h.svc.Cancel(c.Context(), p, id); err != nil {
		return accessRequestError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// List answers GET /v1/access-requests.
//
//	@Summary		Karar bekleyen katılma istekleri
//	@Description	Çağıranın karar verebildiği ekiplere gelen bekleyen istekler, yeniden eskiye; hiç yoksa boş liste. groups:manage (ya da ADMIN, YK grubu) hepsini, TEAM_DELEGATION açıksa Lider yönettiği ekip ve alt ekiplerinkini görür. Privileged okuyucu (DK, global:read) hepsini görür, karar veremez (canDecide false). İsteyenin e-postası maskelidir (a***@example.com).
//	@ID				listAccessRequests
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			status	query		string	false	"Yalnız pending; verilmezse de odur"	Enums(pending)
//	@Success		200		{array}		accessrequest.Item
//	@Failure		400		{object}	openapi.Problem	"status geçersiz (invalid_query, param)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Token bir kişinin değil"
//	@Failure		404		{object}	openapi.Problem	"ACCESS_REQUESTS kapalı"
//	@Failure		503		{object}	openapi.Problem	"Ekipler şu an okunamadı (access_request_unavailable, protection_unverified; Retry-After)"
//	@Router			/access-requests [get]
func (h *AccessRequestsHandler) List(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return accessRequestError(c, err)
	}
	if status := c.Query("status"); status != "" && status != string(accessrequest.StatusPending) {
		return badQuery(c, "status")
	}
	out, err := h.svc.List(c.Context(), p)
	if err != nil {
		return accessRequestError(c, err)
	}
	return c.JSON(out)
}

// Approve answers POST /v1/access-requests/{id}/approve.
//
//	@Summary		Katılma isteğini onayla
//	@Description	Kişiyi onaylayanın adına ekibe sıradan üye olarak ekler ve isteği bitirir. Kişi zaten doğrudan üyeyse yalnız istek biter. Onaylanmış isteği yeniden onaylamak bir şey değiştirmez. Yetki, üye eklemeyle aynıdır: groups:manage (ya da ADMIN, YK grubu); TEAM_DELEGATION açıksa ekibi yöneten Lider de. Ekip silinmiş ya da korumalı olmuşsa ya da isteyenin hesabı etkin değilse istek geçersiz olur (410 access_request_void).
//	@ID				approveAccessRequest
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"İstek kimliği"	format(uuid)
//	@Success		200	{object}	accessrequest.Decided
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id, param)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Ekibin üyeliğini değiştirme yetkisi yok ya da istek çağıranın kendisinin (access_request_own)"
//	@Failure		404	{object}	openapi.Problem	"İstek yok ya da ACCESS_REQUESTS kapalı"
//	@Failure		409	{object}	openapi.Problem	"İstek başka biçimde bitmiş (access_request_closed) ya da kişi şu an eklenemiyor (group_limit, team_code_not_unique, group_tree_mismatch); o zaman istek bekler"
//	@Failure		410	{object}	openapi.Problem	"İstek artık geçerli değil (access_request_void)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"Liderin dakikalık yazma sınırı doldu (rate_limited); istek bekler"
//	@Failure		503	{object}	openapi.Problem	"Şu an okunamadı ya da yazılamadı (access_request_unavailable, protection_unverified, audit_unavailable); istek bekler"
//	@Router			/access-requests/{id}/approve [post]
func (h *AccessRequestsHandler) Approve(c fiber.Ctx) error { return h.decide(c, h.svc.Approve) }

// Deny answers POST /v1/access-requests/{id}/deny.
//
//	@Summary		Katılma isteğini reddet
//	@Description	İsteği bitirir ve gerekçesini siler; kişi aynı ekibe 30 gün sonra yeniden istek gönderebilir. Reddedilmiş isteği yeniden reddetmek bir şey değiştirmez. Yetki onaylamayla aynıdır.
//	@ID				denyAccessRequest
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"İstek kimliği"	format(uuid)
//	@Success		200	{object}	accessrequest.Decided
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id, param)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Ekibin üyeliğini değiştirme yetkisi yok ya da istek çağıranın kendisinin (access_request_own)"
//	@Failure		404	{object}	openapi.Problem	"İstek yok ya da ACCESS_REQUESTS kapalı"
//	@Failure		409	{object}	openapi.Problem	"İstek başka biçimde bitmiş (access_request_closed) ya da grup ağacı uyuşmuyor (group_tree_mismatch)"
//	@Failure		410	{object}	openapi.Problem	"İstek artık geçerli değil (access_request_void)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Şu an okunamadı (access_request_unavailable, protection_unverified; Retry-After)"
//	@Router			/access-requests/{id}/deny [post]
func (h *AccessRequestsHandler) Deny(c fiber.Ctx) error { return h.decide(c, h.svc.Deny) }

func (h *AccessRequestsHandler) decide(c fiber.Ctx, decide func(context.Context, authz.Principal, uuid.UUID) (accessrequest.Decided, error)) error {
	p, err := caller(c)
	if err != nil {
		return accessRequestError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	out, err := decide(auditContext(c, p), p, id)
	if err != nil {
		return accessRequestError(c, err)
	}
	return c.JSON(out)
}

func accessRequestError(c fiber.Ctx, err error) error {
	var refused *accessrequest.RefusalError
	switch {
	case errors.As(err, &refused):
		return problemCode(c, refused.Status, http.StatusText(refused.Status), refused.Code)
	case errors.Is(err, accessrequest.ErrUnavailable):
		c.Set(fiber.HeaderRetryAfter, "5")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "access_request_unavailable")
	case errors.Is(err, accessrequest.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	}
	return identityError(c, err)
}
