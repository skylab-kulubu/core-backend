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
	// The version waiting for YK's decision that is approved.
	VersionID uuid.UUID `json:"versionId"`
	// A non-empty subset of the surfaces the version asks for; left out,
	// all of them.
	Surfaces []string `json:"surfaces"`
	// The decision on the version's e-mail request: approved false takes
	// it off.
	Email *news.EmailDecision `json:"email"`
	// Replaces the version's publishing time; left out, the version's
	// stays; null publishes at once.
	PublishAt *time.Time `json:"publishAt"`
	// Replaces the version's featured end; left out, the version's stays;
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
	// The changed fields readers see, sorted into those the change
	// narrows (restrictive) and those it widens (expansive).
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
	if len(c.Body()) > 0 {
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
//	@Description	Taslağı karara gönderir: üye yazarın taslağı sahip ekibin liderlerine (leader_review), liderin ya da news:manage rolünün taslağı YK'ya (in_review) gider ve karar verecek kişilere bildirim gönderilir. Bekleyen bir sürüm varsa (lider ya da YK önünde ya da zamanını bekleyen onaylı) geri çekilir ve onayı düşer. Yayındaki haberin taslağı yalnız daraltıyorsa (yüzey çıkarma, erken bitiş, öne çıkarmayı ya da e-posta isteğini kaldırma) ve gönderen kısıtlayabiliyorsa taslak onaysız hemen yayına girer (approval: restricted).
//	@Description
//	@Description	Gönderilen taslakta başlık, özet, gövde, en az bir yüzey ve kapağın alt metni olmalı; duyuruda geçmemiş bir bitiş, yayımlanmış haberde değişiklik notu gerekir. Medya yeniden denetlenir. If-Match zorunludur. Yanıt GET /news/{id} ile aynı biçimdedir ve yeni ETag'i taşır; warnings, yeni sürüme taşınamayan medyayı bildirebilir (news_media_left_out).
//	@Description
//	@Description	Yetki: sahip ekibin ya da üst ekiplerinden birinin lideri ya da koordinatörü (korunan ekipte değil); news:manage rolü, ADMIN ya da YK grubu; ekip haber yazmayı üyelerine açtıysa sahip ekipte üye olan yazar. DK grubu üyeliği yazma yetkisi vermez.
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
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed), arşivde (news_archived), taslak yok (news_no_draft) ya da yayındakiyle aynı (news_no_change)"
//	@Failure		412	{object}	openapi.Problem	"Haber okunduktan sonra değişti ya da If-Match bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Eksik alan (news_incomplete, field), kapak alt metni yok (news_alt_required), duyurunun bitişi yok ya da geçmiş (news_expires_required, news_schedule_invalid), değişiklik notu yok (news_change_note_required), medya artık yok ya da zararlı bulundu (news_media_invalid, news_media_rejected); note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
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
//	@Description	Bekleyen sürümü geri çeker; içeriği yeniden taslak olur. Zamanını bekleyen onaylı sürüm geri çekilirse onay düşer. If-Match isteğe bağlıdır. Yanıt GET /news/{id} ile aynı biçimdedir ve yeni ETag'i taşır; warnings, yeni sürüme taşınamayan medyayı bildirebilir (news_media_left_out).
//	@Description
//	@Description	Yetki: lider ya da YK önündeki sürümde gönderen kişi, sahip ekibin ya da üst ekiplerinden birinin lideri ya da koordinatörü ya da news:manage rolü. Zamanını bekleyen onaylı sürümde yalnız kısıtlayabilenler: sahip ekibin ya da üst ekiplerinden birinin lideri ya da koordinatörü; news:manage ya da news:approve rolü, ADMIN ya da YK grubu. Üye yazar ve DK grubu üyeliği kısıtlama yetkisi vermez.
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
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max)"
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
//	@Description	Lider önündeki (leader_review) üye sürümünü YK'ya iletir (in_review); gönderene ve YK'ya bildirim gider. versionId karar verilen sürümdür; bekleyen sürüm o arada değiştiyse istek reddedilir ve haber yeniden okunmalıdır. If-Match karşılaştırılmaz. Yanıt GET /news/{id} ile aynı biçimdedir ve yeni ETag'i taşır; warnings, yeni sürüme taşınamayan medyayı bildirebilir (news_media_left_out).
//	@Description
//	@Description	Yetki: sahip ekibin ya da üst ekiplerinden birinin lideri ya da koordinatörü; news:manage ya da news:approve rolü, ADMIN ya da YK grubu.
//	@ID				forwardNewsReview
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header	string	false	"Karşılaştırılmaz, karar versionId'ye bağlıdır; gönderilirse yalnız biçimi denetlenir"
//	@Param			body	body	news.DecisionInput	true	"versionId: karar verilen bekleyen sürüm; note isteğe bağlı"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Lider kararı veremez (news_not_reviewer)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed), lider önünde sürüm yok (news_not_pending) ya da bekleyen başka sürüm (news_version_changed)"
//	@Failure		412	{object}	openapi.Problem	"If-Match tırnaklı ama bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
//	@Failure		428	{object}	openapi.Problem	"If-Match zayıf etiket ya da * (news_if_match_required)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/review/forward [post]
func (h *NewsHandler) Forward(c fiber.Ctx) error {
	return newsTransition(c, false, func(x newsCall, _ *int64, in news.DecisionInput) (news.View, error) {
		return h.svc.Forward(x.ctx, x.p, x.id, in)
	})
}

