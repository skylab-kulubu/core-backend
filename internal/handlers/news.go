package handlers

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/requestid"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// NewsHandler serves the News routes (docs/news-workflow.md). They are
// mounted only while NEWS_WORKFLOW is on; off, every one is 404.
type NewsHandler struct {
	svc *news.Service
}

func NewNewsHandler(svc *news.Service) *NewsHandler { return &NewsHandler{svc: svc} }

// NewsCapabilitiesSource answers the capabilities' news field
// (news.Service).
type NewsCapabilitiesSource interface {
	CapabilitiesFor(ctx context.Context, p authz.Principal) (news.Capabilities, error)
}

// newsError answers err of a News route.
func newsError(c fiber.Ctx, err error) error {
	var refused *news.ProblemError
	switch {
	case errors.As(err, &refused):
		var fields fiber.Map
		if refused.Field != "" {
			name := "field"
			if refused.Code == "invalid_query" {
				name = "param"
			}
			fields = fiber.Map{name: refused.Field}
		}
		return problemWithFields(c, refused.Status, http.StatusText(refused.Status), refused.Detail, refused.Code, fields)
	case errors.Is(err, news.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, news.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, news.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "invalid_body")
	case errors.Is(err, news.ErrUnavailable):
		c.Set(fiber.HeaderCacheControl, "no-store")
		c.Set(fiber.HeaderRetryAfter, "30")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "directory_unavailable")
	}
	return err
}

// newsCaller is the route's caller; without one, fiber.ErrUnauthorized
// (401).
func newsCaller(c fiber.Ctx) (authz.Principal, context.Context, error) {
	p, err := caller(c)
	if err != nil {
		return p, nil, fiber.ErrUnauthorized
	}
	// The source of what the caller writes, by their token's client
	// (news.SourceOfClient): audit only.
	ctx := news.WithClient(c.Context(), p.Client)
	return p, news.WithCorrelationID(ctx, requestid.FromContext(c)), nil
}

// newsID reads the path's id: 400 invalid_id otherwise.
func newsID(c fiber.Ctx) (uuid.UUID, error) {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return uuid.Nil, &news.ProblemError{Status: fiber.StatusBadRequest, Code: "invalid_id", Detail: "id is not a UUID"}
	}
	return id, nil
}

// MaxNewsBody is the largest body a News write reads (512 KiB): a version
// is far smaller (a body of at most 200 000 bytes before cleaning, short
// lists), so a larger one is refused before it is parsed.
const MaxNewsBody = 512 << 10

// newsBodyTooLarge refuses a body over MaxNewsBody: 413
// news_body_too_large.
func newsBodyTooLarge(c fiber.Ctx) bool { return len(c.Body()) > MaxNewsBody }

func tooLarge(c fiber.Ctx) error {
	return problemWithFields(c, fiber.StatusRequestEntityTooLarge, "Content Too Large",
		"a News write is at most 512 KiB", "news_body_too_large", fiber.Map{"max": MaxNewsBody})
}

// etag is a News's entity tag: its revision, a strong tag.
func etag(revision int64) string { return `"` + strconv.FormatInt(revision, 10) + `"` }

// ifMatch reads If-Match: the one revision it names, or none. A weak tag
// or * is refused (428): a write names the revision it read; any other tag
// than one of our revisions (a list included) matches nothing (412).
func ifMatch(c fiber.Ctx, required bool) (*int64, error) {
	raw := strings.TrimSpace(c.Get(fiber.HeaderIfMatch))
	if raw == "" {
		if required {
			return nil, &news.ProblemError{Status: fiber.StatusPreconditionRequired, Code: news.CodeIfMatchRequired,
				Detail: "send If-Match with the ETag of the News you read"}
		}
		return nil, nil
	}
	if len(raw) < 3 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return nil, &news.ProblemError{Status: fiber.StatusPreconditionRequired, Code: news.CodeIfMatchRequired,
			Detail: "If-Match names one ETag of this News"}
	}
	n, err := strconv.ParseInt(raw[1:len(raw)-1], 10, 64)
	if err != nil || n < 1 {
		// A tag that is no revision of ours matches nothing.
		return nil, &news.ProblemError{Status: fiber.StatusPreconditionFailed, Code: news.CodeVersionConflict,
			Detail: "the News changed since you read it"}
	}
	return &n, nil
}

