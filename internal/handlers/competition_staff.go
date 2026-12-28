package handlers

import (
	"errors"
	"log"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/limiter"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
)

// isStaffError reports whether err is one only a Competition's staff routes
// give (docs/competitions.md "Staff").
func isStaffError(err error) bool {
	return errors.Is(err, competition.ErrStaffAssigned) || errors.Is(err, competition.ErrStaffNotFound) ||
		errors.Is(err, competition.ErrStaffExpired) || errors.Is(err, identity.ErrClubMembersUnavailable)
}

func staffError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, competition.ErrStaffAssigned):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Bu kişi zaten bu yarışmanın görevlisi.", "staff_assigned")
	case errors.Is(err, competition.ErrStaffNotFound):
		return problemDetailCode(c, fiber.StatusNotFound, "Not Found", "Bu kişi bu yarışmanın görevlisi değil.", "staff_not_found")
	case errors.Is(err, competition.ErrStaffExpired):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Etkinliğin üzerinden 30 gün geçti, yarışmaya artık görevli atanmaz. Etkinliğin tarihi yanlışsa önce onu düzeltin.", "staff_expired")
	default:
		// The error names what failed, never a person.
		obslog.Printf(c.Context(), log.Default(), "competition staff: %v", err)
		return directoryUnavailable(c)
	}
}

// StaffCandidatesPerMinute is how many searches for a person to assign one
// organizer may make: each reads the club's people in Keycloak.
const StaffCandidatesPerMinute = 30

// LimitStaffCandidates budgets the search by the caller. A request without
// an identity passes through to the handler, which answers 401.
func LimitStaffCandidates() fiber.Handler {
	return limiter.New(limiter.Config{
		Max:        StaffCandidatesPerMinute,
		Expiration: time.Minute,
		Next: func(c fiber.Ctx) bool {
			_, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
			return !ok
		},
		KeyGenerator: func(c fiber.Ctx) string {
			ident, _ := c.Locals(authn.LocalsIdentity).(authn.Identity)
			return ident.ID.String()
		},
		LimitReached: func(c fiber.Ctx) error {
			seconds, _ := strconv.Atoi(string(c.Response().Header.Peek(fiber.HeaderRetryAfter)))
			return problemWithFields(c, fiber.StatusTooManyRequests, "Too Many Requests",
				"Kısa sürede çok fazla arama yaptınız. Biraz sonra yeniden deneyin.", "staff_search_rate_limited", fiber.Map{"retryAfterSeconds": seconds})
		},
	})
}

// staffGrantBody is POST /v1/competitions/{id}/staff's body.
type staffGrantBody struct {
	UserID uuid.UUID `json:"userId"`
} //	@name	CompetitionStaffGrantRequest

// Staff is GET /v1/competitions/{id}/staff.
//
//	@Summary		Yarışmanın görevlilerini listele
//	@Description	Yalnız bu yarışmayı yöneten kişiler, en eski atama önce. expiresAt yetkinin bittiği andır (etkinlikten 30 gün sonra; tarihsiz etkinlikte gelmez). status: active (yetkisi geçerli), expired (süresi doldu), not_member (kulüpten ayrıldı ya da hesabı kapalı), unknown (üyelik şu an okunamadı; liste yine gelir). Geri alınanlar listede yok; yarışmanın geçmişinde (staff_granted, staff_revoked) durur. Yanıt saklanmaz (no-store). Yetki: yarışmayı yönetenler, görevliler dahil.
//	@ID				listCompetitionStaff
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Yarışma"	format(uuid)
//	@Success		200	{array}		competition.StaffMember
//	@Failure		400	{object}	openapi.Problem	"id geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Yarışmayı okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Router			/competitions/{id}/staff [get]
func (h *CompetitionHandler) Staff(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		staff, err := h.svc.Staff(c.Context(), p, id)
		return staff, fiber.StatusOK, err
	})
}

// GrantStaff is POST /v1/competitions/{id}/staff.
//
//	@Summary		Yarışmaya görevli ata
//	@Description	Kayıtlı bir kişiyi yalnız bu yarışmanın görevlisi yapar; hangi ekipten olduğu fark etmez. Görevli yarışmayı düzenler, durumunu değiştirir, yarışmacı ekler, puan girer ve sonucu ilan eder. Yeni yarışma açamaz, yarışmayı seriye bağlayamaz, arşivleyemez, görevli atayamaz, ilan edilen addan birini kaldıramaz; etkinlikte hiçbir yetkisi olmaz ve kendi puanını giremez. Yetkisi etkinliğin bitişinden 30 gün sonra, geri alındığında ya da kişi üyelikten ayrıldığında biter. Kişi core'a en az bir kez giriş yapmış olmalıdır. Atama yarışmanın geçmişine yazılır. İptal edilmiş yarışmaya ve yetki süresi dolmuş (etkinliğin üzerinden 30 gün geçmiş) yarışmaya atanmaz. Yetki: competition:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil) ya da Ortak düzenleyici kişi; üyelere açık ekip ayarı yetmez.
//	@ID				grantCompetitionStaff
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string							true	"Yarışma"	format(uuid)
//	@Param			body	body		CompetitionStaffGrantRequest	true	"Görevli olacak kişi"
//	@Success		201		{object}	competition.StaffMember
//	@Failure		400		{object}	openapi.Problem	"id (invalid_id) ya da gövde (invalid_body) geçersiz, kişi kayıtlı değil ya da hesabı yok (competition_invalid; reason: staff_not_member, staff_no_account)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Görevli atama yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Kişi zaten görevli (staff_assigned), yetki süresi dolmuş (staff_expired), yarışma iptal edilmiş (competition_status) ya da atama o sırada geri alındı (competition_conflict)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503		{object}	openapi.Problem	"Üyelik okunamıyor (directory_unavailable, Retry-After)"
//	@Router			/competitions/{id}/staff [post]
func (h *CompetitionHandler) GrantStaff(c fiber.Ctx) error {
	var body staffGrantBody
	if err := c.Bind().Body(&body); err != nil || body.UserID == uuid.Nil {
		return badBody(c)
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		staff, err := h.svc.GrantStaff(c.Context(), p, id, body.UserID)
		return staff, fiber.StatusCreated, err
	})
}

