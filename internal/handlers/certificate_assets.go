package handlers

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
)

// assetCacheControl lets the editor's own browser keep an asset's info and
// preview for five minutes: an asset does not change, and only its
// uploader or who may read a template linking it reads it.
const assetCacheControl = "private, max-age=300"

// maxTextConversionBody bounds a text conversion's request: 500 ids and
// their kinds fit many times over.
const maxTextConversionBody = 256 << 10

// AssetInfo answers GET /v1/certificate-assets/{id}/info: the asset's size
// in layout px, with a PDF's page and text counts (pdf-tools).
//
//	@Summary		Sertifika varlığının boyutunu al
//	@Description	Varlığın şablon düzenleyicisinin istediği boyutu, düzen pikseliyle (PDF'te pt × 96/72): PDF'in ilk sayfasının görünen kutusu, sayfa ve metin sayısıyla; resmin doğal boyutu. Yanıt kişinin tarayıcısında 5 dakika tutulur (private, max-age=300). Yalnız certificate_asset ve eski Medya; başka amaçlı Medya 404. Yetki: varlığı yükleyen ya da onu bağlayan bir şablonu okuyabilen (salt okur da: DK, kulüp şablonunda Lider, etkinlik şablonunun okuru); başkasına 404.
//	@ID				getCertificateAssetInfo
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Varlığın Media id'si"	format(uuid)
//	@Success		200	{object}	certificate.AssetInfo
//	@Failure		400	{object}	openapi.Problem	"id uuid değil; varlık boş (asset_empty), PDF ya da resim değil (asset_type_unsupported), PDF okunamıyor, çok büyük ya da şifreli (background_pdf_unreadable, background_pdf_too_large, background_pdf_encrypted), resmin boyutu okunamıyor (background_size_unknown); pdf-tools başka bir nedenle reddetti (render_failed)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Varlık yok, sertifika varlığı değil ya da kişi düzenleyemiyor"
//	@Failure		503	{object}	openapi.Problem	"pdf-tools cevap vermiyor (pdf_tools_unavailable); varlık deposu kurulu değil (asset_storage_unavailable)"
//	@Router			/certificate-assets/{id}/info [get]
func (h *CertificateHandler) AssetInfo(c fiber.Ctx) error {
	p, id, err := certificateTemplateCaller(c)
	if err != nil {
		return certError(c, err)
	}
	info, err := h.svc.AssetInfo(c.Context(), p, id)
	if err != nil {
		return certError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, assetCacheControl)
	return c.JSON(info)
}

