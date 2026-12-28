package handlers

import (
	"errors"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
	"github.com/skylab-kulubu/core-backend/internal/competition/scoring"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// CompetitionJudgingHandler serves who judges a Competition, and what its
// judges do (docs/competition-judging.md, COMPETITION_JUDGING).
type CompetitionJudgingHandler struct {
	svc *competition.Judging
}

func NewCompetitionJudgingHandler(svc *competition.Judging) *CompetitionJudgingHandler {
	return &CompetitionJudgingHandler{svc: svc}
}

var judgingInputDetails = map[competition.InvalidReason]string{
	competition.ErrJudgeNoAccount:      "Bu kişinin hesabı yok ya da siliniyor. Önce e-skylab'a bir kez giriş yapması gerekir.",
	competition.ErrJudgeStages:         "Seçilen aşamalardan biri bu yarışmada yok ya da iki kez seçilmiş.",
	competition.ErrJudgeScores:         "Her kritere, kendi ölçeğinin içinde bir puan verin.",
	competition.ErrJudgePick:           "Bu aşamada böyle bir sıra verilmiyor.",
	competition.ErrJudgeCommentTooLong: "Yorum en çok 2000 karakter olabilir.",
}

func judgingError(c fiber.Ctx, err error) error {
	var reason competition.InvalidReason
	switch {
	case errors.As(err, &reason) && judgingInputDetails[reason] != "":
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", judgingInputDetails[reason], "competition_invalid", fiber.Map{"reason": string(reason)})
	case errors.Is(err, competition.ErrJudgeAssigned):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Bu kişi zaten bu yarışmanın jürisinde.", "judge_assigned")
	case errors.Is(err, competition.ErrJudgeStillAssigned):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Bu kişi hâlâ jüride. Puanlarını saymamak için önce jüriden çıkarın.", "judge_assigned")
	case errors.Is(err, competition.ErrJudgeNotFound):
		return problemDetailCode(c, fiber.StatusNotFound, "Not Found", "Bu kişi bu yarışmanın jürisinde değil.", "judge_not_found")
	case errors.Is(err, competition.ErrJudgingEnded):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Etkinliğin üzerinden 30 gün geçti, yarışma artık değerlendirilmez. Etkinliğin tarihi yanlışsa önce onu düzeltin.", "judging_ended")
	case errors.Is(err, competition.ErrResultPublished):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Sonuç ilan edildi, puanlar artık değişmez.", "result_published")
	case errors.Is(err, competition.ErrPickTaken):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Bu sırayı başka bir teslime verdiniz. Önce onu geri alın; o teslim kuyruğunuzda yoksa içeriği silinmiştir, başka bir sıra verin.", "pick_taken")
	case errors.Is(err, competition.ErrCompetesHere):
		return problemDetailCode(c, fiber.StatusForbidden, "Forbidden", "Yarıştığınız yarışmada jürinin puanlarını göremez ve yönetemezsiniz. Bunu başka bir düzenleyici yapar.", "competes_here")
	case errors.Is(err, competition.ErrSubmissionChanged):
		return problemDetailCode(c, fiber.StatusConflict, "Conflict", "Bu teslim artık puanlanmıyor: yenisi gelmiş ya da değerlendirmeden çıkarılmış olabilir. Kuyruğu yenileyin.", "submission_changed")
	case errors.Is(err, identity.ErrClubMembersUnavailable):
		return directoryUnavailable(c)
	}
	return submissionError(c, err)
}

// onID runs do for the caller and the :id Competition or submission; its answer
// is never cached.
func (h *CompetitionJudgingHandler) onID(c fiber.Ctx, do func(p authz.Principal, id uuid.UUID) (any, int, error)) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	p, err := caller(c)
	if err != nil {
		return judgingError(c, err)
	}
	id, ok := pathID(c, "id")
	if !ok {
		return badID(c, "id")
	}
	out, status, err := do(p, id)
	if err != nil {
		return judgingError(c, err)
	}
	if out == nil {
		return c.SendStatus(status)
	}
	return c.Status(status).JSON(out)
}

