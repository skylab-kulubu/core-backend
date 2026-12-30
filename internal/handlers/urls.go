package handlers

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/clientip"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/middlewares"
	"github.com/skylab-kulubu/core-backend/internal/qr"
	"github.com/skylab-kulubu/core-backend/internal/shorturl"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

var errURLAttributionUnavailable = errors.New("url attribution unavailable")

type URLHandler struct {
	svc              shorturl.Service
	parse            func(string) (authn.Identity, error)
	attributionGuard URLAttributionGuard
	trustedProxies   clientip.Ranges
}

type URLAttributionGuard func(context.Context, uuid.UUID) (user.AttributionState, error)

func NewURLHandler(svc shorturl.Service, parse func(string) (authn.Identity, error), guards ...URLAttributionGuard) *URLHandler {
	h := &URLHandler{svc: svc, parse: parse}
	if len(guards) > 0 {
		h.attributionGuard = guards[0]
	}
	return h
}

// TrustProxies names the peers whose forwarded-for header may be read when a
// hop is recorded. Without it the handler records the socket address, which is
// the edge proxy itself rather than the person who clicked.
func (h *URLHandler) TrustProxies(ranges clientip.Ranges) *URLHandler {
	h.trustedProxies = ranges
	return h
}

type urlBody struct {
	URL   string `json:"url" example:"https://example.com/etkinlik"`
	Alias string `json:"alias" example:"gecekodu"`
} //	@name	ShortLinkRequest

type formLinkBody struct {
	URL     string     `json:"url" example:"https://forms.example.com/f/5f7c2a8e-0000-4000-8000-000000000001"`
	Label   string     `json:"label" example:"Gecekodu başvurusu"`
	Alias   string     `json:"alias" example:"gecekodu-2026"`
	ActorID *uuid.UUID `json:"actorId" example:"5f7c2a8e-0000-4000-8000-000000000002"`
} //	@name	FormShortLinkRequest

type formAliasBody struct {
	Alias      string `json:"alias" example:"gecekodu"`
	Suggestion string `json:"suggestion" example:"Gecekodu 2026"`
} //	@name	FormShortLinkRenameRequest

func urlError(c fiber.Ctx, err error) error {
	var invalid *shorturl.InvalidError
	switch {
	case errors.Is(err, fiber.ErrUnauthorized):
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	case errors.Is(err, shorturl.ErrEventManaged):
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "event_managed")
	case errors.Is(err, shorturl.ErrManaged):
		return problemCode(c, fiber.StatusConflict, "Conflict", "managed")
	case errors.Is(err, shorturl.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, shorturl.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, shorturl.ErrConflict):
		return problemCode(c, fiber.StatusConflict, "Conflict", "slug_taken")
	case errors.As(err, &invalid):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", "short_url_invalid", fiber.Map{"reason": invalid.Reason})
	case errors.Is(err, shorturl.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "short_url_invalid")
	case errors.Is(err, user.ErrAccountBlocked):
		c.Set(fiber.HeaderCacheControl, "no-store")
		c.Set(fiber.HeaderWWWAuthenticate, `Bearer error="invalid_token"`)
		return problemCode(c, fiber.StatusUnauthorized, "Unauthorized", "account_blocked")
	case errors.Is(err, errURLAttributionUnavailable):
		c.Set(fiber.HeaderCacheControl, "no-store")
		c.Set(fiber.HeaderRetryAfter, "1")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "attribution_unavailable")
	default:
		return err
	}
}

