package handlers

import (
	"context"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// The workflow's routes (docs/news-workflow.md "Transitions"): each answers
// the News as GET /v1/news/{id} does, with its ETag.

// newsCall is a transition's caller and News.
type newsCall struct {
	p   authz.Principal
	ctx context.Context
	id  uuid.UUID
}

// newsApproveRequest is POST /v1/news/{id}/approve's body
// (news.ApproveInput), for the document.
type newsApproveRequest struct {
	// VersionID is the version waiting for YK that is approved.
	VersionID uuid.UUID `json:"versionId"`
	// Surfaces keep a part of those the version asks; left out, all.
	Surfaces []string `json:"surfaces"`
	// Email: approved false takes the version's e-mail request off.
	Email *news.EmailDecision `json:"email"`
	// PublishAt replaces the version's; left out, the version's; null, at
	// once.
	PublishAt *time.Time `json:"publishAt"`
	// FeaturedUntil replaces the version's; left out, the version's;
	// null, not featured.
	FeaturedUntil *time.Time `json:"featuredUntil"`
	Note          string     `json:"note"`
} //	@name	NewsApproveRequest

// newsVersionList is GET /v1/news/{id}/versions' answer.
type newsVersionList struct {
	Items  []news.VersionSummary `json:"items"`
	People news.People           `json:"people"`
} //	@name	NewsVersionList

// newsEventList is GET /v1/news/{id}/events' answer.
type newsEventList struct {
	Items  []news.Event `json:"items"`
	People news.People  `json:"people"`
} //	@name	NewsEventList

// newsDiff is GET /v1/news/{id}/diff's answer (news.Diff), for the
// document.
type newsDiff struct {
	From    int               `json:"from"`
	To      int               `json:"to"`
	Changes []newsFieldChange `json:"changes"`
	// Change sorts the fields readers see that a change between them
	// narrows (restrictive) and widens (expansive).
	Change news.Change `json:"classification"`
} //	@name	NewsDiff

// newsFieldChange is a field of newsDiff (news.FieldChange): its JSON
// name and its value in each version, any JSON (null when unset).
type newsFieldChange struct {
	Field string `json:"field"`
	From  any    `json:"from"`
	To    any    `json:"to"`
} //	@name	NewsFieldChange

// newsTransition reads the caller, the id, the If-Match (required or not)
// and the body, and answers what run returns.
func newsTransition[T any](c fiber.Ctx, ifMatchRequired bool, run func(p newsCall, revision *int64, in T) (news.View, error)) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	var in T
	if newsBodyTooLarge(c) {
		return tooLarge(c)
	}
	if bodyLen(c) > 0 {
		if err := decodeStrict(c.Body(), &in); err != nil {
			return problemCode(c, fiber.StatusBadRequest, "Bad Request", "invalid_body")
		}
	}
	revision, err := ifMatch(c, ifMatchRequired)
	if err != nil {
		return newsError(c, err)
	}
	v, err := run(newsCall{p: p, ctx: ctx, id: id}, revision, in)
	if err != nil {
		return newsError(c, err)
	}
	return newsAnswer(c, fiber.StatusOK, v)
}