// Judges is GET /v1/competitions/{id}/judges.
//
//	@Summary		Yarışmanın jürisini listele
//	@Description	Önce bugünkü jüri, en eski atama önde; sonra jüriden çıkarılan ama puan vermiş olanlar (revokedAt dolu). scoresExcludedAt, puanları sayılmayan jüride gelir; çağıran bu yarışmada yarışıyorsa hiç gelmez. stageIds jürinin puanladığı aşamalardır, boşsa jürili her aşama. Kişinin hesabı silinince ya da etkinliğin üzerinden 90 gün geçince userId gelmez, name 'Silinmiş kullanıcı' olur; puanları durur. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_JUDGING on iken var (off iken 404). Yetki: yarışmayı yönetenler, görevliler dahil.
//	@ID				listCompetitionJudges
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Yarışma"	format(uuid)
//	@Success		200	{array}		competition.Judge
//	@Failure		400	{object}	openapi.Problem	"id geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Yarışmayı okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Router			/competitions/{id}/judges [get]
func (h *CompetitionJudgingHandler) Judges(c fiber.Ctx) error {
	return h.onID(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		judges, err := h.svc.Judges(c.Context(), p, id)
		return judges, fiber.StatusOK, err
	})
}

// Progress is GET /v1/competitions/{id}/stages/{stageId}/judging.
//
//	@Summary		Jürinin ilerlemesini getir
//	@Description	Aşamanın jürisi (sonda, çıkarılan ama puan vermiş olanlar), değerlendirilen teslimler (her yarışmacının son teslimi, ilk gönderilen önde) ve her birinin her jürideki durumu: scored, incomplete (aşama bugün daha fazlasını istiyor), pending, recused, own_entrant. İlk ilana kadar yalnız durum gelir; ilandan sonra given ile jürinin verdiği puan, sıra ve yorum da gelir; teslimler, yayınlanmış sonuçların herhangi birinde sayılanlar ile bugün sayılanlardır: biri sonradan çıkarılsa ya da içeriği silinse de durur. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_JUDGING on iken var (off iken 404). Yetki: yarışmayı düzenleyebilen ve orada yarışmayanlar, görevliler dahil.
//	@ID				getCompetitionJudging
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Param			stageId	path		string	true	"Aşama"	format(uuid)
//	@Success		200		{object}	competition.JudgingProgress
//	@Failure		400		{object}	openapi.Problem	"id ya da stageId geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı düzenleme yetkisi yok (forbidden) ya da çağıran bu yarışmada yarışıyor (competes_here)"
//	@Failure		404		{object}	openapi.Problem	"Aşama yok ya da jürili değil (stage_not_found); etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Router			/competitions/{id}/stages/{stageId}/judging [get]
func (h *CompetitionJudgingHandler) Progress(c fiber.Ctx) error {
	stageID, ok := pathID(c, "stageId")
	if !ok {
		return badID(c, "stageId")
	}
	return h.onID(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		progress, err := h.svc.Progress(c.Context(), p, id, stageID)
		return progress, fiber.StatusOK, err
	})
}

// Assign is POST /v1/competitions/{id}/judges.
//
//	@Summary		Yarışmaya jüri üyesi ata
//	@Description	Kişi yarışmacıların teslimlerini görür ve jürili aşamalarda puan verir; başka yetkisi olmaz. Kulüp üyesi olması gerekmez, core'da hesabı olması yeter. stageIds verilirse yalnız o aşamalar, verilmezse ya da boşsa jürili her aşama. Aşamalarını değiştirmek için kişi çıkarılıp yeniden atanır; daha önce verdiği puanlar ve çekilmeleri durur. Yarışmacının üyesi olan kişi de atanabilir, kendi takımının teslimini göremez ve puanlayamaz. Atama yarışmanın geçmişine yazılır; kişiye haber verilmez. Çağıran bu yarışmada yarışıyorsa yanıtta scoresExcludedAt gelmez. Rota yalnız COMPETITION_JUDGING on iken var (off iken 404). Yetki: görevli atayabilenler (yanıttaki can.assignJudges).
//	@ID				assignCompetitionJudge
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string					true	"Yarışma"	format(uuid)
//	@Param			body	body		competition.JudgeInput	true	"Jüri üyesi olacak kişi"
//	@Success		201		{object}	competition.Judge
//	@Failure		400		{object}	openapi.Problem	"id (invalid_id) ya da gövde (invalid_body) geçersiz, kişinin hesabı yok ya da aşama bu yarışmada yok (competition_invalid; reason: judge_no_account, judge_stages_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Jüri atama yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Kişi zaten jüride (judge_assigned), etkinliğin üzerinden 30 gün geçmiş (judging_ended), yarışma iptal edilmiş (competition_status) ya da atama o sırada geri alındı (competition_conflict)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/judges [post]
func (h *CompetitionJudgingHandler) Assign(c fiber.Ctx) error {
	var in competition.JudgeInput
	if err := decodeStrict(c.Body(), &in); err != nil || in.UserID == uuid.Nil {
		return badBody(c)
	}
	return h.onID(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		judge, err := h.svc.Assign(c.Context(), p, id, in)
		return judge, fiber.StatusCreated, err
	})
}

