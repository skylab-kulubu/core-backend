package handlers

import (
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
)

// fontCacheControl lets the editor's own browser keep a certificate font's
// file a day: the file of a font never changes (a new upload is a new
// font), and only who may use it reads it.
const fontCacheControl = "private, max-age=86400"

// ListFonts answers GET /v1/certificate-fonts?team={code}: the current
// certificate fonts of the team and the club the caller may use
// (docs/certificate-fonts.md); without team, the club's. With
// ?template={id}, that template's editor's list: its team's and the club's,
// and the fonts its draft keeps (draftOnly).
//
//	@Summary		Sertifika yazı tiplerini listele
//	@Description	team verilirse o ekibin ve kulübün güncel sertifika yazı tiplerini, verilmezse yalnız kulübünkileri döndürür. template verilirse team yok sayılır ve o şablonun düzenlenmesi için gereken liste gelir: şablonun ekibinin ve kulübün yazı tipleri, ardından taslağın kullandığı başka yazı tipleri (arşivdeki ya da başka ekibin) draftOnly ile. Yanıt önbelleğe alınmaz.
//	@Description
//	@Description	Yetki: ekibin yazı tiplerini o ekibin şablonlarını okuyabilen ya da etkinliklerini düzenleyebilen kişi kullanır; kulübünkileri herhangi bir şablonu okuyabilen ya da certificate_asset yükleyebilen kişi kullanır. template verilirse o şablonu yazabilmek gerekir.
//	@ID				listCertificateFonts
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			team	query	string	false	"Ekip kodu"
//	@Param			template	query	string	false	"Düzenlenen şablonun kimliği"	format(uuid)
//	@Success		200	{array}	certificate.Font
//	@Failure		400	{object}	openapi.Problem	"template geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Ekibin yazı tiplerini ya da hiçbir yazı tipini kullanma yetkisi yok; template'deki şablonu yazma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"template'deki şablon yok ya da etkinlik şablonunun etkinliğini kişi göremiyor"
//	@Failure		503	{object}	openapi.Problem	"Yazı tipi deposu (certificate_fonts_unavailable) ya da şablon deposu (certificate_templates_unavailable) bu ortamda kullanılamıyor"
//	@Router			/certificate-fonts [get]
func (h *CertificateHandler) ListFonts(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	var templateID *uuid.UUID
	if raw := strings.TrimSpace(c.Query("template")); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return certError(c, certificate.ErrInvalid)
		}
		templateID = &id
	}
	fonts, err := h.svc.ListFonts(c.Context(), p, c.Query("team"), templateID)
	if err != nil {
		return certError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(fonts)
}