func newsAnswer(c fiber.Ctx, status int, v news.View) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	c.Set(fiber.HeaderETag, etag(v.Revision))
	return c.Status(status).JSON(v)
}

// Create answers POST /v1/news.
//
//	@Summary		Haber oluştur
//	@Description	Yeni bir haber ya da duyuru ve ilk taslağını oluşturur; kind sonradan değişmez. ownerTeamId verilmezse haber kulübündür ve yalnız news:manage rolüyle yazılır. surfaces verilmezse sahip ekibin siteleri, ana site ve SkyApp seçilir; duyuruda expiresAt verilmezse yayından 30 gün sonrası atanır.
//	@Description
//	@Description	body şu HTML alt kümesidir: p, br, strong, em, s, code, pre, h2, h3, ul, ol, li, blockquote, hr, figure, figcaption, href'li a (https, http, mailto) ve src ile alt taşıyan img. img yalnız src sürümün kendi news_image medyasının https adresiyse ve alt metni varsa kalır; değilse çıkarılır ve yanıtın warnings alanında news_body_images_removed döner. Geri kalan her şey temizlenir: script, style ve iframe içerikleriyle, on* öznitelikleri, style, class, göreli adresler, javascript: ve data: adresleri. body en çok 200 000 bayt gönderilir, temizlendikten sonra en çok 100 000 karakter kalır.
//	@Description
//	@Description	Sınırlar: title 1–120, summary en çok 280 karakter; en çok 8 etiket (her biri en çok 40 karakter), 10 bağlantı (https, http, mailto), 40 galeri fotoğrafı, 10 dosya, 10 ilgili ekip. publishAt en çok 90 gün ileri olabilir, geçmiş tarih yalnız news:manage rolüyle verilir. featuredUntil news:approve rolü ister ve yayından en çok 30 gün sonra olabilir. Duyuruda expiresAt olmalı ve yayından sonra olmalı. Kapak, galeri, dosya ve gövde görselleri çağıranın kullanabildiği news_image ya da news_file medyası olmalı. İstek gövdesi en çok 512 KiB olabilir.
//	@Description
//	@Description	Yetki: sahip ekibin ya da üst ekiplerinden birinin lideri ya da koordinatörü (korunan ekipte değil); news:manage rolü, ADMIN ya da YK grubu; ekip haber yazmayı üyelerine açtıysa sahip ekipte üye olan yazar. DK grubu üyeliği yazma yetkisi vermez. Servis hesabı 403 alır.
//	@ID				createNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		news.CreateInput	true	"Haberin türü, sahip ekibi ve ilk taslağı"
//	@Success		201		{object}	news.View
//	@Header			201		{string}	Location	"/v1/news/{id}"
//	@Header			201		{string}	ETag		"Haberin sürümü (revision), güçlü etiket"
//	@Failure		400		{object}	openapi.Problem	"Gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Bu ekibin ya da kulübün haberini yazamaz ya da servis hesabı (news_not_writable); ekip haber yazmayı üyelerine kapatmış (news_member_authoring_off); featuredUntil news:approve rolü ister (news_featured_not_allowed)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max)"
//	@Failure		422		{object}	openapi.Problem	"Alan geçersiz (news_field_invalid, news_link_invalid, news_surface_not_allowed, news_team_invalid, news_event_not_published, news_season_invalid, news_schedule_invalid, news_expires_required, news_media_invalid, news_media_rejected); field düzeltilecek alanı söyler"
//	@Failure		503		{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news [post]
func (h *NewsHandler) Create(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	if newsBodyTooLarge(c) {
		return tooLarge(c)
	}
	var in news.CreateInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "invalid_body")
	}
	v, err := h.svc.Create(ctx, p, in)
	if err != nil {
		return newsError(c, err)
	}
	c.Location("/v1/news/" + v.ID.String())
	return newsAnswer(c, fiber.StatusCreated, v)
}

