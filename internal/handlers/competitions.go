package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/ownerteam"
	"github.com/skylab-kulubu/core-backend/internal/ticket"
)

// CompetitionHandler serves the organizers' competition routes
// (docs/competitions.md).
type CompetitionHandler struct {
	svc competition.Service
}

func NewCompetitionHandler(svc competition.Service) *CompetitionHandler {
	return &CompetitionHandler{svc: svc}
}

// Both the reason and the detail come from this list. Neither the input
// nor the underlying error text is safe to send to the caller.
var competitionInputDetails = map[competition.InvalidReason]string{
	competition.ErrNameRequired:          "Yarışmanın adını girin.",
	competition.ErrNameTooLong:           fmt.Sprintf("Yarışma adını en fazla %d karakter olacak şekilde kısaltın.", competition.MaxNameRunes),
	competition.ErrDescriptionTooLong:    fmt.Sprintf("Açıklamayı en fazla %d karakter olacak şekilde kısaltın.", competition.MaxDescriptionRunes),
	competition.ErrReasonTooLong:         fmt.Sprintf("Gerekçeyi en fazla %d karakter olacak şekilde kısaltın.", competition.MaxReasonRunes),
	competition.ErrSeriesAddsScores:      "Puanları sıfırın altına inebilen bir yarışma, puanları toplayan seride olamaz; serinin toplama kuralını derece puanı (rank_points) yapın.",
	competition.ErrEntrantModeInvalid:    "Katılım türü geçersiz. Bireysel, takım ya da ikisini seçin.",
	competition.ErrTeamSize:              fmt.Sprintf("Takım üye sayısı 1–%d arasında olur, en azı en çoğundan büyük olamaz.", competition.MaxTeamSize),
	competition.ErrTeamNameRequired:      "Takımın adını girin.",
	competition.ErrTeamNameTooLong:       fmt.Sprintf("Takım adını en fazla %d karakter olacak şekilde kısaltın.", competition.MaxTeamNameRunes),
	competition.ErrTeamNameInvalid:       "Takım adında kullanılamayan bir karakter var. Adı yeniden yazın.",
	competition.ErrTeamEmpty:             "Takımda en az bir üye olmalı. Son üyeyi çıkarmak için önce takımı çekin.",
	competition.ErrNotTeam:               "Bu yarışmacı takım değil; adı ve üyeleri değişmez.",
	competition.ErrTicketNotMember:       "Çıkarılacak kişi bu takımda değil. Takımı yenileyin.",
	competition.ErrImportColumns:         "Listede takım sütunu ile ticketId ya da e-posta sütunu olmalı. İlk satıra sütun adlarını yazın.",
	errEntrantKind:                       "Yarışmacı türü geçersiz. Takım için kind değerini team gönderin.",
	competition.ErrTicketListEmpty:       "Yarışmacı eklemek için en az bir bilet seçin.",
	competition.ErrTooManyTickets:        fmt.Sprintf("Tek seferde en fazla %d bilet seçin.", competition.MaxEntrantsPerRequest),
	competition.ErrTicketIDRequired:      "Kimliği eksik biletleri listeden çıkarıp yeniden seçin.",
	competition.ErrDuplicateTicket:       "Aynı bileti birden fazla kez seçtiniz. Tekrarlanan biletleri kaldırın.",
	competition.ErrTicketInvalid:         "Bilet listesini yenileyip bu etkinliğin biletlerinden seçim yapın.",
	competition.ErrStageNotManual:        "Bu aşamada elle puan girilemiyor. Elle puan girişine açık bir aşama seçin.",
	competition.ErrAdjustmentKind:        "Düzeltme türü geçersiz. Ceza, ek puan ya da eşitlik kararı seçin.",
	competition.ErrAdjustmentPoints:      "Ceza ya da ek puan için sıfırdan büyük bir puan girin.",
	competition.ErrTiebreakPoints:        "Eşitlik kararında puan girilmez. Puanı kaldırıp yeniden deneyin.",
	competition.ErrAheadOfNotTiebreak:    "Eşit olanların listesi yalnız eşitlik kararında gönderilir.",
	competition.ErrScoreListEmpty:        "En az bir puan gönderin.",
	competition.ErrTooManyScores:         fmt.Sprintf("Tek seferde en fazla %d puan gönderin.", competition.MaxScoresPerRequest),
	competition.ErrAttendanceScope:       "Kimlerin ekleneceğini seçin: giriş yapanlar ya da bütün biletler.",
	competition.ErrSlugInvalid:           fmt.Sprintf("Adres yalnız küçük harf (a-z), rakam ve kısa çizgi içerir, en fazla %d karakterdir.", competition.MaxSlugLength),
	competition.ErrAwardTitleRequired:    "Ödülün adını girin.",
	competition.ErrAwardTitleTooLong:     fmt.Sprintf("Ödül adını en fazla %d karakter olacak şekilde kısaltın.", competition.MaxAwardTitleRunes),
	competition.ErrAwardKind:             "Ödül türü geçersiz. Derece aralığı ya da elle verilen ödül seçin.",
	competition.ErrAwardRanks:            fmt.Sprintf("Derece aralığını 1 ile %d arasında, küçükten büyüğe girin. Elle verilen ödülde derece girilmez.", competition.MaxAwardRank),
	competition.ErrAwardPosition:         "Ödülün listedeki sırası geçersiz. Listeyi yenileyin.",
	competition.ErrAwardNotManual:        "Bu ödül derece aralığına bağlı, elle verilmez.",
	competition.ErrTooManyAwards:         fmt.Sprintf("Bir yarışmada arşivdekiler dahil en fazla %d ödül olur.", competition.MaxAwards),
	competition.ErrStaffQueryTooShort:    fmt.Sprintf("Aramak için adın en az %d harfini yazın.", competition.MinStaffQueryRunes),
	competition.ErrStaffQueryTooLong:     fmt.Sprintf("Arama metnini en fazla %d karakter olacak şekilde kısaltın.", competition.MaxStaffQueryRunes),
	competition.ErrStaffNotMember:        "Yalnız SKY LAB hesabı açık olanlar görevli olabilir.",
	competition.ErrStaffNoAccount:        "Bu kişi henüz SKY LAB hesabıyla giriş yapmadı. Bir kez giriş yaptıktan sonra yeniden deneyin.",
	competition.ErrFlagType:              "Bayrağın türü static ya da regex olur.",
	competition.ErrFlag:                  fmt.Sprintf("Bayrağı en fazla %d karakterle, boş bırakmadan yazın.", competition.MaxFlagRunes),
	competition.ErrFlagPattern:           fmt.Sprintf("Bu düzenli ifade okunamıyor, boş metinle de eşleşiyor ya da tekrarları açılınca %d karakteri geçiyor. İfadeyi düzeltin.", competition.MaxPatternSize),
	competition.ErrTooManyFlags:          fmt.Sprintf("Bir görevin en fazla %d bayrağı olur.", competition.MaxFlags),
	competition.ErrHint:                  fmt.Sprintf("İpucunun metni 1–%d karakter, bedeli 0–%d arası tam puan olur; aynı ipucu listede bir kez geçer.", competition.MaxHintRunes, competition.MaxHintCost),
	competition.ErrTooManyHints:          fmt.Sprintf("Bir görevin en fazla %d ipucu olur.", competition.MaxHints),
	competition.ErrCandidateQueryTooLong: fmt.Sprintf("Arama metnini en fazla %d karakter olacak şekilde kısaltın.", competition.MaxCandidateQueryRunes),
}

// errEntrantKind is a new Entrant's kind that is none, or a teamName for a
// person's.
const errEntrantKind competition.InvalidReason = "entrant_kind_invalid"

// competitionError answers the service's errors. A 400 or 409 carries a
// code the panel can branch on.
func competitionError(c fiber.Ctx, err error) error {
	var key *ticket.InvalidError
	var scores *competition.ScoresError
	var teams *competition.TeamImportRefusedError
	var owner *ownerteam.Error
	if ours, err := stageProblem(c, err); ours {
		return err
	}
	if ours, err := resultImportProblem(c, err); ours {
		return err
	}
	switch {
	case isStaffError(err):
		return staffError(c, err)
	case errors.As(err, &owner):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", "owner_team_invalid",
			fiber.Map{"reason": owner.Reason})
	case errors.Is(err, ownerteam.ErrUnavailable):
		return directoryUnavailable(c)
	case errors.Is(err, competition.ErrSeriesNotFound):
		return problemDetailCode(c, fiber.StatusNotFound, "Not Found", "Seri bulunamadı ya da arşivde.", "series_not_found")
	case errors.Is(err, competition.ErrAwardNotFound):
		return problemDetailCode(c, fiber.StatusNotFound, "Not Found", "Ödül bulunamadı ya da arşivde.", "award_not_found")
	case errors.Is(err, competition.ErrAwardPublished):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Ödül ilan edilmiş bir sonuçta yer alıyor, silinemez. Ödülü arşivleyin.", "award_published")
	case errors.Is(err, competition.ErrPeriodNotFound):
		return problemDetailCode(c, fiber.StatusNotFound, "Not Found", "Seride böyle bir dönem yok.", "period_not_found")
	case errors.Is(err, competition.ErrSeriesChanged):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Seri siz düzenlerken değişti. Yeni hâline bakıp yeniden deneyin.", "series_changed")
	case errors.Is(err, competition.ErrPeriodAndSeason):
		return badQuery(c, "season")
	case errors.Is(err, competition.ErrSeriesOwnerMismatch):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Bu etkinlik serinin sahip ekibinin ya da alt ekiplerinden birinin değil.", "series_owner_mismatch")
	case errors.Is(err, competition.ErrSeriesSlugTaken):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Bu adresi başka bir seri kullanıyor. Başka bir adres seçin.", "slug_taken")
	case errors.As(err, &scores):
		return scoresProblem(c, scores)
	case errors.As(err, &teams):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Listede yazılamayan satırlar var; hiçbir takım eklenmedi.",
			"team_import_refused", fiber.Map{"errors": teams.Rows})
	case errors.Is(err, ticket.ErrImportTooLarge), errors.Is(err, ticket.ErrImportTooManyRows), errors.Is(err, ticket.ErrImportEmpty),
		errors.Is(err, ticket.ErrImportUnreadable):
		return importError(c, err)
	case errors.Is(err, fiber.ErrUnauthorized):
		return problemCode(c, fiber.StatusUnauthorized, "Unauthorized", "unauthorized")
	case errors.Is(err, competition.ErrOwnEntrant):
		return problemDetailCode(c, fiber.StatusForbidden, "Forbidden", "nobody writes the score of an entrant they are in", "own_entrant")
	case errors.Is(err, competition.ErrForbidden):
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "forbidden")
	case errors.Is(err, competition.ErrNotFound):
		return problemCode(c, fiber.StatusNotFound, "Not Found", "not_found")
	case errors.Is(err, competition.ErrResultChanged):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Sonuç önizlemeden sonra değişti. Yeni önizlemeyi kontrol edip yeniden ilan edin.", "result_changed")
	case errors.Is(err, competition.ErrStageChanged):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Aşama ya da soruları siz düzenlerken değişti. Yeni hâline bakıp yeniden deneyin.", "stage_changed")
	case errors.Is(err, competition.ErrPredictionsExist):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Bu aşamada puanlanmış ya da sırada bekleyen tahmin var. Ölçü, herkese açık puana giren satırların oranı ve cevap anahtarı değişmez.", "predictions_exist")
	case errors.Is(err, competition.ErrNothingToPublish):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "İlan edilecek yeni bir sonuç yok.", "nothing_to_publish")
	case errors.Is(err, competition.ErrLastStageEmpty):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Son aşamaya henüz kimse geçmedi. Önce geçişi yapın ya da aşamayı kaldırın.", "last_stage_empty")
	case errors.Is(err, competition.ErrSlugTaken):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Bu adresi başka bir yarışma kullanıyor. Başka bir adres seçin.", "slug_taken")
	case errors.Is(err, competition.ErrSlugFixed):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Sonuç ilan edildikten sonra yarışmanın adresi değişmez.", "slug_fixed")
	case errors.Is(err, competition.ErrScoreChanged):
		fields := fiber.Map{}
		var changed *competition.ScoreChangedError
		if errors.As(err, &changed) {
			fields["current"] = changed.Current
		}
		return problemWithFields(c, fiber.StatusConflict, "Conflict", "the score changed since it was read", "score_changed", fields)
	case errors.Is(err, event.ErrCancelled):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Etkinlik iptal edildi. İptal edilmiş etkinliğe yarışma eklenmez, arşivdeki yarışması geri alınmaz.", "event_cancelled")
	case errors.Is(err, competition.ErrPredictsHere):
		return problemDetailCode(c, fiber.StatusForbidden, "Forbidden", "Bu yarışmada yarışıyorsunuz. Gizli puanları sonuç ilan edilince görürsünüz.", "competes_here")
	case errors.Is(err, competition.ErrCompetesHere):
		return problemDetailCode(c, fiber.StatusForbidden, "Forbidden", "Bu yarışmada yarışıyorsunuz. Jürinin verdiği puanları sonuç ilan edilince görürsünüz.", "competes_here")
	case errors.Is(err, competition.ErrJudgesHere):
		return problemDetailCode(c, fiber.StatusForbidden, "Forbidden", "Bu yarışmanın jürisindesiniz. Kuyruğunuzdaki teslimleri puanlayınca ya da onlardan çekilince tablo açılır.", "judges_here")
	case errors.Is(err, competition.ErrStatus):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "the competition's status does not allow this", "competition_status")
	case errors.Is(err, competition.ErrTieChanged):
		var changed *competition.TieChangedError
		aheadOf := []uuid.UUID{}
		if errors.As(err, &changed) {
			aheadOf = changed.AheadOf
		}
		return problemWithFields(c, fiber.StatusConflict, "Conflict", "Eşit olanlar listeniz açıldıktan sonra değişti. Yeni listeyi kontrol edip kararı yeniden verin.", "tie_changed", fiber.Map{"aheadOf": aheadOf})
	case errors.Is(err, competition.ErrIdempotencyConflict):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Bu istek anahtarı başka bir istek için kullanıldı.", "idempotency_conflict")
	case errors.As(err, &key) && key.Code == ticket.CodeRequestKeyTooLong:
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", key.Code)
	case errors.Is(err, competition.ErrNotTied):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Bu yarışmacının derecesini paylaşan başka yarışmacı yok. Sıralamayı yenileyin.", "not_tied")
	case errors.Is(err, competition.ErrEntrantStatus):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Yarışmacının durumu bu işleme uygun değil. Listeyi yenileyin.", "entrant_status")
	case errors.Is(err, competition.ErrEntrantMode):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Bu yarışma bu türde yarışmacı almıyor. Yarışmanın katılım türünü kontrol edin.", "entrant_mode")
	case errors.Is(err, competition.ErrEntrantsExist):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Yarışmacısı olan yarışmanın katılım türü değişmez.", "entrants_exist")
	case errors.Is(err, competition.ErrTeamNameTaken):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Bu yarışmada aynı adda bir takım var. Başka bir ad seçin.", "team_name_taken")
	case errors.Is(err, competition.ErrEntrantTicket):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Yarışmacının bileti etkin değil. Bileti olmadan yarışmaya geri alınamaz.", "entrant_ticket_inactive")
	case errors.Is(err, competition.ErrTicketTaken):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "a ticket already is an entrant of this competition", "ticket_taken")
	case errors.Is(err, competition.ErrConflict):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Yarışma kayıtlarını yenileyip son değişiklikleri kontrol edin.", "competition_conflict")
	case errors.Is(err, competition.ErrReasonRequired):
		return problemDetailCode(c, fiber.StatusBadRequest, "Bad Request", "a reason is required", "reason_required")
	case errors.Is(err, scoring.ErrInvalidPoints):
		return problemDetailCode(c, fiber.StatusBadRequest, "Bad Request", scoring.ErrInvalidPoints.Error(), "invalid_points")
	case errors.Is(err, competition.ErrUnknownEntrant):
		return problemDetailCode(c, fiber.StatusBadRequest, "Bad Request", "not an active entrant of this competition", "unknown_entrant")
	case errors.Is(err, competition.ErrUnknownStage):
		return problemDetailCode(c, fiber.StatusBadRequest, "Bad Request", "not a stage of this competition", "unknown_stage")
	case errors.Is(err, competition.ErrInvalid):
		var reason competition.InvalidReason
		errors.As(err, &reason)
		detail, ok := competitionInputDetails[reason]
		if !ok {
			reason, detail = "invalid_input", "Yarışma bilgilerini kontrol edip tekrar deneyin."
		}
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", detail, "competition_invalid", fiber.Map{"reason": string(reason)})
	default:
		return err
	}
}

