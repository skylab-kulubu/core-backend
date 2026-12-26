package handlers

import (
	"errors"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/attendeeexport"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
)

// The import of external results and the leaderboard's file
// (docs/competitions.md "Importing results", "Leaderboard").

// importInputDetails are the details of a file that cannot be read as asked.
var importInputDetails = map[competition.InvalidReason]string{
	competition.ErrImportFormat:           "Dosya biçimi geçersiz. CSV, CTFd ya da Codeforces seçin.",
	competition.ErrImportFormatStage:      "Bu biçim aşamanın puanlama yöntemine uymuyor. Toplam puanlar elle puanlanan aşamaya, gönderimler sorularla puanlanan aşamaya aktarılır.",
	competition.ErrImportResultColumns:    "Dosyada gereken sütunlar yok. İlk satıra sütun adlarını yazın.",
	competition.ErrImportColumnsAmbiguous: "Dosyada aynı bilgi için birden fazla sütun var. Birini bırakıp ötekini silin.",
	competition.ErrImportMapping:          "Eşleme listesi okunamadı. Her satırda bir hesap ve bir yarışmacı olmalı, aynı hesap ya da aynı bilginin sütunu iki kez geçmemeli.",
	competition.ErrImportMappingRequired:  "Bu biçim için hangi hesabın kime ait olduğunu gösteren eşleme listesi gerekir.",
}

// resultImportProblem answers the errors only an import has; false leaves err
// to competitionError.
func resultImportProblem(c fiber.Ctx, err error) (bool, error) {
	var size *competition.ImportSizeError
	var refused *competition.ImportRefusedError
	var reason competition.InvalidReason
	switch {
	case errors.Is(err, errImportStageID):
		return true, badID(c, "stageId")
	case errors.Is(err, errImportFileRequired):
		return true, problemCode(c, fiber.StatusBadRequest, "Bad Request", "file_required")
	case errors.Is(err, errImportFileUnreadable):
		return true, problemCode(c, fiber.StatusBadRequest, "Bad Request", "file_unreadable")
	case errors.As(err, &size) && size.Rows:
		return true, problemWithFields(c, fiber.StatusRequestEntityTooLarge, "Content Too Large", "Dosyada çok fazla satır var. Dosyayı bölün.",
			"import_too_many_rows", fiber.Map{"maxRows": size.Max})
	case errors.As(err, &size) && size.Columns:
		return true, problemWithFields(c, fiber.StatusRequestEntityTooLarge, "Content Too Large", "Dosyada çok fazla sütun var. Gerekmeyen sütunları silin.",
			"import_too_many_columns", fiber.Map{"maxColumns": size.Max})
	case errors.As(err, &size):
		return true, problemWithFields(c, fiber.StatusRequestEntityTooLarge, "Content Too Large", "Dosya çok büyük.",
			"import_too_large", fiber.Map{"maxBytes": size.Max})
	case errors.As(err, &refused):
		return true, problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Dosyada yazılamayan sonuçlar var; hiçbiri yazılmadı.",
			"import_refused", fiber.Map{"refused": refused.Refused})
	case errors.Is(err, competition.ErrImportChanged):
		return true, problemDetailCode(c, fiber.StatusConflict, "Conflict", "Önizlemeden sonra yarışma ya da dosya değişti. Yeni önizlemeyi kontrol edip yeniden aktarın.", "import_changed")
	case errors.Is(err, competition.ErrNothingToImport):
		return true, problemDetailCode(c, fiber.StatusConflict, "Conflict", "Dosyada yazılacak yeni bir sonuç yok.", "nothing_to_import")
	case errors.Is(err, competition.ErrImportNotFound):
		return true, problemDetailCode(c, fiber.StatusNotFound, "Not Found", "Yarışmada böyle bir içe aktarma yok.", "import_not_found")
	case errors.Is(err, competition.ErrImportReverted):
		return true, problemDetailCode(c, fiber.StatusConflict, "Conflict", "Bu içe aktarma zaten geri alınmış.", "import_reverted")
	case errors.As(err, &reason) && importInputDetails[reason] != "":
		return true, problemWithFields(c, fiber.StatusBadRequest, "Bad Request", importInputDetails[reason], "competition_invalid",
			fiber.Map{"reason": string(reason)})
	}
	return false, nil
}