// Redirect is GET /v1/go/{alias}: the hop behind skyl.app/{alias}.
//
//	@Summary		Kısa bağlantıyı aç
//	@Description	skyl.app/{alias} buraya gelir: tıklamayı sayar ve hedefe 302 ile yönlendirir (bağlantı değişebildiği için kalıcı değil). Yeniden adlandırılmış bir bağlantının eski takma adı da çalışır. Sorgudaki utm_* etiketleri hedef adrese eklenir; utm_source yoksa User-Agent ve Referer'dan kanal çıkarılır (ör. Instagram'dan gelen tıklama) ve o da eklenir. Token göndermeden çağrılır; geçerli bir token gönderilirse tıklama kişinin hesabı izin veriyorsa kişiye yazılır. Bilinmeyen takma ad 404 problem; kapatılmış bağlantı da JSON'da 404. HTML'i JSON'a yeğleyen tarayıcı (Accept) problem yerine HTML sayfa alır: bilinmeyen takma adda 404, kapatılmış bağlantıda 410.
//	@ID				openShortLink
//	@Tags			Kısa bağlantılar
//	@Security		keycloak
//	@Security
//	@Produce		html,plain
//	@Param			alias			path		string	true	"Takma ad"
//	@Param			utm_source		query		string	false	"Kanal; hedefe eklenir ve tıklamada sayılır"
//	@Param			utm_medium		query		string	false	"Ortam (qr: QR'dan okutuldu)"
//	@Param			utm_campaign	query		string	false	"Kampanya"
//	@Param			utm_term		query		string	false	"Terim"
//	@Param			utm_content		query		string	false	"İçerik"
//	@Success		302				{string}	string			"Hedefe yönlendirme; gövde durum metni (Found)"
//	@Header			302				{string}	Location		"Hedef adres, UTM etiketleriyle"
//	@Failure		401				{object}	openapi.Problem	"Gönderilen token geçersiz ya da hesap engelli"
//	@Failure		404				{object}	openapi.Problem	"Takma ad yok ya da bağlantı kapatılmış (HTML isteyen tarayıcıya HTML sayfa)"
//	@Failure		410				{string}	string			"Bağlantı kapatılmış (yalnız HTML isteyen tarayıcıya, HTML sayfa)"
//	@Failure		503				{object}	openapi.Problem	"Token gönderildi ama tıklamanın kişiye yazılıp yazılamayacağı okunamadı"
//	@Router			/go/{alias} [get]
func (h *URLHandler) Redirect(c fiber.Ctx) error {
	return h.redirect(c, shorturl.UTM{})
}

// RedirectChannel serves skyl.app/alias/ig: the suffix names the channel the
// link was shared on and wins over a utm_source in the query.
//
//	@Summary		Kısa bağlantıyı kanal koduyla aç
//	@Description	skyl.app/{alias}/{channel} buraya gelir: GET /go/{alias} gibi tıklamayı sayar ve 302 ile yönlendirir; kanal kodu tıklamanın ve hedefe eklenen utm_source'un yerine geçer: ig (instagram), wa (whatsapp), in (linkedin), yt (youtube), ma (email). Bilinmeyen kod etiket koymaz, bağlantı yine açılır. Token göndermeden çağrılır; geçerli bir token gönderilirse tıklama kişinin hesabı izin veriyorsa kişiye yazılır. Bilinmeyen takma ad ya da kapatılmış bağlantı 404 problem; HTML'i yeğleyen tarayıcı HTML sayfa alır (404 ya da kapatılmışsa 410).
//	@ID				openShortLinkChannel
//	@Tags			Kısa bağlantılar
//	@Security		keycloak
//	@Security
//	@Produce		html,plain
//	@Param			alias			path		string	true	"Takma ad"
//	@Param			channel			path		string	true	"Kanal kodu (bilinmeyen kod etiketsiz açılır)"
//	@Param			utm_source		query		string	false	"Kanal; kanal kodu tanınıyorsa onun yerine geçer"
//	@Param			utm_medium		query		string	false	"Ortam (qr: QR'dan okutuldu)"
//	@Param			utm_campaign	query		string	false	"Kampanya"
//	@Param			utm_term		query		string	false	"Terim"
//	@Param			utm_content		query		string	false	"İçerik"
//	@Success		302				{string}	string			"Hedefe yönlendirme; gövde durum metni (Found)"
//	@Header			302				{string}	Location		"Hedef adres, UTM etiketleriyle"
//	@Failure		401				{object}	openapi.Problem	"Gönderilen token geçersiz ya da hesap engelli"
//	@Failure		404				{object}	openapi.Problem	"Takma ad yok ya da bağlantı kapatılmış (HTML isteyen tarayıcıya HTML sayfa)"
//	@Failure		410				{string}	string			"Bağlantı kapatılmış (yalnız HTML isteyen tarayıcıya, HTML sayfa)"
//	@Failure		503				{object}	openapi.Problem	"Token gönderildi ama tıklamanın kişiye yazılıp yazılamayacağı okunamadı"
//	@Router			/go/{alias}/{channel} [get]
func (h *URLHandler) RedirectChannel(c fiber.Ctx) error {
	return h.redirect(c, shorturl.ChannelUTM(c.Params("channel")))
}