// List answers GET /v1/news?view=&state=&team=&kind=&season=&limit=&cursor=.
//
//	@Summary		Haberleri listele
//	@Description	Çağıranın görebildiği haberleri son değişen önce verir; sayfa doluysa nextCursor sonraki sayfanın cursor değeridir. view: mine (varsayılan) çağıranın yazdıkları; team lideri olduğu ekiplerin ve altlarındaki ekiplerin haberleri; review lider kararı bekleyen üye sürümleri (news:manage ya da news:approve rolüyle bütün ekiplerinki); queue YK kararı bekleyen sürümler; all bütün haberler. state son sürümün durumuna (çöptekiler için trashed), team sahip ekibe, season sezona, kind türe göre süzer.
//	@Description
//	@Description	Her öğe okurlara görünen durumu (publication, GET /news/{id} ile aynı), yayının sitelere ne zamandan beri yazılamadığını (failingSince) ve bekleyen sürüm varsa özetini (pending) taşır. people, sayfada adı geçen kişilerin (createdBy, pending.submittedBy, pending.leaderReviewedBy) kimliğe göre görünen adlarıdır; engellenmiş ya da silinmekte olan hesap "Silinmiş kullanıcı" olarak gelir, core'da kaydı olmayan kişi haritada yer almaz.
//	@Description
//	@Description	Yetki: her kişi token'ı. queue görünümü news:approve rolü; all görünümü news:manage ya da news:approve rolü, DK grubu ya da global:read rolü ister. Servis hesabı 403 alır.
//	@ID				listNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			view	query		string	false	"Görünüm"	Enums(mine,team,review,queue,all)	default(mine)
//	@Param			state	query		string	false	"Son sürümün durumu ya da trashed"	Enums(draft,leader_review,in_review,approved,live,superseded,returned,rejected,dropped,withdrawn,trashed)
//	@Param			team	query		string	false	"Sahip ekibin kimliği"	format(uuid)
//	@Param			kind	query		string	false	"Tür"	Enums(haber,duyuru)
//	@Param			season	query		string	false	"Sezon kimliği"	format(uuid)
//	@Param			limit	query		int		false	"Sayfa boyu, 1–100"	minimum(1)	maximum(100)	default(50)
//	@Param			cursor	query		string	false	"Önceki sayfanın nextCursor'ı"
//	@Success		200		{object}	news.Page
//	@Failure		400		{object}	openapi.Problem	"Sorgu geçersiz (invalid_query, param)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı ya da queue/all görünümüne yetkisi yok (news_view_not_allowed)"
//	@Failure		503		{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news [get]
func (h *NewsHandler) List(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	params := news.ListParams{View: c.Query("view"), State: c.Query("state"), Kind: c.Query("kind"), Cursor: c.Query("cursor")}
	for name, out := range map[string]**uuid.UUID{"team": &params.Team, "season": &params.SeasonID} {
		if raw := c.Query(name); raw != "" {
			id, err := uuid.Parse(raw)
			if err != nil {
				return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", name+" is not a UUID", "invalid_query", fiber.Map{"param": name})
			}
			*out = &id
		}
	}
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > news.MaxPage {
			return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "limit is 1 to 100", "invalid_query", fiber.Map{"param": "limit"})
		}
		params.Limit = n
	}
	page, err := h.svc.List(ctx, p, params)
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(page)
}

// Get answers GET /v1/news/{id}.
//
//	@Summary		Haberi getir
//	@Description	Haberin kaydını, taslağını, bekleyen ve yayındaki sürümünü, sahip ekibini, durumunu (state, pendingState), okurlara görünen durumunu (publication) ve yazarına son geri dönen sürümü notuyla (lastDecided) verir. can, çağıranın bu haberde yapabileceklerinin ipucudur; her istek yine ayrıca denetlenir. people, haberde adı geçen kişilerin kimliğe göre görünen adlarıdır (engellenmiş ya da silinmekte olan hesap "Silinmiş kullanıcı" olarak gelir, core'da kaydı olmayan kişi haritada yer almaz); haber dönen her yazma yanıtında da gelir. ETag, yazma isteklerinde If-Match olarak gönderilir.
//	@Description
//	@Description	Yetki: sahip ekibin ya da üst ekiplerinden birinin lideri ya da koordinatörü (korunan ekipte değil); sahip ekipte üye kaldıkça yazar; news:manage ya da news:approve rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur). Okuyamayan kişi ve servis hesabı 404 alır.
//	@ID				getNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Haber kimliği"	format(uuid)
//	@Success		200	{object}	news.View
//	@Header			200	{string}	ETag	"Haberin sürümü (revision), güçlü etiket"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id} [get]
func (h *NewsHandler) Get(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	v, err := h.svc.Get(ctx, p, id)
	if err != nil {
		return newsError(c, err)
	}
	return newsAnswer(c, fiber.StatusOK, v)
}