// AssetPreview answers GET /v1/certificate-assets/{id}/preview?max=2000: a
// PDF's page as a PNG of that long side (pdf-tools), an image as itself.
// An SVG is answered sandboxed, so it runs nothing opened on its own.
//
//	@Summary		Sertifika varlığının önizlemesini al
//	@Description	Düzenleyicinin arka planı çizdiği görsel: PDF'in sayfası uzun kenarı max piksel PNG olarak (pdf-tools), resim kendisi olarak. SVG sandbox CSP ile döner. Yanıt kişinin tarayıcısında 5 dakika tutulur (private, max-age=300; nosniff). Yetki: varlığı yükleyen ya da onu bağlayan bir şablonu okuyabilen (salt okur da: DK, kulüp şablonunda Lider, etkinlik şablonunun okuru); başkasına 404.
//	@ID				getCertificateAssetPreview
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		image/png,image/jpeg,image/gif,image/webp,image/svg+xml
//	@Param			id	path	string	true	"Varlığın Media id'si"	format(uuid)
//	@Param			max	query	int	false	"PDF sayfasının uzun kenarı, piksel"	default(2000)	minimum(16)	maximum(4000)
//	@Success		200	{file}	binary	"PNG (PDF sayfası) ya da resmin kendisi"
//	@Failure		400	{object}	openapi.Problem	"id uuid değil ya da max sayı değil veya 16–4000 dışında; varlık boş (asset_empty), PDF ya da resim değil (asset_type_unsupported), PDF okunamıyor ya da çok büyük (background_pdf_unreadable, background_pdf_too_large); pdf-tools başka bir nedenle reddetti (render_failed)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Varlık yok, sertifika varlığı değil ya da kişi düzenleyemiyor"
//	@Failure		503	{object}	openapi.Problem	"pdf-tools cevap vermiyor (pdf_tools_unavailable); varlık deposu kurulu değil (asset_storage_unavailable)"
//	@Router			/certificate-assets/{id}/preview [get]
func (h *CertificateHandler) AssetPreview(c fiber.Ctx) error {
	p, id, err := certificateTemplateCaller(c)
	if err != nil {
		return certError(c, err)
	}
	maxPx := certificate.DefaultAssetPreviewPx
	if raw := strings.TrimSpace(c.Query("max")); raw != "" {
		if maxPx, err = strconv.Atoi(raw); err != nil || maxPx < certificate.MinAssetPreviewPx || maxPx > certificate.MaxAssetPreviewPx {
			return badQuery(c, "max")
		}
	}
	preview, err := h.svc.AssetPreview(c.Context(), p, id, maxPx)
	if err != nil {
		return certError(c, err)
	}
	c.Set(fiber.HeaderContentType, preview.ContentType)
	c.Set(fiber.HeaderCacheControl, assetCacheControl)
	c.Set(fiber.HeaderXContentTypeOptions, "nosniff")
	if preview.ContentType == "image/svg+xml" {
		c.Set(fiber.HeaderContentSecurityPolicy, "sandbox")
	}
	return c.Send(preview.Data)
}

// AssetText answers GET /v1/certificate-assets/{id}/text?template={id}: a
// PDF asset's text, piece by piece, with the font each would be set in
// (pdf-tools); with template, its team's and the club's certificate fonts
// first.
//
//	@Summary		PDF varlığının metnini listele
//	@Description	PDF arka planın metni, okuma sırasıyla parça parça (aynı satırda tek biçimli koşu), her parçanın dönüştürülünce alacağı yazı tipiyle. template verilirse önce o şablonun ekibinin ve kulübün sertifika yazı tipleriyle eşlenir (o şablonu yazabilmek gerekir); verilmezse yalnız kulübün. İlk 100 dönüştürülebilir parçadan sonrası limit, pdf-tools'un okuduğundan fazla metni olan PDF'in hepsi truncated nedeniyle dönüştürülemez. Metni hiç olmayan PDF'te textMissing nedenini söyler (outlines, image, unknown). Yanıt 5 dakika tutulur (private, max-age=300). Yetki: varlığı yükleyen ya da onu bağlayan bir şablonu yazabilen; başkasına 404.
//	@ID				listCertificateAssetText
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"PDF varlığın Media id'si"	format(uuid)
//	@Param			template	query	string	false	"Düzenlenen şablon: yazı tipleri önce onun ekibinden"	format(uuid)
//	@Success		200	{object}	certificate.AssetText
//	@Failure		400	{object}	openapi.Problem	"id uuid değil (invalid_id) ya da template uuid değil (invalid_query; param); varlık PDF değil (asset_type_unsupported), boş (asset_empty), PDF okunamıyor, çok büyük ya da şifreli (background_pdf_unreadable, background_pdf_too_large, background_pdf_encrypted); pdf-tools başka bir nedenle reddetti (render_failed)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"template'deki şablonu yazma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Varlık yok, sertifika varlığı değil ya da kişi düzenleyemiyor; template'deki şablon yok"
//	@Failure		503	{object}	openapi.Problem	"pdf-tools cevap vermiyor (pdf_tools_unavailable); varlık deposu kurulu değil (asset_storage_unavailable)"
//	@Router			/certificate-assets/{id}/text [get]
func (h *CertificateHandler) AssetText(c fiber.Ctx) error {
	p, id, err := certificateTemplateCaller(c)
	if err != nil {
		return certError(c, err)
	}
	var templateID *uuid.UUID
	if raw := strings.TrimSpace(c.Query("template")); raw != "" {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			return badQuery(c, "template")
		}
		templateID = &parsed
	}
	text, err := h.svc.AssetText(c.Context(), p, id, templateID)
	if err != nil {
		return certError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, assetCacheControl)
	return c.JSON(text)
}