// RevokeStaff is DELETE /v1/competitions/{id}/staff/{userId}.
//
//	@Summary		Yarışma görevlisini geri al
//	@Description	Kişinin bu yarışmadaki yetkisi o anda biter. Girdiği puanlar ve yaptığı değişiklikler durur. Geri alma yarışmanın geçmişine yazılır; kişi sonra yeniden atanabilir. İptal edilmiş yarışmada da çalışır. Yetki: görevli atayabilenler.
//	@ID				revokeCompetitionStaff
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Param			id		path	string	true	"Yarışma"	format(uuid)
//	@Param			userId	path	string	true	"Görevli"	format(uuid)
//	@Success		204		"Geri alındı"
//	@Failure		400		{object}	openapi.Problem	"id ya da userId geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Görevli atama yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Kişi bu yarışmanın görevlisi değil (staff_not_found); etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/staff/{userId} [delete]
func (h *CompetitionHandler) RevokeStaff(c fiber.Ctx) error {
	userID, ok := pathID(c, "userId")
	if !ok {
		return badID(c, "userId")
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		return nil, fiber.StatusNoContent, h.svc.RevokeStaff(c.Context(), p, id, userID)
	})
}

// StaffCandidates is GET /v1/competitions/{id}/staff-candidates.
//
//	@Summary		Görevli olabilecek kişileri ara
//	@Description	Adında q'nun her kelimesi geçen, hesabı açık kayıtlı kişiler; soyada, sonra ada göre, en çok 10. Türkçe harfli ya da harfsiz yazılabilir. email aynı adlı iki kişiyi ayırmak içindir: okul e-postasının maskelisi, yoksa gelmez. staff, kişinin zaten görevli olduğunu söyler. Yanıt saklanmaz (no-store). Kişi başına dakikada 30 arama. Yetki: görevli atayabilenler.
//	@ID				listCompetitionStaffCandidates
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Yarışma"	format(uuid)
//	@Param			q	query		string	true	"Ad ya da soyad, 3–64 karakter"
//	@Success		200	{array}		competition.StaffCandidate
//	@Failure		400	{object}	openapi.Problem	"id geçersiz (invalid_id) ya da q çok kısa ya da uzun (competition_invalid; reason: staff_query_too_short, staff_query_too_long)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Görevli atama yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		429	{object}	openapi.Problem	"Dakikada 30 arama aşıldı (staff_search_rate_limited; retryAfterSeconds)"
//	@Failure		503	{object}	openapi.Problem	"Üyelik okunamıyor (directory_unavailable, Retry-After)"
//	@Router			/competitions/{id}/staff-candidates [get]
func (h *CompetitionHandler) StaffCandidates(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		people, err := h.svc.StaffCandidates(c.Context(), p, id, c.Query("q"))
		return people, fiber.StatusOK, err
	})
}

// MyStaffCompetitions is GET /v1/competitions/mine-staff.
//
//	@Summary		Görevli olduğum yarışmaları listele
//	@Description	Girişli kişinin görevli olarak yönetebildiği yarışmalar, durumuyla; taslak ve iptal edilmiş yarışma da gelir. Etkinliğin yalnız adı ve tarihleri gelir: görevlinin etkinlikte yetkisi yoktur. Başlangıcı en geç olan etkinlik önce, tarihsiz olanlar sonda. Arşivdeki yarışma ya da etkinlik, taslak etkinlik ve yetkisi bitmiş görev listelenmez. Yanıt saklanmaz (no-store). Yetki: girişli her kişi, yalnız kendi kayıtları; servis hesabı 403 alır.
//	@ID				listMyStaffCompetitions
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}		competition.MyStaffCompetition
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Servis hesabı"
//	@Router			/competitions/mine-staff [get]
func (h *CompetitionHandler) MyStaffCompetitions(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	p, err := caller(c)
	if err != nil {
		return competitionError(c, err)
	}
	list, err := h.svc.MyStaffCompetitions(c.Context(), p)
	if err != nil {
		return competitionError(c, err)
	}
	return c.JSON(list)
}