// PatchDraft answers PATCH /v1/news/{id}/draft: a JSON merge patch
// (application/merge-patch+json or application/json) with If-Match.
//
//	@Summary		Taslağı düzenle
//	@Description	Haberin taslağına JSON merge patch (RFC 7396) uygular; içerik türü application/json ya da application/merge-patch+json olabilir. Gönderilmeyen alan kalır, null alanı siler, nesneler birleşir, listeler bütün olarak değişir. Taslak yoksa (son sürüm onayda ya da yayındaysa) yeni taslak o sürümün okurlara gösterdiği içerikten açılır. kind ve ownerTeamId değiştirilemez. Çağıranın kendisinin koyamayacağı değerler (izni olmayan yüzey, öne çıkarma, geçmiş yayın tarihi) yalnız değiştirildiğinde reddedilir; taslakta zaten olanlar korunur. If-Match zorunludur: okunan ETag gönderilir.
//	@Description
//	@Description	body şu HTML alt kümesidir: p, br, strong, em, s, code, pre, h2, h3, ul, ol, li, blockquote, hr, figure, figcaption, href'li a (https, http, mailto) ve src ile alt taşıyan img. img yalnız src sürümün kendi news_image medyasının https adresiyse ve alt metni varsa kalır; değilse çıkarılır ve yanıtın warnings alanında news_body_images_removed döner. Geri kalan her şey temizlenir: script, style ve iframe içerikleriyle, on* öznitelikleri, style, class, göreli adresler, javascript: ve data: adresleri. body en çok 200 000 bayt gönderilir, temizlendikten sonra en çok 100 000 karakter kalır.
//	@Description
//	@Description	Sınırlar: title 1–120, summary en çok 280 karakter; en çok 8 etiket (her biri en çok 40 karakter), 10 bağlantı (https, http, mailto), 40 galeri fotoğrafı, 10 dosya, 10 ilgili ekip. publishAt en çok 90 gün ileri olabilir, geçmiş tarih yalnız news:manage rolüyle verilir. featuredUntil news:approve rolü ister ve yayından en çok 30 gün sonra olabilir. Duyuruda expiresAt olmalı ve yayından sonra olmalı. Kapak, galeri, dosya ve gövde görselleri çağıranın kullanabildiği news_image ya da news_file medyası olmalı. İstek gövdesi en çok 512 KiB olabilir.
//	@Description
//	@Description	Yetki: sahip ekibin ya da üst ekiplerinden birinin lideri ya da koordinatörü (korunan ekipte değil); news:manage rolü, ADMIN ya da YK grubu; ekip haber yazmayı üyelerine açtıysa sahip ekipte üye olan yazar. DK grubu üyeliği yazma yetkisi vermez.
//	@ID				updateNewsDraft
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id			path		string			true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header		string			true	"Okunan ETag (tırnaklı sürüm)"
//	@Param			body		body		news.Content	true	"Değişen alanlar (merge patch)"
//	@Success		200			{object}	news.View
//	@Header			200			{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400			{object}	openapi.Problem	"Kimlik geçersiz (invalid_id); gövde JSON nesnesi değil ya da taslakta olmayan alan (invalid_body)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Haberi yazamaz (news_not_writable, news_member_authoring_off); featuredUntil news:approve rolü ister (news_featured_not_allowed)"
//	@Failure		404			{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409			{object}	openapi.Problem	"Haber çöpte (news_trashed) ya da arşivde (news_archived)"
//	@Failure		412			{object}	openapi.Problem	"Haber okunduktan sonra değişti (news_version_conflict)"
//	@Failure		413			{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max)"
//	@Failure		422			{object}	openapi.Problem	"kind ya da ownerTeamId gönderildi (news_kind_immutable); alan geçersiz (news_field_invalid, news_link_invalid, news_surface_not_allowed, news_team_invalid, news_event_not_published, news_season_invalid, news_schedule_invalid, news_expires_required, news_media_invalid, news_media_rejected); field düzeltilecek alanı söyler"
//	@Failure		428			{object}	openapi.Problem	"If-Match yok, zayıf etiket ya da * (news_if_match_required)"
//	@Failure		503			{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/draft [patch]
func (h *NewsHandler) PatchDraft(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	if newsBodyTooLarge(c) {
		return tooLarge(c)
	}
	revision, err := ifMatch(c, true)
	if err != nil {
		return newsError(c, err)
	}
	v, err := h.svc.PatchDraft(ctx, p, id, *revision, c.Body())
	if err != nil {
		return newsError(c, err)
	}
	return newsAnswer(c, fiber.StatusOK, v)
}