// errMissingScoreField is an item of a bulk write without its entrantId or
// points.
var errMissingScoreField = errors.New("handlers: entrantId and points are required")

// scoresProblem answers a refused bulk score write: each refused item in
// errors, with the code a single write of it gets. The answer's own status
// and code are the first of the gravest: 403, then 400, then 409.
func scoresProblem(c fiber.Ctx, refused *competition.ScoresError) error {
	status, code := 0, ""
	graver := func(than int) bool {
		rank := map[int]int{fiber.StatusConflict: 1, fiber.StatusBadRequest: 2, fiber.StatusForbidden: 3}
		return rank[than] > rank[status]
	}
	items := make([]fiber.Map, 0, len(refused.Items))
	for _, item := range refused.Items {
		itemStatus, itemCode := fiber.StatusBadRequest, "invalid_points"
		field := fiber.Map{"index": item.Index}
		switch {
		case errors.Is(item.Err, competition.ErrOwnEntrant):
			itemStatus, itemCode = fiber.StatusForbidden, "own_entrant"
		case errors.Is(item.Err, competition.ErrScoreChanged):
			itemStatus, itemCode = fiber.StatusConflict, "score_changed"
			field["current"] = nil
			var changed *competition.ScoreChangedError
			if errors.As(item.Err, &changed) && changed.Current != nil {
				field["current"] = changed.Current
			}
		case errors.Is(item.Err, errMissingScoreField):
			itemCode = "missing_field"
		case errors.Is(item.Err, competition.ErrDuplicateEntrant):
			itemCode = "duplicate_entrant"
		case errors.Is(item.Err, competition.ErrUnknownEntrant):
			itemCode = "unknown_entrant"
		case errors.Is(item.Err, competition.ErrNotInStage):
			itemCode = "entrant_not_in_stage"
		case errors.Is(item.Err, competition.ErrReasonRequired):
			itemCode = "reason_required"
		}
		field["code"] = itemCode
		if graver(itemStatus) {
			status, code = itemStatus, itemCode
		}
		items = append(items, field)
	}
	titles := map[int]string{fiber.StatusConflict: "Conflict", fiber.StatusBadRequest: "Bad Request", fiber.StatusForbidden: "Forbidden"}
	return problemWithFields(c, status, titles[status], "Hiçbir puan yazılmadı. Reddedilen puanları kontrol edin.", code, fiber.Map{"errors": items})
}

func pathID(c fiber.Ctx, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Params(name))
	return id, err == nil
}

// competitionCreateBody is POST /v1/events/{eventId}/competitions's body.
type competitionCreateBody struct {
	Name        string `json:"name" example:"AGC Hafta 1"`
	Description string `json:"description"`
	EntrantMode string `json:"entrantMode" enums:"individual,team,both" example:"individual"`
	// TeamMin and TeamMax are how many members a team should have, 1-100; 0
	// or absent for no limit.
	TeamMin int `json:"teamMin" example:"2"`
	TeamMax int `json:"teamMax" example:"4"`
} //	@name	CompetitionCreateRequest

// Create is POST /v1/events/{eventId}/competitions.
//
//	@Summary		Yarışma oluştur
//	@Description	Etkinliğe taslak (draft) durumunda bir yarışma ekler; ilk aşaması el ile puanlıdır (manual). name 1–200, description en çok 5000 karakter; entrantMode individual (boşsa da), team ya da both. teamMin ve teamMax bir takımın en az ve en çok üye sayısı (1–100, 0 sınır yok); yalnız ilan önizlemesinde uyarır. Taslak etkinliğe de eklenir, iptal edilmişe eklenmez. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				createCompetition
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			eventId	path		string					true	"Etkinlik"	format(uuid)
//	@Param			body	body		CompetitionCreateRequest	true	"Ad, açıklama, katılımcı türü"
//	@Success		201		{object}	Competition
//	@Failure		400		{object}	openapi.Problem	"eventId (invalid_id) ya da gövde (invalid_body) geçersiz; ad, açıklama ya da entrantMode geçersiz (competition_invalid; reason: name_required, name_too_long, description_too_long, entrant_mode_invalid, team_size_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliğin yarışmalarını yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Etkinlik iptal edilmiş (event_cancelled)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{eventId}/competitions [post]
func (h *CompetitionHandler) Create(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitionError(c, err)
	}
	eventID, ok := pathID(c, "eventId")
	if !ok {
		return badID(c, "eventId")
	}
	var body competitionCreateBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	created, err := h.svc.Create(c.Context(), p, eventID, competition.CreateInput{
		Name: body.Name, Description: body.Description, EntrantMode: body.EntrantMode, TeamMin: body.TeamMin, TeamMax: body.TeamMax,
	})
	if err != nil {
		return competitionError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// competitionCopyBody is POST /v1/events/{eventId}/competitions/copy's body.
type competitionCopyBody struct {
	// ID is the copy's id, which the client makes: a retried request
	// answers the copy it made.
	ID                  uuid.UUID `json:"id"`
	SourceCompetitionID uuid.UUID `json:"sourceCompetitionId"`
	// Name is the copy's name; without it the source's.
	Name *string `json:"name" example:"AGC Hafta 2"`
} //	@name	CompetitionCopyRequest

// Copy is POST /v1/events/{eventId}/competitions/copy.
//
//	@Summary		Yarışmayı bu etkinliğe kopyala
//	@Description	sourceCompetitionId yarışmasından bu etkinliğe taslak (draft) bir yarışma oluşturur. Ad (name verilirse o), açıklama, katılımcı türü, publicResults ve aşamalar (sıra, ad, puanlama ayarları) gelir; yarışmacılar, puanlar, düzeltmeler, ilan edilen sonuçlar, durum ve iptal gerekçesi gelmez. İki etkinliğin de başlangıcı varsa aşama tarihleri aradaki fark kadar kayar (İstanbul saatiyle), yoksa boş gelir. Kaynak aynı etkinlikte, başka etkinlikte ya da başka ekipte olabilir; taslak etkinliğe de kopyalanır. Kopyanın id'sini istemci üretir: aynı id, aynı kaynak ve aynı etkinlikle ikinci istek yeni yarışma oluşturmaz, ilk kopyayı şimdiki hâliyle 200 ile döner. Yetki, hem bu etkinlikte hem kaynağın etkinliğinde: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi. Kaynağı okuyamayan kişi 404 alır.
//	@ID				copyCompetition
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			eventId	path		string					true	"Kopyanın etkinliği"	format(uuid)
//	@Param			body	body		CompetitionCopyRequest	true	"Kopyanın kimliği, kaynak yarışma ve ad"
//	@Success		200		{object}	Competition		"Aynı id ile yapılmış kopya"
//	@Success		201		{object}	Competition		"Kopya oluşturuldu"
//	@Failure		400		{object}	openapi.Problem	"eventId (invalid_id) ya da gövde (invalid_body) geçersiz, id ya da sourceCompetitionId yok (missing_field), ad geçersiz (competition_invalid; reason: name_required, name_too_long)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Bu etkinliğin yarışmalarını yönetme yetkisi yok ya da kişi kaynağı okur ama yönetemez"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da kaynak yarışma yok, arşivde ya da kişi göremiyor"
//	@Failure		409		{object}	openapi.Problem	"Etkinlik iptal edilmiş (event_cancelled) ya da id başka bir yarışmanın (competition_conflict)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{eventId}/competitions/copy [post]
func (h *CompetitionHandler) Copy(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitionError(c, err)
	}
	eventID, ok := pathID(c, "eventId")
	if !ok {
		return badID(c, "eventId")
	}
	var body competitionCopyBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	if body.ID == uuid.Nil || body.SourceCompetitionID == uuid.Nil {
		return problemDetailCode(c, fiber.StatusBadRequest, "Bad Request", "id and sourceCompetitionId are required", "missing_field")
	}
	copied, fresh, err := h.svc.Copy(c.Context(), p, eventID, competition.CopyInput{
		ID: body.ID, SourceID: body.SourceCompetitionID, Name: body.Name,
	})
	if err != nil {
		return competitionError(c, err)
	}
	if !fresh {
		return c.JSON(copied)
	}
	return c.Status(fiber.StatusCreated).JSON(copied)
}