// Revoke is DELETE /v1/competitions/{id}/judges/{judgeId}.
//
//	@Summary		Jüri üyesini çıkar
//	@Description	Kişi o andan sonra teslimleri göremez ve puan veremez. Verdiği puanlar durur ve sayılır; sayılmasın isteniyorsa ardından PATCH. Çıkarma yarışmanın geçmişine yazılır; kişi sonra yeniden atanabilir. İptal edilmiş yarışmada da çalışır. Rota yalnız COMPETITION_JUDGING on iken var (off iken 404). Yetki: jüri atayabilenler.
//	@ID				revokeCompetitionJudge
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Param			id		path	string	true	"Yarışma"	format(uuid)
//	@Param			judgeId	path	string	true	"Jüri kaydının kimliği (id), kişinin değil"	format(uuid)
//	@Success		204		"Çıkarıldı"
//	@Failure		400		{object}	openapi.Problem	"id ya da judgeId geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Jüri atama yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Kişi bu yarışmanın jürisinde değil (judge_not_found); etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/judges/{judgeId} [delete]
func (h *CompetitionJudgingHandler) Revoke(c fiber.Ctx) error {
	judgeID, ok := pathID(c, "judgeId")
	if !ok {
		return badID(c, "judgeId")
	}
	return h.onID(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		return nil, fiber.StatusNoContent, h.svc.Revoke(c.Context(), p, id, judgeID)
	})
}

// JudgeScoresInput is whether what a judge gave is left out of the scores, and
// why: needed to leave it out.
type JudgeScoresInput struct {
	ScoresExcluded *bool  `json:"scoresExcluded"`
	Reason         string `json:"reason,omitempty" example:"Bütün teslimlere aynı puanı verdi"`
}

// ExcludeScores is PATCH /v1/competitions/{id}/judges/{judgeId}.
//
//	@Summary		Çıkarılan jüri üyesinin puanlarını sayma
//	@Description	scoresExcluded true: jüriden çıkarılan kişinin verdiği puanlar ortalamaya ve normalleştirmeye girmez. false: yeniden sayılır. Puanlar silinmez. Saymamak için neden zorunlu (reason, en çok 1000 karakter), yeniden saymak için değil; kimin yaptığı ve nedeni yarışmanın geçmişine yazılır, jüri üyesi görmez. İlk sonuç ilan edilene kadar değişir. Kişi yeniden atanırsa işaret durur, yeni puanları da sayılmaz. Aynı isteğin tekrarı bir şeyi değiştirmez. Rota yalnız COMPETITION_JUDGING on iken var (off iken 404). Yetki: jüri atayabilenler; bu yarışmada yarışan düzenleyici yapamaz.
//	@ID				excludeCompetitionJudgeScores
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Param			id		path	string				true	"Yarışma"	format(uuid)
//	@Param			judgeId	path	string				true	"Jüri kaydının kimliği (id), kişinin değil"	format(uuid)
//	@Param			body	body	JudgeScoresInput	true	"Puanlar sayılmasın mı"
//	@Success		204		"Kaydedildi"
//	@Failure		400		{object}	openapi.Problem	"id ya da judgeId (invalid_id) ya da gövde (invalid_body) geçersiz, neden yok (reason_required) ya da çok uzun (competition_invalid; reason: reason_too_long)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Jüri atama yetkisi yok (forbidden) ya da çağıran bu yarışmada yarışıyor (competes_here)"
//	@Failure		404		{object}	openapi.Problem	"Jüri kaydı bu yarışmada yok (judge_not_found); etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak) (not_found)"
//	@Failure		409		{object}	openapi.Problem	"Kişi hâlâ jüride (judge_assigned), sonuç ilan edilmiş (result_published) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/judges/{judgeId} [patch]
func (h *CompetitionJudgingHandler) ExcludeScores(c fiber.Ctx) error {
	judgeID, ok := pathID(c, "judgeId")
	if !ok {
		return badID(c, "judgeId")
	}
	var in JudgeScoresInput
	if err := decodeStrict(c.Body(), &in); err != nil || in.ScoresExcluded == nil {
		return badBody(c)
	}
	return h.onID(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		return nil, fiber.StatusNoContent, h.svc.ExcludeScores(c.Context(), p, id, judgeID, *in.ScoresExcluded, in.Reason)
	})
}