// Submit answers POST /v1/news/{id}/submit (If-Match required).
//
//	@Summary		Taslağı onaya sun
//	@Description	Taslağı gönderir: üye yazarınki sahibi ekibin Liderlerine (leader_review), Liderin ve news:manage'in (ADMIN, YK) YK'ya (in_review); Liderlere ya da YK'ya bildirim gider. Sürüm başka ekibin sitesini istiyorsa YK'ya gidince o ekibin Liderlerine sorulur (pending.surfaceRequests; gönderen o ekibin de Lideriyse hemen kabul edilir); news:manage gönderdiyse sorulmaz, ekibi olmayan site de sorulmaz: ona YK karar verir. Bekleyen bir sürüm (Lider ya da YK önünde, ya da zamanını bekleyen onaylı) varsa geri çekilir, onayı düşer. Yayındaki haberin taslağı yalnız daraltıyorsa (yüzey çıkarma, erken bitiş, öne çıkarmayı kaldırma) ve gönderen kısıtlayabiliyorsa onaysız hemen yayına girer (approval restricted); yayındakiyle aynıysa 409 news_no_change. Zorunlu alanlar: başlık, özet, gövde, en az bir yüzey (news_incomplete, field), kapağın alt metni (news_alt_required), duyurunun geçmemiş bitişi (news_expires_required, news_schedule_invalid), yayımlanmış haberde değişiklik notu (news_change_note_required); E-posta isteyen sürüm ticari içerik beyanını (commercialContentAbsent) ve, üye yazarınki dışında, gönderenin seçebildiği bir kitleyi taşır. Medya yeniden denetlenir (news_media_invalid, news_media_rejected). If-Match zorunlu. Yazabilenler: sahibi ekibin Liderleri ve koordinatörleri (üstündeki ekiplerinkiler de; korunan alt ekipte değil), news:manage (ADMIN, YK) ve ekibin "Haber yazabilenler" ayarı üyelere açıksa ekipte üye olan yazarı (ayar Liderlerdeyse 403 news_member_authoring_off). DK, DK olarak yazamaz (ekibin Lideriyse Lider olarak yazar). Yanıt GET /v1/news/{id} gibidir, yeni ETag'iyle; warnings'de taşınamayan Medya olabilir (news_media_left_out). NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				submitNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header	string	true	"Okunan ETag (tırnaklı sürüm)"
//	@Param			body	body	news.SubmitInput	false	"İsteğe bağlı not"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Haberi yazamaz (news_not_writable, news_member_authoring_off)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed), arşivde (news_archived), taslak yok (news_no_draft), yayındakiyle aynı (news_no_change), haber e-postaları kapalı (news_email_off), kitlenin üyelik yılı bugünün yılı değil (news_email_year_changed) ya da bugün üyelik yılı yok (news_email_year_unavailable), haber bu kitleye zaten gitmiş (news_email_already_sent) ya da kişinin yetkisi o arada değişti (news_version_changed)"
//	@Failure		412	{object}	openapi.Problem	"Haber okunduktan sonra değişti ya da If-Match bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422	{object}	openapi.Problem	"Eksik alan (news_incomplete, field), e-postanın kitlesi yok ya da seçilemez (news_email_audience_required, news_email_audience_not_allowed), kapak alt metni yok (news_alt_required), duyurunun bitişi yok ya da geçmiş (news_expires_required, news_schedule_invalid), değişiklik notu yok (news_change_note_required), Medya artık yok ya da zararlı bulundu (news_media_invalid, news_media_rejected); note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
//	@Failure		428	{object}	openapi.Problem	"If-Match yok, zayıf etiket ya da * (news_if_match_required)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/submit [post]
func (h *NewsHandler) Submit(c fiber.Ctx) error {
	return newsTransition(c, true, func(x newsCall, revision *int64, in news.SubmitInput) (news.View, error) {
		return h.svc.Submit(x.ctx, x.p, x.id, *revision, in)
	})
}

// Withdraw answers POST /v1/news/{id}/withdraw.
//
//	@Summary		Bekleyen sürümü geri çek
//	@Description	Bekleyen sürümü geri alır; içeriği yeniden taslak olur. Lider ya da YK önündeki sürümü gönderen, sahibi ekibin Liderleri ve koordinatörleri (üstündekiler de) ve news:manage geri çeker; zamanını bekleyen onaylı sürümü yalnız kısıtlayabilenler (onay düşer). Kısıtlayabilenler: sahibi ekibin Liderleri ve koordinatörleri (üstündeki ekiplerinkiler de), news:manage ve news:approve (ADMIN, YK); üye yazar ve DK, DK olarak kısıtlayamaz. If-Match isteğe bağlı. Yanıt GET /v1/news/{id} gibidir, yeni ETag'iyle; warnings'de taşınamayan Medya olabilir (news_media_left_out). NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				withdrawNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header	string	false	"Okunan ETag (tırnaklı sürüm); verilirse haberin sürümü tutmalı"
//	@Param			body	body	news.WithdrawInput	false	"İsteğe bağlı not"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bu sürümü geri çekemez (news_not_withdrawable)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed) ya da bekleyen sürüm yok (news_not_pending)"
//	@Failure		412	{object}	openapi.Problem	"Haber okunduktan sonra değişti ya da If-Match bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422	{object}	openapi.Problem	"Medya artık bağlanamıyor (news_media_invalid); note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
//	@Failure		428	{object}	openapi.Problem	"If-Match zayıf etiket ya da * (news_if_match_required)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/withdraw [post]
func (h *NewsHandler) Withdraw(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, revision *int64, in news.WithdrawInput) (news.View, error) {
		return h.svc.Withdraw(x.ctx, x.p, x.id, revision, in)
	})
}