// competitionImportPreviewForm documents PreviewImport's multipart body.
type competitionImportPreviewForm struct {
	// File is the results, at most 5 MiB.
	File string `json:"file" validate:"required" format:"binary"`
	// Mapping is a CSV list of whose account in the source is whose, at most
	// 256 KiB: a column handle (or hesap) and one of ticketId, eposta, takim
	// or ad.
	Mapping string `json:"mapping" format:"binary"`
	Format  string `json:"format" validate:"required" enums:"csv,ctfd,codeforces_gym" example:"ctfd"`
	// StageID is the Stage the results are of; the first one when left out.
	StageID string `json:"stageId" format:"uuid"`
} //	@name	CompetitionImportPreviewRequest

// competitionImportForm documents ImportResults' multipart body.
type competitionImportForm struct {
	competitionImportPreviewForm
	// BasedOn is the preview's.
	BasedOn string `json:"basedOn" validate:"required"`
	// SkipRefused writes the rest when some results are refused.
	SkipRefused string `json:"skipRefused" enums:"true,false" example:"false"`
} //	@name	CompetitionImportRequest

// What is wrong with an import's multipart body, before its file is read.
var (
	errImportStageID        = errors.New("handlers: stageId is not an id")
	errImportFileRequired   = errors.New("handlers: the import has no file")
	errImportFileUnreadable = errors.New("handlers: the import's file cannot be read")
)

// readResultImport reads the parts a preview and an import share.
func readResultImport(c fiber.Ctx) (competition.ImportInput, error) {
	in := competition.ImportInput{Format: competition.ImportFormat(c.FormValue("format"))}
	if raw := c.FormValue("stageId"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return in, errImportStageID
		}
		in.StageID = &id
	}
	var err error
	if in.File, err = importPart(c, "file", competition.MaxImportFileBytes); err != nil {
		return in, err
	}
	in.Mapping, err = importPart(c, "mapping", competition.MaxImportMappingBytes)
	if errors.Is(err, errImportFileRequired) {
		err = nil
	}
	return in, err
}

// importPart is a file of the multipart body, at most max bytes.
func importPart(c fiber.Ctx, name string, max int) ([]byte, error) {
	header, err := c.FormFile(name)
	if err != nil || header == nil {
		return nil, errImportFileRequired
	}
	if header.Size > int64(max) {
		return nil, &competition.ImportSizeError{Max: max}
	}
	f, err := header.Open()
	if err != nil {
		return nil, errImportFileUnreadable
	}
	defer f.Close()
	return readUploadedFile(f, header.Size)
}