// ConvertAssetText answers POST /v1/certificate-assets/{id}/text-conversion:
// the chosen pieces of a PDF background's text as layout elements, over a
// new PDF without them, which the editor applies to its draft.
//
//	@Summary		PDF arka planın metnini düzen öğelerine dönüştür
//	@Description	Seçilen metin parçalarını (spanIds, en çok 500) düzen öğelerine çevirir ve onlarsız yeni bir PDF arka plan yükler; düzenleyici bunu taslağına uygular, taslak kaydedilene dek hiçbir şablon değişmez. Yeni PDF kişinin bekleyen certificate_asset Medyasıdır, bir şablon bağlamazsa 24 saatte silinir. kinds bir parçayı recipientName, eventName, eventDates ya da issueDate öğesine çevirir. page 300–4000 piksel; placement yoksa PDF eski düzenlerdeki gibi yerleşir. Yeni ve kalan öğeler (existingElements) birlikte en çok 100. PDF tek sayfa olmalı. Gövde en çok 256 KiB (413). Yanıt önbelleğe alınmaz. Yetki: varlığı yükleyen ya da onu bağlayan bir şablonu yazabilen, ayrıca certificate_asset yükleyebilen (sertifika şablonu oluşturabilen, etkinlik düzenleyebilen ya da Ortak düzenleyici).
//	@ID				convertCertificateAssetText
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"PDF varlığın Media id'si"	format(uuid)
//	@Param			body	body	certificate.TextConversionRequest	true	"Dönüştürülecek parçalar ve sayfa"
//	@Success		200	{object}	certificate.TextConversion
//	@Failure		400	{object}	openapi.Problem	"id uuid değil ya da gövde geçersiz; parça seçilmedi, dönüştürülemiyor ya da hepsi sayfa dışında (background_text_selection_empty); page boyutu (layout_size_invalid) ya da placement (layout_background_placement_invalid) geçersiz; öğeler 100'ü aşıyor (layout_element_count); PDF tek sayfa değil (background_pdf_pages), metni yok (background_pdf_no_text), okunamıyor, çok büyük ya da şifreli (background_pdf_unreadable, background_pdf_too_large, background_pdf_encrypted); varlık PDF değil (asset_type_unsupported), boş (asset_empty); pdf-tools metni silemedi (background_text_strip_failed) ya da başka bir nedenle reddetti (render_failed)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"certificate_asset yükleme ya da templateId'deki şablonu yazma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Varlık yok, sertifika varlığı değil ya da kişi düzenleyemiyor; templateId'deki şablon yok"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'tan büyük; gövde 1 MiB'den büyükse body_too_large (max)"
//	@Failure		503	{object}	openapi.Problem	"pdf-tools cevap vermiyor (pdf_tools_unavailable); varlık deposu kurulu değil (asset_storage_unavailable)"
//	@Router			/certificate-assets/{id}/text-conversion [post]
func (h *CertificateHandler) ConvertAssetText(c fiber.Ctx) error {
	p, id, err := certificateTemplateCaller(c)
	if err != nil {
		return certError(c, err)
	}
	if bodyLen(c) > maxTextConversionBody {
		return problemWithFields(c, fiber.StatusRequestEntityTooLarge, "Request Entity Too Large", "Request Entity Too Large",
			"body_too_large", fiber.Map{"max": maxTextConversionBody})
	}
	var req certificate.TextConversionRequest
	if err := json.Unmarshal(c.Body(), &req); err != nil {
		return badBody(c)
	}
	conversion, err := h.svc.ConvertAssetText(c.Context(), p, id, req)
	if err != nil {
		return certError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(conversion)
}