// Forward answers POST /v1/news/{id}/review/forward.
//
//	@Summary		Üye sürümünü YK'ya ilet
//	@Description	Liderin kararı: Lider önündeki (leader_review) üye sürümünü YK'ya iletir (in_review); gönderene ve YK'ya bildirim gider. Üye e-posta istemişse kitleyi Lider burada seçer (email.audience: all ya da teamIds): Lider yalnız yönettiği ekipleri (altındakilerle), news:manage ve news:approve (ADMIN, YK) herkesi; kitlesi olmayan istek seçilmeden iletilemez (422 news_email_audience_required). versionId bekleyen sürüm değilse 409 news_version_changed (haberi yeniden okuyun). Karar verebilenler: sahibi ekibin Liderleri ve koordinatörleri (üstündekiler de), news:manage ve news:approve (ADMIN, YK). If-Match karşılaştırılmaz. Yanıt GET /v1/news/{id} gibidir, yeni ETag'iyle; warnings'de taşınamayan Medya olabilir (news_media_left_out). Sürümün istediği başka ekip sitelerinin Liderlerine de o anda sorulur. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				forwardNewsReview
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header	string	false	"Karşılaştırılmaz (karar versionId ile bağlanır); gönderilirse yalnız biçimi denetlenir"
//	@Param			body	body	news.ForwardInput	true	"versionId: karar verilen bekleyen sürüm; note isteğe bağlı; email.audience: üyenin e-posta isteğinin kitlesi"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Lider kararı veremez (news_not_reviewer)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed), Lider önünde sürüm yok (news_not_pending) bekleyen başka sürüm (news_version_changed), haber e-postaları kapalıyken kitle verilmiş (news_email_off), kitlenin üyelik yılı bugünün yılı değil (news_email_year_changed) ya da bugün üyelik yılı yok (news_email_year_unavailable) ya da haber bu kitleye zaten gitmiş (news_email_already_sent)"
//	@Failure		412	{object}	openapi.Problem	"If-Match tırnaklı ama bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422	{object}	openapi.Problem	"Kitle seçilmemiş (news_email_audience_required), seçilemez (news_email_audience_not_allowed), ekip yok (news_team_invalid) ya da e-posta istenmemiş (news_email_not_requested); note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
//	@Failure		428	{object}	openapi.Problem	"If-Match zayıf etiket ya da * (news_if_match_required)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/review/forward [post]
func (h *NewsHandler) Forward(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, _ *int64, in news.ForwardInput) (news.View, error) {
		return h.svc.Forward(x.ctx, x.p, x.id, in)
	})
}

// LeaderReturn answers POST /v1/news/{id}/review/return.
//
//	@Summary		Üye sürümünü geri gönder
//	@Description	Liderin kararı: Lider önündeki (leader_review) üye sürümü notla yazarına döner (returned); içeriği yeniden taslak olur, gönderene bildirim gider. Not zorunlu (422 news_note_required). versionId bekleyen sürüm değilse 409 news_version_changed (haberi yeniden okuyun). Karar verebilenler: sahibi ekibin Liderleri ve koordinatörleri (üstündekiler de), news:manage ve news:approve (ADMIN, YK). If-Match karşılaştırılmaz. Yanıt GET /v1/news/{id} gibidir, yeni ETag'iyle; warnings'de taşınamayan Medya olabilir (news_media_left_out). NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				returnNewsReview
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header	string	false	"Karşılaştırılmaz (karar versionId ile bağlanır); gönderilirse yalnız biçimi denetlenir"
//	@Param			body	body	news.DecisionInput	true	"versionId: karar verilen bekleyen sürüm; note zorunlu, yazara gider"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Lider kararı veremez (news_not_reviewer)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed), Lider önünde sürüm yok (news_not_pending) ya da bekleyen başka sürüm (news_version_changed)"
//	@Failure		412	{object}	openapi.Problem	"If-Match tırnaklı ama bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422	{object}	openapi.Problem	"Not yok (news_note_required); Medya artık bağlanamıyor (news_media_invalid); note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
//	@Failure		428	{object}	openapi.Problem	"If-Match zayıf etiket ya da * (news_if_match_required)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/review/return [post]
func (h *NewsHandler) LeaderReturn(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, _ *int64, in news.DecisionInput) (news.View, error) {
		return h.svc.LeaderReturn(x.ctx, x.p, x.id, in)
	})
}

