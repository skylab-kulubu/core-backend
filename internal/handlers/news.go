package handlers

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/news"
	"github.com/skylab-kulubu/skykit-go/obs"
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
		if refused.Status == fiber.StatusTooManyRequests {
			c.Set(fiber.HeaderRetryAfter, "60")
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
	return p, news.WithCorrelationID(ctx, obs.RequestID(c)), nil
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
func newsBodyTooLarge(c fiber.Ctx) bool { return bodyLen(c) > MaxNewsBody }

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
//	@Description	Yeni haberi (haber ya da duyuru) ve ilk taslağını yazar; kind sonradan değişmez. ownerTeamId yoksa kulübün haberidir ve yalnız news:manage (ADMIN, YK) yazar; ekip değilse 422 news_team_invalid. Yazabilenler: sahibi ekibin Liderleri ve koordinatörleri (üstündeki ekiplerinkiler de; korunan alt ekipte değil), news:manage (ADMIN, YK) ve ekibin "Haber yazabilenler" ayarı üyelere açıksa ekipte üye olan yazarı (ayar Liderlerdeyse 403 news_member_authoring_off). DK, DK olarak yazamaz (ekibin Lideriyse Lider olarak yazar). Servis hesabı 403 news_not_writable alır. surfaces gönderilmezse sahibi ekibin kendi siteleri, ana site ve SkyApp; duyurunun bitişi gönderilmezse yayından 30 gün sonrası. body HTML alt kümesidir: p, br, strong, em, s, code, pre, h2, h3, ul, ol, li, blockquote, hr, figure, figcaption, href'li a (https, http, mailto) ve src ile alt'lı img; img yalnız https adresi sürümün kendi news_image Medyası ve alt metni olduğunda kalır, yoksa çıkarılır ve yanıtın warnings'inde news_body_images_removed döner. Başka her şey temizlenir (script, style, iframe içerikleriyle; on* öznitelikleri, style, class, göreli ve javascript:/data: adresler). body en çok 200 000 bayt gönderilir, temizlenince en çok 100 000 karakter kalır. Sınırlar: title 1–120, summary 280 karakter; en çok 8 etiket (40 karakter), 10 bağlantı (https, http, mailto), 40 galeri fotoğrafı, 10 dosya, 10 ilgili ekip. publishAt en çok 90 gün ileri, geçmiş tarih yalnız news:manage; featuredUntil yalnız news:approve (yoksa 403 news_featured_not_allowed), yayından en çok 30 gün sonra; duyurunun bitişi (expiresAt) olmalı ve yayından sonra olmalı. email "yayımla ve e-postala" isteğidir: requested, audience (all ya da en çok 20 teamIds), format (full ya da summary; gönderilmezse duyuruda full, haberde summary), subject, preheader, commercialContentAbsent (ticari içerik yok beyanı; onaya sunarken zorunlu). Kitleyi Lider yalnız yönettiği ekiplerden (altındakilerle), news:manage ve news:approve (ADMIN, YK) serbestçe seçer; üye yazar kitle seçmez, Lideri iletirken seçer. Medya (kapak, galeri, dosya, gövde görselleri) kişinin kullanabildiği news_image/news_file Medyası olmalı. 512 KiB'den büyük gövde 413 (news_body_too_large, max). NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				createNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		news.CreateInput	true	"Haberin türü, sahibi ekibi ve ilk taslağı"
//	@Success		201		{object}	news.View
//	@Header			201		{string}	Location	"/v1/news/{id}"
//	@Header			201		{string}	ETag		"Haberin sürümü (revision), güçlü etiket"
//	@Failure		400		{object}	openapi.Problem	"Gövde JSON değil ya da bilinmeyen alan taşıyor (invalid_body)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Bu ekibin ya da kulübün haberini yazamaz (news_not_writable); ekipte üye ama ayar Liderlerde (news_member_authoring_off); featuredUntil yalnız news:approve (news_featured_not_allowed)"
//	@Failure		409		{object}	openapi.Problem	"E-posta isteniyor ama haber e-postaları kapalı (news_email_off), kitlenin üyelik yılı bugünün yılı değil (news_email_year_changed) ya da bugün üyelik yılı yok (news_email_year_unavailable)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422		{object}	openapi.Problem	"Alan geçersiz (news_field_invalid, news_email_audience_not_allowed, news_link_invalid, news_surface_not_allowed, news_team_invalid, news_event_not_published, news_season_invalid, news_schedule_invalid, news_expires_required, news_media_invalid, news_media_rejected); field düzeltilecek alanı söyler"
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
//	@Description	Kişinin görebildiği haberler, en son değişen önce; sayfa doluysa nextCursor sonraki sayfanın cursor'ıdır. view: mine (varsayılan) kişinin yazdıkları; team Lideri olduğu ekiplerin (ve altlarındakilerin) haberleri; review Lider kararı bekleyen üye sürümleri (Lideri olduğu ekipler; news:manage ve news:approve için bütün ekipler); queue YK kararı bekleyen sürümler (yalnız news:approve); all bütün haberler (news:manage, news:approve, DK, global:read). queue ve all'u alamayan 403 news_view_not_allowed. state son sürümün durumuna (çöptekiler için trashed) göre süzer; team sahibi ekibe, season sezona, kind türe göre. Okuyamadığı haber listede yer almaz. Her öğe okurlardaki durumu (publication: GET /v1/news/{id} ile aynı), yayının inscribed'a ne zamandan beri yazılamadığını (failingSince) ve bekleyen sürüm varsa özetini (pending: numarası, durumu, başlığı, kendi istediği yüzeyler, e-posta isteği, değişiklik notu, kim ne zaman sundu ve Lider ne zaman gözden geçirdi) taşır. people, sayfanın andığı kişilerin (createdBy, pending.submittedBy, pending.leaderReviewedBy) core'daki adlarıdır: kimliğe göre displayName; engellenmiş ya da silinmekte olan hesap "Silinmiş kullanıcı", core'da kaydı olmayan kişi haritada yok. Servis hesabı 403 alır. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				listNews
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			view	query		string	false	"Görünüm"	Enums(mine,team,review,queue,all)	default(mine)
//	@Param			state	query		string	false	"Son sürümün durumu ya da trashed"	Enums(draft,leader_review,in_review,approved,live,superseded,returned,rejected,dropped,withdrawn,trashed)
//	@Param			team	query		string	false	"Sahibi ekibin kimliği"	format(uuid)
//	@Param			kind	query		string	false	"Tür"	Enums(haber,duyuru)
//	@Param			season	query		string	false	"Sezon kimliği"	format(uuid)
//	@Param			limit	query		int		false	"Sayfa boyu, 1–100"	minimum(1)	maximum(100)	default(50)
//	@Param			cursor	query		string	false	"Önceki sayfanın nextCursor'ı"
//	@Success		200		{object}	news.Page
//	@Failure		400		{object}	openapi.Problem	"Sorgu geçersiz (invalid_query, param)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı; ya da queue/all görünümü kişiye kapalı (news_view_not_allowed)"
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
//	@Description	Haberin kaydı, taslağı, bekleyen ve yayındaki sürümü, sahibi ekibi (Keycloak'taki adıyla), durumu (state, pendingState), okurlardaki durumu (publication), son geri dönen sürümü notuyla (lastDecided), e-postalarını (emailSends, en yenisi önce: waiting onaylı, createdAt yoksa ileri tarihe onaylı ve sürümüyle gider, varsa yayında ama sitelere henüz yazılmadı; pending gönderim sırasında, sending ise o anda veriliyor ya da yanıtı gelmedi, geri çekilemez (409 news_email_sending); sent, failed, cancelled; istenen format ve giden sentFormat, kaç kişiye gittiği, gönderimin son durumu), kişinin yapabildikleri (can: panel düğmeleri için ipucu; her istek yeniden karar verilir; can.withdrawEmail gitmemiş e-postayı şu an geri çekebilir, yalnız bu yanıtta), e-posta kitlelerindeki ekiplerin adlarını (emailTeams: kimliğe göre; silinmiş, şu an okunamayan ya da kişinin göremeyeceği gizli ekip haritada yok, kimliği kitlede kalır) ve andığı kişilerin core'daki adlarını (people: kaydın createdBy'ı ile taslağın, bekleyen, yayındaki ve son geri dönen sürümün createdBy, updatedBy, submittedBy, leaderReviewedBy ve decidedBy'ı; kimliğe göre displayName, engellenmiş ya da silinmekte olan hesap "Silinmiş kullanıcı", core'da kaydı olmayan kişi haritada yok; haber dönen her yazma ve geçiş yanıtında da). ETag yazma isteklerinin If-Match'idir. Okuyabilenler: sahibi ekibin Liderleri ve koordinatörleri (üstündeki ekiplerinkiler de; korunan alt ekipte değil), sahibi ekipte üye kaldıkça yazarı, news:manage ve news:approve (ADMIN, YK) ve Privileged okuyucu (DK, global:read); okuyamayana ve servis hesabına 404. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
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
//	@Description	Haberin taslağına JSON merge patch (RFC 7396; içerik türü application/json ya da application/merge-patch+json) yazar: gönderilmeyen alan kalır, null siler, nesne birleşir, liste bütün olarak değişir. Taslak yoksa (son sürüm onayda ya da yayında) o sürümün okurlara gösterdiğinden yeni taslak açılır. kind ve ownerTeamId değişmez (422 news_kind_immutable); taslakta olmayan alan 400 invalid_body. If-Match zorunlu: okunan ETag; yoksa 428 news_if_match_required, haber o arada değiştiyse 412 news_version_conflict. Çöpteki haber 409 news_trashed, arşivdeki 409 news_archived. Yazabilenler: sahibi ekibin Liderleri ve koordinatörleri (üstündeki ekiplerinkiler de; korunan alt ekipte değil), news:manage (ADMIN, YK) ve ekibin "Haber yazabilenler" ayarı üyelere açıksa ekipte üye olan yazarı (ayar Liderlerdeyse 403 news_member_authoring_off). DK, DK olarak yazamaz (ekibin Lideriyse Lider olarak yazar). body HTML alt kümesidir: p, br, strong, em, s, code, pre, h2, h3, ul, ol, li, blockquote, hr, figure, figcaption, href'li a (https, http, mailto) ve src ile alt'lı img; img yalnız https adresi sürümün kendi news_image Medyası ve alt metni olduğunda kalır, yoksa çıkarılır ve yanıtın warnings'inde news_body_images_removed döner. Başka her şey temizlenir (script, style, iframe içerikleriyle; on* öznitelikleri, style, class, göreli ve javascript:/data: adresler). body en çok 200 000 bayt gönderilir, temizlenince en çok 100 000 karakter kalır. Sınırlar: title 1–120, summary 280 karakter; en çok 8 etiket (40 karakter), 10 bağlantı (https, http, mailto), 40 galeri fotoğrafı, 10 dosya, 10 ilgili ekip. publishAt en çok 90 gün ileri, geçmiş tarih yalnız news:manage; featuredUntil yalnız news:approve (yoksa 403 news_featured_not_allowed), yayından en çok 30 gün sonra; duyurunun bitişi (expiresAt) olmalı ve yayından sonra olmalı. email "yayımla ve e-postala" isteğidir: requested, audience (all ya da en çok 20 teamIds), format (full ya da summary; gönderilmezse duyuruda full, haberde summary), subject, preheader, commercialContentAbsent (ticari içerik yok beyanı; onaya sunarken zorunlu). Kitleyi Lider yalnız yönettiği ekiplerden (altındakilerle), news:manage ve news:approve (ADMIN, YK) serbestçe seçer; üye yazar kitle seçmez, Lideri iletirken seçer. Medya (kapak, galeri, dosya, gövde görselleri) kişinin kullanabildiği news_image/news_file Medyası olmalı. 512 KiB'den büyük gövde 413 (news_body_too_large, max). Kişinin koyamayacağı değerler (başka yüzey, öne çıkarma, geçmiş yayın tarihi) yalnız değiştirildiğinde reddedilir: Liderin düzenlemesi YK'nın koyduğunu korur. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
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
//	@Failure		403			{object}	openapi.Problem	"Haberi yazamaz (news_not_writable, news_member_authoring_off); featuredUntil yalnız news:approve (news_featured_not_allowed)"
//	@Failure		404			{object}	openapi.Problem	"Haber yok ya da okunamıyor"
//	@Failure		409			{object}	openapi.Problem	"Haber çöpte (news_trashed) ya da arşivde (news_archived); e-posta isteniyor ama haber e-postaları kapalı (news_email_off), kitlenin üyelik yılı bugünün yılı değil (news_email_year_changed) ya da bugün üyelik yılı yok (news_email_year_unavailable) ya da haber bu kitleye zaten gitmiş (news_email_already_sent)"
//	@Failure		412			{object}	openapi.Problem	"Haber okunduktan sonra değişti (news_version_conflict)"
//	@Failure		413			{object}	openapi.Problem	"Gövde 512 KiB'den büyük (news_body_too_large, max); gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		422			{object}	openapi.Problem	"kind ya da ownerTeamId gönderildi (news_kind_immutable); alan geçersiz (news_field_invalid, news_email_audience_not_allowed, news_link_invalid, news_surface_not_allowed, news_team_invalid, news_event_not_published, news_season_invalid, news_schedule_invalid, news_expires_required, news_media_invalid, news_media_rejected); field düzeltilecek alanı söyler"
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
//	@Description	Hiç yayımlanmamış ve karar beklemeyen haberi çöpe atar; değilse 409 news_not_trashable, zaten çöpteyse 409 news_trashed. If-Match isteğe bağlı: verilirse haberin sürümü tutmalı (412 news_version_conflict). Yazabilenler: sahibi ekibin Liderleri ve koordinatörleri (üstündeki ekiplerinkiler de; korunan alt ekipte değil), news:manage (ADMIN, YK) ve ekibin "Haber yazabilenler" ayarı üyelere açıksa ekipte üye olan yazarı (ayar Liderlerdeyse 403 news_member_authoring_off). DK, DK olarak yazamaz (ekibin Lideriyse Lider olarak yazar). NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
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
//	@Failure		413			{object}	openapi.Problem	"Gövde 1 MiB'den büyük (body_too_large, max)"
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
//	@Description	Bir sürümü okurların göreceği gibi verir (yayıncının inscribed'a yazdığı biçim): YK'nın koşulları (yüzeyler, yayın ve öne çıkarma zamanı) sürümün istediklerinin yerine, sahibi ve ilgili ekipler kod ve adla, sezon adıyla, yazar olarak kişi değil ekip adı (kulübün haberinde SKY LAB), slug (sabitlendiyse o, yoksa başlığın şimdi alacağı) ve kanonik adres. version: latest (varsayılan; taslak, yoksa bekleyen, yoksa yayındaki), draft, pending, live; o sürüm yoksa 404. Okuyabilenler: sahibi ekibin Liderleri ve koordinatörleri (üstündeki ekiplerinkiler de; korunan alt ekipte değil), sahibi ekipte üye kaldıkça yazarı, news:manage ve news:approve (ADMIN, YK) ve Privileged okuyucu (DK, global:read); okuyamayana ve servis hesabına 404. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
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