// ListByEvent is GET /v1/events/{eventId}/competitions.
//
//	@Summary		Etkinliğin yarışmalarını listele
//	@Description	Etkinliğin yarışmaları, aşamalarıyla. lifecycle: current (varsayılan) arşivde olmayanlar, inactive yalnız arşivdekiler, all hepsi. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				listEventCompetitions
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId		path		string	true	"Etkinlik"	format(uuid)
//	@Param			lifecycle	query		string	false	"Arşiv görünümü"	Enums(current,inactive,all)	default(current)
//	@Success		200			{array}		Competition
//	@Failure		400			{object}	openapi.Problem	"eventId ya da lifecycle geçersiz"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Etkinliğin yarışmalarını okuma yetkisi yok"
//	@Failure		404			{object}	openapi.Problem	"Etkinlik yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Router			/events/{eventId}/competitions [get]
func (h *CompetitionHandler) ListByEvent(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitionError(c, err)
	}
	eventID, ok := pathID(c, "eventId")
	if !ok {
		return badID(c, "eventId")
	}
	visibility, err := lifecycleVisibility(c)
	if err != nil {
		return badQuery(c, "lifecycle")
	}
	list, err := h.svc.ListByEvent(c.Context(), p, eventID, visibility)
	if err != nil {
		return competitionError(c, err)
	}
	return c.JSON(list)
}

// Mine is GET /v1/competitions/me.
//
//	@Summary		Katıldığım yarışmaları listele
//	@Description	Girişli kişinin biletinin yarışmacı olduğu yarışmalar: yarışma, etkinlik, yarışmacı ve ilan edilmiş sonuç. Hesaba bağlanmış misafir bileti de sayılır. Başlangıcı en geç olan etkinlik önce gelir, tarihsiz olanlar sonda. Taslak ya da arşivdeki yarışma ve etkinlik, çekilmiş ya da çıkarılmış yarışmacı ve iptal edilmiş bilet listelenmez; iptal edilen yarışma cancelled durumuyla listelenir, gerekçesi gelmez. result, sonuç ilan edilene kadar null'dır; ilan edilmemiş puan hiçbir alanda yoktur. teamName bireysel yarışmacıda, startDate ve endDate tarihsiz etkinlikte null'dır. Yanıt saklanmaz (no-store). Yetki: girişli her kişi, yalnız kendi kayıtları; servis hesabı 403 alır.
//	@ID				listMyCompetitions
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}		competition.MyCompetition
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Servis hesabı"
//	@Router			/competitions/me [get]
func (h *CompetitionHandler) Mine(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return competitionError(c, err)
	}
	list, err := h.svc.Mine(c.Context(), p)
	if err != nil {
		return competitionError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(list)
}

// withCompetition runs do for the caller and the :id competition.
func (h *CompetitionHandler) withCompetition(c fiber.Ctx, do func(p authz.Principal, id uuid.UUID) (any, int, error)) error {
	p, err := caller(c)
	if err != nil {
		return competitionError(c, err)
	}
	id, ok := pathID(c, "id")
	if !ok {
		return badID(c, "id")
	}
	out, status, err := do(p, id)
	if err != nil {
		return competitionError(c, err)
	}
	if out == nil {
		return c.SendStatus(status)
	}
	return c.Status(status).JSON(out)
}

// Get is GET /v1/competitions/{id}.
//
//	@Summary		Yarışmayı al
//	@Description	Yarışma, aşamaları ve etkinliğin Owner team'iyle. Arşivdeki yarışma 404. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				getCompetition
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Success		200		{object}	Competition
//	@Failure		400		{object}	openapi.Problem	"id geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Router			/competitions/{id} [get]
func (h *CompetitionHandler) Get(c fiber.Ctx) error {
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		got, err := h.svc.Get(c.Context(), p, id)
		return got, fiber.StatusOK, err
	})
}

// competitionUpdateBody is PATCH /v1/competitions/{id}'s body: what is
// given changes.
type competitionUpdateBody struct {
	Name        *string `json:"name" example:"AGC Hafta 1"`
	Description *string `json:"description"`
	// PublicResults is whether the public pages may show the published
	// result.
	PublicResults *bool `json:"publicResults"`
	// EntrantMode, TeamMin and TeamMax change while the Competition is a
	// draft or open; EntrantMode only without Entrants. A limit of 0 is taken
	// off.
	EntrantMode *string `json:"entrantMode" enums:"individual,team,both" example:"team"`
	TeamMin     *int    `json:"teamMin" example:"2"`
	TeamMax     *int    `json:"teamMax" example:"4"`
	// Slug is the address of the public result; it does not change once a
	// result is published.
	Slug *string `json:"slug" example:"agc-hafta-1"`
} //	@name	CompetitionUpdateRequest

// Update is PATCH /v1/competitions/{id}.
//
//	@Summary		Yarışmayı düzenle
//	@Description	Gövdede verilen alanları değiştirir: name 1–200, description en çok 5000 karakter, publicResults ilan edilen sonucun herkese açık sayfalarda gösterilip gösterilmeyeceği, slug herkese açık sonucun adresi (a-z, rakam ve kısa çizgi, en çok 100 karakter). Slug verilmeden değişen ad, adres core'un eski addan ürettiği ise adresi de yeni addan üretir; ilk ilandan sonra adres hiç değişmez. entrantMode (individual, team, both), teamMin ve teamMax (1–100, 0 sınırı kaldırır) yalnız draft ve open durumunda değişir (409 competition_status); yarışmacı varken, çekilen ve diskalifiye edilen dahil, entrantMode değişmez (409 entrants_exist). İptal edilmiş yarışma değişmez (409 competition_status). Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				updateCompetition
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Param			body	body		CompetitionUpdateRequest	true	"Değişecek alanlar"
//	@Success		200		{object}	Competition
//	@Failure		400		{object}	openapi.Problem	"id (invalid_id) ya da gövde (invalid_body) geçersiz; ad, açıklama, katılım türü, takım sınırı ya da adres geçersiz (competition_invalid; reason: name_required, name_too_long, description_too_long, entrant_mode_invalid, team_size_invalid, slug_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Yarışma iptal edilmiş ya da durumu katılım türünün ve takım sınırının değişmesine izin vermiyor (competition_status), yarışmacı varken katılım türü değişmez (entrants_exist), adresi başka bir yarışma kullanıyor (slug_taken) ya da sonuç ilan edildiği için adres değişmez (slug_fixed)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id} [patch]
func (h *CompetitionHandler) Update(c fiber.Ctx) error {
	var body competitionUpdateBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		got, err := h.svc.Update(c.Context(), p, id, competition.UpdateInput{
			Name: body.Name, Description: body.Description, PublicResults: body.PublicResults, Slug: body.Slug,
			EntrantMode: body.EntrantMode, TeamMin: body.TeamMin, TeamMax: body.TeamMax,
		})
		return got, fiber.StatusOK, err
	})
}

// reasonBody is the body of a cancellation, of a score's revocation and of an
// Entrant's status change.
type reasonBody struct {
	Reason string `json:"reason" example:"Etkinlik ertelendi"`
} //	@name	CompetitionReasonRequest

// Transition answers POST /v1/competitions/:id/{open,start,close,reopen,cancel}.
func (h *CompetitionHandler) Transition(action string) fiber.Handler {
	return func(c fiber.Ctx) error {
		var body reasonBody
		if action == "cancel" {
			if err := c.Bind().Body(&body); err != nil {
				return badBody(c)
			}
		}
		return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
			var got competition.Competition
			var err error
			ctx := c.Context()
			switch action {
			case "open":
				got, err = h.svc.Open(ctx, p, id)
			case "start":
				got, err = h.svc.Start(ctx, p, id)
			case "close":
				got, err = h.svc.Close(ctx, p, id)
			case "reopen":
				got, err = h.svc.Reopen(ctx, p, id)
			case "cancel":
				got, err = h.svc.Cancel(ctx, p, id, body.Reason)
			default:
				return nil, 0, competition.ErrNotFound
			}
			return got, fiber.StatusOK, err
		})
	}
}

// OpenCompetition is POST /v1/competitions/{id}/open: Transition("open") under
// its own name, for the document.
//
//	@Summary		Yarışmayı aç
//	@Description	Durum geçişi: draft → open. Başka durumdaki yarışma 409 competition_status; arşivdeki 404. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				openCompetition
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Success		200		{object}	Competition
//	@Failure		400		{object}	openapi.Problem	"id geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Yarışmanın durumu bu geçişe izin vermiyor (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/open [post]
func (h *CompetitionHandler) OpenCompetition(c fiber.Ctx) error { return h.Transition("open")(c) }

// StartCompetition is POST /v1/competitions/{id}/start: Transition("start") under
// its own name, for the document.
//
//	@Summary		Yarışmayı başlat
//	@Description	Durum geçişi: draft ya da open → running. Başka durumdaki yarışma 409 competition_status; arşivdeki 404. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				startCompetition
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Success		200		{object}	Competition
//	@Failure		400		{object}	openapi.Problem	"id geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Yarışmanın durumu bu geçişe izin vermiyor (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/start [post]
func (h *CompetitionHandler) StartCompetition(c fiber.Ctx) error { return h.Transition("start")(c) }

// CloseCompetition is POST /v1/competitions/{id}/close: Transition("close") under
// its own name, for the document.
//
//	@Summary		Yarışmayı kapat
//	@Description	Durum geçişi: draft, open ya da running → closed. Kapalı yarışmaya puan yazılmaya devam eder (sonuçlar çoğu zaman etkinlikten sonra girilir); katılımcı eklenmez. Başka durumdaki yarışma 409 competition_status; arşivdeki 404. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				closeCompetition
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Success		200		{object}	Competition
//	@Failure		400		{object}	openapi.Problem	"id geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Yarışmanın durumu bu geçişe izin vermiyor (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/close [post]
func (h *CompetitionHandler) CloseCompetition(c fiber.Ctx) error { return h.Transition("close")(c) }

// ReopenCompetition is POST /v1/competitions/{id}/reopen: Transition("reopen") under
// its own name, for the document.
//
//	@Summary		Yarışmayı yeniden aç
//	@Description	Durum geçişi: closed → running (unutulan bir katılımcıyı eklemek için). Başka durumdaki yarışma 409 competition_status; arşivdeki 404. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				reopenCompetition
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Success		200		{object}	Competition
//	@Failure		400		{object}	openapi.Problem	"id geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Yarışmanın durumu bu geçişe izin vermiyor (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/reopen [post]
func (h *CompetitionHandler) ReopenCompetition(c fiber.Ctx) error { return h.Transition("reopen")(c) }

// CancelCompetition is POST /v1/competitions/{id}/cancel: Transition("cancel")
// under its own name, for the document.
//
//	@Summary		Yarışmayı iptal et
//	@Description	Durum geçişi: draft, open, running ya da closed → cancelled; kesindir, geri alınmaz. Neden zorunlu (boşsa 400 reason_required), en çok 1000 karakter; cancelReason'da görünür. İptal edilmiş yarışma 409 competition_status; arşivdeki 404. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				cancelCompetition
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Param			body	body		CompetitionReasonRequest	true	"İptal nedeni"
//	@Success		200		{object}	Competition
//	@Failure		400		{object}	openapi.Problem	"id ya da gövde geçersiz, neden yok (reason_required) ya da çok uzun (competition_invalid; reason: reason_too_long)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Yarışma zaten iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/cancel [post]
func (h *CompetitionHandler) CancelCompetition(c fiber.Ctx) error { return h.Transition("cancel")(c) }

// Archive is POST /v1/competitions/{id}/archive.
//
//	@Summary		Yarışmayı arşivle
//	@Description	Yarışmayı arşive kaldırır: okumalarda görünmez, durumu korunur, restore ile geri gelir. Zaten arşivdeyse de 204. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil) ya da Ortak düzenleyici kişi; üyelere açık ekip ayarı yetmez.
//	@ID				archiveCompetition
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Success		204	"Arşivlendi"
//	@Failure		400	{object}	openapi.Problem	"id geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Arşivleme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Yarışma ya da etkinliği yok, ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/archive [post]
func (h *CompetitionHandler) Archive(c fiber.Ctx) error {
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		return nil, fiber.StatusNoContent, h.svc.Archive(c.Context(), p, id)
	})
}