// LeaderReject answers POST /v1/news/{id}/review/reject.
//
//	@Summary		Üye sürümünü reddet
//	@Description	Liderin kararı: Lider önündeki (leader_review) üye sürümü reddedilir (rejected) ve notla yazarına döner; içeriği yeniden taslak olur, gönderene bildirim gider. Not zorunlu (422 news_note_required). versionId bekleyen sürüm değilse 409 news_version_changed (haberi yeniden okuyun). Karar verebilenler: sahibi ekibin Liderleri ve koordinatörleri (üstündekiler de), news:manage ve news:approve (ADMIN, YK). If-Match karşılaştırılmaz. Yanıt GET /v1/news/{id} gibidir, yeni ETag'iyle; warnings'de taşınamayan Medya olabilir (news_media_left_out). NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				rejectNewsReview
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header	string	false	"Karşılaştırılmaz (karar versionId ile bağlanır); gönderilirse yalnız biçimi denetlenir"
//	@Param			body	body	news.DecisionInput	true	"versionId: karar verilen bekleyen sürüm; note zorunlu, yazara gider"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Lider kararı veremez (news_not_reviewer)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed), Lider önünde sürüm yok (news_not_pending) ya da bekleyen başka sürüm (news_version_changed)"
//	@Failure		412	{object}	openapi.Problem	"If-Match tırnaklı ama bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422	{object}	openapi.Problem	"Not yok (news_note_required); Medya artık bağlanamıyor (news_media_invalid); note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
//	@Failure		428	{object}	openapi.Problem	"If-Match zayıf etiket ya da * (news_if_match_required)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/review/reject [post]
func (h *NewsHandler) LeaderReject(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, _ *int64, in news.DecisionInput) (news.View, error) {
		return h.svc.LeaderReject(x.ctx, x.p, x.id, in)
	})
}

// Approve answers POST /v1/news/{id}/approve.
//
//	@Summary		Sürümü onayla
//	@Description	YK'nın onayı: YK önündeki (in_review) sürümü onaylar; kişi kendi gönderdiğini de onaylar (selfApproved). YK'nın koşulları: surfaces istenen yüzeylerden boş olmayan bir alt küme (eklenemez; 422 news_surface_not_allowed), sürüm e-posta istiyorsa email.approved zorunlu (yoksa 422 news_email_decision_required; haber e-postaları kapalıyken aranmaz): true onaylar, false isteği kaldırır (istenmemişse true 422 news_email_not_requested); onaylanan e-posta, sürüm yayımlandıktan sonra bir kez gider (emailSends), publishAt ve featuredUntil sürümünkini değiştirir (gönderilmezse sürümünki, null: hemen, öne çıkarılmadan); yayın en çok 90 gün ileri ve bitişten önce, öne çıkarma yayından en çok 30 gün sonra ve aynı anda en çok 5 haber (409 news_featured_limit). İlk onayda slug sabitlenir (boş adres yoksa 409 news_slug_unavailable). Başka ekibin sitesi, o ekip kabul etmediyse ya da ekip kapandıysa onaydan düşer: warnings'de news_surfaces_dropped, denetimde surface_dropped; onaylanan e-posta yine gider; geriye yayın yeri kalmıyorsa 409 news_surface_not_accepted. Zamanı gelmiş (ya da zamansız) sürüm hemen yayına girer, değilse zamanını onaylı bekler; gönderene bildirim gider. versionId bekleyen sürüm değilse 409 news_version_changed (haberi yeniden okuyun). Yetki: yalnız news:approve (ADMIN, YK). If-Match karşılaştırılmaz. Yanıt GET /v1/news/{id} gibidir, yeni ETag'iyle; warnings'de taşınamayan Medya (news_media_left_out) ya da haber e-postaları kapalı olduğu için düşen e-posta isteği (news_email_off) olabilir. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				approveNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header	string	false	"Karşılaştırılmaz (karar versionId ile bağlanır); gönderilirse yalnız biçimi denetlenir"
//	@Param			body	body	newsApproveRequest	true	"versionId ve YK'nın koşulları"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"news:approve yok (news_not_approver)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed), arşivde (news_archived), YK önünde sürüm yok (news_not_pending), bekleyen başka sürüm (news_version_changed), istenen sitelerin hiçbiri kabul etmedi (news_surface_not_accepted, field), 5 haber öne çıkarılmış (news_featured_limit), haber bu kitleye zaten gitmiş (news_email_already_sent), haber e-postaları kapalı (news_email_off), onaylanan e-postada kitlenin üyelik yılı bugünün yılı değil (news_email_year_changed) ya da bugün üyelik yılı yok (news_email_year_unavailable) ya da başlık için boş adres yok (news_slug_unavailable)"
//	@Failure		412	{object}	openapi.Problem	"If-Match tırnaklı ama bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422	{object}	openapi.Problem	"Yüzey istenenlerde yok ya da boş (news_surface_not_allowed), e-posta isteği yanıtsız (news_email_decision_required) ya da e-posta istenmemiş (news_email_not_requested), kitlesi ya da ticari içerik beyanı yok (news_email_audience_required, news_incomplete), zaman geçersiz (news_schedule_invalid, field), Medya artık bağlanamıyor (news_media_invalid); note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
//	@Failure		428	{object}	openapi.Problem	"If-Match zayıf etiket ya da * (news_if_match_required)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/approve [post]
func (h *NewsHandler) Approve(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, _ *int64, in news.ApproveInput) (news.View, error) {
		return h.svc.Approve(x.ctx, x.p, x.id, in)
	})
}

