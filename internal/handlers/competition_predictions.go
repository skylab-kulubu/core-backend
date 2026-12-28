package handlers

import (
	"errors"
	"log"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/metric"
)

// CompetitionPredictionHandler serves the files of predictions of a Stage and
// its answer key (docs/competition-predictions.md, COMPETITION_METRIC).
type CompetitionPredictionHandler struct {
	svc *competition.Predictions
}

func NewCompetitionPredictionHandler(svc *competition.Predictions) *CompetitionPredictionHandler {
	return &CompetitionPredictionHandler{svc: svc}
}

var predictionRefusalDetails = map[competition.PredictionRefusal]string{
	competition.PredictionsStatus:   "Yarışma şu an tahmin almıyor.",
	competition.PredictionsNotTaken: "Bu aşama şu an tahmin dosyası almıyor.",
	competition.PredictionsNotOpen:  "Aşama henüz başlamadı.",
	competition.PredictionsClosed:   "Aşamanın süresi doldu.",
	competition.PredictionsLimit:    "Bugünkü gönderim hakkınız bitti. Yarın yeniden gönderebilirsiniz.",
}

func predictionError(c fiber.Ctx, err error) error {
	if handled, answer := privateProblem(c, err, log.Printf); handled {
		return answer
	}
	var refusal competition.PredictionRefusal
	var file *metric.FileError
	switch {
	case errors.As(err, &refusal):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", predictionRefusalDetails[refusal], string(refusal))
	case errors.As(err, &file):
		fields := fiber.Map{"reason": file.Reason}
		if file.Line > 0 {
			fields["line"] = file.Line
		}
		return problemWithFields(c, fiber.StatusUnprocessableEntity, "Unprocessable Content",
			"Cevap anahtarı okunamadı. Dosya, başlığı olan iki sütunlu bir CSV olmalı.", "metric_key_invalid", fields)
	case errors.Is(err, competition.ErrFileInvalid):
		return problemDetailCode(c, fiber.StatusUnprocessableEntity, "Unprocessable Content", "Dosyayı yeniden yükleyip tekrar deneyin.", "file_invalid")
	case errors.Is(err, competition.ErrFileTooBig):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Dosya bu aşama için izin verilenden büyük.", "competition_invalid",
			fiber.Map{"reason": string(competition.ErrFileTooBig)})
	case errors.Is(err, competition.ErrTooManySelected):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Sonuç için izin verilenden fazla tahmin seçtiniz.", "competition_invalid",
			fiber.Map{"reason": string(competition.ErrTooManySelected)})
	case errors.Is(err, competition.ErrNotPredicted):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Bu aşama tahmin dosyasıyla puanlanmıyor. Önce aşamanın puanlama yöntemini değiştirin.",
			string(competition.PredictionsNotTaken))
	case errors.Is(err, competition.ErrPredictionNotFound):
		return problemDetailCode(c, fiber.StatusNotFound, "Not Found", "Seçtiğiniz tahminlerden biri yok ya da puanlanamadı. Listeyi yenileyin.", "prediction_not_found")
	case errors.Is(err, competition.ErrCompetesHere):
		return problemDetailCode(c, fiber.StatusForbidden, "Forbidden", "Yarıştığınız yarışmanın tahminlerini ve cevap anahtarını siz yönetemezsiniz.", "competes_here")
	}
	return competitionError(c, err)
}

// onStage runs do for the caller and the :id Competition's :stageId; its
// answer is never cached.
func (h *CompetitionPredictionHandler) onStage(c fiber.Ctx, do func(p authz.Principal, id, stageID uuid.UUID) (any, int, error)) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	p, err := caller(c)
	if err != nil {
		return predictionError(c, err)
	}
	id, ok := pathID(c, "id")
	if !ok {
		return badID(c, "id")
	}
	stageID, ok := pathID(c, "stageId")
	if !ok {
		return badID(c, "stageId")
	}
	out, status, err := do(p, id, stageID)
	if err != nil {
		return predictionError(c, err)
	}
	return c.Status(status).JSON(out)
}

// stageMetricKey is what is known of a Stage's answer key, null without one.
type stageMetricKey struct {
	Key *competition.MetricKey `json:"key"`
} //	@name	CompetitionStageMetricKey

// predictionFile is an uploaded file of one of the two purposes.
type predictionFile struct {
	MediaID uuid.UUID `json:"mediaId" format:"uuid"`
} //	@name	CompetitionPredictionFile

// predictionSelection is every prediction the Entrant chooses.
type predictionSelection struct {
	PredictionIDs []uuid.UUID `json:"predictionIds"`
} //	@name	CompetitionPredictionSelection