// Restore is POST /v1/competitions/{id}/restore.
//
//	@Summary		Yarışmayı arşivden geri al
//	@Description	Arşivdeki yarışmayı geri getirir; arşivde değilse de 200. İptal edilmiş etkinliğin yarışması, kendisi de iptal edilmemişse geri getirilmez; iptal geri alınınca getirilir. Yanıt güncel yarışmadır. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil) ya da Ortak düzenleyici kişi; üyelere açık ekip ayarı yetmez.
//	@ID				restoreCompetition
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Success		200		{object}	Competition
//	@Failure		400		{object}	openapi.Problem	"id geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Geri alma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Yarışma ya da etkinliği yok, ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Yarışma arşivde, etkinliği iptal edilmiş ve kendisi iptal edilmemiş (event_cancelled)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/restore [post]
func (h *CompetitionHandler) Restore(c fiber.Ctx) error {
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		got, err := h.svc.Restore(c.Context(), p, id)
		return got, fiber.StatusOK, err
	})
}

// History is GET /v1/competitions/{id}/history.
//
//	@Summary		Yarışmanın geçmişini listele
//	@Description	Yarışmayı kim, ne zaman ve hangi yetkiyle (basis) oluşturdu, düzenledi, durumunu değiştirdi, arşivledi ya da geri aldı; en yenisi önce. kind: created, copied_from (etkinlikle ya da tek başına kopyalandı; data.competitionId ve data.eventId kaynağı), updated (data.fields değişen alanların adları, değerleri değil), status (data.from, data.to, iptalde data.reason; etkinliğin iptaliyle ya da iptalinin geri alınmasıyla değiştiyse data.withEvent true), archived, restored, entrant_status (yarışmacı çekildi, diskalifiye edildi ya da geri alındı; data.entrantId, data.from, data.to, data.reason), member_joined ve member_left (takıma üye eklendi ya da çıkarıldı; data.entrantId, data.ticketId, varsa data.reason), entrant_renamed (takımın adı değişti; data.entrantId, varsa data.reason), published (sonuç ilan edildi; data.version, varsa data.reason), name_hidden (ilan edilen sonuçtan bir ad kaldırıldı; data.entrantId, data.reason, takımın tek üyesinin adıysa data.ticketId), series_attached ve series_detached (seriye bağlandı ya da seriden ayrıldı; data.seriesId), staff_granted ve staff_revoked (görevli atandı ya da geri alındı; personName kişinin bugünkü adı, data.staffId), judge_assigned ve judge_revoked (jüriye atandı ya da jüriden çıkarıldı; personName, data.judgeId), judge_recused (jüri üyesi bir yarışmacıyı değerlendirmekten çekildi; basis judge, data.judgeId, data.entrantId), judge_rescored (jüri üyesi verdiği puanı değiştirdi, puanın kendisi yazılmaz; basis judge, data.judgeId, data.stageId, data.entrantId, data.version), judge_scores_excluded ve judge_scores_restored (çıkarılan jüri üyesinin puanları sayılmaz yapıldı ya da yeniden sayıldı; personName, data.judgeId), results_imported ve import_reverted (dış sonuçlar içe aktarıldı ya da o aktarma geri alındı; data.importId, data.stageId, data.rows satır sayısı, geri almada data.reason), emails_exported (sıralama e-postalarla indirildi; data.rows adres sayısı), submission_sent (düzenleyici yarışmacı adına teslim etti; data.stageId, data.entrantId, data.version), submission_status (yarışmacının teslimine karar verildi; data.stageId, data.entrantId, data.version, data.from, data.to), submission_removed (düzenleyici bir teslim sürümünün içeriğini kaldırdı; data.stageId, data.entrantId, data.version). Yeni türler eklenebilir. Puanlar burada değil, defterdedir (entries). actorName kişinin bugünkü adıdır; hesabı silinmişse 'Silinmiş kullanıcı' ve actorId gelmez. Etkinlikle birlikte gelen değişikliklerde basis yoktur. Kayıt bu uçla birlikte başladı: daha eski değişiklikler listede yoktur. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				listCompetitionHistory
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Success		200		{array}		competition.HistoryEvent	"Geçmiş, en yenisi önce. submission_ ile başlayan satırlar ve judge_assigned ile judge_revoked dışında judge_ ile başlayanlar, yarışmanın kendisinde yarışan düzenleyiciye gelmez"
//	@Failure		400		{object}	openapi.Problem	"id geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Router			/competitions/{id}/history [get]
func (h *CompetitionHandler) History(c fiber.Ctx) error {
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		list, err := h.svc.History(c.Context(), p, id)
		return list, fiber.StatusOK, err
	})
}

// entrantsBody is POST /v1/competitions/{id}/entrants's body.
type entrantsBody struct {
	// Kind is individual (the default, one Entrant per Ticket) or team (one
	// Entrant of all the Tickets, with TeamName).
	Kind      string      `json:"kind" enums:"individual,team" example:"team"`
	TeamName  string      `json:"teamName" example:"Kediler"`
	TicketIDs []uuid.UUID `json:"ticketIds"`
} //	@name	CompetitionEntrantsRequest

// AddEntrants is POST /v1/competitions/{id}/entrants.
//
//	@Summary		Katılımcı ekle
//	@Description	Etkinliğin etkin biletlerinin her biri için bir bireysel katılımcı ekler; ya hepsi ya hiçbiri. kind team ise biletlerin hepsi teamName adlı tek takım olur: ad 1–100 karakter, büyük/küçük harf ve İ/I/ı/i ayrılmadan yarışmada tekil (409 team_name_taken). Yarışmanın entrantMode değeri türü almalı (409 entrant_mode). Bir istekte 1–500 bilet, tekrar ve boş id yok; her bilet yarışmanın etkinliğinin olmalı (400). Bir bilet zaten bir katılımcıdaysa 409 ticket_taken. Yarışma draft, open ya da running olmalı (409 competition_status). Yanıt eklenen katılımcılardır, biletlerin sırasıyla. Hesabı silinmiş (ya da silinmekte olan) kişinin ve adı silinmiş misafirin bileti eklenmez (ticket_invalid). Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				addCompetitionEntrants
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Param			body	body		CompetitionEntrantsRequest	true	"Eklenecek biletler"
//	@Success		201		{array}		competition.Entrant
//	@Failure		400		{object}	openapi.Problem	"id (invalid_id) ya da gövde (invalid_body) geçersiz; bilet listesi geçersiz (competition_invalid; reason: ticket_list_empty, too_many_tickets, ticket_id_required, duplicate_ticket, ticket_invalid; takımda ayrıca team_name_required, team_name_too_long, team_name_invalid; tür geçersizse ya da bireysel eklemede teamName varsa entrant_kind_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Yarışmanın durumu izin vermiyor (competition_status), bilet zaten katılımcı (ticket_taken), yarışma bu türü almıyor (entrant_mode) ya da takım adı kullanılıyor (team_name_taken)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/entrants [post]
func (h *CompetitionHandler) AddEntrants(c fiber.Ctx) error {
	var body entrantsBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		if body.Kind == competition.KindTeam {
			team, err := h.svc.AddTeam(c.Context(), p, id, body.TeamName, body.TicketIDs)
			return []competition.Entrant{team}, fiber.StatusCreated, err
		}
		if body.Kind != "" && body.Kind != competition.KindIndividual || body.TeamName != "" {
			return nil, 0, errEntrantKind
		}
		added, err := h.svc.AddEntrants(c.Context(), p, id, body.TicketIDs)
		return added, fiber.StatusCreated, err
	})
}

// entrantBody is PATCH /v1/competitions/{id}/entrants/{entrantId}'s body: what
// is given changes.
type entrantBody struct {
	TeamName        *string     `json:"teamName" example:"Kediler"`
	AddTicketIDs    []uuid.UUID `json:"addTicketIds"`
	RemoveTicketIDs []uuid.UUID `json:"removeTicketIds"`
	Reason          string      `json:"reason" example:"Takım değiştirdi"`
} //	@name	CompetitionEntrantUpdateRequest

// ChangeEntrant is PATCH /v1/competitions/{id}/entrants/{entrantId}.
//
//	@Summary		Takımı düzenle
//	@Description	Takımın adını değiştirir, üye ekler ve çıkarır; hepsi birlikte ya da hiçbiri. Yalnız takım yarışmacısında (bireyselde entrant_not_team). Çıkarılan bilet başka bir yarışmacıya eklenebilir; takımın puanı takımda kalır. Takımda en az bir üye kalır (team_empty); son üye ancak takım çekildikten (withdraw) sonra çıkarılır, bileti başka takıma eklenebilir. Her giriş, çıkış ve ad değişikliği geçmişe yazılır ve silinmez (member_joined, member_left, entrant_renamed); reason isteğe bağlı, en çok 1000 karakter. Üyeler yarışma draft, open ya da running iken, ad iptal edilmemiş yarışmada değişir (409 competition_status). Çekilmiş ya da diskalifiye edilmiş takım da düzenlenir. Kimse üyesi olduğu takımı düzenleyemez, kendini var olan bir takıma ekleyemez (403 own_entrant). Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				updateCompetitionEntrant
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id			path		string							true	"Yarışma"	format(uuid)
//	@Param			entrantId	path		string							true	"Takım"	format(uuid)
//	@Param			body		body		CompetitionEntrantUpdateRequest	true	"Değişecek alanlar"
//	@Success		200		{object}	competition.Entrant
//	@Failure		400		{object}	openapi.Problem	"id, entrantId (invalid_id) ya da gövde (invalid_body) geçersiz; ad ya da bilet listesi geçersiz (competition_invalid; reason: team_name_required, team_name_too_long, team_name_invalid, team_empty, entrant_not_team, ticket_not_member, too_many_tickets, ticket_id_required, duplicate_ticket, ticket_invalid, reason_too_long)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok ya da kişi takımın üyesi (own_entrant)"
//	@Failure		404		{object}	openapi.Problem	"Yarışma, etkinliği ya da yarışmacı yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Yarışmanın durumu izin vermiyor (competition_status), bilet zaten bir yarışmacıda (ticket_taken) ya da takım adı kullanılıyor (team_name_taken)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/entrants/{entrantId} [patch]
func (h *CompetitionHandler) ChangeEntrant(c fiber.Ctx) error {
	entrantID, ok := pathID(c, "entrantId")
	if !ok {
		return badID(c, "entrantId")
	}
	var body entrantBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		team, err := h.svc.ChangeTeam(c.Context(), p, id, entrantID, competition.TeamInput{
			Name: body.TeamName, AddTicketIDs: body.AddTicketIDs, RemoveTicketIDs: body.RemoveTicketIDs, Reason: body.Reason,
		})
		return team, fiber.StatusOK, err
	})
}

// teamImportBody is POST /v1/competitions/{id}/entrants/import's body.
type teamImportBody struct {
	// Text is the list: a CSV file's text or rows pasted from a spreadsheet,
	// the column names first.
	Text string `json:"text" example:"takim,eposta"`
} //	@name	CompetitionTeamImportRequest