// Return answers POST /v1/news/{id}/return.
//
//	@Summary		Sürümü YK'dan geri gönder
//	@Description	YK'nın kararı: YK önündeki (in_review) sürüm notla yazarına döner (returned); içeriği yeniden taslak olur, gönderene bildirim gider. Not zorunlu (422 news_note_required). versionId bekleyen sürüm değilse 409 news_version_changed (haberi yeniden okuyun). Yetki: yalnız news:approve (ADMIN, YK). If-Match karşılaştırılmaz. Yanıt GET /v1/news/{id} gibidir, yeni ETag'iyle; warnings'de taşınamayan Medya olabilir (news_media_left_out). NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				returnNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header	string	false	"Karşılaştırılmaz (karar versionId ile bağlanır); gönderilirse yalnız biçimi denetlenir"
//	@Param			body	body	news.DecisionInput	true	"versionId: karar verilen bekleyen sürüm; note zorunlu, yazara gider"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"news:approve yok (news_not_approver)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed), YK önünde sürüm yok (news_not_pending) ya da bekleyen başka sürüm (news_version_changed)"
//	@Failure		412	{object}	openapi.Problem	"If-Match tırnaklı ama bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422	{object}	openapi.Problem	"Not yok (news_note_required); Medya artık bağlanamıyor (news_media_invalid); note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
//	@Failure		428	{object}	openapi.Problem	"If-Match zayıf etiket ya da * (news_if_match_required)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/return [post]
func (h *NewsHandler) Return(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, _ *int64, in news.DecisionInput) (news.View, error) {
		return h.svc.Return(x.ctx, x.p, x.id, in)
	})
}

// Reject answers POST /v1/news/{id}/reject.
//
//	@Summary		Sürümü YK'da reddet
//	@Description	YK'nın kararı: YK önündeki (in_review) sürüm reddedilir (rejected) ve notla yazarına döner; içeriği yeniden taslak olur, gönderene bildirim gider. Not zorunlu (422 news_note_required). versionId bekleyen sürüm değilse 409 news_version_changed (haberi yeniden okuyun). Yetki: yalnız news:approve (ADMIN, YK). If-Match karşılaştırılmaz. Yanıt GET /v1/news/{id} gibidir, yeni ETag'iyle; warnings'de taşınamayan Medya olabilir (news_media_left_out). NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				rejectNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header	string	false	"Karşılaştırılmaz (karar versionId ile bağlanır); gönderilirse yalnız biçimi denetlenir"
//	@Param			body	body	news.DecisionInput	true	"versionId: karar verilen bekleyen sürüm; note zorunlu, yazara gider"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"news:approve yok (news_not_approver)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed), YK önünde sürüm yok (news_not_pending) ya da bekleyen başka sürüm (news_version_changed)"
//	@Failure		412	{object}	openapi.Problem	"If-Match tırnaklı ama bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422	{object}	openapi.Problem	"Not yok (news_note_required); Medya artık bağlanamıyor (news_media_invalid); note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
//	@Failure		428	{object}	openapi.Problem	"If-Match zayıf etiket ya da * (news_if_match_required)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/reject [post]
func (h *NewsHandler) Reject(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, _ *int64, in news.DecisionInput) (news.View, error) {
		return h.svc.Reject(x.ctx, x.p, x.id, in)
	})
}