func (h *URLHandler) redirect(c fiber.Ctx, channel shorturl.UTM) error {
	userID, err := h.hopUserID(c)
	if err != nil {
		return urlError(c, err)
	}
	utm := shorturl.UTMFromQuery(func(key string) string { return strings.Clone(c.Query(key)) })
	if channel.Source != "" {
		utm.Source = channel.Source
	}
	userAgent := strings.Clone(c.Get(fiber.HeaderUserAgent))
	referer := strings.Clone(c.Get(fiber.HeaderReferer))
	// The inferred source is forwarded to the target too, so the form counts
	// the response under the same channel as the click.
	utm = utm.WithInferredSource(userAgent, referer)
	u, err := h.svc.Redirect(c.Context(), c.Params("alias"), shorturl.Hit{
		IP:        h.hopIP(c),
		UserAgent: userAgent,
		Referer:   referer,
		UTM:       utm,
		UserID:    userID,
	})
	if errors.Is(err, shorturl.ErrNotFound) {
		c.Vary(fiber.HeaderAccept)
		if wantsShortLinkPage(c) {
			return shortLinkMissPage(c, errors.Is(err, shorturl.ErrGone))
		}
	}
	if err != nil {
		return urlError(c, err)
	}
	// 302: a short link's target and its count change (it may be edited,
	// closed or renamed), so no browser may keep the hop as permanent.
	c.Set(fiber.HeaderLocation, utm.FillInto(u.URL))
	return c.SendStatus(fiber.StatusFound)
}

// QR is GET /v1/go/{alias}/qr: the link's QR code, PNG or SVG.
//
//	@Summary		Kısa bağlantının QR kodunu al
//	@Description	Bağlantının (skyl.app/{alias}) QR kodu, PNG ya da SVG. Sorgudaki utm_* etiketleri koda yazılır (ör. afiş için utm_source=qr), böylece okutmalar tıklamalardan ayrı sayılır; bilinen bir kanalın kodu (ig, wa, in, yt, ma) köşeye basılır. Giriş yok. Yeniden adlandırılmış bağlantının eski takma adı da çalışır.
//	@ID				getShortLinkQR
//	@Tags			Kısa bağlantılar
//	@Security
//	@Produce		png,image/svg+xml
//	@Param			alias			path		string	true	"Takma ad"
//	@Param			format			query		string	false	"svg ise SVG, başka her değer PNG"	Enums(png,svg)
//	@Param			size			query		int		false	"PNG kenarı, piksel; 64–1024 dışı 256 olur"	default(256)
//	@Param			logo			query		string	false	"1, true ya da yes: ortada kulüp logosu"
//	@Param			utm_source		query		string	false	"Kanal; koda yazılır"
//	@Param			utm_medium		query		string	false	"Ortam; koda yazılır"
//	@Param			utm_campaign	query		string	false	"Kampanya; koda yazılır"
//	@Param			utm_term		query		string	false	"Terim; koda yazılır"
//	@Param			utm_content		query		string	false	"İçerik; koda yazılır"
//	@Success		200				{file}		binary			"QR kodu (image/png ya da image/svg+xml)"
//	@Failure		400				{object}	openapi.Problem	"Kod çizilemedi (içerik çok uzun)"
//	@Failure		404				{object}	openapi.Problem	"Takma ad yok"
//	@Router			/go/{alias}/qr [get]
func (h *URLHandler) QR(c fiber.Ctx) error {
	u, err := h.svc.Lookup(c.Context(), c.Params("alias"))
	if err != nil {
		return urlError(c, err)
	}
	// The code carries the tags it was asked for (utm_source=qr on a poster),
	// so scans are counted apart from clicks on the same link.
	utm := shorturl.UTMFromQuery(func(key string) string { return strings.Clone(c.Query(key)) })
	content := utm.FillInto(qr.ShortURL(u.Alias))
	logo := qr.LogoFromQuery(c.Query("logo"))
	corner := shorturl.ChannelCode(utm.Source)
	if strings.EqualFold(c.Query("format"), "svg") {
		svg, err := qr.StyledSVG(content, logo, corner)
		if err != nil {
			return problemCode(c, fiber.StatusBadRequest, "Bad Request", "qr_content_invalid")
		}
		c.Set(fiber.HeaderContentType, "image/svg+xml")
		return c.Send(svg)
	}
	png, err := qr.StyledPNG(content, qr.SizeFromQuery(c.Query("size")), logo, corner)
	if err != nil {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "qr_content_invalid")
	}
	c.Set(fiber.HeaderContentType, "image/png")
	return c.Send(png)
}