// ImportEntrants is POST /v1/competitions/{id}/entrants/import?dryRun=true.
//
//	@Summary		Takımları listeden ekle
//	@Description	CSV dosyasının metnindeki ya da hesap tablosundan yapıştırılan satırlardaki takımları ekler. İlk satır sütun adlarıdır: takim ile ticketId ya da eposta (ikisi de varsa ticketId okunur); öteki sütunlar okunmaz. Her satır bir üyedir; adı aynı olan satırlar (büyük/küçük harf ve İ/I/ı/i ayrılmaz) tek takım olur. E-posta (hesabın okul e-postası da) yalnız bu etkinliğin etkin biletleriyle eşleşir ve hiçbir yanıtta dönmez. dryRun=true hiçbir şey yazmaz: kurulacak takımları (teams) ve hatalı satırları (errors: line, code) döner. dryRun olmadan tek hatalı satır bütün listeyi durdurur (400 team_import_refused; errors). Satır kodları: team_name_required, team_name_too_long, team_name_invalid, team_name_taken (yarışmada bu adda takım var; liste var olan takıma üye eklemez), ticket_invalid (etkinliğin etkin bileti değil ya da e-postanın bileti yok), email_ambiguous (e-postanın birden çok bileti var), ticket_taken (bilet zaten bir yarışmacıda), duplicate_ticket (bilet listede daha önce geçti). En çok 2 MB ve 1000 satır. Core listeyi saklamaz. Yarışma draft, open ya da running olmalı. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				importCompetitionEntrants
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string							true	"Yarışma"	format(uuid)
//	@Param			dryRun	query		string							false	"Yalnız önizle, yazma"	Enums(true,false)
//	@Param			body	body		CompetitionTeamImportRequest	true	"Liste"
//	@Success		200		{object}	competition.TeamImport	"Önizleme (dryRun=true)"
//	@Success		201		{object}	competition.TeamImport	"Takımlar eklendi"
//	@Failure		400		{object}	openapi.Problem	"id (invalid_id), dryRun (invalid_query) ya da gövde (invalid_body) geçersiz; sütunlar eksik (competition_invalid; reason: import_columns_missing), listede satır yok (import_empty), liste okunamadı (import_unreadable) ya da hatalı satır var (team_import_refused; errors)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Yarışma ya da etkinliği yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Yarışmanın durumu izin vermiyor (competition_status), yarışma takım almıyor (entrant_mode) ya da liste yazılırken bir bilet ya da ad başkasına geçti (ticket_taken, team_name_taken)"
//	@Failure		413		{object}	openapi.Problem	"Liste 2 MB'tan (import_too_large, maxBytes) ya da 1000 satırdan uzun (import_too_many_rows, maxRows); gövde 4 MiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/entrants/import [post]
func (h *CompetitionHandler) ImportEntrants(c fiber.Ctx) error {
	raw := c.Query("dryRun")
	if raw != "" && raw != "true" && raw != "false" {
		return badQuery(c, "dryRun")
	}
	var body teamImportBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		dryRun, status := raw == "true", fiber.StatusCreated
		if dryRun {
			status = fiber.StatusOK
		}
		out, err := h.svc.ImportTeams(c.Context(), p, id, body.Text, dryRun)
		return out, status, err
	})
}

// entrantsFromAttendanceBody is POST
// /v1/competitions/{id}/entrants/from-attendance's body.
type entrantsFromAttendanceBody struct {
	// Scope is checked_in (the Tickets that came: a check-in at a live
	// Session, or a Venue entry on an Event with no live Session) or all.
	Scope string `json:"scope" validate:"required" enums:"checked_in,all" example:"checked_in"`
} //	@name	CompetitionEntrantsFromAttendanceRequest

// AddEntrantsFromAttendance is POST
// /v1/competitions/{id}/entrants/from-attendance.
//
//	@Summary		Gelenleri yarışmacı yap
//	@Description	Etkinliğin etkin biletlerinden yarışmacı olmayanların her biri için bir bireysel yarışmacı ekler, misafirler dahil. scope checked_in: gelenler, yani canlı (iptal edilmemiş, arşivde olmayan) bir oturumda yoklaması olan biletler; etkinliğin canlı oturumu yoksa kapıda alana giriş kaydı olanlar (sertifika kuralının ölçüsü). Canlı oturumu olan etkinlikte yalnız alana giriş yetmez. all: hepsi. İki kapsamda da bileti zaten bir yarışmacıda olan (çekilen ve diskalifiye edilen dahil) ile hesabı silinen kişinin bileti eklenmez, skipped'te sayılır; istek güvenle tekrarlanır. added yeni yarışmacılardır, biletlerin sırasıyla; eklenecek bilet yoksa boş. Hepsi tek işlemde yazılır. Yalnız takım alan yarışmada 409 entrant_mode. Yarışma draft, open ya da running olmalı (409 competition_status). Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				addCompetitionEntrantsFromAttendance
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string										true	"Yarışma"	format(uuid)
//	@Param			body	body		CompetitionEntrantsFromAttendanceRequest	true	"Kimlerin ekleneceği"
//	@Success		200		{object}	competition.AttendanceEntrants
//	@Failure		400		{object}	openapi.Problem	"id (invalid_id), gövde (invalid_body) ya da scope geçersiz (competition_invalid; reason: attendance_scope_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Yarışmanın durumu izin vermiyor (competition_status) ya da yarışma yalnız takım alıyor (entrant_mode)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/entrants/from-attendance [post]
func (h *CompetitionHandler) AddEntrantsFromAttendance(c fiber.Ctx) error {
	var body entrantsFromAttendanceBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		got, err := h.svc.AddEntrantsFromAttendance(c.Context(), p, id, competition.AttendanceScope(body.Scope))
		return got, fiber.StatusOK, err
	})
}

// Entrants is GET /v1/competitions/{id}/entrants.
//
//	@Summary		Katılımcıları listele
//	@Description	Yarışmanın katılımcıları, en eskisi önce, üyelerinin bugünkü adlarıyla (hesabı silinen kişi 'Silinmiş kullanıcı'); çekilen ve diskalifiye edilenler dahil. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi. Panel katılımcıları sıralamadan (leaderboard) ve aday listesinden okur; bu liste (çekilen ve diskalifiye edilenler dahil) API kullanıcıları içindir, bugün çağıran istemci yok.
//	@ID				listCompetitionEntrants
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Success		200		{array}		competition.Entrant
//	@Failure		400		{object}	openapi.Problem	"id geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Router			/competitions/{id}/entrants [get]
func (h *CompetitionHandler) Entrants(c fiber.Ctx) error {
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		list, err := h.svc.Entrants(c.Context(), p, id)
		return list, fiber.StatusOK, err
	})
}

// WithdrawEntrant is POST
// /v1/competitions/{id}/entrants/{entrantId}/withdraw.
//
//	@Summary		Yarışmacıyı çek
//	@Description	Etkin bir yarışmacıyı yarışmadan çeker (withdrawn): sıralamada ve kişinin kendi yarışma listesinde görünmez, puan defteri durur, reinstate ile döner. Neden zorunlu (reason_required), en çok 1000 karakter; geçmişe yazılır. Kimse üyesi olduğu yarışmacının durumunu değiştiremez (403 own_entrant). Yarışma iptal edilmişse 409 competition_status. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				withdrawCompetitionEntrant
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id			path		string						true	"Yarışma"	format(uuid)
//	@Param			entrantId	path		string						true	"Yarışmacı"	format(uuid)
//	@Param			body		body		CompetitionReasonRequest	true	"Çekilme nedeni"
//	@Success		200		{object}	competition.Entrant
//	@Failure		400		{object}	openapi.Problem	"id, entrantId (invalid_id) ya da gövde (invalid_body) geçersiz, neden yok (reason_required) ya da çok uzun (competition_invalid; reason: reason_too_long)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok ya da kişi yarışmacının üyesi (own_entrant)"
//	@Failure		404		{object}	openapi.Problem	"Yarışma, etkinliği ya da yarışmacı yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Yarışmacının durumu izin vermiyor (entrant_status) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/entrants/{entrantId}/withdraw [post]
func (h *CompetitionHandler) WithdrawEntrant(c fiber.Ctx) error {
	return h.changeEntrant(c, h.svc.Withdraw)
}

// DisqualifyEntrant is POST
// /v1/competitions/{id}/entrants/{entrantId}/disqualify.
//
//	@Summary		Yarışmacıyı diskalifiye et
//	@Description	Etkin ya da çekilmiş bir yarışmacıyı diskalifiye eder (disqualified): sıralamada ve kişinin kendi yarışma listesinde görünmez, puan defteri durur, reinstate ile döner. Neden zorunlu (reason_required), en çok 1000 karakter; geçmişe yazılır. Kimse üyesi olduğu yarışmacının durumunu değiştiremez (403 own_entrant). Yarışma iptal edilmişse 409 competition_status. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				disqualifyCompetitionEntrant
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id			path		string						true	"Yarışma"	format(uuid)
//	@Param			entrantId	path		string						true	"Yarışmacı"	format(uuid)
//	@Param			body		body		CompetitionReasonRequest	true	"Diskalifiye nedeni"
//	@Success		200		{object}	competition.Entrant
//	@Failure		400		{object}	openapi.Problem	"id, entrantId (invalid_id) ya da gövde (invalid_body) geçersiz, neden yok (reason_required) ya da çok uzun (competition_invalid; reason: reason_too_long)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok ya da kişi yarışmacının üyesi (own_entrant)"
//	@Failure		404		{object}	openapi.Problem	"Yarışma, etkinliği ya da yarışmacı yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Yarışmacının durumu izin vermiyor (entrant_status) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/entrants/{entrantId}/disqualify [post]
func (h *CompetitionHandler) DisqualifyEntrant(c fiber.Ctx) error {
	return h.changeEntrant(c, h.svc.Disqualify)
}

// ReinstateEntrant is POST
// /v1/competitions/{id}/entrants/{entrantId}/reinstate.
//
//	@Summary		Yarışmacıyı geri al
//	@Description	Çekilmiş ya da diskalifiye edilmiş yarışmacıyı etkin yapar; puanlarıyla sıralamaya döner. Bu arada bileti iptal edilmişse 409 entrant_ticket_inactive. Neden zorunlu (reason_required), en çok 1000 karakter; geçmişe yazılır. Kimse üyesi olduğu yarışmacının durumunu değiştiremez (403 own_entrant). Yarışma iptal edilmişse 409 competition_status. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				reinstateCompetitionEntrant
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id			path		string						true	"Yarışma"	format(uuid)
//	@Param			entrantId	path		string						true	"Yarışmacı"	format(uuid)
//	@Param			body		body		CompetitionReasonRequest	true	"Geri alma nedeni"
//	@Success		200		{object}	competition.Entrant
//	@Failure		400		{object}	openapi.Problem	"id, entrantId (invalid_id) ya da gövde (invalid_body) geçersiz, neden yok (reason_required), çok uzun ya da takımın üyesi yok (competition_invalid; reason: reason_too_long, team_empty)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok ya da kişi yarışmacının üyesi (own_entrant)"
//	@Failure		404		{object}	openapi.Problem	"Yarışma, etkinliği ya da yarışmacı yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Yarışmacının durumu izin vermiyor (entrant_status), bileti etkin değil (entrant_ticket_inactive) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/entrants/{entrantId}/reinstate [post]
func (h *CompetitionHandler) ReinstateEntrant(c fiber.Ctx) error {
	return h.changeEntrant(c, h.svc.Reinstate)
}

// changeEntrant answers an Entrant's status change with the reason in the
// body.
func (h *CompetitionHandler) changeEntrant(c fiber.Ctx, change func(ctx context.Context, p authz.Principal, id, entrantID uuid.UUID, reason string) (competition.Entrant, error)) error {
	entrantID, ok := pathID(c, "entrantId")
	if !ok {
		return badID(c, "entrantId")
	}
	var body reasonBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		entrant, err := change(c.Context(), p, id, entrantID, body.Reason)
		return entrant, fiber.StatusOK, err
	})
}

// EntrantCandidates answers GET
// /v1/competitions/{id}/entrant-candidates?q=&checkedIn=true|false: the
// Event's Tickets an organizer may add, by name, without contact details.
//
//	@Summary		Eklenebilecek biletleri listele
//	@Description	Etkinliğin katılımcı olarak eklenebilecek biletleri, en eskisi önce: yalnız ad, bilet türü, yoklama ve zaten katılımcı olup olmadığı; e-posta, telefon ya da form yanıtı yok. Hesabı silinmiş (ya da silinmekte olan) kişinin ve adı silinmiş misafirin bileti listede yoktur. q adın bir parçası (büyük/küçük harf ayrılmaz, en çok 100 karakter), checkedIn gelen/gelmeyen: canlı bir oturumda yoklaması olan, etkinliğin canlı oturumu yoksa alana girişi olan gelmiştir. Okuma değil yönetme yetkisi ister (liste eklemek içindir). Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				listCompetitionEntrantCandidates
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id			path		string	true	"Yarışma"	format(uuid)
//	@Param			q			query		string	false	"Adın bir parçası, en çok 100 karakter"
//	@Param			checkedIn	query		string	false	"Yalnız gelenler (true) ya da gelmeyenler (false)"	Enums(true,false)
//	@Success		200			{array}		competition.Candidate
//	@Failure		400			{object}	openapi.Problem	"id (invalid_id) ya da checkedIn (invalid_query) geçersiz; q 100 karakterden uzun (competition_invalid; reason: candidate_query_too_long)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok"
//	@Failure		404			{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Router			/competitions/{id}/entrant-candidates [get]
func (h *CompetitionHandler) EntrantCandidates(c fiber.Ctx) error {
	filter := competition.CandidateFilter{Query: c.Query("q")}
	if raw := c.Query("checkedIn"); raw != "" {
		if raw != "true" && raw != "false" {
			return badQuery(c, "checkedIn")
		}
		checkedIn := raw == "true"
		filter.CheckedIn = &checkedIn
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		list, err := h.svc.EntrantCandidates(c.Context(), p, id, filter)
		return list, fiber.StatusOK, err
	})
}

