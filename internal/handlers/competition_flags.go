package handlers

import (
	"errors"
	"math"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/limiter"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
)

// CompetitionFlagHandler serves the tasks solved by their flags
// (docs/competition-flags.md, COMPETITION_CTF).
type CompetitionFlagHandler struct {
	svc *competition.Flags
}

func NewCompetitionFlagHandler(svc *competition.Flags) *CompetitionFlagHandler {
	return &CompetitionFlagHandler{svc: svc}
}

var flagRefusalDetails = map[competition.FlagRefusal]string{
	competition.FlagsStatus:   "Yarışma şu an sürmüyor.",
	competition.FlagsNotTaken: "Bu aşama bayrakla puanlanmıyor.",
	competition.FlagsNotOpen:  "Aşama henüz başlamadı.",
	competition.FlagsClosed:   "Aşamanın süresi doldu.",
	competition.TaskNotReady:  "Bu görev henüz hazır değil. Düzenleyiciye haber verin.",
	competition.TaskSolved:    "Bu görevi zaten çözdünüz.",
	competition.AttemptsUsed:  "Bu görevdeki deneme hakkınız bitti.",
	competition.HintTooDear:   "Puanınız bu ipucunu açmaya yetmiyor.",
}

func flagError(c fiber.Ctx, err error) error {
	var refusal competition.FlagRefusal
	var hasty *competition.FlagRateError
	switch {
	case errors.As(err, &refusal):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", flagRefusalDetails[refusal], string(refusal))
	case errors.As(err, &hasty):
		seconds := max(1, int(math.Ceil(hasty.RetryAfter.Seconds())))
		c.Set(fiber.HeaderRetryAfter, strconv.Itoa(seconds))
		return tooManyFlags(c, seconds)
	case errors.Is(err, competition.ErrNotFlagged):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Bu aşama bayrakla puanlanmıyor. Önce aşamanın puanlama yöntemini değiştirin.",
			string(competition.FlagsNotTaken))
	case errors.Is(err, competition.ErrHintNotFound):
		return problemDetailCode(c, fiber.StatusNotFound, "Not Found", "İpucu bulunamadı. Listeyi yenileyin.", "hint_not_found")
	case errors.Is(err, competition.ErrHintOpened):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Bir yarışmacının açtığı ipucu değişmez ve silinmez. Yeni bir ipucu ekleyin.", "hint_opened")
	case errors.Is(err, competition.ErrCompetesHere):
		return problemDetailCode(c, fiber.StatusForbidden, "Forbidden", "Yarıştığınız yarışmanın bayraklarını ve ipuçlarını siz yönetemezsiniz.", "competes_here")
	}
	return competitionError(c, err)
}

func tooManyFlags(c fiber.Ctx, seconds int) error {
	return problemWithFields(c, fiber.StatusTooManyRequests, "Too Many Requests",
		"Kısa sürede çok fazla denediniz. Biraz sonra yeniden deneyin.", "flag_rate_limited", fiber.Map{"retryAfterSeconds": seconds})
}

// FlagCallsPerMinute is how many times a minute one person may try a flag, or
// open a hint, whatever comes of it: more than the wrong ones any Stage allows
// (wrongPerMinute), which counts for the whole team.
const FlagCallsPerMinute = 100

// LimitFlagCalls budgets a route by the caller, never by their address. A
// request without an identity passes through to the handler, which answers 401.
func LimitFlagCalls() fiber.Handler {
	return limiter.New(limiter.Config{
		Max:        FlagCallsPerMinute,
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
			c.Set(fiber.HeaderCacheControl, "no-store")
			seconds, _ := strconv.Atoi(string(c.Response().Header.Peek(fiber.HeaderRetryAfter)))
			return tooManyFlags(c, seconds)
		},
	})
}

// onStage runs do for the caller and the :id Competition's :stageId; its answer
// is never cached.
func (h *CompetitionFlagHandler) onStage(c fiber.Ctx, do func(p authz.Principal, id, stageID uuid.UUID) (any, error)) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	p, err := caller(c)
	if err != nil {
		return flagError(c, err)
	}
	id, ok := pathID(c, "id")
	if !ok {
		return badID(c, "id")
	}
	stageID, ok := pathID(c, "stageId")
	if !ok {
		return badID(c, "stageId")
	}
	out, err := do(p, id, stageID)
	if err != nil {
		return flagError(c, err)
	}
	return c.JSON(out)
}