// PreviewImport is POST /v1/competitions/{id}/imports/preview.
//
//	@Summary		Dış sonuçları önizle
//	@Description	Başka bir yerde yapılan yarışmanın sonuç dosyasını okur ve içe aktarılsa ne yazılacağını döner; hiçbir şey yazmaz, dosyayı saklamaz. format: csv (core'un kendi biçimi), ctfd (CTFd'nin scoreboard CSV dışa aktarması) ya da codeforces_gym (Codeforces API'sinin contest.status yanıtı, JSON). Elle puanlanan (manual) aşamaya toplam puanlar aktarılır (csv: puan, varsa derece ve zaman; ctfd), sorularla puanlanan aşamaya gönderimler (csv: soru, sonuç, zaman; codeforces_gym). csv'de yarışmacı şu sütunlardan ilk dolu olanla bulunur: ticketId, eposta, takım, ad; ya da handle sütunuyla eşleme listesinden. ctfd'de kişiler e-postayla, takımlar takım adıyla, ikisi de eşleme listesiyle bulunur. codeforces_gym'de eşleme listesi zorunludur ve yalnız yarışma sırasındaki gönderimler (CONTESTANT) sayılır. Saat dilimi yazılmayan zaman İstanbul saatidir. entrants yazılacak sonuçları yarışmacı yarışmacı, refused yazılamayanları (kod, dosyadaki ad, ilk satır, satır sayısı), skipped karar gerektirmeyenleri (already_recorded: defterde zaten var; not_contestant), warnings dikkat edilecekleri sayar: file_imported (aynı dosya daha önce aktarıldı), submissions_same_minute (yazılacak count gönderim, aynı yarışmacının aynı soruda ve aynı dakikada daha önce aktarılmış ama bu dosyada olmayan bir gönderiminin yanına yazılacak; iki ayrı gönderim olabilir, ama aynı yarışma önce saniyeli sonra dakikalı dosyadan geldiyse iki kez sayılır), rejected_without_subtasks (yalnız IOI kurallarında: yazılacak count "rejected" gönderim, yarışmacının o soruda ne dosyada ne defterde kabul edilen gönderimi var; dosyada alt görev puanı olmadığı için her biri 0 puan alır, puan alanlar elle girilir), external_rank_unused (kaynak eşit puanlıları ayırmış, aşama ayırmıyor; tieChain'e external_rank eklenebilir), external_rank_contradicts (kaynağın sırası puanlarla çelişiyor), entrants_missing (dosyada sonucu olmayan yarışmacı var). Yanıtta e-posta maskelidir. basedOn içe aktarma isteğinde gönderilir. verdict_changed: defterde aynı gönderim başka hükümle duruyor, kaynak onu sonradan yeniden değerlendirmiş ya da hükmünü kaldırmış (SKIPPED gibi); önceki aktarmayı geri alıp yeniden aktarın. Bir yarışmayı hep aynı biçimden aktarın; biçim değişecekse önce öncekini geri alın. Yalnız yeni satırları taşıyan dosyada aynı dakikadaki eski satırlar da olmalı. revoked_before: bu sonuç aktarıldıktan sonra tek başına geri çekilmiş, aktarma onu geri getirmez; geçerliyse satırı geri getirin. Bütünüyle geri alınan aktarmanın sonuçları yeniden aktarılabilir. En çok 5 MiB, 10.000 sonuç ve CSV'de satır başına 100 hücre; dosya UTF-8 olmalı. Yetki: puan yazma yetkisi, yani competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi, 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi ya da yarışmanın görevlisi.
//	@ID				previewCompetitionImport
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			multipart/form-data
//	@Produce		json
//	@Param			id		path		string							true	"Yarışma"	format(uuid)
//	@Param			body	body		CompetitionImportPreviewRequest	true	"Dosya, biçimi, aşama ve eşleme listesi"
//	@Success		200		{object}	competition.ImportPreview
//	@Failure		400		{object}	openapi.Problem	"id ya da stageId geçersiz (invalid_id), dosya yok (file_required), dosya okunamadı ya da UTF-16 (import_unreadable, file_unreadable), dosyada sonuç yok (import_empty), aşama bu yarışmanın değil (unknown_stage) ya da dosya bu aşamaya uymuyor (competition_invalid; reason: import_format_unknown, import_format_stage, import_result_columns_missing, import_columns_ambiguous, import_mapping_invalid, import_mapping_required, stage_start_required)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Puan yazma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Yarışma iptal edilmiş (competition_status)"
//	@Failure		413		{object}	openapi.Problem	"Dosya 5 MiB'tan ya da eşleme listesi 256 KiB'tan büyük (import_too_large, maxBytes), 10.000'den çok satır var (import_too_many_rows, maxRows) ya da CSV'nin bir satırında 100'den çok hücre var (import_too_many_columns, maxColumns); gövde 6 MiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/imports/preview [post]
func (h *CompetitionHandler) PreviewImport(c fiber.Ctx) error {
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		in, err := readResultImport(c)
		if err != nil {
			return nil, 0, err
		}
		preview, err := h.svc.PreviewImport(c.Context(), p, id, in)
		return preview, fiber.StatusOK, err
	})
}