// LeaderReturn answers POST /v1/news/{id}/review/return.
//
//	@Summary		Üye sürümünü geri gönder
//	@Description	Lider önündeki (leader_review) üye sürümünü notla yazarına geri gönderir (returned); içeriği yeniden taslak olur ve gönderene bildirim gider. note zorunludur. versionId karar verilen sürümdür; bekleyen sürüm o arada değiştiyse istek reddedilir ve haber yeniden okunmalıdır. If-Match karşılaştırılmaz. Yanıt GET /news/{id} ile aynı biçimdedir ve yeni ETag'i taşır; warnings, yeni sürüme taşınamayan medyayı bildirebilir (news_media_left_out).
//	@Description
//	@Description	Yetki: sahip ekibin ya da üst ekiplerinden birinin lideri ya da koordinatörü; news:manage ya da news:approve rolü, ADMIN ya da YK grubu.
//	@ID				returnNewsReview
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header	string	false	"Karşılaştırılmaz, karar versionId'ye bağlıdır; gönderilirse yalnız biçimi denetlenir"
//	@Param			body	body	news.DecisionInput	true	"versionId: karar verilen bekleyen sürüm; note zorunlu, yazara iletilir"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Lider kararı veremez (news_not_reviewer)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed), lider önünde sürüm yok (news_not_pending) ya da bekleyen başka sürüm (news_version_changed)"
//	@Failure		412	{object}	openapi.Problem	"If-Match tırnaklı ama bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Not yok (news_note_required); medya artık bağlanamıyor (news_media_invalid); note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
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
//	@Description	Lider önündeki (leader_review) üye sürümünü reddeder (rejected) ve notla yazarına döndürür; içeriği yeniden taslak olur ve gönderene bildirim gider. note zorunludur. versionId karar verilen sürümdür; bekleyen sürüm o arada değiştiyse istek reddedilir ve haber yeniden okunmalıdır. If-Match karşılaştırılmaz. Yanıt GET /news/{id} ile aynı biçimdedir ve yeni ETag'i taşır; warnings, yeni sürüme taşınamayan medyayı bildirebilir (news_media_left_out).
//	@Description
//	@Description	Yetki: sahip ekibin ya da üst ekiplerinden birinin lideri ya da koordinatörü; news:manage ya da news:approve rolü, ADMIN ya da YK grubu.
//	@ID				rejectNewsReview
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header	string	false	"Karşılaştırılmaz, karar versionId'ye bağlıdır; gönderilirse yalnız biçimi denetlenir"
//	@Param			body	body	news.DecisionInput	true	"versionId: karar verilen bekleyen sürüm; note zorunlu, yazara iletilir"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Lider kararı veremez (news_not_reviewer)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed), lider önünde sürüm yok (news_not_pending) ya da bekleyen başka sürüm (news_version_changed)"
//	@Failure		412	{object}	openapi.Problem	"If-Match tırnaklı ama bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Not yok (news_note_required); medya artık bağlanamıyor (news_media_invalid); note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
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
//	@Description	YK önündeki (in_review) sürümü onaylar; çağıran kendi gönderdiği sürümü de onaylayabilir (selfApproved). Onaylarken surfaces ile istenen yüzeylerin boş olmayan bir alt kümesi seçilir (yüzey eklenemez), email.approved false e-posta isteğini kaldırır, publishAt ve featuredUntil sürümünkilerin yerine geçer (gönderilmezse sürümünkiler kalır; null hemen yayın ya da öne çıkarma yok demektir). Yayın en çok 90 gün ileri ve bitişten önce olmalı; öne çıkarma yayından en çok 30 gün sonra bitmeli ve aynı anda en çok 5 haber öne çıkarılabilir.
//	@Description
//	@Description	İlk onayda slug sabitlenir. Zamanı gelmiş ya da zamanı verilmemiş sürüm hemen yayına girer, değilse zamanını onaylı bekler; gönderene bildirim gider. versionId karar verilen sürümdür; bekleyen sürüm o arada değiştiyse istek reddedilir ve haber yeniden okunmalıdır. If-Match karşılaştırılmaz. Yanıt GET /news/{id} ile aynı biçimdedir ve yeni ETag'i taşır; warnings, yeni sürüme taşınamayan medyayı bildirebilir (news_media_left_out).
//	@Description
//	@Description	Yetki: news:approve rolü, ADMIN ya da YK grubu.
//	@ID				approveNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header	string	false	"Karşılaştırılmaz, karar versionId'ye bağlıdır; gönderilirse yalnız biçimi denetlenir"
//	@Param			body	body	newsApproveRequest	true	"versionId ve YK'nın koşulları"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"news:approve rolü yok (news_not_approver)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed), arşivde (news_archived), YK önünde sürüm yok (news_not_pending), bekleyen başka sürüm (news_version_changed), 5 haber öne çıkarılmış (news_featured_limit) ya da başlık için boş adres yok (news_slug_unavailable)"
//	@Failure		412	{object}	openapi.Problem	"If-Match tırnaklı ama bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Yüzey istenenlerde yok ya da boş (news_surface_not_allowed), e-posta istenmemiş (news_email_not_requested), zaman geçersiz (news_schedule_invalid, field), medya artık bağlanamıyor (news_media_invalid); note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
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
//	@Summary		Sürümü YK kararıyla geri gönder
//	@Description	YK önündeki (in_review) sürümü notla yazarına geri gönderir (returned); içeriği yeniden taslak olur ve gönderene bildirim gider. note zorunludur. versionId karar verilen sürümdür; bekleyen sürüm o arada değiştiyse istek reddedilir ve haber yeniden okunmalıdır. If-Match karşılaştırılmaz. Yanıt GET /news/{id} ile aynı biçimdedir ve yeni ETag'i taşır; warnings, yeni sürüme taşınamayan medyayı bildirebilir (news_media_left_out).
//	@Description
//	@Description	Yetki: news:approve rolü, ADMIN ya da YK grubu.
//	@ID				returnNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header	string	false	"Karşılaştırılmaz, karar versionId'ye bağlıdır; gönderilirse yalnız biçimi denetlenir"
//	@Param			body	body	news.DecisionInput	true	"versionId: karar verilen bekleyen sürüm; note zorunlu, yazara iletilir"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"news:approve rolü yok (news_not_approver)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed), YK önünde sürüm yok (news_not_pending) ya da bekleyen başka sürüm (news_version_changed)"
//	@Failure		412	{object}	openapi.Problem	"If-Match tırnaklı ama bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Not yok (news_note_required); medya artık bağlanamıyor (news_media_invalid); note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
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
//	@Summary		Sürümü YK kararıyla reddet
//	@Description	YK önündeki (in_review) sürümü reddeder (rejected) ve notla yazarına döndürür; içeriği yeniden taslak olur ve gönderene bildirim gider. note zorunludur. versionId karar verilen sürümdür; bekleyen sürüm o arada değiştiyse istek reddedilir ve haber yeniden okunmalıdır. If-Match karşılaştırılmaz. Yanıt GET /news/{id} ile aynı biçimdedir ve yeni ETag'i taşır; warnings, yeni sürüme taşınamayan medyayı bildirebilir (news_media_left_out).
//	@Description
//	@Description	Yetki: news:approve rolü, ADMIN ya da YK grubu.
//	@ID				rejectNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header	string	false	"Karşılaştırılmaz, karar versionId'ye bağlıdır; gönderilirse yalnız biçimi denetlenir"
//	@Param			body	body	news.DecisionInput	true	"versionId: karar verilen bekleyen sürüm; note zorunlu, yazara iletilir"
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"news:approve rolü yok (news_not_approver)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed), YK önünde sürüm yok (news_not_pending) ya da bekleyen başka sürüm (news_version_changed)"
//	@Failure		412	{object}	openapi.Problem	"If-Match tırnaklı ama bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Not yok (news_note_required); medya artık bağlanamıyor (news_media_invalid); note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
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
//	@Description	Yayındaki haberi onaysız ve hemen daraltır: surfaces yayındaki yüzeylerin boş olmayan bir kısmını bırakır, expiresAt bitişi gelecekte daha erken bir zamana çeker, endFeatured öne çıkarmayı bitirir, withdrawEmail e-posta isteğini geri çeker. Yeni bir yayın sürümü yazılır (approval: restricted), zamanını bekleyen onay düşer ve YK günlük özetle bilgilendirilir. Genişleten değişiklik burada yapılamaz; taslak olarak onaya sunulur.
//	@Description
//	@Description	If-Match isteğe bağlıdır. Yanıt GET /news/{id} ile aynı biçimdedir ve yeni ETag'i taşır; warnings, yeni sürüme taşınamayan medyayı bildirebilir (news_media_left_out).
//	@Description
//	@Description	Yetki: sahip ekibin ya da üst ekiplerinden birinin lideri ya da koordinatörü; news:manage ya da news:approve rolü, ADMIN ya da YK grubu. Üye yazar ve DK grubu üyeliği kısıtlama yetkisi vermez.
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
//	@Failure		403	{object}	openapi.Problem	"Kısıtlama yetkisi yok (news_restrict_not_allowed)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed), yayında değil (news_not_published) ya da değişiklik yok (news_no_change)"
//	@Failure		412	{object}	openapi.Problem	"Haber okunduktan sonra değişti ya da If-Match bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Yüzey listesi boş (news_surface_not_allowed), bitiş geçmiş (news_schedule_invalid), değişiklik genişletiyor (news_not_restrictive), medya artık bağlanamıyor (news_media_invalid); note 2000 karakterden uzun ya da denetim karakteri taşıyor (news_field_invalid, field)"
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
//	@Description	Yayındaki haberi onaysız olarak okurlara açık bütün yüzeylerden kaldırır; zamanını bekleyen onay düşer ve YK günlük özetle bilgilendirilir. Haberi yeniden yayımlamak yeni bir sunum ve YK onayı ister. If-Match isteğe bağlıdır. Yanıt GET /news/{id} ile aynı biçimdedir ve yeni ETag'i taşır; warnings, yeni sürüme taşınamayan medyayı bildirebilir (news_media_left_out).
//	@Description
//	@Description	Yetki: sahip ekibin ya da üst ekiplerinden birinin lideri ya da koordinatörü; news:manage ya da news:approve rolü, ADMIN ya da YK grubu. Üye yazar ve DK grubu üyeliği kısıtlama yetkisi vermez.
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
//	@Failure		403	{object}	openapi.Problem	"Kısıtlama yetkisi yok (news_restrict_not_allowed)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed) ya da yayında değil (news_not_published)"
//	@Failure		412	{object}	openapi.Problem	"Haber okunduktan sonra değişti ya da If-Match bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max)"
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
//	@Description	Haberi hangi durumdaysa arşive kaldırır: bekleyen sürüm taslağa döner, zamanını bekleyen onay düşer, yayındaki haber okurlardan kalkar. Arşivdeki haber düzenlenemez, sunulamaz ve onaylanamaz. If-Match isteğe bağlıdır. Yanıt GET /news/{id} ile aynı biçimdedir ve yeni ETag'i taşır; warnings, yeni sürüme taşınamayan medyayı bildirebilir (news_media_left_out).
//	@Description
//	@Description	Yetki: news:manage rolü, ADMIN ya da YK grubu.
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
//	@Failure		403	{object}	openapi.Problem	"news:manage rolü yok (news_archive_not_allowed)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed) ya da zaten arşivde (news_archived)"
//	@Failure		412	{object}	openapi.Problem	"Haber okunduktan sonra değişti ya da If-Match bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max)"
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
//	@Description	Arşivdeki haberi geri getirir; yayımlanmış haber yayından kaldırılmış olarak döner ve yeniden yayın için yeni bir sunum ve YK onayı gerekir. If-Match isteğe bağlıdır. Yanıt GET /news/{id} ile aynı biçimdedir ve yeni ETag'i taşır; warnings, yeni sürüme taşınamayan medyayı bildirebilir (news_media_left_out).
//	@Description
//	@Description	Yetki: news:manage rolü, ADMIN ya da YK grubu.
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
//	@Failure		403	{object}	openapi.Problem	"news:manage rolü yok (news_archive_not_allowed)"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409	{object}	openapi.Problem	"Çöpte (news_trashed) ya da arşivde değil (news_not_archived)"
//	@Failure		412	{object}	openapi.Problem	"Haber okunduktan sonra değişti ya da If-Match bir sürüm değil (news_version_conflict)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max)"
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
//	@Description	n numaralı sürümün okurlara gösterdiği içeriği (YK'nın onayladığı değerlerle) yeni taslak yapar; varsa mevcut taslağın üzerine yazar. Değişiklik notu boşalır ve taslağın yeniden onaya sunulması gerekir. İstek gövdesi gönderilmez ya da boş nesnedir; If-Match zorunludur. Yanıt GET /news/{id} ile aynı biçimdedir ve yeni ETag'i taşır; warnings, yeni sürüme taşınamayan medyayı bildirebilir (news_media_left_out).
//	@Description
//	@Description	Yetki: sahip ekibin ya da üst ekiplerinden birinin lideri ya da koordinatörü (korunan ekipte değil); news:manage rolü, ADMIN ya da YK grubu; ekip haber yazmayı üyelerine açtıysa sahip ekipte üye olan yazar. DK grubu üyeliği yazma yetkisi vermez.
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
//	@Failure		413	{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max)"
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
//	@Description	Haberin bütün sürümlerini en yenisi önce, gövdesiz özet olarak verir: durum, başlık, değişiklik notu, yüzeyler (onaylanmış sürümde YK'nın onayladıkları), gönderen ve karar veren. people, sürümlerde adı geçen kişilerin (createdBy, submittedBy, leaderReviewedBy, decidedBy) kimliğe göre görünen adlarıdır; engellenmiş ya da silinmekte olan hesap "Silinmiş kullanıcı" olarak gelir, core'da kaydı olmayan kişi haritada yer almaz.
//	@Description
//	@Description	Yetki: sahip ekibin ya da üst ekiplerinden birinin lideri ya da koordinatörü (korunan ekipte değil); sahip ekipte üye kaldıkça yazar; news:manage ya da news:approve rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur). Okuyamayan kişi ve servis hesabı 404 alır.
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
//	@Description	Bir sürümün bütün içeriğini ve iş akışı alanlarını verir. terms, sürümün okurlara gösterilen hâlidir: YK yüzeyleri, e-postayı, yayın ya da öne çıkarma zamanını değiştirdiyse onaylanan değerleri taşır.
//	@Description
//	@Description	Yetki: sahip ekibin ya da üst ekiplerinden birinin lideri ya da koordinatörü (korunan ekipte değil); sahip ekipte üye kaldıkça yazar; news:manage ya da news:approve rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur). Okuyamayan kişi ve servis hesabı 404 alır.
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
//	@Description	from sürümünden to sürümüne, okurlara gösterilen hâlin (terms) alan alan farkını verir. classification, farkın daraltan (restrictive) ve genişleten (expansive) alanlarını ayırır; yalnız daraltan değişiklik onaysız yayına girebilir.
//	@Description
//	@Description	Yetki: sahip ekibin ya da üst ekiplerinden birinin lideri ya da koordinatörü (korunan ekipte değil); sahip ekipte üye kaldıkça yazar; news:manage ya da news:approve rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur). Okuyamayan kişi ve servis hesabı 404 alır.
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
//	@Summary		Haberin denetim kaydını listele
//	@Description	Haberin denetim kayıtlarını en eskisi önce verir: kim (kimliği ve dayanağı: leader, member, manager, approver, system, import), ne zaman, hangi sürümde ne yaptı ve notu; yayın satırlarında sitelere yazmanın sonucu (sync). people, satırlardaki actorId'lerin kimliğe göre görünen adlarıdır; engellenmiş ya da silinmekte olan hesap "Silinmiş kullanıcı" olarak gelir, core'da kaydı olmayan kişi ve sistem satırı haritada yer almaz.
//	@Description
//	@Description	Yetki: sahip ekibin ya da üst ekiplerinden birinin lideri ya da koordinatörü (korunan ekipte değil); sahip ekipte üye kaldıkça yazar; news:manage ya da news:approve rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur). Okuyamayan kişi ve servis hesabı 404 alır.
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