// onItem is onStage for the Stage's :itemId.
func (h *CompetitionFlagHandler) onItem(c fiber.Ctx, do func(p authz.Principal, id, stageID, itemID uuid.UUID) (any, error)) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	itemID, ok := pathID(c, "itemId")
	if !ok {
		return badID(c, "itemId")
	}
	return h.onStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, error) { return do(p, id, stageID, itemID) })
}

// taskFlag is one of a task's flags. The flag itself is in no answer.
type taskFlag struct {
	Type string `json:"type" validate:"required" enums:"static,regex" example:"static"`
	// Flag is a text, or a pattern that all of what is tried has to match.
	Flag            string `json:"flag" validate:"required" example:"bayrak{ornek}"`
	CaseInsensitive bool   `json:"caseInsensitive" example:"false"`
} //	@name	CompetitionTaskFlagRequest

// taskFlags are all of them.
type taskFlags struct {
	Flags []taskFlag `json:"flags" validate:"required"`
} //	@name	CompetitionTaskFlagsRequest

// taskHint is one of a task's hints.
type taskHint struct {
	// ID is that of a hint that stays; left out, the hint is a new one.
	ID   *uuid.UUID `json:"id" format:"uuid"`
	Cost int        `json:"cost" minimum:"0" maximum:"1000000" example:"50"`
	Text string     `json:"text" validate:"required" example:"Sayfanın başlıklarına bakın."`
} //	@name	CompetitionTaskHintRequest

// taskHints are all of them, in their order.
type taskHints struct {
	Hints []taskHint `json:"hints" validate:"required"`
} //	@name	CompetitionTaskHintsRequest

// flagTry is a flag to try.
type flagTry struct {
	Flag string `json:"flag" validate:"required" example:"bayrak{ornek}"`
} //	@name	CompetitionFlagTryRequest

// Tasks is GET /v1/competitions/{id}/stages/{stageId}/tasks.
//
//	@Summary		Aşamanın görevlerini düzenleyici için listele
//	@Description	Bayrakla puanlanan aşamanın (strategy ctf) arşivde olmayan her sorusu için ne ayarlandığı: bayrakların türü (kendileri hiç kimseye dönmez), ipuçları metinleriyle ve kaç yarışmacının açtığı (openedBy). ready false ise görevde bayrak yok ya da core'un şimdiki anahtarıyla saklanmamış, yeniden yazılmalı; o görev çözülemez. Yarışmanın kendisinde yarışan düzenleyici sonuç ilan edilene kadar ve yarışma yeniden açılıp sürerken okuyamaz. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_CTF on iken var (off iken 404). Yetki: yarışmayı düzenleyebilenler, görevliler dahil.
//	@ID				listCompetitionTasks
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string	true	"Aşama"	format(uuid)
//	@Success		200		{array}		competition.Task
//	@Failure		400		{object}	openapi.Problem	"id ya da stageId geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı düzenleme yetkisi yok (forbidden) ya da kişi bu yarışmada yarışıyor (competes_here)"
//	@Failure		404		{object}	openapi.Problem	"Yarışma yok, arşivde ya da kişi etkinliği göremiyor (not_found); aşama yok (stage_not_found)"
//	@Failure		409		{object}	openapi.Problem	"Aşama bayrakla puanlanmıyor (flags_not_taken)"
//	@Router			/competitions/{id}/stages/{stageId}/tasks [get]
func (h *CompetitionFlagHandler) Tasks(c fiber.Ctx) error {
	return h.onStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, error) {
		return h.svc.Tasks(c.Context(), p, id, stageID)
	})
}