// Availability is GET /v1/urls/availability?alias=: whether a link could
// take alias.
//
//	@Summary		Takma adın boş olup olmadığına bak
//	@Description	alias bir bağlantıya verilebilir mi: available false ise reason invalid (biçim: harf ya da rakamla başlar, en çok 64 karakter, harf, rakam, _ ve -), reserved (v1, health, go, urls, api, docs, c) ya da taken (başka bir bağlantının adı ya da eski adı). Yetki: bağlantı oluşturabilen (url:create, url:access, ADMIN ya da YK grubu) ya da form bağlantısı okuyabilen (url:forms, url:moderator, ADMIN, YK ya da DK grubu, global:read). Forms'un servis hesabı da url:forms ile çağırır.
//	@ID				checkShortLinkAlias
//	@Tags			Kısa bağlantılar
//	@Security		keycloak
//	@Produce		json
//	@Param			alias	query		string	false	"Bakılan takma ad"
//	@Success		200		{object}	shorturl.Availability
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yetki yok"
//	@Router			/urls/availability [get]
func (h *URLHandler) Availability(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return urlError(c, err)
	}
	out, err := h.svc.Availability(c.Context(), p, c.Query("alias"))
	if err != nil {
		return urlError(c, err)
	}
	return c.JSON(out)
}

// FormLink is GET /v1/urls/forms/{formId}: the form's short link.
//
//	@Summary		Formun kısa bağlantısını getir
//	@Description	Bir Forms formunun kısa bağlantısı. Yetki: url:forms, url:moderator, ADMIN, YK ya da DK grubu, global:read. Forms'un servis hesabı url:forms ile çağırır.
//	@ID				getFormShortLink
//	@Tags			Kısa bağlantılar
//	@Security		keycloak
//	@Produce		json
//	@Param			formId	path		string	true	"Formun kimliği"	format(uuid)
//	@Success		200		{object}	shorturl.URL
//	@Failure		400		{object}	openapi.Problem	"Form kimliği geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yetki yok"
//	@Failure		404		{object}	openapi.Problem	"Formun bağlantısı yok"
//	@Router			/urls/forms/{formId} [get]
func (h *URLHandler) FormLink(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return urlError(c, err)
	}
	formID, err := uuid.Parse(c.Params("formId"))
	if err != nil {
		return badID(c, "formId")
	}
	link, err := h.svc.FormLink(c.Context(), p, formID)
	if err != nil {
		return urlError(c, err)
	}
	return c.JSON(link)
}

// EnsureFormLink is PUT /v1/urls/forms/{formId}: the form's short link,
// created when it has none.
//
//	@Summary		Formun kısa bağlantısını oluştur
//	@Description	Formun bağlantısı yoksa oluşturur, varsa onu döner; iki durumda da 200. Var olan bağlantının etiketi label'dan farklıysa ve bağlantıyı bir etkinlik yönetmiyorsa etiket güncellenir; adresi ve takma adı değişmez. Yeni bağlantıda url formun kimliğini içermeli (şemasızsa https:// eklenir); alias formun önerdiği okunur ad: alınmışsa -2, -3 … eklenir, hiçbiri boş değilse rastgele 8 karakter. actorId Forms'un adına çalıştığı kişi: core tanıyorsa bağlantıyı oluşturan o olur, tanımıyorsa çağıran. Yetki: url:forms, url:moderator, ADMIN ya da YK grubu. Forms'un servis hesabı url:forms ile çağırır.
//	@ID				ensureFormShortLink
//	@Tags			Kısa bağlantılar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			formId	path		string					true	"Formun kimliği"	format(uuid)
//	@Param			body	body		formLinkBody			true	"Formun adresi, etiketi, önerilen takma ad, adına çalışılan kişi"
//	@Success		200		{object}	shorturl.URL
//	@Failure		400		{object}	openapi.Problem			"Form kimliği, gövde ya da adres geçersiz (adres formun kimliğini içermiyor)"
//	@Failure		401		{object}	openapi.Problem			"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem			"Yetki yok"
//	@Failure		409		{object}	openapi.Problem			"Boş takma ad bulunamadı"
//	@Failure		413		{object}	openapi.Problem			"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/urls/forms/{formId} [put]
func (h *URLHandler) EnsureFormLink(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return urlError(c, err)
	}
	formID, err := uuid.Parse(c.Params("formId"))
	if err != nil {
		return badID(c, "formId")
	}
	var b formLinkBody
	if err := c.Bind().Body(&b); err != nil {
		return badBody(c)
	}
	link, err := h.svc.EnsureFormLink(c.Context(), p, formID, shorturl.FormLinkInput{URL: b.URL, Label: b.Label, Alias: b.Alias, ActorID: b.ActorID})
	if err != nil {
		return urlError(c, err)
	}
	return c.JSON(link)
}