// ImportResults is POST /v1/competitions/{id}/imports.
//
//	@Summary		Dış sonuçları içe aktar
//	@Description	Önizlenen dosyanın sonuçlarını deftere tek işlemde yazar; ya hepsi ya hiçbiri. Aynı dosya, biçim, aşama ve eşleme listesi önizlemenin basedOn'uyla gönderilir; o arada yazılacaklar değiştiyse 409 import_changed ve hiçbir şey yazılmaz. Yazılamayan sonuç varsa 400 import_refused (refused; önizlemedekiler); skipRefused=true onları dışarıda bırakıp kalanını yazar. Yanıttaki warnings önizlemedeki uyarılardır; saklanmaz, tekrarlanan istekte ve listede yoktur. Satırların source'u import:<içe aktarma>, occurredAt'i kaynağın zamanıdır; toplam puanda zaman yoksa aktarmanın anıdır. Aktarılan puan elle girilen gibi düzeltilir (replacesId), geri çekilir ve ilan edilir. Dosya saklanmaz: yalnız SHA-256 özeti ve sayılar kalır. Aynı Idempotency-Key ve içerikle ikinci istek yeni satır yazmaz, ilk içe aktarmayı şimdiki hâliyle döner; içerik farklıysa 409 idempotency_conflict. Kimse üyesi olduğu yarışmacının sonucunu aktaramaz (refused; own_entrant). Yetki: puan yazma yetkisi, yani competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi, 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi ya da yarışmanın görevlisi.
//	@ID				importCompetitionResults
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			multipart/form-data
//	@Produce		json
//	@Param			id				path		string					true	"Yarışma"	format(uuid)
//	@Param			Idempotency-Key	header		string					false	"İsteğin tekrar anahtarı: yazan kişiye ve yarışmaya özel, en çok 128 karakter"
//	@Param			body			body		CompetitionImportRequest	true	"Önizlenen dosya ve basedOn"
//	@Success		201				{object}	competition.Import
//	@Failure		400				{object}	openapi.Problem	"Önizlemenin 400'leri; basedOn yok (missing_field); Idempotency-Key 128 karakterden uzun (request_key_too_long); yazılamayan sonuç var (import_refused; refused)"
//	@Failure		401				{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403				{object}	openapi.Problem	"Puan yazma yetkisi yok"
//	@Failure		404				{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409				{object}	openapi.Problem	"Yazılacaklar önizlemeden sonra değişti (import_changed), yazılacak yeni sonuç yok (nothing_to_import), anahtar başka bir istekte kullanılmış (idempotency_conflict) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413				{object}	openapi.Problem	"Dosya 5 MiB'tan ya da eşleme listesi 256 KiB'tan büyük (import_too_large, maxBytes), 10.000'den çok satır var (import_too_many_rows, maxRows) ya da CSV'nin bir satırında 100'den çok hücre var (import_too_many_columns, maxColumns); gövde 6 MiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/imports [post]
func (h *CompetitionHandler) ImportResults(c fiber.Ctx) error {
	if c.FormValue("basedOn") == "" {
		return problemDetailCode(c, fiber.StatusBadRequest, "Bad Request", "basedOn is required", "missing_field")
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		in, err := readResultImport(c)
		if err != nil {
			return nil, 0, err
		}
		in.BasedOn, in.SkipRefused, in.RequestKey = c.FormValue("basedOn"), c.FormValue("skipRefused") == "true", c.Get("Idempotency-Key")
		made, err := h.svc.ImportResults(c.Context(), p, id, in)
		return made, fiber.StatusCreated, err
	})
}

// Imports is GET /v1/competitions/{id}/imports.
//
//	@Summary		İçe aktarmaları listele
//	@Description	Yarışmaya içe aktarılan dış sonuçlar, en yenisi önce, geri alınanlar dahil: biçim, dosyanın SHA-256 özeti, dosyadaki sonuç sayısı (rows), yazılan (written) ve bugün geçerli olan (live) satır sayısı, kim ve ne zaman; geri alındıysa revertedAt ve revertReason. Dosyanın kendisi saklanmaz. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi, 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi ya da yarışmanın görevlisi.
//	@ID				listCompetitionImports
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma"	format(uuid)
//	@Success		200		{array}		competition.Import
//	@Failure		400		{object}	openapi.Problem	"id geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yarışmayı okuma yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Router			/competitions/{id}/imports [get]
func (h *CompetitionHandler) Imports(c fiber.Ctx) error {
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		list, err := h.svc.Imports(c.Context(), p, id)
		return list, fiber.StatusOK, err
	})
}

// RevertImport is POST /v1/competitions/{id}/imports/{importId}/revert.
//
//	@Summary		İçe aktarmayı geri al
//	@Description	İçe aktarmanın bugün geçerli olan bütün satırlarını tek işlemde, nedeniyle geri çeker; hiçbiri silinmez. Sonradan elle düzeltilen puan olduğu gibi kalır. Neden zorunlu (reason_required), en çok 1000 karakter. İlan edilmiş sonuç değişmez; sonucu düzeltmek için yeni sürüm ilan edilir. İçinde kişinin üyesi olduğu yarışmacının geçerli bir satırı varsa 403 own_entrant ve hiçbir satır geri çekilmez. Yetki: puan yazma yetkisi, yani competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi, 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi ya da yarışmanın görevlisi.
//	@ID				revertCompetitionImport
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id			path		string		true	"Yarışma"		format(uuid)
//	@Param			importId	path		string		true	"İçe aktarma"	format(uuid)
//	@Param			body		body		CompetitionReasonRequest	true	"Neden"
//	@Success		200			{object}	competition.Import
//	@Failure		400			{object}	openapi.Problem	"id ya da importId geçersiz (invalid_id), gövde okunamadı (invalid_body), neden yok (reason_required) ya da çok uzun (competition_invalid; reason: reason_too_long)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Puan yazma yetkisi yok ya da kişi yarışmacılardan birinin üyesi (own_entrant)"
//	@Failure		404			{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak); içe aktarma yok (import_not_found)"
//	@Failure		409			{object}	openapi.Problem	"Zaten geri alınmış (import_reverted) ya da yarışma iptal edilmiş (competition_status)"
//	@Failure		413			{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/competitions/{id}/imports/{importId}/revert [post]
func (h *CompetitionHandler) RevertImport(c fiber.Ctx) error {
	importID, ok := pathID(c, "importId")
	if !ok {
		return badID(c, "importId")
	}
	var body reasonBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	return h.withCompetition(c, func(p authz.Principal, id uuid.UUID) (any, int, error) {
		out, err := h.svc.RevertImport(c.Context(), p, id, importID, body.Reason)
		return out, fiber.StatusOK, err
	})
}