// Restrict answers POST /v1/news/{id}/restrict.
//
//	@Summary		Yayındaki haberi daralt
//	@Description	Yayındaki haberi onaysız hemen daraltır: kalacak yüzeyler (surfaces, yayındakilerin boş olmayan bir parçası), daha erken bitiş (expiresAt, gelecekte), öne çıkarmayı bitirme (endFeatured), henüz gitmemiş e-postayı geri çekme (withdrawEmail; başka daraltma e-postayı durdurmaz). Yeni yayın sürümü yazılır (approval restricted), zamanını bekleyen onay düşer, YK günün özetinde (09:00) bilgilenir. Genişleten değişiklik 422 news_not_restrictive (onaya sunulur), değişiklik yoksa 409 news_no_change, yayında değilse 409 news_not_published. Kısıtlayabilenler: sahibi ekibin Liderleri ve koordinatörleri (üstündeki ekiplerinkiler de), news:manage ve news:approve (ADMIN, YK); üye yazar ve DK, DK olarak kısıtlayamaz. If-Match isteğe bağlı. Yanıt GET /v1/news/{id} gibidir, yeni ETag'iyle; warnings'de taşınamayan Medya olabilir (news_media_left_out). NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				restrictNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header	string	false	"Okunan ETag (tırnaklı sürüm); verilirse haberin sürümü tutmalı"
//	@Param			body	body	news.RestrictInput	true	"Daraltma ve isteğe bağlı not"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kısıtlayamaz (news_restrict_not_allowed)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed), yayında değil (news_not_published) değişiklik yok (news_no_change), e-posta gitmiş (news_email_already_sent) ya da gitmekte (news_email_sending)"
//	@Failure		412	{object}	openapi.Problem	"Haber okunduktan sonra değişti ya da If-Match bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422	{object}	openapi.Problem	"Yüzey listesi boş (news_surface_not_allowed), bitiş geçmiş (news_schedule_invalid), değişiklik genişletiyor (news_not_restrictive), Medya artık bağlanamıyor (news_media_invalid); note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
//	@Failure		428	{object}	openapi.Problem	"If-Match zayıf etiket ya da * (news_if_match_required)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/restrict [post]
func (h *NewsHandler) Restrict(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, revision *int64, in news.RestrictInput) (news.View, error) {
		return h.svc.Restrict(x.ctx, x.p, x.id, revision, in)
	})
}

// Unpublish answers POST /v1/news/{id}/unpublish.
//
//	@Summary		Haberi yayından kaldır
//	@Description	Yayındaki haberi onaysız okurların yüzeylerinden kaldırır; zamanını bekleyen onay düşer, YK günün özetinde (09:00) bilgilenir. Yeniden yayın yeni bir sunum ve YK onayıdır. Yayında değilse 409 news_not_published. Kısıtlayabilenler: sahibi ekibin Liderleri ve koordinatörleri (üstündeki ekiplerinkiler de), news:manage ve news:approve (ADMIN, YK); üye yazar ve DK, DK olarak kısıtlayamaz. If-Match isteğe bağlı. Yanıt GET /v1/news/{id} gibidir, yeni ETag'iyle; warnings'de taşınamayan Medya olabilir (news_media_left_out). NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				unpublishNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header	string	false	"Okunan ETag (tırnaklı sürüm); verilirse haberin sürümü tutmalı"
//	@Param			body	body	news.OffInput	false	"İsteğe bağlı not"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kısıtlayamaz (news_restrict_not_allowed)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed) ya da yayında değil (news_not_published)"
//	@Failure		412	{object}	openapi.Problem	"Haber okunduktan sonra değişti ya da If-Match bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422	{object}	openapi.Problem	"note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
//	@Failure		428	{object}	openapi.Problem	"If-Match zayıf etiket ya da * (news_if_match_required)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/unpublish [post]
func (h *NewsHandler) Unpublish(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, revision *int64, in news.OffInput) (news.View, error) {
		return h.svc.Unpublish(x.ctx, x.p, x.id, revision, in)
	})
}

// Archive answers POST /v1/news/{id}/archive.
//
//	@Summary		Haberi arşivle
//	@Description	Haberi her durumdan arşive kaldırır: bekleyen sürüm taslağa döner, zamanını bekleyen onay düşer, yayındaki haber okurlardan kalkar. Arşivdeki haber düzenlenemez, sunulamaz, onaylanamaz. Yetki: yalnız news:manage (ADMIN, YK). If-Match isteğe bağlı. Yanıt GET /v1/news/{id} gibidir, yeni ETag'iyle; warnings'de taşınamayan Medya olabilir (news_media_left_out). NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				archiveNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header	string	false	"Okunan ETag (tırnaklı sürüm); verilirse haberin sürümü tutmalı"
//	@Param			body	body	news.OffInput	false	"İsteğe bağlı not"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"news:manage yok (news_archive_not_allowed)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed) ya da zaten arşivde (news_archived)"
//	@Failure		412	{object}	openapi.Problem	"Haber okunduktan sonra değişti ya da If-Match bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422	{object}	openapi.Problem	"Medya artık bağlanamıyor (news_media_invalid); note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
//	@Failure		428	{object}	openapi.Problem	"If-Match zayıf etiket ya da * (news_if_match_required)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/archive [post]
func (h *NewsHandler) Archive(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, revision *int64, in news.OffInput) (news.View, error) {
		return h.svc.Archive(x.ctx, x.p, x.id, revision, in)
	})
}