// Trash answers POST /v1/news/{id}/trash; If-Match is optional.
//
//	@Summary		Haberi çöpe at
//	@Description	Hiç yayımlanmamış ve karar beklemeyen haberi çöpe atar. If-Match isteğe bağlıdır; verilirse haberin güncel sürümüyle eşleşmelidir.
//	@Description
//	@Description	Yetki: sahip ekibin ya da üst ekiplerinden birinin lideri ya da koordinatörü (korunan ekipte değil); news:manage rolü, ADMIN ya da YK grubu; ekip haber yazmayı üyelerine açtıysa sahip ekipte üye olan yazar. DK grubu üyeliği yazma yetkisi vermez.
//	@ID				trashNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			id			path		string	true	"Haber kimliği"	format(uuid)
//	@Param			If-Match	header		string	false	"Okunan ETag (tırnaklı sürüm)"
//	@Success		200			{object}	news.View
//	@Header			200			{string}	ETag	"Haberin yeni sürümü (revision)"
//	@Failure		400			{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Haberi yazamaz (news_not_writable, news_member_authoring_off)"
//	@Failure		404			{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409			{object}	openapi.Problem	"Zaten çöpte (news_trashed) ya da yayımlanmış ya da karar bekliyor (news_not_trashable)"
//	@Failure		412			{object}	openapi.Problem	"Haber okunduktan sonra değişti ya da If-Match bir sürüm değil (news_version_conflict)"
//	@Failure		428			{object}	openapi.Problem	"If-Match zayıf etiket ya da * (news_if_match_required)"
//	@Failure		503			{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/trash [post]
func (h *NewsHandler) Trash(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	revision, err := ifMatch(c, false)
	if err != nil {
		return newsError(c, err)
	}
	v, err := h.svc.Trash(ctx, p, id, revision)
	if err != nil {
		return newsError(c, err)
	}
	return newsAnswer(c, fiber.StatusOK, v)
}

// Preview answers GET /v1/news/{id}/preview?version=latest|draft|pending|live.
//
//	@Summary		Haberi önizle
//	@Description	Bir sürümü okurların göreceği biçimde verir: YK onaylarken değiştirdiyse yüzeyler, yayın ve öne çıkarma zamanı onaylanan değerlerle; sahip ve ilgili ekipler kodu ve adıyla; sezon adıyla; yazar olarak kişi değil ekip adı (kulübün haberinde SKY LAB); slug (sabitlendiyse o, değilse başlıktan şimdi üretilecek olan) ve kanonik adresle. version: latest (varsayılan; taslak, yoksa bekleyen, yoksa yayındaki sürüm), draft, pending ya da live.
//	@Description
//	@Description	Yetki: sahip ekibin ya da üst ekiplerinden birinin lideri ya da koordinatörü (korunan ekipte değil); sahip ekipte üye kaldıkça yazar; news:manage ya da news:approve rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur). Okuyamayan kişi ve servis hesabı 404 alır.
//	@ID				previewNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Haber kimliği"	format(uuid)
//	@Param			version	query		string	false	"Önizlenen sürüm"	Enums(latest,draft,pending,live)	default(latest)
//	@Success		200		{object}	news.Projection
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id) ya da version geçersiz (invalid_query, param)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404		{object}	openapi.Problem	"Haber yok, okunamıyor ya da istenen sürüm yok"
//	@Failure		503		{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/news/{id}/preview [get]
func (h *NewsHandler) Preview(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	out, err := h.svc.Preview(ctx, p, id, c.Query("version"))
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(out)
}
