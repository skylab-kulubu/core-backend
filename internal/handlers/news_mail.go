package handlers

import (
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/news"
)

// EmailCount answers GET /v1/news/{id}/email/count.
//
//	@Summary		Haber e-postasının kaç kişiye gideceği
//	@Description	Haberin e-postası bugün kaç kişiye gider: sürümün istediği kitleye, ya da all=true veya teams ile sorulan kitleye (onay vermeden önce seçerken). skipped, neden dışarıda kaldıklarıyla atlananlardır; kitle gönderim anında yeniden okunur. Bu haberi daha önce alanlar sayıda durur, gönderimde ikinci kez almaz. format istenen, sentFormat gidecek biçimdir: sitelerin haber sayfaları açılana kadar (capabilities news.email.summary false) özet isteği tam metin gider. alreadySent: haber bu kitleye gitti ya da gitmek üzere, ikinci istek 409 news_email_already_sent alır. Kitle kuralı: Lider yalnız yönettiği ekipleri (altındakilerle) sorar, news:manage ve news:approve (ADMIN, YK) herkesi; ekibin üye yazarı yalnız seçilmiş kitleyi görür. Haberi yazabilen, ön onaylayan ya da onaylayan sorar. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				countNewsEmail
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Haber kimliği"	format(uuid)
//	@Param			version	query		string	false	"E-postası sorulan sürüm"	Enums(latest,draft,pending,live)	default(latest)
//	@Param			all		query		boolean	false	"Bütün üyeler"
//	@Param			teams	query		string	false	"Ekip kimlikleri, virgülle ayrılmış, en çok 20"
//	@Success		200		{object}	news.EmailCount
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id) ya da sorgu geçersiz (invalid_query, param)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Haberi yalnız okuyabiliyor (news_not_writable, news_member_authoring_off)"
//	@Failure		404		{object}	openapi.Problem	"Haber yok, okunamıyor ya da istenen sürüm yok"
//	@Failure		409		{object}	openapi.Problem	"Haber e-postaları kapalı (news_email_off)"
//	@Failure		422		{object}	openapi.Problem	"Kitle seçilmemiş (news_email_audience_required), seçilemez (news_email_audience_not_allowed), ekip yok (news_team_invalid) ya da 20 ekipten çok (news_field_invalid)"
//	@Failure		503		{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30) ya da iletişim tercihleri kapalı (news_email_unavailable)"
//	@Router			/news/{id}/email/count [get]
func (h *NewsHandler) EmailCount(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	asked, err := askedAudience(c)
	if err != nil {
		return newsError(c, err)
	}
	out, err := h.svc.EmailCount(ctx, p, id, c.Query("version"), asked)
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(out)
}

// askedAudience reads ?all= and ?teams=; nil: neither.
func askedAudience(c fiber.Ctx) (*news.EmailAudience, error) {
	invalid := func(param, detail string) error {
		return &news.ProblemError{Status: fiber.StatusBadRequest, Code: "invalid_query", Field: param, Detail: detail}
	}
	var out news.EmailAudience
	switch c.Query("all") {
	case "", "false":
	case "true":
		out.All = true
	default:
		return nil, invalid("all", "all is true or false")
	}
	if raw := c.Query("teams"); raw != "" {
		for _, one := range strings.Split(raw, ",") {
			id, err := uuid.Parse(strings.TrimSpace(one))
			if err != nil {
				return nil, invalid("teams", "teams are Team ids, separated by commas")
			}
			out.TeamIDs = append(out.TeamIDs, id)
		}
	}
	if !out.All && out.TeamIDs == nil {
		return nil, nil
	}
	return &out, nil
}

// EmailTest answers POST /v1/news/{id}/email/test.
//
//	@Summary		Haber e-postasının denemesini kendine gönder
//	@Description	Sürümün e-postasını okurların alacağı hâliyle, konusunun başında [Deneme] ile, yalnız isteyenin kendi Birincil adresine gönderir; başka adres verilemez. E-posta istenmemiş sürümde türün varsayılan biçimiyle gider (duyuru tam metin, haber özet). sentFormat giden biçimdir: sitelerin haber sayfaları açılana kadar özet tam metin gider. Kişi başına dakikada en çok üç deneme; her deneme haberin kaydına yazılır (email_test). Haberi yazabilen, ön onaylayan ya da onaylayan ister. NEWS_WORKFLOW kapalıyken bütün haber rotaları 404.
//	@ID				testNewsEmail
//	@Tags			Haberler
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Haber kimliği"	format(uuid)
//	@Param			version	query		string	false	"Gönderilen sürüm"	Enums(latest,draft,pending,live)	default(latest)
//	@Success		202		{object}	news.EmailTest
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz (invalid_id) ya da version geçersiz (invalid_query, param)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Haberi yalnız okuyabiliyor (news_not_writable, news_member_authoring_off)"
//	@Failure		404		{object}	openapi.Problem	"Haber yok, okunamıyor ya da istenen sürüm yok"
//	@Failure		409		{object}	openapi.Problem	"Haber e-postaları kapalı (news_email_off) ya da hesabın Birincil e-postası yok (news_email_no_address)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429		{object}	openapi.Problem	"Dakikada üçten çok deneme (news_email_test_limit; Retry-After 60)"
//	@Failure		503		{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable; Retry-After 30) ya da posta servisi denemeyi almadı (news_email_unavailable)"
//	@Router			/news/{id}/email/test [post]
func (h *NewsHandler) EmailTest(c fiber.Ctx) error {
	p, ctx, err := newsCaller(c)
	if err != nil {
		return err
	}
	id, err := newsID(c)
	if err != nil {
		return newsError(c, err)
	}
	out, err := h.svc.EmailTest(ctx, p, id, c.Query("version"))
	if err != nil {
		return newsError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.Status(fiber.StatusAccepted).JSON(out)
}