// Key is GET /v1/competitions/{id}/stages/{stageId}/metric-key.
//
//	@Summary		Aşamanın cevap anahtarını al
//	@Description	Tahmin dosyasıyla puanlanan aşamanın (strategy metric) cevap anahtarından bilinenler: sütunları, satır sayısı ve kaç satırın herkese açık puana girdiği. Anahtarın içeriği hiç kimseye dönmez. key null ise anahtar yok ya da aşama tahminle puanlanmıyor. ready false ise anahtar başka bir ölçü için yüklenmiş, yeniden yüklenmeli. locked true ise puanlanmış ya da sırada bekleyen tahmin var, anahtar değişmez; yalnız puanlanamamış (failed) tahminler anahtarı kilitlemez. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_METRIC on iken var (off iken 404). Yetki: yarışmayı düzenleyebilenler, görevliler dahil.
//	@ID				getCompetitionMetricKey
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string	true	"Aşama"	format(uuid)
//	@Success		200		{object}	CompetitionStageMetricKey
//	@Failure		400		{object}	openapi.Problem	"id ya da stageId geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı düzenleme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Yarışma yok, arşivde ya da kişi etkinliği göremiyor (not_found); aşama yok (stage_not_found)"
//	@Router			/competitions/{id}/stages/{stageId}/metric-key [get]
func (h *CompetitionPredictionHandler) Key(c fiber.Ctx) error {
	return h.onStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		key, err := h.svc.Key(c.Context(), p, id, stageID)
		return stageMetricKey{key}, fiber.StatusOK, err
	})
}

// SetKey is PUT /v1/competitions/{id}/stages/{stageId}/metric-key.
//
//	@Summary		Aşamanın cevap anahtarını yaz
//	@Description	mediaId, önce POST /v1/media ile purpose=competition_answer_key yüklenen CSV dosyasıdır: ilk satırı başlık, iki sütun (satırın kimliği ve doğru değer), UTF-8, en çok 10 MiB ve 200000 satır. Sütunlar virgülle ayrılır, sayılarda ondalık ayırıcı noktadır. Dosya okunup denetlenir; okunamazsa 422 metric_key_invalid (reason, varsa line). Hangi satırların herkese açık puana girdiğini core rastgele seçer; kimse seçemez ve hiçbir yanıtta yer almaz. Aynı dosya yeniden gelirse bir şey yazılmaz. Puanlanmış ya da sırada bekleyen tahmin varken anahtar değişmez (409 predictions_exist); yalnız puanlanamamış tahminler varsa değişir. Yarışmanın geçmişine içeriği olmadan yazılır. Yarışmanın kendisinde yarışan düzenleyici yazamaz. Rota yalnız COMPETITION_METRIC on iken var (off iken 404). Yetki: yarışmayı düzenleyebilenler, görevliler dahil.
//	@ID				setCompetitionMetricKey
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string						true	"Aşama"	format(uuid)
//	@Param			body	body		CompetitionPredictionFile	true	"Yüklenen cevap anahtarı"
//	@Success		200		{object}	CompetitionStageMetricKey
//	@Failure		400		{object}	openapi.Problem	"id ya da stageId (invalid_id) ya da gövde (invalid_body) geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı düzenleme yetkisi yok (forbidden) ya da kişi bu yarışmada yarışıyor (competes_here)"
//	@Failure		404		{object}	openapi.Problem	"Yarışma yok, arşivde ya da kişi etkinliği göremiyor (not_found); aşama yok (stage_not_found)"
//	@Failure		409		{object}	openapi.Problem	"Aşama tahmin dosyasıyla puanlanmıyor (predictions_not_taken), puanlanmış ya da bekleyen tahmin var (predictions_exist), aşamanın ölçüsü o arada değişmiş (stage_changed) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422		{object}	openapi.Problem	"Dosya anahtar olarak okunamıyor (metric_key_invalid; reason: unreadable, columns, row_count, row_twice, value; line), çağıranın bunun için yüklediği bir dosya değil, süresi dolmuş ya da başka yerde kullanılıyor (file_invalid) ya da özel Media kapalı (private_media_disabled)"
//	@Failure		503		{object}	openapi.Problem	"Özel Media deposuna ulaşılamıyor (private_media_unavailable; Retry-After)"
//	@Router			/competitions/{id}/stages/{stageId}/metric-key [put]
func (h *CompetitionPredictionHandler) SetKey(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	var in predictionFile
	if err := decodeStrict(c.Body(), &in); err != nil || in.MediaID == uuid.Nil {
		return badBody(c)
	}
	return h.onStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		key, err := h.svc.SetKey(c.Context(), p, id, stageID, in.MediaID)
		return stageMetricKey{key}, fiber.StatusOK, err
	})
}