// ExportLeaderboard is GET /v1/competitions/{id}/leaderboard.csv.
//
//	@Summary		Sıralamayı CSV olarak indir
//	@Description	Bir aşamanın (stageId; verilmezse ilk aşama) canlı sıralamasının (GET /competitions/{id}/leaderboard) dosyası: derece, yarışmacının görünen adı, türü, puanı, ceza ve ek puanı, ceza süresi (icpc kuralında dakika, atcoder kuralında saniye) ve sorularla puanlanan aşamada her sorunun, jürili aşamada her kriterin puanı; eksik jüri puanı varsa Jüri puanı eksik sütunu. UTF-8, noktalı virgülle ayrılır, ondalık ayırıcı virgüldür; formül gibi başlayan metin metin kalır. E-posta varsayılan olarak yoktur: withEmail=true ekler (takımda bütün üyelerinki; silinen hesabınki yok), etkinliğin biletlerini okuma yetkisi ister ve dosyadaki adres sayısıyla yarışmanın geçmişine yazılır (emails_exported). Dosya saklanmaz. Yetki: competition:manage (eski adı competitor:manage; ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi, 'Yarışmaları kim yönetir' ayarı tüm üyeler olan düzenleyici ekibin üyesi ya da yarışmanın görevlisi.
//	@ID				exportCompetitionLeaderboard
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		text/csv
//	@Param			id			path		string	true	"Yarışma"	format(uuid)
//	@Param			stageId		query		string	false	"Aşama; verilmezse ilk aşama"	format(uuid)
//	@Param			withEmail	query		string	false	"E-posta sütunu"	Enums(true,false)
//	@Success		200			{file}		binary	"CSV dosya"
//	@Header			200			{string}	Content-Disposition	"attachment; dosya adı"
//	@Failure		400			{object}	openapi.Problem	"id (invalid_id), stageId ya da withEmail (invalid_query) geçersiz ya da aşama bu yarışmanın değil (unknown_stage)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Yarışmayı okuma ya da (withEmail=true) etkinliğin biletlerini okuma yetkisi yok, ya da aşamayı jüri puanlıyor ve çağıran bu yarışmada yarışıyor (competes_here; ilk sonuç ilan edilene kadar) ya da aşamanın jürisinde ve puanlamadığı teslim var (judges_here)"
//	@Failure		404			{object}	openapi.Problem	"Etkinlik ya da yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Router			/competitions/{id}/leaderboard.csv [get]
func (h *CompetitionHandler) ExportLeaderboard(c fiber.Ctx) error {
	raw := c.Query("withEmail")
	if raw != "" && raw != "true" && raw != "false" {
		return badQuery(c, "withEmail")
	}
	stageID, ok := queryStage(c)
	if !ok {
		return badQuery(c, "stageId")
	}
	p, err := caller(c)
	if err != nil {
		return competitionError(c, err)
	}
	id, ok := pathID(c, "id")
	if !ok {
		return badID(c, "id")
	}
	board, err := h.svc.ExportLeaderboard(c.Context(), p, id, stageID, raw == "true")
	if err != nil {
		return competitionError(c, err)
	}
	file, err := attendeeexport.MakeLeaderboard(board, time.Now())
	if err != nil {
		return err
	}
	c.Set(fiber.HeaderContentType, file.ContentType)
	c.Set(fiber.HeaderContentDisposition, attendeeexport.Disposition(file.Name))
	c.Set(fiber.HeaderCacheControl, "no-store")
	c.Set(fiber.HeaderXContentTypeOptions, "nosniff")
	return c.Status(fiber.StatusOK).Send(file.Body)
}