// CreateFont answers POST /v1/certificate-fonts {mediaId, ownerTeam}: the
// caller's certificate_font upload, checked by pdf-tools, kept as the
// team's (or the club's) font. 201 with the font.
//
//	@Summary		Sertifika yazı tipi ekle
//	@Description	Çağıranın purpose değeri certificate_font olarak yüklediği dosyayı (TTF, OTF ya da WOFF2; en çok 10 MiB) denetler, WOFF2 olarak saklar ve ekibin (ownerTeam boşsa kulübün) sertifika yazı tipi olarak 201 ile döndürür. Aile adı, kalınlık ve eğiklik dosyadan okunur; ekipte aynı yazı tipi yüzü zaten varsa yenisi eklenmez. missingTurkish, yazı tipinde bulunmayan Türkçe harfleri listeler.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; ekibin ya da üst ekibinin lideri; ekipte certificate:template:manage rolü olan üye. Kulübün yazı tipini yalnız certificate:manage rolü, ADMIN ya da YK grubu ekler.
//	@ID				createCertificateFont
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body	certificate.FontInput	true	"Yüklenen dosyanın medya kimliği ve ekip"
//	@Success		201	{object}	certificate.Font
//	@Failure		400	{object}	openapi.Problem	"Gövde geçersiz ya da mediaId yok; dosya okunamıyor (font_unreadable), çok büyük (font_too_large), desteklenmiyor (font_unsupported) ya da gömülmesine izin vermiyor (font_embedding_restricted); dosya işlenemedi (render_failed)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Ekibin yazı tiplerini yönetme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Medya yok, purpose değeri certificate_font değil ya da kişinin değil"
//	@Failure		409	{object}	openapi.Problem	"Ekipte aynı yazı tipi yüzü var (font_exists; fontId)"
//	@Failure		503	{object}	openapi.Problem	"PDF işleme hizmeti cevap vermiyor (pdf_tools_unavailable), yazı tipi deposu (certificate_fonts_unavailable) ya da varlık deposu (asset_storage_unavailable) bu ortamda kullanılamıyor"
//	@Router			/certificate-fonts [post]
func (h *CertificateHandler) CreateFont(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	var input certificate.FontInput
	if err := c.Bind().Body(&input); err != nil {
		return certError(c, certificate.ErrInvalid)
	}
	font, err := h.svc.CreateFont(c.Context(), p, input)
	if err != nil {
		return certError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(font)
}

// FontFile answers GET /v1/certificate-fonts/{id}/file: the font's checked
// WOFF2, which the editor loads with the FontFace API.
//
//	@Summary		Sertifika yazı tipinin dosyasını al
//	@Description	Yazı tipinin denetlenmiş WOFF2 dosyasını döndürür; tarayıcıda FontFace API'siyle yüklenebilir. Arşivdeki yazı tipinin dosyası da gelir. Yanıt çağıranın tarayıcısında bir gün saklanabilir (Cache-Control: private, max-age=86400).
//	@Description
//	@Description	Yetki: yazı tipini kullanabilen kişi (GET /certificate-fonts ile aynı kural) ya da onu kullanan bir şablonu okuyabilen kişi. Başkası için yazı tipi yokmuş gibi 404 döner.
//	@ID				getCertificateFontFile
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		font/woff2
//	@Param			id	path	string	true	"Yazı tipi kimliği"	format(uuid)
//	@Success		200	{file}	binary	"WOFF2 yazı tipi"
//	@Failure		400	{object}	openapi.Problem	"id geçersiz; dosya WOFF2 değil (asset_type_unsupported), boş (asset_empty) ya da çok büyük (asset_too_large)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Yazı tipi ya da dosyası yok veya kişi kullanamıyor"
//	@Failure		503	{object}	openapi.Problem	"Yazı tipi deposu (certificate_fonts_unavailable) ya da varlık deposu (asset_storage_unavailable) bu ortamda kullanılamıyor"
//	@Router			/certificate-fonts/{id}/file [get]
func (h *CertificateHandler) FontFile(c fiber.Ctx) error {
	p, id, err := certificateTemplateCaller(c)
	if err != nil {
		return certError(c, err)
	}
	file, err := h.svc.FontFile(c.Context(), p, id)
	if err != nil {
		return certError(c, err)
	}
	c.Set(fiber.HeaderContentType, "font/woff2")
	c.Set(fiber.HeaderCacheControl, fontCacheControl)
	c.Set(fiber.HeaderXContentTypeOptions, "nosniff")
	return c.Send(file.Data)
}

// ArchiveFont answers DELETE /v1/certificate-fonts/{id}: the font is
// archived, not deleted (204). Drafts and versions that use it go on
// printing it; no new element may.
//
//	@Summary		Sertifika yazı tipini arşivle
//	@Description	Yazı tipini arşivler, silmez: onu kullanan taslaklar ve sürümler yazı tipini basmaya devam eder, yeni öğede seçilemez. Zaten arşivdeki yazı tipi için de 204 döner.
//	@Description
//	@Description	Yetki: POST /certificate-fonts ile aynı. Yazı tipini kullanabilen ama yönetemeyen kişi 403, kullanamayan kişi 404 alır.
//	@ID				archiveCertificateFont
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Param			id	path	string	true	"Yazı tipi kimliği"	format(uuid)
//	@Success		204	"Yazı tipi arşivlendi"
//	@Failure		400	{object}	openapi.Problem	"id geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Yazı tipini kullanabiliyor ama yönetemiyor"
//	@Failure		404	{object}	openapi.Problem	"Yazı tipi yok ya da kişi kullanamıyor"
//	@Failure		503	{object}	openapi.Problem	"Yazı tipi deposu bu ortamda kullanılamıyor (certificate_fonts_unavailable)"
//	@Router			/certificate-fonts/{id} [delete]
func (h *CertificateHandler) ArchiveFont(c fiber.Ctx) error {
	p, id, err := certificateTemplateCaller(c)
	if err != nil {
		return certError(c, err)
	}
	if err := h.svc.ArchiveFont(c.Context(), p, id); err != nil {
		return certError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}