// Mine is GET /v1/competitions/{id}/stages/{stageId}/predictions/mine.
//
//	@Summary		Kendi tahminlerimi al
//	@Description	Çağıranın bu aşamadaki yarışmacısının (kendisi ya da takımı) tahminleri, son gönderilen önce, ve aşamanın ne aldığı. settings null ise aşama şu an tahmin almıyor. publicScore satırların bir bölümünden hesaplanan ve yarışma sürerken tabloda görünen puandır; privateScore öteki satırlarındır, sonuç ilan edilene kadar yanıtta hiç yer almaz. state queued puanlanmayı bekler, failed puanlanamamıştır (failure ve varsa failureLine). canSubmit false ise submitRefusal nedenidir: competition_status, predictions_not_taken, predictions_not_open, predictions_closed, prediction_daily_limit. leftToday bugün (Türkiye saati) kalan haktır; puanlanamayan dosya haktan düşmez ama günde en çok 20 tanesi alınır. Aşamada etkin yarışmacısı olmayan herkes, düzenleyiciler dahil, yarışma ya da aşama yokmuş gibi 404 alır. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_METRIC on iken var (off iken 404). Yetki: yarışmacının kendisi ya da takımının şu anki üyesi.
//	@ID				listMyCompetitionPredictions
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string	true	"Aşama"	format(uuid)
//	@Success		200		{object}	competition.MyPredictions
//	@Failure		400		{object}	openapi.Problem	"id ya da stageId geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı"
//	@Failure		404		{object}	openapi.Problem	"Yarışma ya da aşama yok ya da çağıran bu aşamada yarışmıyor"
//	@Router			/competitions/{id}/stages/{stageId}/predictions/mine [get]
func (h *CompetitionPredictionHandler) Mine(c fiber.Ctx) error {
	return h.onStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		mine, err := h.svc.Mine(c.Context(), p, id, stageID)
		return mine, fiber.StatusOK, err
	})
}

// Submit is POST /v1/competitions/{id}/stages/{stageId}/predictions.
//
//	@Summary		Tahmin dosyası gönder
//	@Description	Çağıranın yarışmacısı (kendisi ya da takımı) adına bir tahmin dosyası gönderir. mediaId, önce POST /v1/media ile purpose=competition_prediction yüklenen ve çağıranın yüklediği, hiçbir şeye bağlı olmayan CSV dosyasıdır; ilk satırı ve kimlikleri cevap anahtarınınkilerle aynı olmalı, her satır bir kez geçmeli. Dosya sıraya girer (state queued), birkaç saniye içinde puanlanır; okunamayan dosya failed olur ve haktan düşmez. Günlük hak yarışmacınındır, takım birlikte kullanır; gün Türkiye saatiyledir. Aynı mediaId yeniden gelirse yeni tahmin yazılmaz, 200 ile o tahmin döner. Aşamada etkin yarışmacısı olmayan herkes, düzenleyiciler dahil, yarışma ya da aşama yokmuş gibi 404 alır. Rota yalnız COMPETITION_METRIC on iken var (off iken 404). Yetki: yarışmacının kendisi ya da takımının şu anki üyesi.
//	@ID				submitCompetitionPrediction
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string						true	"Aşama"	format(uuid)
//	@Param			body	body		CompetitionPredictionFile	true	"Yüklenen tahmin dosyası"
//	@Success		201		{object}	competition.Prediction
//	@Success		200		{object}	competition.Prediction	"Bu dosya zaten gönderilmiş"
//	@Failure		400		{object}	openapi.Problem	"id ya da stageId (invalid_id) ya da gövde (invalid_body) geçersiz, dosya aşamanın aldığından büyük (competition_invalid; reason submission_file_too_big)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı ya da hesabı silinmekte olan kişi"
//	@Failure		404		{object}	openapi.Problem	"Yarışma ya da aşama yok ya da çağıran bu aşamada yarışmıyor"
//	@Failure		409		{object}	openapi.Problem	"Şu an tahmin alınmıyor: competition_status, predictions_not_taken, predictions_not_open, predictions_closed, prediction_daily_limit"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422		{object}	openapi.Problem	"Dosya çağıranın bunun için yüklediği bir dosya değil, süresi dolmuş ya da başka yerde kullanılıyor (file_invalid)"
//	@Router			/competitions/{id}/stages/{stageId}/predictions [post]
func (h *CompetitionPredictionHandler) Submit(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	var in predictionFile
	if err := decodeStrict(c.Body(), &in); err != nil || in.MediaID == uuid.Nil {
		return badBody(c)
	}
	return h.onStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		prediction, created, err := h.svc.Submit(c.Context(), p, id, stageID, in.MediaID)
		if created {
			return prediction, fiber.StatusCreated, err
		}
		return prediction, fiber.StatusOK, err
	})
}