// Candidates is GET /v1/competitions/{id}/judge-candidates.
//
//	@Summary		Jüri üyesi olabilecek kişileri ara
//	@Description	q bir addır ya da tam bir e-posta adresidir. Adla: adında q'nun her kelimesi geçen, hesabı açık Üyeler (görevli aramasıyla aynı), en çok 10; email okul e-postasının maskelisi, yoksa gelmez. Tam adresle: o adresle hesabı olan kişi, Üye olmasa da; adresin bir kısmıyla kimse bulunmaz. judge, kişinin zaten jüride olduğunu söyler. Yanıt saklanmaz (no-store). Kişi başına dakikada 30 arama. Rota yalnız COMPETITION_JUDGING on iken var (off iken 404). Yetki: jüri atayabilenler.
//	@ID				listCompetitionJudgeCandidates
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Yarışma"	format(uuid)
//	@Param			q	query		string	true	"Ad ya da soyad, 3–64 karakter, ya da tam e-posta adresi"
//	@Success		200	{array}		competition.JudgeCandidate
//	@Failure		400	{object}	openapi.Problem	"id geçersiz (invalid_id) ya da q çok kısa ya da uzun (competition_invalid; reason: staff_query_too_short, staff_query_too_long)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Jüri atama yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		429	{object}	openapi.Problem	"Dakikada 30 arama aşıldı (staff_search_rate_limited; retryAfterSeconds)"
//	@Failure		503	{object}	openapi.Problem	"Üyelik okunamıyor (directory_unavailable, Retry-After)"
//	@Router			/competitions/{id}/judge-candidates [get]
func (h *CompetitionJudgingHandler) Candidates(c fiber.Ctx) error {
	return h.onID(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		people, err := h.svc.Candidates(c.Context(), p, id, c.Query("q"))
		return people, fiber.StatusOK, err
	})
}

// Queue is GET /v1/judging/queue.
//
//	@Summary		Jüri kuyruğum
//	@Description	Çağıranın jürisinde olduğu ve şu an değerlendirilen yarışmalar; her birinde puanladığı aşamalar, o aşamada ne istendiği (criteria: kriter başına min–max arası puan; ya da picks: kaç sıra verileceği) ve teslimler. Her yarışmacının yalnız son teslimi vardır, ilk gönderilen önde. Kendi takımının, çekildiği yarışmacının, reddedilen, gizlenen, diskalifiye edilen teslimler ile yarışmadan ayrılan yarışmacılar kuyrukta yoktur. scored, çağıranın bugün istenen her şeyi verdiğidir: yarışmacı yeniden teslim ederse ya da kritere dokunulursa yeniden false olur. Yarışma açık, sürüyor ya da kapalıyken, ilk ilana kadar ve etkinlikten en çok 30 gün sonraya kadar listelenir. Başka jürinin puanı hiçbir yerde görünmez. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_JUDGING on iken var (off iken 404). Yetki: girişli herkes; jüri olmayan boş liste alır.
//	@ID				getMyJudgingQueue
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}		competition.JudgingCompetition
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Servis hesabı (forbidden)"
//	@Router			/judging/queue [get]
func (h *CompetitionJudgingHandler) Queue(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	p, err := caller(c)
	if err != nil {
		return judgingError(c, err)
	}
	queue, err := h.svc.Queue(c.Context(), p)
	if err != nil {
		return judgingError(c, err)
	}
	return c.JSON(queue)
}

