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
//	@Description	Sertifika varlığının düzendeki boyutunu döndürür (düzen pikseli; PDF'te pt × 96/72). PDF için ilk sayfanın görünen kutusu ile sayfa ve metin sayısı, resim için doğal boyutu gelir. Yalnız purpose değeri certificate_asset ya da legacy olan medya için çalışır. Yanıt çağıranın tarayıcısında 5 dakika saklanabilir (Cache-Control: private, max-age=300).
//	@Description
//	@Description	Yetki: varlığı yükleyen kişi ya da varlığı kullanan bir şablonu okuyabilen kişi (yalnız okuyanlar da: DK grubu, kulüp şablonunda ekip lideri, etkinlik şablonunu okuyabilen). Başkası için varlık yokmuş gibi 404 döner.
//	@ID				getCertificateAssetInfo
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Varlığın medya kimliği"	format(uuid)
//	@Success		200	{object}	certificate.AssetInfo
//	@Failure		400	{object}	openapi.Problem	"id geçersiz; varlık boş (asset_empty), PDF ya da resim değil (asset_type_unsupported), PDF okunamıyor, çok büyük ya da şifreli (background_pdf_unreadable, background_pdf_too_large, background_pdf_encrypted), resmin boyutu okunamıyor (background_size_unknown); PDF işlenemedi (render_failed)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Varlık yok, sertifika varlığı değil ya da kişinin erişimi yok"
//	@Failure		503	{object}	openapi.Problem	"PDF işleme hizmeti cevap vermiyor (pdf_tools_unavailable) ya da varlık deposu bu ortamda kullanılamıyor (asset_storage_unavailable)"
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
//	@Description	Sertifika varlığının önizleme görselini döndürür: PDF'in sayfası, uzun kenarı max piksel olan PNG olarak; resim olduğu gibi. SVG, Content-Security-Policy: sandbox başlığıyla döner. Yanıt çağıranın tarayıcısında 5 dakika saklanabilir (Cache-Control: private, max-age=300).
//	@Description
//	@Description	Yetki: varlığı yükleyen kişi ya da varlığı kullanan bir şablonu okuyabilen kişi (yalnız okuyanlar da: DK grubu, kulüp şablonunda ekip lideri, etkinlik şablonunu okuyabilen). Başkası için varlık yokmuş gibi 404 döner.
//	@ID				getCertificateAssetPreview
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		image/png,image/jpeg,image/gif,image/webp,image/svg+xml
//	@Param			id	path	string	true	"Varlığın medya kimliği"	format(uuid)
//	@Param			max	query	int	false	"PDF sayfasının uzun kenarı, piksel"	default(2000)	minimum(16)	maximum(4000)
//	@Success		200	{file}	binary	"PNG (PDF sayfası) ya da resmin kendisi"
//	@Failure		400	{object}	openapi.Problem	"id geçersiz ya da max sayı değil veya 16–4000 dışında; varlık boş (asset_empty), PDF ya da resim değil (asset_type_unsupported), PDF okunamıyor ya da çok büyük (background_pdf_unreadable, background_pdf_too_large); PDF işlenemedi (render_failed)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Varlık yok, sertifika varlığı değil ya da kişinin erişimi yok"
//	@Failure		503	{object}	openapi.Problem	"PDF işleme hizmeti cevap vermiyor (pdf_tools_unavailable) ya da varlık deposu bu ortamda kullanılamıyor (asset_storage_unavailable)"
//	@Router			/certificate-assets/{id}/preview [get]
func (h *CertificateHandler) AssetPreview(c fiber.Ctx) error {
	p, id, err := certificateTemplateCaller(c)
	if err != nil {
		return certError(c, err)
	}
	maxPx := certificate.DefaultAssetPreviewPx
	if raw := strings.TrimSpace(c.Query("max")); raw != "" {
		if maxPx, err = strconv.Atoi(raw); err != nil {
			return certError(c, certificate.ErrInvalid)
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
//	@Description	PDF arka planının metnini okuma sırasıyla parça parça döndürür; parça, aynı satırdaki tek biçimli metindir. Her parça, düzen öğesine dönüştürülünce alacağı yazı tipiyle gelir: template verilirse önce o şablonun ekibinin, sonra kulübün sertifika yazı tipleriyle eşlenir; verilmezse yalnız kulübünkilerle. İlk 100 dönüştürülebilir parçadan sonrakiler reason: limit ile gelir; PDF'in metni okunabilenden fazlaysa (truncated) hiçbir parça dönüştürülemez. Metni hiç olmayan PDF'te textMissing nedeni söyler (outlines, image, unknown). Yanıt çağıranın tarayıcısında 5 dakika saklanabilir (Cache-Control: private, max-age=300).
//	@Description
//	@Description	Yetki: varlığı yükleyen kişi ya da varlığı kullanan bir şablonu yazabilen kişi; template verilirse o şablonu yazabilmek de gerekir. Başkası için varlık yokmuş gibi 404 döner.
//	@ID				listCertificateAssetText
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"PDF varlığının medya kimliği"	format(uuid)
//	@Param			template	query	string	false	"Düzenlenen şablonun kimliği; yazı tipleri önce onun ekibinden seçilir"	format(uuid)
//	@Success		200	{object}	certificate.AssetText
//	@Failure		400	{object}	openapi.Problem	"id ya da template geçersiz; varlık PDF değil (asset_type_unsupported), boş (asset_empty), PDF okunamıyor, çok büyük ya da şifreli (background_pdf_unreadable, background_pdf_too_large, background_pdf_encrypted); PDF işlenemedi (render_failed)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"template'deki şablonu yazma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Varlık yok, sertifika varlığı değil ya da kişinin erişimi yok; template'deki şablon yok"
//	@Failure		503	{object}	openapi.Problem	"PDF işleme hizmeti cevap vermiyor (pdf_tools_unavailable) ya da varlık deposu bu ortamda kullanılamıyor (asset_storage_unavailable)"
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
			return certError(c, certificate.ErrInvalid)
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
//	@Summary		PDF arka planının metnini düzen öğelerine dönüştür
//	@Description	Seçilen metin parçalarını (spanIds, en çok 500) düzen öğelerine çevirir ve bu metin silinmiş yeni bir PDF arka plan yükler. Yanıt taslağa uygulanmak içindir; taslak kaydedilene dek hiçbir şablon değişmez. Yeni PDF, çağıranın purpose değeri certificate_asset olan bekleyen medyasıdır; bir şablona bağlanmazsa 24 saat sonra silinir.
//	@Description	kinds bir parçayı recipientName, eventName, eventDates ya da issueDate öğesine çevirir. page 300–4000 piksel olur; placement verilmezse PDF, yerleşimi belirtilmemiş bir düzendeki gibi yerleşir. Yeni öğeler ve taslakta kalanlar (existingElements) birlikte en çok 100 olur. PDF tek sayfa olmalı; istek gövdesi en çok 256 KiB. Yanıt önbelleğe alınmaz.
//	@Description
//	@Description	Yetki: varlığı yükleyen kişi ya da varlığı kullanan bir şablonu yazabilen kişi; ayrıca certificate_asset yükleyebilmek gerekir (sertifika şablonu oluşturabilen, etkinlik düzenleyebilen ya da ortak düzenleyen kişi). templateId verilirse o şablonu yazabilmek de gerekir.
//	@ID				convertCertificateAssetText
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"PDF varlığının medya kimliği"	format(uuid)
//	@Param			body	body	certificate.TextConversionRequest	true	"Dönüştürülecek parçalar ve sayfa"
//	@Success		200	{object}	certificate.TextConversion
//	@Failure		400	{object}	openapi.Problem	"id ya da gövde geçersiz; parça seçilmedi, dönüştürülemiyor ya da hepsi sayfa dışında (background_text_selection_empty); page boyutu (layout_size_invalid) ya da placement (layout_background_placement_invalid) geçersiz; öğeler 100'ü aşıyor (layout_element_count); PDF tek sayfa değil (background_pdf_pages), metni yok (background_pdf_no_text), okunamıyor, çok büyük ya da şifreli (background_pdf_unreadable, background_pdf_too_large, background_pdf_encrypted); varlık PDF değil (asset_type_unsupported) ya da boş (asset_empty); metin PDF'ten silinemedi (background_text_strip_failed) ya da PDF işlenemedi (render_failed)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"certificate_asset yükleme ya da templateId'deki şablonu yazma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Varlık yok, sertifika varlığı değil ya da kişinin erişimi yok; templateId'deki şablon yok"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'tan büyük"
//	@Failure		503	{object}	openapi.Problem	"PDF işleme hizmeti cevap vermiyor (pdf_tools_unavailable) ya da varlık deposu bu ortamda kullanılamıyor (asset_storage_unavailable)"
//	@Router			/certificate-assets/{id}/text-conversion [post]
func (h *CertificateHandler) ConvertAssetText(c fiber.Ctx) error {
	p, id, err := certificateTemplateCaller(c)
	if err != nil {
		return certError(c, err)
	}
	if len(c.Body()) > maxTextConversionBody {
		return problem(c, fiber.StatusRequestEntityTooLarge, "Request Entity Too Large")
	}
	var req certificate.TextConversionRequest
	if err := json.Unmarshal(c.Body(), &req); err != nil {
		return certError(c, certificate.ErrInvalid)
	}
	conversion, err := h.svc.ConvertAssetText(c.Context(), p, id, req)
	if err != nil {
		return certError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(conversion)
}