// scoreBody is POST /v1/competitions/{id}/scores's body. Points is a JSON
// number with at most three decimals.
type scoreBody struct {
	EntrantID  uuid.UUID       `json:"entrantId"`
	StageID    *uuid.UUID      `json:"stageId"`
	ReplacesID *uuid.UUID      `json:"replacesId"`
	Points     *scoring.Points `json:"points" swaggertype:"number" example:"50.5"`
	Reason     string          `json:"reason"`
} //	@name	CompetitionScoreRequest

// SetScore is POST /v1/competitions/{id}/scores.
//
//	@Summary		Puan yaz
//	@Description	Katılımcının bir aşamadaki el ile puanını deftere yazar (stageId yoksa ilk aşama). points en çok üç ondalıklı sayı, ±1000000000 içinde (invalid_points). replacesId kişinin gördüğü canlı puandır: verilirse o satır reason ile geri çekilir ve yenisi yazılır (neden yoksa 400 reason_required). Canlı puan replacesId değilse, ya da replacesId yokken canlı puan var ve reason verilmemişse hiçbir şey yazılmaz: 409 score_changed, current alanında canlı puan (yoksa null). Kimse üyesi olduğu katılımcının puanını yazamaz (403 own_entrant). Yarışma iptal edilmişse 409 competition_status; kapalı yarışmaya yazılır. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				setCompetitionScore
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Param			body	body		CompetitionScoreRequest	true	"Katılımcı, puan, düzeltilen satır ve neden"
//	@Success		201		{object}	CompetitionEntry
//	@Failure		400		{object}	openapi.Problem	"id geçersiz, gövde puan değil (invalid_body), entrantId ya da points yok (missing_field), puan geçersiz (invalid_points), katılımcı etkin değil (unknown_entrant), aşama yarışmanın değil (unknown_stage), neden yok (reason_required), aşama el ile puan almıyor ya da neden çok uzun (competition_invalid; reason: stage_not_manual, reason_too_long)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok ya da kişi katılımcının üyesi (own_entrant)"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Canlı puan değişmiş (score_changed; current: canlı puan), yarışma iptal edilmiş (competition_status) ya da aynı anda yazılan başka puan (competition_conflict)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/scores [post]
func (h *CompetitionHandler) SetScore(c fiber.Ctx) error {
	var body scoreBody
	if err := c.Bind().Body(&body); err != nil {
		if errors.Is(err, scoring.ErrInvalidPoints) {
			return competitionError(c, scoring.ErrInvalidPoints)
		}
		return problemDetailCode(c, fiber.StatusBadRequest, "Bad Request", "the body is not a score", "invalid_body")
	}
	if body.Points == nil || body.EntrantID == uuid.Nil {
		return problemDetailCode(c, fiber.StatusBadRequest, "Bad Request", "entrantId and points are required", "missing_field")
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		entry, err := h.svc.SetScore(c.Context(), p, id, competition.ScoreInput{
			EntrantID: body.EntrantID, StageID: body.StageID, ReplacesID: body.ReplacesID, Points: *body.Points, Reason: body.Reason,
		})
		return entry, fiber.StatusCreated, err
	})
}

// scoresBody is POST /v1/competitions/{id}/scores/bulk's body. Points is
// read per item, so that a bad one is answered with its index.
type scoresBody struct {
	Items []struct {
		EntrantID  uuid.UUID       `json:"entrantId"`
		Points     json.RawMessage `json:"points"`
		ReplacesID *uuid.UUID      `json:"replacesId"`
	} `json:"items"`
	StageID *uuid.UUID `json:"stageId"`
	Reason  string     `json:"reason"`
}

// competitionScoresRequest is scoresBody for the document.
type competitionScoresRequest struct {
	Items []competitionScoresItem `json:"items" validate:"required" minItems:"1" maxItems:"500"`
	// StageID is the Stage the scores are of; the first one without it.
	StageID *uuid.UUID `json:"stageId"`
	// Reason is the corrections' reason, for every item with replacesId;
	// required when there is one.
	Reason string `json:"reason" maxLength:"1000" example:"Son soru yeniden okundu"`
} //	@name	CompetitionScoresRequest

// competitionScoresItem is one Entrant's score of CompetitionScoresRequest.
type competitionScoresItem struct {
	EntrantID uuid.UUID `json:"entrantId" validate:"required"`
	Points    float64   `json:"points" validate:"required" example:"30"`
	// ReplacesID is the live score the caller saw and corrects; left out
	// when it saw none.
	ReplacesID *uuid.UUID `json:"replacesId"`
} //	@name	CompetitionScoresItem

// SetScores is POST /v1/competitions/{id}/scores/bulk.
//
//	@Summary		Toplu puan yaz
//	@Description	1–500 yarışmacının bir aşamadaki (stageId; verilmezse ilk aşama) el ile puanını tek işlemde yazar; ya hepsi ya hiçbiri. Her puan tek yazımın (POST /competitions/{id}/scores) kurallarına uyar, bir farkla: canlı puanı olan yarışmacıda replacesId her zaman gerekir; reason tek başına görülmemiş puanın üstüne yazmaz (score_changed). reason, replacesId'si olan bütün puanların düzeltme nedenidir. Bir puan bile reddedilirse hiçbir şey yazılmaz ve errors reddedilenlerin hepsini sayar: index (items'taki sıra, 0'dan), code ve score_changed'de current (canlı puan ya da null). Yanıtın durumu ve kodu bunların en ağırının ilkidir: önce 403, sonra 400, sonra 409. points ya da entrantId hatası olan istek, öteki kurallara bakılmadan yanıtlanır. Aynı Idempotency-Key ve içerikle ikinci istek yeni satır yazmaz, ilk satırları şimdiki hâliyle döner; içerik farklıysa 409 idempotency_conflict. Yanıttaki satırlar items'ın sırasındadır. Kimse üyesi olduğu yarışmacının puanını yazamaz (403 own_entrant). Yarışma iptal edilmişse 409 competition_status; kapalı yarışmaya yazılır. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				setCompetitionScores
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id				path		string						true	"Yarışma"	format(uuid)
//	@Param			Idempotency-Key	header		string						false	"İsteğin tekrar anahtarı: yazan kişiye ve yarışmaya özel, en çok 128 karakter"
//	@Param			body			body		CompetitionScoresRequest	true	"Puanlar ve düzeltme nedeni"
//	@Success		201		{array}		CompetitionEntry
//	@Failure		400		{object}	openapi.Problem	"id geçersiz, gövde okunamadı (invalid_body), Idempotency-Key 128 karakterden uzun (request_key_too_long), liste boş ya da uzun, aşama bu yarışmanın değil (unknown_stage), neden çok uzun, aşama el ile puan almıyor (competition_invalid; reason: score_list_empty, too_many_scores, reason_too_long, stage_not_manual) ya da reddedilen puan var (errors; missing_field, invalid_points, duplicate_entrant, unknown_entrant, entrant_not_in_stage, reason_required)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok ya da kişi yarışmacılardan birinin üyesi (own_entrant; errors)"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Canlı puan değişmiş (score_changed; errors), anahtar başka bir istekte kullanılmış (idempotency_conflict) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/scores/bulk [post]
func (h *CompetitionHandler) SetScores(c fiber.Ctx) error {
	var body scoresBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	in := competition.ScoresInput{StageID: body.StageID, Reason: body.Reason, RequestKey: c.Get("Idempotency-Key")}
	var refused competition.ScoresError
	for i, item := range body.Items {
		var points scoring.Points
		err := errMissingScoreField
		if item.EntrantID != uuid.Nil && len(item.Points) > 0 && string(item.Points) != "null" {
			points, err = scoring.ParsePoints(string(item.Points))
		}
		if err != nil {
			refused.Items = append(refused.Items, competition.ScoreItemError{Index: i, Err: err})
		}
		in.Items = append(in.Items, competition.ScoreItem{EntrantID: item.EntrantID, Points: points, ReplacesID: item.ReplacesID})
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		if len(refused.Items) > 0 && len(in.Items) <= competition.MaxScoresPerRequest {
			return nil, 0, &refused
		}
		entries, err := h.svc.SetScores(c.Context(), p, id, in)
		return entries, fiber.StatusCreated, err
	})
}

// RevokeEntry is POST /v1/competitions/{id}/entries/{entryId}/revoke.
//
//	@Summary		Puan satırını geri çek
//	@Description	Defterdeki canlı bir satırı nedeniyle geri çeker (silinmez; revokedAt, revokeReason dolar). Neden zorunlu (reason_required), en çok 1000 karakter. Zaten geri çekilmiş satır 409; kimse üyesi olduğu katılımcının satırını geri çekemez (403 own_entrant). Yarışma iptal edilmişse 409 competition_status. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				revokeCompetitionEntry
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Yarışma"	format(uuid)
//	@Param			entryId	path		string						true	"Defter satırı"	format(uuid)
//	@Param			body	body		CompetitionReasonRequest	true	"Geri çekme nedeni"
//	@Success		200		{object}	CompetitionEntry
//	@Failure		400		{object}	openapi.Problem	"id, entryId ya da gövde geçersiz, neden yok (reason_required) ya da çok uzun (competition_invalid; reason: reason_too_long)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok ya da kişi katılımcının üyesi (own_entrant)"
//	@Failure		404		{object}	openapi.Problem	"Yarışma, etkinliği ya da satır yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Satır zaten geri çekilmiş (competition_conflict) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/entries/{entryId}/revoke [post]
func (h *CompetitionHandler) RevokeEntry(c fiber.Ctx) error {
	var body reasonBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	entryID, ok := pathID(c, "entryId")
	if !ok {
		return badID(c, "entryId")
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		entry, err := h.svc.Revoke(c.Context(), p, id, entryID, body.Reason)
		return entry, fiber.StatusOK, err
	})
}

// restoreEntryBody is POST
// /v1/competitions/{id}/entries/{entryId}/restore's body.
type restoreEntryBody struct {
	Reason string `json:"reason" validate:"required" example:"Yanlışlıkla geri çekildi"`
	// ReplacesID is the live score the caller saw; left out when there is
	// none.
	ReplacesID *uuid.UUID `json:"replacesId"`
} //	@name	CompetitionEntryRestoreRequest

// RestoreEntry is POST /v1/competitions/{id}/entries/{entryId}/restore.
//
//	@Summary		Geri çekilen satırı geri getir
//	@Description	Geri çekilmiş bir el ile puanı ya da gönderim sonucunu yeni bir satır olarak yeniden yazar; eski satır geri çekilmiş kalır, yenisi onu restoresId ile gösterir ve nedeni restoreReason'da tutar. Neden zorunlu (reason_required), en çok 1000 karakter. Yarışmacının canlı puanı varsa replacesId onu göstermeli: o satır aynı nedenle geri çekilir. replacesId yoksa ya da canlı puan o değilse hiçbir şey yazılmaz: 409 score_changed, current alanında canlı puan (yoksa null). Gönderim sonucu hiçbir satırın yerine geçmez: replacesId verilmez, satır occurredAt'iyle geri gelir ve geri gelen satır canlıyken ikinci kez gelmez (409 competition_conflict). Geri çekilmemiş satır 409 competition_conflict. Kimse üyesi olduğu katılımcının puanını geri getiremez (403 own_entrant). Yarışma iptal edilmişse 409 competition_status. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				restoreCompetitionEntry
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string							true	"Yarışma"	format(uuid)
//	@Param			entryId	path		string							true	"Geri çekilmiş defter satırı"	format(uuid)
//	@Param			body	body		CompetitionEntryRestoreRequest	true	"Neden ve varsa değiştirilen canlı puan"
//	@Success		201		{object}	CompetitionEntry
//	@Failure		400		{object}	openapi.Problem	"id, entryId ya da gövde geçersiz, neden yok (reason_required), katılımcı etkin değil (unknown_entrant), satır el ile yazılmamış, aşamanın puanlaması satırın türünü almıyor, soru arşivde ya da neden çok uzun (competition_invalid; reason: stage_not_manual, stage_takes_no_items, unknown_item, verdict_outside_stage, reason_too_long)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok ya da kişi katılımcının üyesi (own_entrant)"
//	@Failure		404		{object}	openapi.Problem	"Yarışma, etkinliği ya da satır yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Satır geri çekilmemiş ya da zaten geri getirilmiş (competition_conflict), canlı puan değişmiş (score_changed; current: canlı puan) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/entries/{entryId}/restore [post]
func (h *CompetitionHandler) RestoreEntry(c fiber.Ctx) error {
	entryID, ok := pathID(c, "entryId")
	if !ok {
		return badID(c, "entryId")
	}
	var body restoreEntryBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		entry, err := h.svc.RestoreEntry(c.Context(), p, id, entryID, body.ReplacesID, body.Reason)
		return entry, fiber.StatusCreated, err
	})
}