// RenameFormLink is PATCH /v1/urls/forms/{formId}: the form's link under
// another alias.
//
//	@Summary		Formun kısa bağlantısını yeniden adlandır
//	@Description	Formun bağlantısına alias'ı verir; eski takma ad bu bağlantıya ayrılmış kalır ve yönlendirmeye devam eder. alias boşsa suggestion'dan okunur ad kurulur (alınmışsa -2, -3 …); kullanılamayan bir öneri reddedilir (400), rastgele ada düşülmez. Aynı ad verilirse bağlantı değişmeden döner. Bağlantıyı bir etkinlik yönetiyorsa takma ad yalnız etkinlik kaydedilince değişir: 403 event_managed. Yetki: url:forms, url:moderator, ADMIN ya da YK grubu. Forms'un servis hesabı url:forms ile çağırır.
//	@ID				renameFormShortLink
//	@Tags			Kısa bağlantılar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			formId	path		string						true	"Formun kimliği"	format(uuid)
//	@Param			body	body		formAliasBody				true	"Yeni takma ad ya da boşsa öneri"
//	@Success		200		{object}	shorturl.URL
//	@Failure		400		{object}	openapi.Problem				"Form kimliği, gövde, takma ad ya da öneri geçersiz"
//	@Failure		401		{object}	openapi.Problem				"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem				"Yetki yok ya da bağlantıyı etkinlik yönetiyor (event_managed)"
//	@Failure		404		{object}	openapi.Problem				"Formun bağlantısı yok"
//	@Failure		409		{object}	openapi.Problem				"Takma ad alınmış"
//	@Failure		413		{object}	openapi.Problem				"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/urls/forms/{formId} [patch]
func (h *URLHandler) RenameFormLink(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return urlError(c, err)
	}
	formID, err := uuid.Parse(c.Params("formId"))
	if err != nil {
		return badID(c, "formId")
	}
	var b formAliasBody
	if err := c.Bind().Body(&b); err != nil {
		return badBody(c)
	}
	link, err := h.svc.RenameFormLink(c.Context(), p, formID, b.Alias, b.Suggestion)
	if err != nil {
		return urlError(c, err)
	}
	return c.JSON(link)
}

// FormStats is GET /v1/urls/forms/{formId}/stats: the form link's clicks
// by channel.
//
//	@Summary		Form bağlantısının kanal istatistiğini al
//	@Description	Formun bağlantısının son 90 gündeki tıklamaları kanala (utm_source) göre; etiketsiz tıklamalar boş kaynakta, scans QR'dan okutulanlar. Formun bağlantısı yoksa sıfır. Yetki: url:forms, url:moderator, ADMIN, YK ya da DK grubu, global:read. Forms'un servis hesabı url:forms ile çağırır.
//	@ID				getFormShortLinkStats
//	@Tags			Kısa bağlantılar
//	@Security		keycloak
//	@Produce		json
//	@Param			formId	path		string	true	"Formun kimliği"	format(uuid)
//	@Success		200		{object}	shorturl.Stats
//	@Failure		400		{object}	openapi.Problem	"Form kimliği geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yetki yok"
//	@Router			/urls/forms/{formId}/stats [get]
func (h *URLHandler) FormStats(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return urlError(c, err)
	}
	formID, err := uuid.Parse(c.Params("formId"))
	if err != nil {
		return badID(c, "formId")
	}
	stats, err := h.svc.FormStats(c.Context(), p, formID)
	if err != nil {
		return urlError(c, err)
	}
	return c.JSON(stats)
}

// withSource narrows a listing to one kind of link (form, event, news, personal);
// an empty filter keeps everything.
func withSource(items []shorturl.URL, source string) []shorturl.URL {
	source = strings.ToLower(strings.TrimSpace(source))
	if source == "" {
		return items
	}
	out := make([]shorturl.URL, 0, len(items))
	for _, item := range items {
		if item.Source() == source {
			out = append(out, item)
		}
	}
	return out
}