// SetFlags is PUT /v1/competitions/{id}/stages/{stageId}/items/{itemId}/flags.
//
//	@Summary		Görevin bayraklarını yaz
//	@Description	Gövde görevin bayraklarının tamamıdır; boş liste hepsini kaldırır ve görev çözülemez olur. En çok 10 bayrak, her biri baştaki ve sondaki boşluklar atılınca 1–500 karakter; biri doğruysa görev çözülür. static aynen, regex (RE2 yazımı) denenenin tamamıyla eşleşmelidir. Desenin tekrarları açıldığında uzunluğu en çok 1000 olabilir. caseInsensitive ikisinde de büyük küçük harfe bakmaz: I ile i aynı, İ ile ı yalnız kendisidir. Bayrak düz metin saklanmaz ve hiçbir yanıtta dönmez; yarışmanın geçmişine içeriği olmadan yazılır. Görevi önceden çözenler çözmüş kalır. Yarışmanın kendisinde yarışan düzenleyici yazamaz. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_CTF on iken var (off iken 404). Yetki: yarışmayı düzenleyebilenler, görevliler dahil.
//	@ID				setCompetitionTaskFlags
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string						true	"Aşama"	format(uuid)
//	@Param			itemId	path		string						true	"Görev"	format(uuid)
//	@Param			body	body		CompetitionTaskFlagsRequest	true	"Bayrakların tamamı"
//	@Success		200		{object}	competition.Task
//	@Failure		400		{object}	openapi.Problem	"id, stageId ya da itemId (invalid_id) ya da gövde (invalid_body) geçersiz ya da bayrak hatalı (competition_invalid; reason: flag_type_invalid, flag_invalid, flag_pattern_invalid, too_many_flags)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı düzenleme yetkisi yok (forbidden) ya da kişi bu yarışmada yarışıyor (competes_here)"
//	@Failure		404		{object}	openapi.Problem	"Yarışma yok, arşivde ya da kişi etkinliği göremiyor (not_found); aşama yok (stage_not_found); görev aşamada yok ya da arşivde (item_not_found)"
//	@Failure		409		{object}	openapi.Problem	"Aşama bayrakla puanlanmıyor (flags_not_taken) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/stages/{stageId}/items/{itemId}/flags [put]
func (h *CompetitionFlagHandler) SetFlags(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	var in taskFlags
	if err := decodeStrict(c.Body(), &in); err != nil || in.Flags == nil {
		return badBody(c)
	}
	return h.onItem(c, func(p authz.Principal, id, stageID, itemID uuid.UUID) (any, error) {
		flags := make([]competition.Flag, len(in.Flags))
		for i, f := range in.Flags {
			flags[i] = competition.Flag(f)
		}
		return h.svc.SetFlags(c.Context(), p, id, stageID, itemID, flags)
	})
}

// SetHints is PUT /v1/competitions/{id}/stages/{stageId}/items/{itemId}/hints.
//
//	@Summary		Görevin ipuçlarını yaz
//	@Description	Gövde görevin ipuçlarının sırasıyla tamamıdır; id'siyle gelen kalır, id'siz gelen yenidir, gelmeyen silinir. En çok 10 ipucu, metin 1–2000 karakter, cost 0–1000000 tam puan (0 ücretsiz). Bir yarışmacının açtığı ipucunun metni ve bedeli değişmez, ipucu silinmez (409 hint_opened). Yarışmanın geçmişine içeriği olmadan yazılır. Yarışmanın kendisinde yarışan düzenleyici yazamaz. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_CTF on iken var (off iken 404). Yetki: yarışmayı düzenleyebilenler, görevliler dahil.
//	@ID				setCompetitionTaskHints
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string						true	"Aşama"	format(uuid)
//	@Param			itemId	path		string						true	"Görev"	format(uuid)
//	@Param			body	body		CompetitionTaskHintsRequest	true	"İpuçlarının tamamı"
//	@Success		200		{object}	competition.Task
//	@Failure		400		{object}	openapi.Problem	"id, stageId ya da itemId (invalid_id) ya da gövde (invalid_body) geçersiz ya da ipucu hatalı (competition_invalid; reason: hint_invalid, too_many_hints)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı düzenleme yetkisi yok (forbidden) ya da kişi bu yarışmada yarışıyor (competes_here)"
//	@Failure		404		{object}	openapi.Problem	"Yarışma yok, arşivde ya da kişi etkinliği göremiyor (not_found); aşama yok (stage_not_found); görev aşamada yok ya da arşivde (item_not_found); gönderilen id görevin ipucu değil (hint_not_found)"
//	@Failure		409		{object}	openapi.Problem	"Açılmış ipucu değişiyor ya da siliniyor (hint_opened), aşama bayrakla puanlanmıyor (flags_not_taken) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/stages/{stageId}/items/{itemId}/hints [put]
func (h *CompetitionFlagHandler) SetHints(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	var in taskHints
	if err := decodeStrict(c.Body(), &in); err != nil || in.Hints == nil {
		return badBody(c)
	}
	return h.onItem(c, func(p authz.Principal, id, stageID, itemID uuid.UUID) (any, error) {
		hints := make([]competition.Hint, len(in.Hints))
		for i, hint := range in.Hints {
			hints[i] = competition.Hint(hint)
		}
		return h.svc.SetHints(c.Context(), p, id, stageID, itemID, hints)
	})
}