// Submission is GET /v1/judging/submissions/{id}.
//
//	@Summary		Kuyruğumdaki teslimi aç
//	@Description	id teslim sürümünün kimliğidir, kuyruktan alınır. Bağlantılar, dosyalar, geç gelip gelmediği, aşamada ne istendiği ve çağıranın daha önce verdiği (given; yoksa null). Kimin gönderdiği ve düzenleyicinin notu gelmez. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_JUDGING on iken var (off iken 404). Yetki: teslimin aşamasının jürisi; o yarışmacının içinde olan ya da ondan çekilen jüri dahil başka herkes, yokmuş gibi 404 alır.
//	@ID				getJudgingSubmission
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Teslim sürümü"	format(uuid)
//	@Success		200	{object}	competition.JudgingView
//	@Failure		400	{object}	openapi.Problem	"id geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Servis hesabı (forbidden)"
//	@Failure		404	{object}	openapi.Problem	"Teslim yok ya da çağıran onu değerlendirmiyor"
//	@Failure		409	{object}	openapi.Problem	"Yarışmacının daha yeni bir teslimi var ya da teslim değerlendirmeden çıktı (submission_changed), sonuç ilan edildi (result_published), yarışma iptal edildi (competition_status) ya da etkinliğin üzerinden 30 gün geçti (judging_ended)"
//	@Router			/judging/submissions/{id} [get]
func (h *CompetitionJudgingHandler) Submission(c fiber.Ctx) error {
	return h.onID(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		view, err := h.svc.Submission(c.Context(), p, id)
		return view, fiber.StatusOK, err
	})
}

// Score is PUT /v1/judging/submissions/{id}/scores.
//
//	@Summary		Teslime puan ver
//	@Description	Çağıranın bu teslim için verdiği önceki puanın yerine geçer; önceki, yorumu silinerek kayıtta durur. scores, aşamanın her kriterini bir kez ve ölçeğinin içinde, en çok üç ondalıkla taşır. Sıra verilen aşamada (picks) scores yoktur: pick 1..picks arasındadır, bakılıp seçilmeyen teslim için null; aynı sıra tek teslime verilir, içeriği silinen teslim de sırasını korur. comment isteğe bağlıdır, en çok 2000 karakter; yalnız yazan görür ve etkinlikten bir yıl sonra silinir. Aynı istek yeniden gelirse bir şey değişmez. Verilmiş puanın değişmesi yarışmanın geçmişine yazılır (puanın kendisi değil). İlk ilandan sonra puan verilmez. Rota yalnız COMPETITION_JUDGING on iken var (off iken 404). Yetki: teslimin aşamasının jürisi; başkası 404 alır.
//	@ID				scoreJudgingSubmission
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Teslim sürümü"	format(uuid)
//	@Param			body	body		competition.JudgeCardInput	true	"Kriter puanları ya da sıra, ve yorum"
//	@Success		200		{object}	competition.JudgeCard
//	@Failure		400		{object}	openapi.Problem	"id (invalid_id), gövde (invalid_body) ya da bir puan (invalid_points) geçersiz; kriter eksik, fazla ya da ölçeğin dışında, sıra yok ya da yorum uzun (competition_invalid; reason: judge_scores_invalid, judge_pick_invalid, judge_comment_too_long)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı (forbidden)"
//	@Failure		404		{object}	openapi.Problem	"Teslim yok ya da çağıran onu değerlendirmiyor"
//	@Failure		409		{object}	openapi.Problem	"Sıra başka bir teslime verilmiş (pick_taken), teslim artık puanlanmıyor (submission_changed), sonuç ilan edildi (result_published), yarışma iptal edildi (competition_status), etkinliğin üzerinden 30 gün geçti (judging_ended) ya da yazım o sırada geri alındı (competition_conflict)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/judging/submissions/{id}/scores [put]
func (h *CompetitionJudgingHandler) Score(c fiber.Ctx) error {
	var in competition.JudgeCardInput
	if err := decodeStrict(c.Body(), &in); errors.Is(err, scoring.ErrInvalidPoints) {
		return competitionError(c, scoring.ErrInvalidPoints)
	} else if err != nil {
		return badBody(c)
	}
	return h.onID(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		card, err := h.svc.Score(c.Context(), p, id, in)
		return card, fiber.StatusOK, err
	})
}

