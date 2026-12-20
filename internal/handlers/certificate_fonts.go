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
//	@Description	team verilirse o ekibin ve kulübün güncel sertifika yazı tipleri, verilmezse yalnız kulübünkiler; kişinin kullanabildikleri. template verilirse o şablonun düzenleyicisinin listesi: şablonun ekibinin ve kulübün yazı tipleri, ardından taslağın kullandığı başka (arşivdeki ya da başka ekibin) yazı tipleri draftOnly ile (team yok sayılır). Yanıt önbelleğe alınmaz. Yetki: ekibin yazı tiplerini o ekibin şablonlarını okuyabilen ya da etkinliklerini düzenleyebilen; kulübünküleri bir şablon okuyabilen ya da certificate_asset yükleyebilen kullanır; template ile o şablonu yazabilen.
//	@ID				listCertificateFonts
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			team	query	string	false	"Ekip kodu"
//	@Param			template	query	string	false	"Düzenlenen şablon"	format(uuid)
//	@Success		200	{array}	certificate.Font
//	@Failure		400	{object}	openapi.Problem	"template uuid değil (invalid_query; param)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Ekibin ya da hiçbir yazı tipini kullanma yetkisi yok; template'deki şablonu yazma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"template'deki şablon yok ya da Etkinlik şablonunun etkinliğini kişi göremiyor"
//	@Failure		503	{object}	openapi.Problem	"Yazı tipi deposu kurulu değil (certificate_fonts_unavailable); şablon deposu kurulu değil (certificate_templates_unavailable)"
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
			return badQuery(c, "template")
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
//	@Description	Kişinin kendi certificate_font yüklemesini (TTF, OTF, WOFF2; en çok 10 MiB) pdf-tools'ta denetletir, WOFF2 olarak saklar ve ekibin (ownerTeam boşsa kulübün) yazı tipi olarak 201 ile döner. Aile adı, kalınlık ve eğiklik dosyadan okunur; ekibin aynı yüzü zaten varsa 409 font_exists (fontId ile). missingTurkish yazı tipinde olmayan harfleri söyler. Yetki: ekibin şablonlarını oluşturabilen (certificate:manage, ya da ADMIN, YK grubu; ekibin Lideri, üst ekibin Lideri dahil; certificate:template:manage rolüyle ekibin üyesi); kulübünkini yalnız certificate:manage.
//	@ID				createCertificateFont
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body	certificate.FontInput	true	"Yüklenen dosyanın Media id'si ve ekip"
//	@Success		201	{object}	certificate.Font
//	@Failure		400	{object}	openapi.Problem	"Gövde geçersiz ya da mediaId yok; dosya okunamıyor (font_unreadable), çok büyük (font_too_large), desteklenmiyor (font_unsupported) ya da gömülmesine izin vermiyor (font_embedding_restricted); pdf-tools başka bir nedenle reddetti (render_failed); sahip ekip ekip değil (owner_team_invalid, reason: privileged_team yönetim kökünün altındaki grup, ör. BASKAN; unknown_team ekip olmayan ya da bulunamayan grup, ör. LIDERLER; invalid_code yol)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Ekibin yazı tiplerini yönetme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Media yok, certificate_font değil ya da kişinin değil"
//	@Failure		409	{object}	openapi.Problem	"Ekibin aynı yüzü var (font_exists: fontId)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"pdf-tools cevap vermiyor (pdf_tools_unavailable); yazı tipi deposu kurulu değil (certificate_fonts_unavailable); varlık deposu kurulu değil (asset_storage_unavailable); sahip ekip denetlenemedi, Keycloak grupları okunamadı (directory_unavailable; Retry-After 30)"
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
//	@Description	Yazı tipinin denetlenmiş WOFF2 dosyası; düzenleyici FontFace ile yükler. Arşivdeki yazı tipinin de dosyası döner. Kişinin tarayıcısında bir gün tutulur (private, max-age=86400; nosniff). Yetki: yazı tipini kullanabilen (listeleme kuralı) ya da onu kullanan bir şablonu okuyabilen; başkasına 404.
//	@ID				getCertificateFontFile
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		font/woff2
//	@Param			id	path	string	true	"Yazı tipi"	format(uuid)
//	@Success		200	{file}	binary	"WOFF2 yazı tipi"
//	@Failure		400	{object}	openapi.Problem	"id uuid değil; dosya WOFF2 değil (asset_type_unsupported), boş (asset_empty) ya da çok büyük (asset_too_large)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Yazı tipi ya da dosyası yok veya kişi kullanamıyor"
//	@Failure		503	{object}	openapi.Problem	"Yazı tipi deposu kurulu değil (certificate_fonts_unavailable); varlık deposu kurulu değil (asset_storage_unavailable)"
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
//	@Description	Yazı tipini arşivler, silmez: onu kullanan taslaklar ve sürümler basmaya devam eder, yeni öğe seçemez. Zaten arşivdeyse de 204. Yetki: ekleme kuralı (ekibin şablonlarını oluşturabilen; kulübünkini yalnız certificate:manage). Kullanabilen ama yönetemeyen 403, ikisi de olmayan 404.
//	@ID				archiveCertificateFont
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Param			id	path	string	true	"Yazı tipi"	format(uuid)
//	@Success		204	"Yazı tipi arşivlendi"
//	@Failure		400	{object}	openapi.Problem	"id uuid değil (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Yazı tipini kullanabiliyor ama yönetemiyor"
//	@Failure		404	{object}	openapi.Problem	"Yazı tipi yok ya da kişi kullanamıyor"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Yazı tipi deposu kurulu değil (certificate_fonts_unavailable)"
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
