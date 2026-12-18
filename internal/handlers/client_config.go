package handlers

import (
	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/clientconfig"
)

// ClientConfigPath is the mobile app's configuration (docs/client-config.md).
const ClientConfigPath = "/v1/client-config"

// clientConfigCacheControl: any cache may keep an answer five minutes; the
// ETag revalidates it after. A raised minVersion reaches every app within
// that.
const clientConfigCacheControl = "public, max-age=300"

// ClientConfigHandler answers GET /v1/client-config from the file carried
// in the binary (config/client-config.json).
type ClientConfigHandler struct {
	config clientconfig.Config
}

func NewClientConfigHandler(c clientconfig.Config) *ClientConfigHandler {
	return &ClientConfigHandler{config: c}
}

// Get answers GET /v1/client-config?platform=ios|android.
//
//	@Summary		Mobil uygulamanın yapılandırmasını getir
//	@Description	SkyApp açılışta okur: platformun en düşük sürümü (minVersion: daha eski derleme devam etmeden önce güncellenmeli), mağazadaki en yeni sürüm (latestVersion: daha eski derleme güncellemeyi önerebilir), iki mağazanın adresi (uygulama o mağazada değilse null; adres yoksa uygulama kimseyi güncelleme ekranında durdurmaz) ve uygulamanın bayrakları (listede olmayan bayrak kapalı). Sürümler MAJOR.MINOR.PATCH biçimindedir, derleme numarasız; sayısal karşılaştırılır (0.10.0 > 0.9.0; eksik parça 0 sayılır: 0.1 = 0.1.0). Uygulama yanıt alamazsa (429, 5xx, ağ hatası) durmadan devam eder. Girişsiz okunur ve yanıt herkese aynıdır; gönderilen token okunmaz (süresi dolmuş token da güncelleme ekranını engellemez). Değerler core'un deposundaki config/client-config.json dosyasıdır, core'un yayınıyla değişir. İstemci adresi başına dakikada 120 istek; Cache-Control public, max-age=300 ve ETag. platform yoksa ya da ios, android değilse 400 invalid_query (param platform).
//	@ID				getClientConfig
//	@Tags			Mobil uygulama
//	@Security
//	@Produce		json
//	@Param			platform	query		string	true	"Uygulamanın platformu"	Enums(ios, android)
//	@Success		200			{object}	clientconfig.View
//	@Header			200			{string}	ETag	"Yanıtın etiketi"
//	@Failure		400			{object}	openapi.Problem	"platform yok ya da bilinmiyor (invalid_query, param)"
//	@Failure		429			{object}	openapi.Problem	"İstemci adresinin bütçesi bitti (rate_limited; Retry-After)"
//	@Router			/client-config [get]
func (h *ClientConfigHandler) Get(c fiber.Ctx) error {
	view, ok := h.config.For(c.Query("platform"))
	if !ok {
		return badQuery(c, "platform")
	}
	c.Set(fiber.HeaderCacheControl, clientConfigCacheControl)
	return c.JSON(view)
}