// Attempts is GET /v1/competitions/{id}/stages/{stageId}/attempts.
//
//	@Summary		Bir yarışmacının bayrak denemelerini listele
//	@Description	entrantId yarışmacısının bu aşamadaki denemeleri, son denenen önce: hangi görev, ne zaman, doğru mu. Denenen metin saklanmaz, denemeyi takımdan kimin yaptığı da tutulmaz. attempts etkinlik bittikten 90 gün sonra silinir; wrong (görev başına yanlış deneme sayısı) kalır. Yarışmanın kendisinde yarışan düzenleyici sonuç ilan edilene kadar ve yarışma yeniden açılıp sürerken okuyamaz. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_CTF on iken var (off iken 404). Yetki: yarışmayı düzenleyebilenler, görevliler dahil.
//	@ID				listCompetitionFlagAttempts
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id			path		string	true	"Yarışma"	format(uuid)
//	@Param			stageId		path		string	true	"Aşama"	format(uuid)
//	@Param			entrantId	query		string	true	"Yarışmacı"	format(uuid)
//	@Success		200			{object}	competition.EntrantAttempts
//	@Failure		400			{object}	openapi.Problem	"id ya da stageId (invalid_id) ya da entrantId (invalid_query) geçersiz ya da eksik"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Yarışmayı düzenleme yetkisi yok (forbidden) ya da kişi bu yarışmada yarışıyor (competes_here)"
//	@Failure		404			{object}	openapi.Problem	"Yarışma yok, arşivde ya da kişi etkinliği göremiyor (not_found); aşama yok (stage_not_found)"
//	@Router			/competitions/{id}/stages/{stageId}/attempts [get]
func (h *CompetitionFlagHandler) Attempts(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	entrant, err := uuid.Parse(c.Query("entrantId"))
	if err != nil {
		return badQuery(c, "entrantId")
	}
	return h.onStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, error) {
		return h.svc.Attempts(c.Context(), p, id, stageID, entrant)
	})
}

// Mine is GET /v1/competitions/{id}/stages/{stageId}/tasks/mine.
//
//	@Summary		Aşamanın görevlerini yarışmacı olarak al
//	@Description	Çağıranın bu aşamadaki yarışmacısının (kendisi ya da takımı) gözünden görevler, sıralarıyla. Aşama başlamadan tasks boştur; aşama bitince görevler görünmeye devam eder. points görevin şu an verdiği puandır; değeri çözüldükçe düşen görevde, yarışmacılar tabloyu göremezken ve sonuç ilan edildikten sonra null'dır, tablo donmuşsa donduğu andaki değerdir. solvedAt yarışmacının çözdüğü an, attemptsLeft görevde kalan yanlış deneme hakkı (sınır yoksa null). İpucunun metni (text) yarışmacı açana kadar null'dır. ready false olan görev henüz çözülemez. canTry false ise tryRefusal nedenidir: competition_status, flags_not_taken, flags_not_open, flags_closed. Aşamada etkin yarışmacısı olmayan herkes, düzenleyiciler dahil, yarışma ya da aşama yokmuş gibi 404 alır. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_CTF on iken var (off iken 404). Yetki: yarışmacının kendisi ya da takımının şu anki üyesi.
//	@ID				listMyCompetitionTasks
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string	true	"Aşama"	format(uuid)
//	@Success		200		{object}	competition.MyTasks
//	@Failure		400		{object}	openapi.Problem	"id ya da stageId geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı"
//	@Failure		404		{object}	openapi.Problem	"Yarışma ya da aşama yok ya da çağıran bu aşamada yarışmıyor"
//	@Router			/competitions/{id}/stages/{stageId}/tasks/mine [get]
func (h *CompetitionFlagHandler) Mine(c fiber.Ctx) error {
	return h.onStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, error) {
		return h.svc.Mine(c.Context(), p, id, stageID)
	})
}