// Unarchive answers POST /v1/news/{id}/unarchive.
//
//	@Summary		Haberi arşivden çıkar
//	@Description	Arşivdeki haberi geri getirir; yayımlanmış haber yayından kaldırılmış olarak döner (yeniden yayın yeni bir sunum ve YK onayıdır). Arşivde değilse 409 news_not_archived. Yetki: yalnız news:manage (ADMIN, YK). If-Match isteğe bağlı. Yanıt GET /v1/news/{id} gibidir, yeni ETag'iyle; warnings'de taşınamayan Medya olabilir (news_media_left_out). NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				unarchiveNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header	string	false	"Okunan ETag (tırnaklı sürüm); verilirse haberin sürümü tutmalı"
//	@Param			body	body	news.OffInput	false	"İsteğe bağlı not"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"news:manage yok (news_archive_not_allowed)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed) ya da arşivde değil (news_not_archived)"
//	@Failure		412	{object}	openapi.Problem	"Haber okunduktan sonra değişti ya da If-Match bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422	{object}	openapi.Problem	"note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
//	@Failure		428	{object}	openapi.Problem	"If-Match zayıf etiket ya da * (news_if_match_required)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/unarchive [post]
func (h *NewsHandler) Unarchive(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, revision *int64, in news.OffInput) (news.View, error) {
		return h.svc.Unarchive(x.ctx, x.p, x.id, revision, in)
	})
}

// versionNumber reads the path's {n}: 400 invalid_version otherwise.
func versionNumber(raw string) (int, error) {
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, &news.ProblemError{Status: fiber.StatusBadRequest, Code: "invalid_version", Detail: "a version is a number from 1"}
	}
	return n, nil
}

// RestoreVersion answers POST /v1/news/{id}/versions/{n}/restore (If-Match
// required).
//
//	@Summary		Eski sürümü taslak yap
//	@Description	n numaralı sürümün okurlara gösterdiğini (YK'nın koşullarıyla) yeni taslak yapar, varsa taslağın üstüne; değişiklik notu boşalır ve taslak yeniden onaya gider. Gövde göndermeyin (ya da boş nesne). Sürüm yoksa 404 news_version_not_found. If-Match zorunlu. Yazabilenler: sahibi ekibin Liderleri ve koordinatörleri (üstündeki ekiplerinkiler de; korunan alt ekipte değil), news:manage (ADMIN, YK) ve ekibin "Haber yazabilenler" ayarı üyelere açıksa ekipte üye olan yazarı (ayar Liderlerdeyse 403 news_member_authoring_off). DK, DK olarak yazamaz (ekibin Lideriyse Lider olarak yazar). Yanıt GET /v1/news/{id} gibidir, yeni ETag'iyle; warnings'de taşınamayan Medya olabilir (news_media_left_out). NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				restoreNewsVersion
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			n	path	int	true	"Sürüm numarası"	minimum(1)
//	@Param			If-Match	header	string	true	"Okunan ETag (tırnaklı sürüm)"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da sürüm numarası geçersiz (invalid_id, invalid_version); gövde boş nesne değil (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Haberi yazamaz (news_not_writable, news_member_authoring_off)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok, okunamıyor ya da sürüm yok (news_version_not_found)"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed) ya da arşivde (news_archived)"
//	@Failure		412	{object}	openapi.Problem	"Haber okunduktan sonra değişti ya da If-Match bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422	{object}	openapi.Problem	"İçerik artık denetimden geçmiyor (ör. news_media_invalid, news_media_rejected, news_surface_not_allowed; field)"
//	@Failure		428	{object}	openapi.Problem	"If-Match yok, zayıf etiket ya da * (news_if_match_required)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/versions/{n}/restore [post]
func (h *NewsHandler) RestoreVersion(c fiber.Ctx) error {
	number, err := versionNumber(c.Params("n"))
	if err != nil {
		return newsError(c, err)
	}
	return newsTransition(c, true, func(x newsCall, revision *int64, _ struct{}) (news.View, error) {
		return h.svc.RestoreVersion(x.ctx, x.p, x.id, number, *revision)
	})
}

// Versions answers GET /v1/news/{id}/versions.
//
//	@Summary		Sürümleri listele
//	@Description	Haberin bütün sürümleri, en yenisi önce; gövdesiz özet (durum, başlık, değişiklik notu, yüzeyler: onaylanmış sürümde YK'nınkiler, kim gönderdi ve karar verdi). people, sürümlerin andığı kişilerin (createdBy, submittedBy, leaderReviewedBy, decidedBy) core'daki adlarıdır: kimliğe göre displayName; engellenmiş ya da silinmekte olan hesap "Silinmiş kullanıcı", core'da kaydı olmayan kişi haritada yok. Okuyabilenler: sahibi ekibin Liderleri ve koordinatörleri (üstündeki ekiplerinkiler de; korunan alt ekipte değil), sahibi ekipte üye kaldıkça yazarı, news:manage ve news:approve (ADMIN, YK) ve Privileged okuyucu (DK, global:read); okuyamayana ve servis hesabına 404. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				listNewsVersions
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Haber kimliği"	format(uuid)
//	@Success		200	{object}	newsVersionList
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/versions [get]
func (h *NewsHandler) Versions(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	list, people, err := h.svc.Versions(ctx, p, id)
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(newsVersionList{Items: list, People: people})
}