// Create is POST /v1/urls: a personal short link.
//
//	@Summary		Kısa bağlantı oluştur
//	@Description	Kişinin kendi kısa bağlantısı. url bir http ya da https adresi olmalı; şemasızsa https:// eklenir, adres değilse 400 (short_url_invalid, reason url_invalid). alias boşsa rastgele 8 karakter; verilirse harf ya da rakamla başlar, en çok 64 karakter (harf, rakam, _ ve -), ayrılmış adlar (v1, health, go, urls, api, docs, c) ve başka bağlantının adı ya da eski adı alınamaz. Yetki: url:create ya da url:access, ya da ADMIN ya da YK grubu.
//	@ID				createShortLink
//	@Tags			Kısa bağlantılar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		urlBody			true	"Hedef adres ve isteğe bağlı takma ad"
//	@Success		201		{object}	shorturl.URL
//	@Failure		400		{object}	openapi.Problem	"Gövde, adres ya da takma ad geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yetki yok"
//	@Failure		409		{object}	openapi.Problem	"Takma ad alınmış"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/urls [post]
func (h *URLHandler) Create(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return urlError(c, err)
	}
	var b urlBody
	if err := c.Bind().Body(&b); err != nil {
		return badBody(c)
	}
	created, err := h.svc.Create(c.Context(), p, b.URL, b.Alias)
	if err != nil {
		return urlError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// ListMine is GET /v1/urls: the links the caller created.
//
//	@Summary		Kendi kısa bağlantılarını listele
//	@Description	Kişinin oluşturduğu bağlantılar. lifecycle=current (varsayılan) etkinleri, inactive kapatılmışları, all ikisini verir; source=form, event, news ya da personal bağlantıyı yöneten tarafa göre süzer; formun bağlantısı formId, etkinliğinki eventId, bir haberin ortak bağlantısı newsId taşır (başka değer boş liste). Yetki: url:get, url:access ya da url:moderator; ADMIN, YK ya da DK grubu; global:read.
//	@ID				listMyShortLinks
//	@Tags			Kısa bağlantılar
//	@Security		keycloak
//	@Produce		json
//	@Param			lifecycle	query		string	false	"Etkin, kapatılmış ya da hepsi"	Enums(current,inactive,all)	default(current)
//	@Param			source		query		string	false	"Yöneten taraf"	Enums(form,event,news,personal)
//	@Success		200			{array}		shorturl.URL
//	@Failure		400			{object}	openapi.Problem	"lifecycle geçersiz ya da kişinin kimliği uuid değil"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Yetki yok"
//	@Router			/urls [get]
func (h *URLHandler) ListMine(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return urlError(c, err)
	}
	visibility, err := lifecycleVisibility(c)
	if err != nil {
		return badQuery(c, "lifecycle")
	}
	var items []shorturl.URL
	if visibility == lifecycle.CurrentOnly {
		items, err = h.svc.ListMine(c.Context(), p)
	} else {
		items, err = h.svc.ListMineLifecycle(c.Context(), p, visibility)
	}
	if err != nil {
		return urlError(c, err)
	}
	return c.JSON(withSource(items, c.Query("source")))
}

// ListAll is GET /v1/urls/all: every link.
//
//	@Summary		Bütün kısa bağlantıları listele
//	@Description	Herkesin bağlantıları. lifecycle=current (varsayılan) etkinleri, inactive kapatılmışları, all ikisini verir; source=form, event, news ya da personal süzer (başka değer boş liste). Yetki: url:moderator, ADMIN, YK ya da DK grubu, global:read.
//	@ID				listShortLinks
//	@Tags			Kısa bağlantılar
//	@Security		keycloak
//	@Produce		json
//	@Param			lifecycle	query		string	false	"Etkin, kapatılmış ya da hepsi"	Enums(current,inactive,all)	default(current)
//	@Param			source		query		string	false	"Yöneten taraf"	Enums(form,event,news,personal)
//	@Success		200			{array}		shorturl.URL
//	@Failure		400			{object}	openapi.Problem	"lifecycle geçersiz"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Yetki yok"
//	@Router			/urls/all [get]
func (h *URLHandler) ListAll(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return urlError(c, err)
	}
	visibility, err := lifecycleVisibility(c)
	if err != nil {
		return badQuery(c, "lifecycle")
	}
	var items []shorturl.URL
	if visibility == lifecycle.CurrentOnly {
		items, err = h.svc.ListAll(c.Context(), p)
	} else {
		items, err = h.svc.ListAllLifecycle(c.Context(), p, visibility)
	}
	if err != nil {
		return urlError(c, err)
	}
	return c.JSON(withSource(items, c.Query("source")))
}