// Try is POST /v1/competitions/{id}/stages/{stageId}/items/{itemId}/attempts.
//
//	@Summary		Görev için bayrak dene
//	@Description	Çağıranın yarışmacısı (kendisi ya da takımı) adına bir bayrak dener. Doğruysa (correct true) görev çözülür ve puanı hemen yazılır. Yanlış denemeler sayılır: attemptsLeft görevde kalan haktır (sınır yoksa null). Yarışmacının aşamadaki yanlış denemeleri bir dakikada wrongPerMinute sayısına ulaşınca yeni deneme, doğru olup olmadığı söylenmeden 429 flag_rate_limited döner (Retry-After, retryAfterSeconds); bir kişi ayrıca dakikada en çok 100 istek yapabilir. Denenen metin saklanmaz. Aşamada etkin yarışmacısı olmayan herkes, düzenleyiciler dahil, yarışma ya da aşama yokmuş gibi 404 alır. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_CTF on iken var (off iken 404). Yetki: yarışmacının kendisi ya da takımının şu anki üyesi.
//	@ID				tryCompetitionFlag
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string						true	"Aşama"	format(uuid)
//	@Param			itemId	path		string						true	"Görev"	format(uuid)
//	@Param			body	body		CompetitionFlagTryRequest	true	"Denenen bayrak"
//	@Success		200		{object}	competition.FlagResult
//	@Failure		400		{object}	openapi.Problem	"id, stageId ya da itemId (invalid_id) ya da gövde (invalid_body) geçersiz ya da bayrak boş ya da 500 karakterden uzun (competition_invalid; reason flag_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı"
//	@Failure		404		{object}	openapi.Problem	"Yarışma ya da aşama yok ya da çağıran bu aşamada yarışmıyor (not_found); görev aşamada yok ya da arşivde (item_not_found)"
//	@Failure		409		{object}	openapi.Problem	"Şu an bayrak denenmiyor (competition_status, flags_not_taken, flags_not_open, flags_closed), görev hazır değil (task_not_ready), çözülmüş (already_solved) ya da deneme hakkı bitmiş (flag_attempt_limit)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429		{object}	openapi.Problem	"Çok sık deneniyor (flag_rate_limited; retryAfterSeconds, Retry-After)"
//	@Router			/competitions/{id}/stages/{stageId}/items/{itemId}/attempts [post]
func (h *CompetitionFlagHandler) Try(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	var in flagTry
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	return h.onItem(c, func(p authz.Principal, id, stageID, itemID uuid.UUID) (any, error) {
		return h.svc.Try(c.Context(), p, id, stageID, itemID, in.Flag)
	})
}

// OpenHint is POST /v1/competitions/{id}/stages/{stageId}/items/{itemId}/hints/{hintId}/open.
//
//	@Summary		Görevin ipucunu aç
//	@Description	İpucunu çağıranın yarışmacısı (kendisi ya da takımı) için açar ve metnini döner. Bedeli (cost) yarışmacının puanından düşer: puan bedelden azsa açılmaz (409 hint_cost_not_covered). Açılmış ipucu yeniden istenirse puan düşmeden aynı metin döner. Çözülmüş görevin ipucu açılmaz (409 already_solved). Aşamada etkin yarışmacısı olmayan herkes, düzenleyiciler dahil, yarışma ya da aşama yokmuş gibi 404 alır. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_CTF on iken var (off iken 404). Yetki: yarışmacının kendisi ya da takımının şu anki üyesi.
//	@ID				openCompetitionHint
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string	true	"Aşama"	format(uuid)
//	@Param			itemId	path		string	true	"Görev"	format(uuid)
//	@Param			hintId	path		string	true	"İpucu"	format(uuid)
//	@Success		200		{object}	competition.MyHint
//	@Failure		400		{object}	openapi.Problem	"id, stageId, itemId ya da hintId geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı"
//	@Failure		404		{object}	openapi.Problem	"Yarışma ya da aşama yok ya da çağıran bu aşamada yarışmıyor (not_found); görev aşamada yok ya da arşivde (item_not_found); ipucu görevin değil (hint_not_found)"
//	@Failure		409		{object}	openapi.Problem	"Şu an ipucu açılmıyor (competition_status, flags_not_taken, flags_not_open, flags_closed), görev çözülmüş (already_solved) ya da puan yetmiyor (hint_cost_not_covered)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429		{object}	openapi.Problem	"Çok sık isteniyor (flag_rate_limited; retryAfterSeconds, Retry-After)"
//	@Router			/competitions/{id}/stages/{stageId}/items/{itemId}/hints/{hintId}/open [post]
func (h *CompetitionFlagHandler) OpenHint(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	hintID, ok := pathID(c, "hintId")
	if !ok {
		return badID(c, "hintId")
	}
	return h.onItem(c, func(p authz.Principal, id, stageID, itemID uuid.UUID) (any, error) {
		return h.svc.OpenHint(c.Context(), p, id, stageID, itemID, hintID)
	})
}