// Version answers GET /v1/news/{id}/versions/{n}.
//
//	@Summary		Sürümü getir
//	@Description	Bir sürümün bütün içeriği ve iş akışı alanları; terms okurlara gösterdiği hâlidir (YK'nın yüzeyleri, e-postası, yayın ve öne çıkarma zamanı sürümün istediklerinin yerine). Okuyabilenler: sahibi ekibin Liderleri ve koordinatörleri (üstündeki ekiplerinkiler de; korunan alt ekipte değil), sahibi ekipte üye kaldıkça yazarı, news:manage ve news:approve (ADMIN, YK) ve Privileged okuyucu (DK, global:read); okuyamayana ve servis hesabına 404. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				getNewsVersion
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Haber kimliği"	format(uuid)
//	@Param			n	path		int		true	"Sürüm numarası"	minimum(1)
//	@Success		200	{object}	news.VersionView
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da sürüm numarası geçersiz (invalid_id, invalid_version)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Haber yok, okunamıyor ya da sürüm yok (news_version_not_found)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/versions/{n} [get]
func (h *NewsHandler) Version(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	number, err := versionNumber(c.Params("n"))
	if err != nil {
		return newsError(c, err)
	}
	v, err := h.svc.Version(ctx, p, id, number)
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(v)
}

// Diff answers GET /v1/news/{id}/diff?from=&to=.
//
//	@Summary		İki sürümü karşılaştır
//	@Description	from sürümünden to sürümüne okurlara gösterilenin (terms) alan alan farkı ve aradaki değişikliğin sınıfı: restrictive (daraltan) ve expansive (genişleten) alanlar; yalnız daraltan değişiklik onaysız yayına girebilir. Okuyabilenler: sahibi ekibin Liderleri ve koordinatörleri (üstündeki ekiplerinkiler de; korunan alt ekipte değil), sahibi ekipte üye kaldıkça yazarı, news:manage ve news:approve (ADMIN, YK) ve Privileged okuyucu (DK, global:read); okuyamayana ve servis hesabına 404. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				diffNewsVersions
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Haber kimliği"	format(uuid)
//	@Param			from	query		int		true	"Önceki sürüm numarası"	minimum(1)
//	@Param			to		query		int		true	"Sonraki sürüm numarası"	minimum(1)
//	@Success		200		{object}	newsDiff
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id) ya da from/to sürüm numarası değil (invalid_query, param)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404		{object}	openapi.Problem	"Haber yok, okunamıyor ya da sürümlerden biri yok (news_version_not_found)"
//	@Failure		503		{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/diff [get]
func (h *NewsHandler) Diff(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	var numbers [2]int
	for i, name := range []string{"from", "to"} {
		n, err := strconv.Atoi(c.Query(name))
		if err != nil || n < 1 {
			return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", name+" is a version number", "invalid_query", fiber.Map{"param": name})
		}
		numbers[i] = n
	}
	d, err := h.svc.Diff(ctx, p, id, numbers[0], numbers[1])
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(d)
}

// Events answers GET /v1/news/{id}/events.
//
//	@Summary		Haberin denetim kaydını getir
//	@Description	Haberin denetim kayıtları, en eskisi önce: kim (kimlik ve dayanağı: leader, member, manager, approver, system, import), ne zaman, hangi sürümde ne yaptı, notu ve yayıncı kayıtlarında inscribed sonucu (sync). people, satırların actorId'lerinin core'daki adlarıdır: kimliğe göre displayName; engellenmiş ya da silinmekte olan hesap "Silinmiş kullanıcı", core'da kaydı olmayan kişi (sistem satırı dahil) haritada yok. Okuyabilenler: sahibi ekibin Liderleri ve koordinatörleri (üstündeki ekiplerinkiler de; korunan alt ekipte değil), sahibi ekipte üye kaldıkça yazarı, news:manage ve news:approve (ADMIN, YK) ve Privileged okuyucu (DK, global:read); okuyamayana ve servis hesabına 404. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				listNewsEvents
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Haber kimliği"	format(uuid)
//	@Success		200	{object}	newsEventList
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/events [get]
func (h *NewsHandler) Events(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	list, people, err := h.svc.Events(ctx, p, id)
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(newsEventList{Items: list, People: people})
}