// Entries is GET /v1/competitions/{id}/entries.
//
//	@Summary		Puan defterini listele
//	@Description	Yarışmanın defter satırları, geri çekilenler dahil, en eskisi önce: kim, hangi yetkiyle (basis), ne zaman yazdı ve geri çekti. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				listCompetitionEntries
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Success		200		{array}		CompetitionEntry
//	@Failure		400		{object}	openapi.Problem	"id geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Router			/competitions/{id}/entries [get]
func (h *CompetitionHandler) Entries(c fiber.Ctx) error {
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		list, err := h.svc.Entries(c.Context(), p, id)
		return list, fiber.StatusOK, err
	})
}

// adjustmentBody is POST /v1/competitions/{id}/adjustments's body.
type adjustmentBody struct {
	EntrantID uuid.UUID       `json:"entrantId"`
	StageID   *uuid.UUID      `json:"stageId"`
	Kind      string          `json:"kind"`
	Points    *scoring.Points `json:"points"`
	Reason    string          `json:"reason"`
	AheadOf   []uuid.UUID     `json:"aheadOf"`
}

// competitionAdjustmentRequest is adjustmentBody for the document: points is
// a JSON number (scoring.Points).
type competitionAdjustmentRequest struct {
	EntrantID uuid.UUID  `json:"entrantId" validate:"required"`
	StageID   *uuid.UUID `json:"stageId"`
	Kind      string     `json:"kind" validate:"required" enums:"penalty,bonus,tiebreak" example:"penalty"`
	// Points is a positive number for penalty and bonus; left out for
	// tiebreak.
	Points *float64 `json:"points" example:"10"`
	Reason string   `json:"reason" validate:"required" example:"Geç teslim"`
	// AheadOf are the Entrants the caller saw tied with this one, only for
	// tiebreak and in any order; left out, the decision covers whoever is
	// tied when it is written.
	AheadOf []uuid.UUID `json:"aheadOf"`
} //	@name	CompetitionAdjustmentRequest

// Adjust is POST /v1/competitions/{id}/adjustments.
//
//	@Summary		Ceza, ek puan ya da eşitlik kararı yaz
//	@Description	Yarışmacıya gerekçeli bir düzeltme yazar (stageId yoksa ilk aşama). penalty points kadar düşer, bonus ekler; points sıfırdan büyük, en çok üç ondalıklı. Puanı olmayan yarışmacı sıralamaya girmez, düzeltmesi puanı yazılınca sayılır. tiebreak yarışma dışında verilmiş eşitlik kararıdır (ani ölüm turu): yarışmacıyı o an derecesini paylaştığı herkesin önüne koyar (aheadOf), puanı değiştirmez, points almaz; derecesini paylaşan yoksa 409 not_tied. aheadOf gönderilirse karar yalnız o an eşit olanlar bu listeyle aynıysa yazılır; değilse 409 tie_changed ve yeni liste (aheadOf). Karar yalnız kendi eşitliğindekilerin sırasını değiştirir: biri eşitlikten çıkarsa kalanlar arasında geçerli kalır; aynı puana yeni biri gelirse düşer (lapsed), hepsi eşit görünür ve yeniden karar verilir. Neden zorunlu (reason_required), en çok 1000 karakter. Aynı Idempotency-Key ve içerikle ikinci istek yeni satır yazmaz, ilk satırı şimdiki hâliyle döner; içerik farklıysa 409 idempotency_conflict. Kimse üyesi olduğu yarışmacıya düzeltme yazamaz (403 own_entrant). Çekilmiş ya da diskalifiye yarışmacıya yazılmaz (409 entrant_status). Yarışma iptal edilmişse 409 competition_status; kapalı yarışmaya yazılır. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				addCompetitionAdjustment
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id				path		string							true	"Yarışma"	format(uuid)
//	@Param			Idempotency-Key	header		string							false	"İsteğin tekrar anahtarı: yazan kişiye ve yarışmaya özel, en çok 128 karakter"
//	@Param			body			body		CompetitionAdjustmentRequest	true	"Yarışmacı, tür, puan, neden ve eşitlik kararında görülen liste"
//	@Success		201		{object}	CompetitionAdjustment
//	@Failure		400		{object}	openapi.Problem	"id geçersiz, gövde okunamadı (invalid_body), entrantId ya da kind yok (missing_field), puan geçersiz (invalid_points), yarışmacı yarışmanın değil (unknown_entrant), aşama yarışmanın değil (unknown_stage), neden yok (reason_required), Idempotency-Key 128 karakterden uzun (request_key_too_long) ya da girdi hatalı (competition_invalid; reason: adjustment_kind_invalid, adjustment_points_invalid, tiebreak_points, ahead_of_not_tiebreak, reason_too_long)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok ya da kişi yarışmacının üyesi (own_entrant), ya da tiebreak'te aşamayı jüri puanlıyor ve çağıran bu yarışmada yarışıyor (competes_here; ilk sonuç ilan edilene kadar) ya da aşamanın jürisinde ve puanlamadığı teslim var (judges_here)"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Yarışmacının derecesini paylaşan yok (not_tied), eşit olanlar gönderilenden farklı (tie_changed; aheadOf: şimdiki liste), yarışmacı çekilmiş ya da diskalifiye (entrant_status), anahtar başka bir düzeltmede kullanılmış (idempotency_conflict) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/adjustments [post]
func (h *CompetitionHandler) Adjust(c fiber.Ctx) error {
	var body adjustmentBody
	if err := c.Bind().Body(&body); err != nil {
		if errors.Is(err, scoring.ErrInvalidPoints) {
			return competitionError(c, scoring.ErrInvalidPoints)
		}
		return badBody(c)
	}
	if body.EntrantID == uuid.Nil || body.Kind == "" {
		return problemDetailCode(c, fiber.StatusBadRequest, "Bad Request", "entrantId and kind are required", "missing_field")
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		adjustment, err := h.svc.Adjust(c.Context(), p, id, competition.AdjustmentInput{
			EntrantID: body.EntrantID, StageID: body.StageID, Kind: body.Kind, Points: body.Points, Reason: body.Reason,
			SeenAheadOf: body.AheadOf, RequestKey: c.Get("Idempotency-Key"),
		})
		return adjustment, fiber.StatusCreated, err
	})
}

// RevokeAdjustment is POST
// /v1/competitions/{id}/adjustments/{adjustmentId}/revoke.
//
//	@Summary		Düzeltmeyi geri al
//	@Description	Canlı bir cezayı, ek puanı ya da eşitlik kararını nedeniyle geri alır; satır silinmez, sıralamada artık sayılmaz. Neden zorunlu (reason_required), en çok 1000 karakter. Zaten geri alınmışsa 409. Kimse üyesi olduğu yarışmacının düzeltmesini, onu geriye koyan eşitlik kararını da, geri alamaz (403 own_entrant). Yarışma iptal edilmişse 409 competition_status. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				revokeCompetitionAdjustment
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id				path		string						true	"Yarışma"	format(uuid)
//	@Param			adjustmentId	path		string						true	"Düzeltme"	format(uuid)
//	@Param			body			body		CompetitionReasonRequest	true	"Geri alma nedeni"
//	@Success		200		{object}	CompetitionAdjustment
//	@Failure		400		{object}	openapi.Problem	"id, adjustmentId ya da gövde geçersiz, neden yok (reason_required) ya da çok uzun (competition_invalid; reason: reason_too_long)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı yönetme yetkisi yok ya da düzeltme kişinin kendi yarışmacısını etkiliyor (own_entrant)"
//	@Failure		404		{object}	openapi.Problem	"Yarışma, etkinliği ya da düzeltme yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Düzeltme zaten geri alınmış (competition_conflict) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/adjustments/{adjustmentId}/revoke [post]
func (h *CompetitionHandler) RevokeAdjustment(c fiber.Ctx) error {
	adjustmentID, ok := pathID(c, "adjustmentId")
	if !ok {
		return badID(c, "adjustmentId")
	}
	var body reasonBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		adjustment, err := h.svc.RevokeAdjustment(c.Context(), p, id, adjustmentID, body.Reason)
		return adjustment, fiber.StatusOK, err
	})
}

// Adjustments is GET /v1/competitions/{id}/adjustments.
//
//	@Summary		Düzeltmeleri listele
//	@Description	Yarışmanın cezaları, ek puanları ve eşitlik kararları, geri alınanlar dahil, eskiden yeniye. lapsed true ise eşitlik kararı geri alınmamıştır ama artık sayılmaz: aynı puana yeni biri gelmiş ya da yerine yeni bir karar yazılmıştır. Her okumada hesaplanır; yeni gelen eşitlikten çıkarsa, araya yeni karar girmediyse, karar yeniden sayılır. Jürinin puanladığı aşamanın tablosu çağırana kapalıysa (competes_here, judges_here) o aşamanın satırlarında lapsed yoktur. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				listCompetitionAdjustments
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Success		200		{array}		CompetitionAdjustment
//	@Failure		400		{object}	openapi.Problem	"id geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Router			/competitions/{id}/adjustments [get]
func (h *CompetitionHandler) Adjustments(c fiber.Ctx) error {
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		list, err := h.svc.Adjustments(c.Context(), p, id)
		return list, fiber.StatusOK, err
	})
}

// Leaderboard is GET /v1/competitions/{id}/leaderboard.
//
//	@Summary		Sıralamayı al
//	@Description	Bir aşamanın (stageId; verilmezse ilk aşama) canlı sıralaması, o aşamadaki yarışmacılarla; her okumada defterden hesaplanır; asOf verilirse o andaki hâli: sonraki kayıt, düzeltme, geri alma, durum ve puanlama değişiklikleri olmamış sayılır (entryId null), adlar ve takım üyeleri bugünküdür. public, tablonun düzenleyici ekranı dışında ne durumda olduğudur (state) ve kimin gördüğüdür (audience); asOf'u dışarıda görünen kayıtların son anıdır. aheadOfPublic true ise satırlarda herkesin görmediği bilgi olabilir (sonraki kayıtlar, puanı olmayan bir katılımcı, itiraz üzerine gizlenen bir ad): başkalarının gördüğü bir ekrana yansıtılmaz, onun yerine herkese açık sayfa yansıtılır; asOf verildiğinde, dondurmanın ya da kapanışın tam anı (public.asOf) dışında hep true. false yalnız fazladan kayıt, satır ya da gizli ad olmadığını söyler: deneme sayısı, alt puan, kabul dakikası ve düzeltmeler yine düzenleyiciye özeldir. Satırlar: sıralı etkin katılımcılar önce, puanı olmayanlar (rank ve score null) sonra. score cezaları ve ek puanları içerir; rawScore onlarsız puandır, puanı düzelten form onu gösterir (puan yoksa null); adjustments bunların toplamıdır (ceza ağır basarsa eksi), düzeltme yoksa gelmez. Eşit puanlıları aşamanın eşitlik kuralları (config.tieChain), sonra eşitlik kararı (tiebreak) ayırır; ayrılmayanlar aynı dereceyi paylaşır. tieReopened true ise satırın eşitliği için daha önce karar verilmişti ama karar düştü: yeniden karar verilmesi gerekir. Sorularla puanlanan aşamada items yarışmacının her sorudaki durumudur: çözdü mü (solved), sayılan gönderimleri (attempts), aldığı puan ve kabul anı; penaltyTime icpc kuralındaki ceza süresidir (dakika). Jürinin puanladığı aşamada items kriterlerdir: points jürilerin o kriterdeki puanının ağırlıksız ortalaması (ya da ortancası), judges kaç jürinin sayıldığı; partiallyJudged true ise yarışmacıyı aşamanın istediğinden az jüri puanlamıştır ya da bir jüri her kritere puan vermemiştir. entryId katılımcının canlı puanıdır, elle girilen ya da içe aktarılan (düzeltmede replacesId). Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi.
//	@ID				getCompetitionLeaderboard
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Param			stageId	query		string	false	"Aşama; verilmezse ilk aşama"	format(uuid)
//	@Param			asOf	query		string	false	"Tablonun istenen anı"	format(date-time)
//	@Success		200		{object}	CompetitionLeaderboard
//	@Failure		400		{object}	openapi.Problem	"id geçersiz, stageId ya da asOf okunamadı (invalid_query; param) ya da aşama bu yarışmanın değil (unknown_stage)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı okuma yetkisi yok, ya da aşamayı jüri puanlıyor ve çağıran bu yarışmada yarışıyor (competes_here; ilk sonuç ilan edilene kadar) ya da aşamanın jürisinde ve puanlamadığı teslim var (judges_here)"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Router			/competitions/{id}/leaderboard [get]
func (h *CompetitionHandler) Leaderboard(c fiber.Ctx) error {
	var asOf *time.Time
	if raw := c.Query("asOf"); raw != "" {
		at, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return badQuery(c, "asOf")
		}
		asOf = new(at.UTC())
	}
	stageID, ok := queryStage(c)
	if !ok {
		return badQuery(c, "stageId")
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		board, err := h.svc.LeaderboardAt(c.Context(), p, id, stageID, asOf)
		return board, fiber.StatusOK, err
	})
}