// Select is PUT /v1/competitions/{id}/stages/{stageId}/predictions/final.
//
//	@Summary		Sonuç için tahminlerimi seç
//	@Description	Yarışmacının sonuca girecek tahminlerini belirler; gövde seçimin tamamıdır, boş liste seçimi kaldırır. En çok finalSelections tane seçilir; sonuç, seçilenlerin privateScore değerlerinin en iyisidir. Eksik kalan yer, en iyi publicScore ile doldurulur. Puanlanmayı bekleyen tahmin de seçilebilir, puanlanamayan seçilemez. Aşama süresince ve sonuç ilan edilene kadar değiştirilebilir. Rota yalnız COMPETITION_METRIC on iken var (off iken 404). Yetki: yarışmacının kendisi ya da takımının şu anki üyesi.
//	@ID				selectCompetitionPredictions
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string							true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string							true	"Aşama"	format(uuid)
//	@Param			body	body		CompetitionPredictionSelection	true	"Seçilen tahminlerin tamamı"
//	@Success		200		{object}	competition.MyPredictions
//	@Failure		400		{object}	openapi.Problem	"id ya da stageId (invalid_id) ya da gövde (invalid_body) geçersiz, izin verilenden fazla seçim (competition_invalid; reason too_many_selected)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı"
//	@Failure		404		{object}	openapi.Problem	"Yarışma ya da aşama yok ya da çağıran bu aşamada yarışmıyor (not_found); seçilenlerden biri yarışmacının tahmini değil ya da puanlanamamış (prediction_not_found)"
//	@Failure		409		{object}	openapi.Problem	"Şu an seçim yapılmıyor: competition_status, predictions_not_taken, predictions_not_open, predictions_closed"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/stages/{stageId}/predictions/final [put]
func (h *CompetitionPredictionHandler) Select(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	var in predictionSelection
	if err := decodeStrict(c.Body(), &in); err != nil || in.PredictionIDs == nil {
		return badBody(c)
	}
	return h.onStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		mine, err := h.svc.Select(c.Context(), p, id, stageID, in.PredictionIDs)
		return mine, fiber.StatusOK, err
	})
}

// List is GET /v1/competitions/{id}/stages/{stageId}/predictions.
//
//	@Summary		Bir yarışmacının tahminlerini listele
//	@Description	entrantId yarışmacısının bu aşamadaki bütün tahminleri, son gönderilen önce, iki puanıyla (publicScore, privateScore). Dosyanın kendisi hiç kimseye dönmez. Yarışmanın kendisinde yarışan düzenleyici sonuç ilan edilene kadar okuyamaz, yalnız kendi tahminlerini görür. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_METRIC on iken var (off iken 404). Yetki: yarışmayı düzenleyebilenler, görevliler dahil.
//	@ID				listCompetitionPredictions
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id			path		string	true	"Yarışma"	format(uuid)
//	@Param			stageId		path		string	true	"Aşama"	format(uuid)
//	@Param			entrantId	query		string	true	"Yarışmacı"	format(uuid)
//	@Success		200			{array}		competition.Prediction
//	@Failure		400			{object}	openapi.Problem	"id ya da stageId (invalid_id) ya da entrantId (invalid_query) geçersiz ya da eksik"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Yarışmayı düzenleme yetkisi yok (forbidden) ya da kişi bu yarışmada yarışıyor (competes_here)"
//	@Failure		404			{object}	openapi.Problem	"Yarışma yok, arşivde ya da kişi etkinliği göremiyor (not_found); aşama yok (stage_not_found)"
//	@Router			/competitions/{id}/stages/{stageId}/predictions [get]
func (h *CompetitionPredictionHandler) List(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	entrant, err := uuid.Parse(c.Query("entrantId"))
	if err != nil {
		return badQuery(c, "entrantId")
	}
	return h.onStage(c, func(p authz.Principal, id, stageID uuid.UUID) (any, int, error) {
		list, err := h.svc.List(c.Context(), p, id, stageID, entrant)
		return list, fiber.StatusOK, err
	})
}