// Restore is POST /v1/urls/{id}/restore: a disabled link back in use.
//
//	@Summary		Kapatılmış kısa bağlantıyı geri aç
//	@Description	Kapatılmış bağlantıyı yeniden açar; yönlendirme sürer. Bir formun ya da etkinliğin bağlantısını ve haberin ortak bağlantısını yalnız url:moderator ya da ADMIN veya YK grubu açar, başkasına 409 managed. Yetki: kendi bağlantısında url:delete ya da url:access; url:moderator ya da ADMIN veya YK grubu her bağlantıda.
//	@ID				restoreShortLink
//	@Tags			Kısa bağlantılar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Bağlantının kimliği"	format(uuid)
//	@Success		200	{object}	shorturl.URL
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Yetki yok"
//	@Failure		404	{object}	openapi.Problem	"Bağlantı yok"
//	@Failure		409	{object}	openapi.Problem	"Bağlantıyı form, etkinlik ya da haber yönetiyor (managed)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/urls/{id}/restore [post]
func (h *URLHandler) Restore(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return urlError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	restored, err := h.svc.Restore(c.Context(), p, id)
	if err != nil {
		return urlError(c, err)
	}
	return c.JSON(restored)
}

// ListHits is GET /v1/urls/{id}/hits: the link's clicks, one by one.
//
//	@Summary		Kısa bağlantının tıklamalarını listele
//	@Description	Bağlantının son 90 gündeki tıklamaları tek tek: zaman, istemci adresi, tarayıcı, yönlendiren, UTM etiketleri ve tıklayan giriş yapmışsa kimliği. Yetki: url:moderator, ADMIN, YK ya da DK grubu, global:read. Panel tıklamaları tek tek göstermez, yalnız GET /urls/{id}/stats özetini; bu liste (istemci adresi ve tarayıcı gibi kişisel alanlarla) moderasyon incelemesi için API'den okunur, bilerek panelsizdir.
//	@ID				listShortLinkHits
//	@Tags			Kısa bağlantılar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Bağlantının kimliği"	format(uuid)
//	@Success		200	{array}		shorturl.Hit
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Yetki yok"
//	@Failure		404	{object}	openapi.Problem	"Bağlantı yok"
//	@Router			/urls/{id}/hits [get]
func (h *URLHandler) ListHits(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return urlError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	hits, err := h.svc.ListHits(c.Context(), p, id)
	if err != nil {
		return urlError(c, err)
	}
	return c.JSON(hits)
}