// competitionDoc is competition.Competition for the document: its Stages'
// config is any JSON, which swag cannot read from json.RawMessage.
type competitionDoc struct {
	ID      uuid.UUID `json:"id"`
	EventID uuid.UUID `json:"eventId"`
	// OwnerTeam is the Event's.
	OwnerTeam string `json:"ownerTeam" example:"WEBLAB"`
	// SeriesID is the Series its published results count in, null without
	// one or while that is archived.
	SeriesID *uuid.UUID `json:"seriesId"`
	// ScorePresets are the Series' scores to offer in a score form.
	ScorePresets []float64 `json:"scorePresets" example:"30,50,60"`
	// Slug is the address of the public result; fixed with the first
	// publication.
	Slug        string `json:"slug" example:"agc-hafta-1-1f9c2e"`
	Name        string `json:"name" example:"AGC Hafta 1"`
	Description string `json:"description"`
	EntrantMode string `json:"entrantMode" enums:"individual,team,both" example:"individual"`
	// TeamMin and TeamMax are how many members a team should have, null
	// without a limit. They only warn (competition.ResultPreview).
	TeamMin *int `json:"teamMin" example:"2"`
	TeamMax *int `json:"teamMax" example:"4"`
	// Status is draft, open, running, closed or cancelled.
	Status       string                `json:"status" example:"draft"`
	CancelReason string                `json:"cancelReason,omitempty"`
	Stages       []competitionStageDoc `json:"stages"`
	// Composite is how the result is made of the Stages; absent with one
	// Stage.
	Composite *competition.Composite `json:"composite,omitempty"`
	// PublicResults is whether the public pages may show the published
	// result.
	PublicResults bool `json:"publicResults"`
	// LatestResult is the last published version, null until one is.
	LatestResult *competition.LatestResult `json:"latestResult"`
	// UnpublishedChanges is whether places, scores, awards or names changed
	// since that version; false without one.
	UnpublishedChanges bool `json:"unpublishedChanges"`
	// Can is what the caller may do, whatever the status.
	Can        competition.Can `json:"can"`
	CreatedBy  *uuid.UUID      `json:"createdBy,omitempty"`
	ArchivedAt *time.Time      `json:"archivedAt,omitempty"`
	ArchivedBy *uuid.UUID      `json:"archivedBy,omitempty"`
	CreatedAt  time.Time       `json:"createdAt"`
	UpdatedAt  time.Time       `json:"updatedAt"`
} //	@name	Competition

// competitionStageDoc is competition.Stage for the document.
type competitionStageDoc struct {
	ID            uuid.UUID `json:"id"`
	CompetitionID uuid.UUID `json:"competitionId"`
	Position      int       `json:"position" example:"1"`
	Name          string    `json:"name"`
	// Strategy is the Scoring strategy: manual takes scores typed in,
	// problems verdicts on the Stage's Items. GET /competition-strategies
	// lists them.
	Strategy string `json:"strategy" example:"manual"`
	// Config is the strategy's settings, by its configSchema.
	Config        any        `json:"config"`
	ConfigVersion int        `json:"configVersion" example:"1"`
	StartsAt      *time.Time `json:"startsAt,omitempty"`
	EndsAt        *time.Time `json:"endsAt,omitempty"`
	// Weight is the Stage's percent in a weighted sum; absent in another
	// Composite.
	Weight *float64 `json:"weight,omitempty" example:"70"`
	// OutsideEvent is whether the Stage's dates go outside the Event's;
	// absent when they do not, and with one Stage.
	OutsideEvent bool `json:"outsideEvent,omitempty" example:"true"`
	// Visibility is who sees the table before the result is published;
	// FreezeAt is when a frozen one freezes, absent for the others.
	Visibility string     `json:"visibility" enums:"hidden,live,frozen,participants" example:"hidden"`
	FreezeAt   *time.Time `json:"freezeAt,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
} //	@name	CompetitionStage

// competitionEntryDoc is competition.Entry for the document: points is a
// JSON number with at most three decimals (scoring.Points).
type competitionEntryDoc struct {
	ID            uuid.UUID `json:"id"`
	CompetitionID uuid.UUID `json:"competitionId"`
	StageID       uuid.UUID `json:"stageId"`
	EntrantID     uuid.UUID `json:"entrantId"`
	// Source is where the row came from: manual for one typed in,
	// "import:<importId>" for an imported one.
	Source string `json:"source" example:"manual"`
	// ImportID is the import that wrote the row, ExternalRank the place its
	// source gave the score.
	ImportID     *uuid.UUID `json:"importId,omitempty"`
	ExternalRank *int       `json:"externalRank,omitempty" example:"2"`
	// Points is null on a verdict.
	Points *float64 `json:"points" example:"50.5"`
	// ItemID and Verdict are what became of a submission to an Item; absent
	// on a score.
	ItemID  *uuid.UUID `json:"itemId,omitempty"`
	Verdict string     `json:"verdict,omitempty" enums:"accepted,rejected,compile_error" example:"accepted"`
	// Subtasks is what a rejected submission got from each subtask of the
	// Item; absent when nobody said.
	Subtasks []float64 `json:"subtasks,omitempty" example:"30,12.5"`
	// OccurredAt is the contest's time of it, RecordedAt when it was
	// written.
	OccurredAt time.Time  `json:"occurredAt"`
	RecordedAt time.Time  `json:"recordedAt"`
	RecordedBy *uuid.UUID `json:"recordedBy,omitempty"`
	// Basis is its writer's authority: privileged, leader, member_setting
	// or staff; empty on rows written before it was kept.
	Basis        string     `json:"basis,omitempty" example:"leader"`
	ReplacesID   *uuid.UUID `json:"replacesId,omitempty"`
	RevokedAt    *time.Time `json:"revokedAt,omitempty"`
	RevokedBy    *uuid.UUID `json:"revokedBy,omitempty"`
	RevokeReason string     `json:"revokeReason,omitempty"`
	RevokedBasis string     `json:"revokedBasis,omitempty"`
	// RestoresID is the revoked row this one brings back, RestoreReason why.
	RestoresID    *uuid.UUID `json:"restoresId,omitempty"`
	RestoreReason string     `json:"restoreReason,omitempty"`
} //	@name	CompetitionEntry

// competitionAdjustmentDoc is competition.Adjustment for the document:
// points is a JSON number with at most three decimals (scoring.Points).
type competitionAdjustmentDoc struct {
	ID            uuid.UUID `json:"id"`
	CompetitionID uuid.UUID `json:"competitionId"`
	StageID       uuid.UUID `json:"stageId"`
	EntrantID     uuid.UUID `json:"entrantId"`
	// Kind is hint for what a task's hint cost, which core writes itself. It
	// does not count while the task is archived.
	Kind string `json:"kind" enums:"penalty,bonus,hint,tiebreak" example:"penalty"`
	// Points is what a penalty or a hint takes off or a bonus adds, always
	// positive; absent on a tiebreak.
	Points *float64 `json:"points,omitempty" example:"10"`
	// AheadOf are the Entrants a tiebreak puts its Entrant ahead of.
	AheadOf []uuid.UUID `json:"aheadOf,omitempty"`
	// Lapsed is whether a tiebreak that is not revoked no longer counts:
	// somebody else reached the tie, or a later tiebreak replaced it. Always
	// false on the others, and absent in a Stage whose table the caller may
	// not see (competes_here, judges_here).
	Lapsed     *bool      `json:"lapsed,omitempty" example:"false"`
	Reason     string     `json:"reason" example:"Geç teslim"`
	OccurredAt time.Time  `json:"occurredAt"`
	RecordedAt time.Time  `json:"recordedAt"`
	RecordedBy *uuid.UUID `json:"recordedBy,omitempty"`
	// Basis is its writer's authority: privileged, leader, member_setting
	// or staff.
	Basis        string     `json:"basis,omitempty" example:"leader"`
	RevokedAt    *time.Time `json:"revokedAt,omitempty"`
	RevokedBy    *uuid.UUID `json:"revokedBy,omitempty"`
	RevokeReason string     `json:"revokeReason,omitempty"`
	RevokedBasis string     `json:"revokedBasis,omitempty"`
} //	@name	CompetitionAdjustment

// competitionLeaderboardDoc is competition.Leaderboard for the document.
type competitionLeaderboardDoc struct {
	CompetitionID uuid.UUID `json:"competitionId"`
	StageID       uuid.UUID `json:"stageId"`
	Strategy      string    `json:"strategy" example:"manual"`
	// AsOf is the earlier moment that was asked for; absent on the live
	// table.
	AsOf *time.Time `json:"asOf,omitempty"`
	// Public is the table outside the organizers' screens now.
	Public competition.TableView `json:"public"`
	// AheadOfPublic is whether the rows may hold what not everyone sees, a
	// later record, a row or a name: a screen that others see must not show
	// them.
	AheadOfPublic bool                           `json:"aheadOfPublic" example:"true"`
	Rows          []competitionLeaderboardRowDoc `json:"rows"`
} //	@name	CompetitionLeaderboard

// competitionLeaderboardRowDoc is competition.LeaderboardRow for the
// document: an Entrant without a score has neither rank nor score.
type competitionLeaderboardRowDoc struct {
	Rank        *int                 `json:"rank" example:"1"`
	EntrantID   uuid.UUID            `json:"entrantId"`
	Kind        string               `json:"kind" enums:"individual,team" example:"individual"`
	DisplayName string               `json:"displayName" example:"Ayşe Işık"`
	Members     []competition.Member `json:"members"`
	// Score has the penalties and bonuses in it.
	Score *float64 `json:"score" example:"50.5"`
	// RawScore is the score without them; null without a score.
	RawScore *float64 `json:"rawScore" example:"60.5"`
	// Adjustments is what the live penalties and bonuses add up to; absent
	// without any.
	Adjustments *float64 `json:"adjustments,omitempty" example:"-10"`
	// TieReopened is whether the row shares its rank in a tie that was
	// decided before and has to be decided again.
	TieReopened bool `json:"tieReopened" example:"false"`
	// EntryID is the Entrant's live manual score in the Stage; null in a
	// Stage scored by verdicts.
	EntryID *uuid.UUID `json:"entryId"`
	// PenaltyTime is the minutes the solved Items took and their rejected
	// submissions cost, by the ICPC rules; absent under any other, and
	// without a score. It is no part of the score.
	PenaltyTime *int64 `json:"penaltyTime,omitempty" example:"135"`
	// PenaltySeconds is the penalty time by the AtCoder rules, in seconds;
	// absent as PenaltyTime is.
	PenaltySeconds *int64 `json:"penaltySeconds,omitempty" example:"963"`
	// Items are the Entrant's results on the Stage's Items, in their order;
	// absent in a Stage without any, and without a score.
	Items []scoring.ItemResult `json:"items,omitempty"`
} //	@name	CompetitionLeaderboardRow