// Recuse is POST /v1/judging/submissions/{id}/recuse.
//
//	@Summary		Yarışmacıyı değerlendirmekten çekil
//	@Description	Teslimin sahibi yarışmacı çağıranın kuyruğundan her aşamada ve bütün teslimleriyle kalıcı olarak çıkar; ona verdiği puanlar sayılmaz, yorumları silinir. Geri alınmaz. Çekilme yarışmanın geçmişine yazılır, sebep sorulmaz. Yeniden çekilmek bir şey değiştirmez. Rota yalnız COMPETITION_JUDGING on iken var (off iken 404). Yetki: teslimin aşamasının jürisi; başkası 404 alır.
//	@ID				recuseFromJudgingSubmission
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Param			id	path	string	true	"Teslim sürümü"	format(uuid)
//	@Success		204	"Çekildi"
//	@Failure		400	{object}	openapi.Problem	"id geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Servis hesabı (forbidden)"
//	@Failure		404	{object}	openapi.Problem	"Teslim yok ya da çağıran onu değerlendirmiyor"
//	@Failure		409	{object}	openapi.Problem	"Sonuç ilan edildi (result_published), yarışma iptal edildi (competition_status), etkinliğin üzerinden 30 gün geçti (judging_ended) ya da yazım o sırada geri alındı (competition_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/judging/submissions/{id}/recuse [post]
func (h *CompetitionJudgingHandler) Recuse(c fiber.Ctx) error {
	return h.onID(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		return nil, fiber.StatusNoContent, h.svc.Recuse(c.Context(), p, id)
	})
}

// FileLink is POST /v1/judging/submissions/{id}/files/{mediaId}/link.
//
//	@Summary		Kuyruğumdaki teslimin dosyasını aç
//	@Description	Dosyaya 5 dakika geçerli bir okuma bağlantısı verir. Yalnız virüs taraması temiz bulduğunda; verilen her bağlantı ve her açılış kayda geçer. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_JUDGING on iken var (off iken 404). Yetki: teslimin aşamasının jürisi; başkası 404 alır.
//	@ID				createJudgingSubmissionFileLink
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Teslim sürümü"	format(uuid)
//	@Param			mediaId	path		string	true	"Dosyanın Media kimliği"	format(uuid)
//	@Success		201		{object}	media.ReadLink
//	@Failure		400		{object}	openapi.Problem	"Kimliklerden biri geçersiz (invalid_id)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı (forbidden)"
//	@Failure		404		{object}	openapi.Problem	"Teslim ya da dosya yok ya da çağıran onu değerlendirmiyor"
//	@Failure		409		{object}	openapi.Problem	"Dosya taranıyor (media_scanning; retryAfterSeconds), teslim artık puanlanmıyor (submission_changed), sonuç ilan edildi (result_published), yarışma iptal edildi (competition_status) ya da etkinliğin üzerinden 30 gün geçti (judging_ended)"
//	@Failure		410		{object}	openapi.Problem	"Tarama dosyayı reddetti, silindi (media_rejected; scanResult)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422		{object}	openapi.Problem	"Özel Media kapalı (private_media_disabled)"
//	@Failure		503		{object}	openapi.Problem	"Özel Media deposuna ulaşılamıyor (private_media_unavailable; Retry-After)"
//	@Router			/judging/submissions/{id}/files/{mediaId}/link [post]
func (h *CompetitionJudgingHandler) FileLink(c fiber.Ctx) error {
	mediaID, ok := pathID(c, "mediaId")
	if !ok {
		return badID(c, "mediaId")
	}
	return h.onID(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		link, err := h.svc.FileLink(c.Context(), p, id, mediaID)
		return link, fiber.StatusCreated, err
	})
}