// LinkStats is one link's clicks counted by day, channel, referring site and
// device (?days=, 1 to 90, 30 when left out); no click's address or browser
// string is in it.
//
//	@Summary		Kısa bağlantının tıklama özetini al
//	@Description	Bağlantının son days takvim gününün (Europe/Istanbul, bugün dahil) tıklamaları sayılmış olarak: günlük (sıfırlar dahil, eskiden yeniye), kanal (bilinen kanal, other ya da etiketsiz için boş), yönlendiren site (www. olmadan, ilk 10, gerisi other), cihaz (mobile, tablet, desktop, bot, unknown); scans QR'dan okutulanlar. Hiçbir tıklamanın adresi ya da tarayıcısı yok. Yetki: url:moderator, ADMIN, YK ya da DK grubu, global:read her bağlantıyı; oluşturan kişi kendi bağlantısını url:get, url:access ya da url:moderator ile okur.
//	@ID				getShortLinkStats
//	@Tags			Kısa bağlantılar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Bağlantının kimliği"	format(uuid)
//	@Param			days	query		int		false	"Gün sayısı, 1–90"	minimum(1)	maximum(90)	default(30)
//	@Success		200		{object}	shorturl.LinkStats
//	@Failure		400		{object}	openapi.Problem	"Kimlik ya da days geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yetki yok"
//	@Failure		404		{object}	openapi.Problem	"Bağlantı yok"
//	@Router			/urls/{id}/stats [get]
func (h *URLHandler) LinkStats(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return urlError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	days := 0
	if raw := c.Query("days"); raw != "" {
		days, err = strconv.Atoi(raw)
		if err != nil || days < 1 {
			return badQuery(c, "days")
		}
	}
	stats, err := h.svc.LinkStats(c.Context(), p, id, days)
	if err != nil {
		return urlError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(stats)
}

// Update is PATCH /v1/urls/{id}: another target or alias.
//
//	@Summary		Kısa bağlantıyı değiştir
//	@Description	Bağlantının hedefini (url: http ya da https adresi, şemasızsa https:// eklenir) ve takma adını (alias) değiştirir; boş alan değişmez. Eski takma ad bu bağlantıya ayrılmış kalır. Bir formun bağlantısının hedefi ya da adı buradan değişmez: 409 managed (Forms'tan ya da etkinlikten değişir). Haberin ortak bağlantısınınki de değişmez; hedefi haberin sayfasını kendisi izler. Yetki: kendi bağlantısında url:update ya da url:access; url:moderator ya da ADMIN veya YK grubu her bağlantıda.
//	@ID				updateShortLink
//	@Tags			Kısa bağlantılar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string			true	"Bağlantının kimliği"	format(uuid)
//	@Param			body	body		urlBody			true	"Yeni hedef ve/veya takma ad"
//	@Success		200		{object}	shorturl.URL
//	@Failure		400		{object}	openapi.Problem	"Kimlik, gövde, adres ya da takma ad geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yetki yok"
//	@Failure		404		{object}	openapi.Problem	"Bağlantı yok"
//	@Failure		409		{object}	openapi.Problem	"Takma ad alınmış ya da bağlantıyı form ya da haber yönetiyor (managed)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/urls/{id} [patch]
func (h *URLHandler) Update(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return urlError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	var b urlBody
	if err := c.Bind().Body(&b); err != nil {
		return badBody(c)
	}
	updated, err := h.svc.Update(c.Context(), p, id, b.URL, b.Alias)
	if err != nil {
		return urlError(c, err)
	}
	return c.JSON(updated)
}

// Delete is DELETE /v1/urls/{id}: the link disabled, not erased.
//
//	@Summary		Kısa bağlantıyı kapat
//	@Description	Bağlantıyı kapatır, silmez: yönlendirme durur (JSON'da 404, tarayıcıya 410 sayfası), takma ad başkasına verilmez, restore ile geri açılır. Bir formun ya da etkinliğin bağlantısını ve haberin ortak bağlantısını yalnız url:moderator ya da ADMIN veya YK grubu kapatır, başkasına 409 managed. Yetki: kendi bağlantısında url:delete ya da url:access; url:moderator ya da ADMIN veya YK grubu her bağlantıda.
//	@ID				deleteShortLink
//	@Tags			Kısa bağlantılar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Bağlantının kimliği"	format(uuid)
//	@Success		204	"Kapatıldı"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Yetki yok"
//	@Failure		404	{object}	openapi.Problem	"Bağlantı yok"
//	@Failure		409	{object}	openapi.Problem	"Bağlantıyı form, etkinlik ya da haber yönetiyor (managed)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/urls/{id} [delete]
func (h *URLHandler) Delete(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return urlError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	if err := h.svc.Delete(c.Context(), p, id); err != nil {
		return urlError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func (h *URLHandler) hopUserID(c fiber.Ctx) (*uuid.UUID, error) {
	if h.attributionGuard == nil {
		return nil, nil
	}
	if ident, ok := c.Locals(authn.LocalsIdentity).(authn.Identity); ok && ident.ID != uuid.Nil {
		state, err := h.attributionGuard(c.Context(), ident.ID)
		if err != nil {
			return nil, errURLAttributionUnavailable
		}
		switch state {
		case user.AttributionAllowed:
			id := ident.ID
			return &id, nil
		case user.AttributionAnonymous:
			return nil, nil
		case user.AttributionBlocked:
			return nil, user.ErrAccountBlocked
		default:
			return nil, errURLAttributionUnavailable
		}
	}
	ident, err := middlewares.IdentityFromBearer(c.Get(fiber.HeaderAuthorization), h.parse)
	if err != nil || ident.ID == uuid.Nil {
		return nil, nil
	}
	state, err := h.attributionGuard(c.Context(), ident.ID)
	if err != nil {
		return nil, errURLAttributionUnavailable
	}
	switch state {
	case user.AttributionAllowed:
		id := ident.ID
		return &id, nil
	case user.AttributionAnonymous:
		return nil, nil
	case user.AttributionBlocked:
		return nil, user.ErrAccountBlocked
	default:
		return nil, errURLAttributionUnavailable
	}
}

// hopIP is the address recorded on a short-link hit. It is the address the
// edge proxy accepted the click from, never the leftmost forwarded-for entry:
// that end of the chain belongs to the caller, who would otherwise choose what
// url_hits.ip says about them. A value that does not parse as an address is
// stored as "" rather than as the text that was sent.
func (h *URLHandler) hopIP(c fiber.Ctx) string {
	return clientip.FromCtx(c, h.trustedProxies)
}
