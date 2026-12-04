package handlers

import (
	"net/url"
	"os"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
)

func (h *CertificateHandler) PublicPage(c fiber.Ctx) error {
	// The same validated value pdfUrl uses (certificate.PublicPageOrigin;
	// core stops at startup on a bad one); unset, production's page.
	origin, err := certificate.PublicPageOrigin(os.Getenv("CERTIFICATE_PUBLIC_PAGE_ORIGIN"))
	if err != nil || origin == "" {
		origin = "https://yildizskylab.com/sertifika"
	}
	c.Set(fiber.HeaderLocation, origin+"/"+url.PathEscape(c.Params("serial")))
	return c.SendStatus(fiber.StatusFound)
}

func (h *CertificateHandler) Summary(c fiber.Ctx) error {
	p, eventID, err := certificateEventCaller(c)
	if err != nil {
		return certError(c, err)
	}
	result, err := h.svc.Summary(c.Context(), p, eventID)
	if err != nil {
		return certError(c, err)
	}
	return c.JSON(result)
}

// Attendance is the certificate workspace's list of who attended how much
// (docs/certificate-rule.md): for whoever may read the Summary, no e-mail.
func (h *CertificateHandler) Attendance(c fiber.Ctx) error {
	p, eventID, err := certificateEventCaller(c)
	if err != nil {
		return certError(c, err)
	}
	result, err := h.svc.Attendance(c.Context(), p, eventID)
	if err != nil {
		return certError(c, err)
	}
	return c.JSON(result)
}

func (h *CertificateHandler) Finalize(c fiber.Ctx) error {
	p, eventID, err := certificateEventCaller(c)
	if err != nil {
		return certError(c, err)
	}
	result, err := h.svc.Finalize(c.Context(), p, eventID)
	if err != nil {
		return certError(c, err)
	}
	return c.Status(fiber.StatusAccepted).JSON(result)
}

// Rescan queues who became eligible after the attendance closed
// (docs/certificate-rule.md): 202 with the batch, 200 with queued 0 and no
// batch when there is no one.
func (h *CertificateHandler) Rescan(c fiber.Ctx) error {
	p, eventID, err := certificateEventCaller(c)
	if err != nil {
		return certError(c, err)
	}
	result, err := h.svc.Rescan(c.Context(), p, eventID)
	if err != nil {
		return certError(c, err)
	}
	if result.Batch == nil {
		return c.JSON(result)
	}
	return c.Status(fiber.StatusAccepted).JSON(result)
}

func (h *CertificateHandler) Resolve(c fiber.Ctx) error {
	p, eventID, err := certificateEventCaller(c)
	if err != nil {
		return certError(c, err)
	}
	result, err := h.svc.ResolveTemplate(c.Context(), p, eventID)
	if err != nil {
		return certError(c, err)
	}
	return c.JSON(result)
}

func (h *CertificateHandler) PreviewEvent(c fiber.Ctx) error {
	p, eventID, err := certificateEventCaller(c)
	if err != nil {
		return certError(c, err)
	}
	pdf, err := h.svc.PreviewEvent(c.Context(), p, eventID)
	if err != nil {
		return certError(c, err)
	}
	c.Set(fiber.HeaderContentType, "application/pdf")
	return c.Send(pdf)
}

// ListBatches is GET /v1/events/{eventId}/certificate-batches.
//
//	@Summary		Etkinliğin sertifika partilerini listele
//	@Description	Etkinlik için kuyruğa alınmış sertifika üretim partileri (kesinleştirme, yeniden tarama, el ile verme, yeniden düzenleme), sayılarıyla. status queued, running ya da completed. Yetki: certificate:manage (ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da certificate:issue veya certificate:revoke rolüyle düzenleyici ekibin üyesi.
//	@ID				listEventCertificateBatches
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path	string	true	"Etkinlik"	format(uuid)
//	@Success		200	{array}	certificate.Batch
//	@Failure		400	{object}	openapi.Problem	"eventId uuid değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikalarını okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da kişi göremiyor (taslak)"
//	@Router			/events/{eventId}/certificate-batches [get]
func (h *CertificateHandler) ListBatches(c fiber.Ctx) error {
	p, eventID, err := certificateEventCaller(c)
	if err != nil {
		return certError(c, err)
	}
	result, err := h.svc.ListBatches(c.Context(), p, eventID)
	if err != nil {
		return certError(c, err)
	}
	return c.JSON(result)
}

// GetBatch is GET /v1/certificate-batches/{id}.
//
//	@Summary		Sertifika partisini al
//	@Description	Bir sertifika üretim partisi, sayıları ve işleriyle (jobs). Yetki: partinin etkinliğinde certificate:manage (ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da certificate:issue veya certificate:revoke rolüyle düzenleyici ekibin üyesi.
//	@ID				getCertificateBatch
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Parti"	format(uuid)
//	@Success		200	{object}	certificate.Batch
//	@Failure		400	{object}	openapi.Problem	"id uuid değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikalarını okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Parti yok ya da etkinliğini kişi göremiyor"
//	@Router			/certificate-batches/{id} [get]
func (h *CertificateHandler) GetBatch(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return certError(c, certificate.ErrInvalid)
	}
	result, err := h.svc.GetBatch(c.Context(), p, id)
	if err != nil {
		return certError(c, err)
	}
	return c.JSON(result)
}

// RetryBatch is POST /v1/certificate-batches/{id}/retry.
//
//	@Summary		Sertifika partisinin başarısız işlerini yeniden dene
//	@Description	Partinin başarısız (failed) işlerini yeniden kuyruğa alır ve partiyi 202 ile döner; başarısız işi olmayan parti 409. Yetki: partiyi okuyabilen ve etkinlikte sertifika verebilen: certificate:manage (ya da ADMIN, YK grubu), düzenleyici ekiplerden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da certificate:issue rolüyle düzenleyici ekibin üyesi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				retryCertificateBatch
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Parti"	format(uuid)
//	@Success		202	{object}	certificate.Batch
//	@Failure		400	{object}	openapi.Problem	"id uuid değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Partiyi okuma ya da etkinlikte sertifika verme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Parti yok ya da etkinliğini kişi göremiyor"
//	@Failure		409	{object}	openapi.Problem	"Partide başarısız iş yok"
//	@Router			/certificate-batches/{id}/retry [post]
func (h *CertificateHandler) RetryBatch(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return certError(c, certificate.ErrInvalid)
	}
	result, err := h.svc.RetryBatch(c.Context(), p, id)
	if err != nil {
		return certError(c, err)
	}
	return c.Status(fiber.StatusAccepted).JSON(result)
}

func (h *CertificateHandler) Reissue(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	result, err := h.svc.Reissue(c.Context(), p, c.Params("serial"))
	if err != nil {
		return certError(c, err)
	}
	return c.Status(fiber.StatusAccepted).JSON(result)
}

// ListTemplates is GET /v1/certificate-templates.
//
//	@Summary		Sertifika şablonlarını listele
//	@Description	eventId yoksa kişinin okuyabildiği ekip ve kulüp şablonları (Etkinlik şablonları hiç); eventId ile yalnız o etkinliğin Etkinlik şablonu (yoksa boş liste). Arşivdeki şablonlar listelenmez. Yetki (her şablon için ayrı; okuyamadığı listede yok): certificate:manage (ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), şablonun Owner team'inin Lideri (üst ekibin Lideri dahil) ya da certificate:template:manage veya certificate:binding:manage rolüyle ekibin üyesi; kulüp şablonunu (ownerTeam boş) her ekip Lideri ve bu iki rolden birini taşıyan her ekip üyesi okur. Etkinlik şablonunu etkinliği düzenleyebilen ya da etkinliğin sertifika çalışma alanını okuyabilen okur.
//	@ID				listCertificateTemplates
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	query	string	false	"Yalnız bu etkinliğin Etkinlik şablonu"	format(uuid)
//	@Success		200	{array}	certificate.Template
//	@Failure		400	{object}	openapi.Problem	"eventId uuid değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"eventId'deki etkinliğin şablonlarını okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"eventId'deki etkinlik yok ya da kişi göremiyor"
//	@Router			/certificate-templates [get]
func (h *CertificateHandler) ListTemplates(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	// ?eventId= lists that Event's Event template alone; without it the
	// team and club templates (docs/certificate-event-templates.md).
	var filter certificate.TemplateFilter
	if raw := c.Query("eventId"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return certError(c, certificate.ErrInvalid)
		}
		filter.EventID = &id
	}
	result, err := h.svc.ListTemplates(c.Context(), p, filter)
	if err != nil {
		return certError(c, err)
	}
	return c.JSON(result)
}

// EventTemplate is the Event's template state: what its certificates use
// now, its Event template and the templates it may be bound to
// (docs/certificate-event-templates.md).
//
//	@Summary		Etkinliğin sertifika şablonu durumunu al
//	@Description	Etkinliğin sertifikalarının şimdi aldığı şablon (resolution: etkinlik bağlaması, Owner team bağlaması ya da kulüp varsayılanı; hiçbiri yoksa null), etkinliğin kendi Etkinlik şablonu (eventTemplate; publishedVersion yalnız yayımlanmışsa) ve etkinliğin bağlanabileceği yayımlanmış ekip ve kulüp şablonları (choices; yalnız ad ve sürüm). resolution, şablonu okuyamayana yalnız adları ve sürümüyle döner, düzeni olmadan. Yetki: etkinliği düzenleyebilen ya da sertifika çalışma alanını okuyabilen: certificate:manage (ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), düzenleyici ekiplerden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da certificate:issue, certificate:revoke, certificate:template:manage veya certificate:binding:manage rolüyle düzenleyici ekibin üyesi.
//	@ID				getEventCertificateTemplate
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path	string	true	"Etkinlik"	format(uuid)
//	@Success		200	{object}	certificate.EventTemplateState
//	@Failure		400	{object}	openapi.Problem	"eventId uuid değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifika şablonlarını okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da kişi göremiyor (taslak)"
//	@Router			/events/{eventId}/certificate-template [get]
func (h *CertificateHandler) EventTemplate(c fiber.Ctx) error {
	p, eventID, err := certificateEventCaller(c)
	if err != nil {
		return certError(c, err)
	}
	result, err := h.svc.EventTemplate(c.Context(), p, eventID)
	if err != nil {
		return certError(c, err)
	}
	return c.JSON(result)
}

// CreateEventTemplate creates the Event's Event template: 201 with it, 409
// template_event_exists with the current one's templateId.
//
//	@Summary		Etkinlik şablonu oluştur
//	@Description	Etkinliğin kendi Etkinlik şablonunu taslak olarak oluşturur; adı '<etkinlik adı> sertifikası', Owner team'i etkinliğinki. from başlangıcı seçer: current (boşsa da) etkinliğin şimdi kullandığı düzen (çözülen şablon yoksa boş sayfa), blank boş A4 yatay sayfa (alıcı adı, etkinlik adı, doğrulama QR'ı), ya da etkinliğin bağlanabileceği yayımlanmış bir ekip veya kulüp şablonunun id'si. Kaynak şablonun sourceRef ve sourceEditUrl alanları yalnız onu okuyabilene kopyalanır. Etkinliğin zaten bir Etkinlik şablonu varsa 409 template_event_exists (templateId ile). Yayımlanınca etkinliğe kendiliğinden bağlanır. Yetki: etkinliği düzenleyebilen (Ortak düzenleyiciler dahil) ya da certificate:manage (ya da ADMIN, YK grubu), Owner team'in Lideri (üst ekibin Lideri dahil) veya certificate:template:manage rolüyle Owner team üyesi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				createEventCertificateTemplate
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			eventId	path	string	true	"Etkinlik"	format(uuid)
//	@Param			body	body	certificate.EventTemplateInput	true	"Başlangıç: current, blank ya da şablon id'si"
//	@Success		201	{object}	certificate.Template
//	@Failure		400	{object}	openapi.Problem	"eventId uuid değil, gövde ya da from geçersiz; başlangıç düzeninde görsel yerinde yazı tipi dosyası (asset_type_unsupported)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinlik şablonu oluşturma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da kişi göremiyor; from'daki şablon yok, yayımlanmamış ya da etkinliğe bağlanamaz"
//	@Failure		409	{object}	openapi.Problem	"Etkinliğin zaten Etkinlik şablonu var (template_event_exists: templateId)"
//	@Failure		422	{object}	openapi.Problem	"Media bu rol için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Router			/events/{eventId}/certificate-template [post]
func (h *CertificateHandler) CreateEventTemplate(c fiber.Ctx) error {
	p, eventID, err := certificateEventCaller(c)
	if err != nil {
		return certError(c, err)
	}
	var input certificate.EventTemplateInput
	if err := c.Bind().Body(&input); err != nil {
		return certError(c, certificate.ErrInvalid)
	}
	result, err := h.svc.CreateEventTemplate(c.Context(), p, eventID, input)
	if err != nil {
		return certError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(result)
}

// GetTemplate is GET /v1/certificate-templates/{id}.
//
//	@Summary		Sertifika şablonunu al
//	@Description	Şablon, taslak düzeni (draftLayout) ve son yayımlanmış sürümüyle (publishedVersion). Yetki: certificate:manage (ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), şablonun Owner team'inin Lideri (üst ekibin Lideri dahil) ya da certificate:template:manage veya certificate:binding:manage rolüyle ekibin üyesi; kulüp şablonunu (ownerTeam boş) her ekip Lideri ve bu iki rolden birini taşıyan her ekip üyesi okur. Etkinlik şablonunu etkinliği düzenleyebilen ya da etkinliğin sertifika çalışma alanını okuyabilen okur.
//	@ID				getCertificateTemplate
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Şablon"	format(uuid)
//	@Success		200	{object}	certificate.Template
//	@Failure		400	{object}	openapi.Problem	"id uuid değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Şablonu okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Şablon yok ya da Etkinlik şablonunun etkinliğini kişi göremiyor"
//	@Router			/certificate-templates/{id} [get]
func (h *CertificateHandler) GetTemplate(c fiber.Ctx) error {
	p, id, err := certificateTemplateCaller(c)
	if err != nil {
		return certError(c, err)
	}
	result, err := h.svc.GetTemplate(c.Context(), p, id)
	if err != nil {
		return certError(c, err)
	}
	return c.JSON(result)
}

// CreateTemplate is POST /v1/certificate-templates.
//
//	@Summary		Sertifika şablonu oluştur
//	@Description	Ekip ya da kulüp şablonunu (ownerTeam boş) taslak olarak oluşturur; yayımlanana dek sertifikada kullanılmaz. name 1–160 bayt; sourceKind upload, canva, figma ya da sky; sourceRef en çok 500, sourceEditUrl en çok 2000 karakter ve http(s) adresi. Düzende yeni bağlanan her Media bağlanabilir olmalı (certificate_asset ya da eski Medya); yazı tipi ekibin ya da kulübün güncel sertifika yazı tipi olmalı. Yetki: certificate:manage (ya da ADMIN, YK grubu), Owner team'in Lideri (üst ekibin Lideri dahil) ya da certificate:template:manage rolüyle ekibin üyesi; kulüp şablonunu (ownerTeam boş) yalnız certificate:manage. Privileged okuyucu (DK, global:read) yazamaz. Etkinlik şablonunu etkinliği düzenleyebilen (Ortak düzenleyiciler dahil) ya da Owner team'in bu kuralına uyan değiştirir.
//	@ID				createCertificateTemplate
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body	certificate.TemplateDraft	true	"Şablon taslağı"
//	@Success		201	{object}	certificate.Template
//	@Failure		400	{object}	openapi.Problem	"Gövde geçersiz; ad boş ya da 160 bayttan uzun (template_name_invalid); sourceKind, sourceRef ya da sourceEditUrl geçersiz (template_source_invalid); düzen geçersiz (layout_size_invalid, layout_orientation_invalid, layout_color_invalid, layout_element_count, layout_element_id_invalid, layout_element_kind_unknown, layout_element_out_of_bounds, layout_element_style_invalid, layout_text_too_long, layout_image_missing, layout_recipient_name_missing, layout_not_verifiable, layout_background_placement_invalid); yazı tipi şablonun ekibinin ya da kulübün değil (layout_font_out_of_scope); görsel yerinde yazı tipi dosyası (asset_type_unsupported)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bu Owner team'de şablon oluşturma yetkisi yok"
//	@Failure		422	{object}	openapi.Problem	"Media bu rol için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Router			/certificate-templates [post]
func (h *CertificateHandler) CreateTemplate(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	var input certificate.TemplateDraft
	if err := c.Bind().Body(&input); err != nil {
		return certError(c, certificate.ErrInvalid)
	}
	result, err := h.svc.CreateTemplate(c.Context(), p, input)
	if err != nil {
		return certError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(result)
}

// UpdateTemplate is PUT /v1/certificate-templates/{id}.
//
//	@Summary		Sertifika şablonunun taslağını değiştir
//	@Description	Şablonun adını, kaynağını, Owner team'ini ve taslak düzenini gövdedekiyle değiştirir; yayımlanmış sürümler değişmez. Etkinlik şablonunun Owner team'i etkinliğinkidir, gövdedeki yok sayılır. Ekip şablonunu başka ekibe taşımak iki ekipte de yazma yetkisi ister. Sınırlar oluşturmadakiyle aynı; önceki taslakta zaten bağlı Media ve yazı tipleri yeniden denetlenmez. Yetki: certificate:manage (ya da ADMIN, YK grubu), Owner team'in Lideri (üst ekibin Lideri dahil) ya da certificate:template:manage rolüyle ekibin üyesi; kulüp şablonunu (ownerTeam boş) yalnız certificate:manage. Privileged okuyucu (DK, global:read) yazamaz. Etkinlik şablonunu etkinliği düzenleyebilen (Ortak düzenleyiciler dahil) ya da Owner team'in bu kuralına uyan değiştirir.
//	@ID				updateCertificateTemplate
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Şablon"	format(uuid)
//	@Param			body	body	certificate.TemplateDraft	true	"Şablonun yeni taslağı"
//	@Success		200	{object}	certificate.Template
//	@Failure		400	{object}	openapi.Problem	"id uuid değil; Gövde geçersiz; ad boş ya da 160 bayttan uzun (template_name_invalid); sourceKind, sourceRef ya da sourceEditUrl geçersiz (template_source_invalid); düzen geçersiz (layout_size_invalid, layout_orientation_invalid, layout_color_invalid, layout_element_count, layout_element_id_invalid, layout_element_kind_unknown, layout_element_out_of_bounds, layout_element_style_invalid, layout_text_too_long, layout_image_missing, layout_recipient_name_missing, layout_not_verifiable, layout_background_placement_invalid); yazı tipi şablonun ekibinin ya da kulübün değil (layout_font_out_of_scope); görsel yerinde yazı tipi dosyası (asset_type_unsupported)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Şablonu ya da yeni Owner team'i yazma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Şablon yok ya da Etkinlik şablonunun etkinliğini kişi göremiyor"
//	@Failure		422	{object}	openapi.Problem	"Media bu rol için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Router			/certificate-templates/{id} [put]
func (h *CertificateHandler) UpdateTemplate(c fiber.Ctx) error {
	p, id, err := certificateTemplateCaller(c)
	if err != nil {
		return certError(c, err)
	}
	var input certificate.TemplateDraft
	if err := c.Bind().Body(&input); err != nil {
		return certError(c, certificate.ErrInvalid)
	}
	result, err := h.svc.UpdateTemplate(c.Context(), p, id, input)
	if err != nil {
		return certError(c, err)
	}
	return c.JSON(result)
}

// PublishTemplate is POST /v1/certificate-templates/{id}/publish.
//
//	@Summary		Sertifika şablonunu yayımla
//	@Description	Taslak düzeni yeni bir sürüm olarak yayımlar ve sürümü 201 ile döner; varlıklarının kopyası sürümle saklanır. Önce örnek verilerle bir PDF çizilir; çizilemezse sürüm oluşmaz. Etkinlik şablonu yayımlanınca etkinliğine bağlanır. Yetki: şablonu okuyabilen ve yazabilen: certificate:manage (ya da ADMIN, YK grubu), Owner team'in Lideri (üst ekibin Lideri dahil) ya da certificate:template:manage rolüyle ekibin üyesi; kulüp şablonunu (ownerTeam boş) yalnız certificate:manage. Privileged okuyucu (DK, global:read) yazamaz. Etkinlik şablonunu etkinliği düzenleyebilen (Ortak düzenleyiciler dahil) ya da Owner team'in bu kuralına uyan değiştirir.
//	@ID				publishCertificateTemplate
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Şablon"	format(uuid)
//	@Success		201	{object}	certificate.TemplateVersion
//	@Failure		400	{object}	openapi.Problem	"id uuid değil; düzen geçersiz (layout_… kodları); varlık boş, çok büyük ya da okunamıyor (asset_empty, asset_too_large, asset_storage_unavailable, background_pdf_unreadable, background_pdf_too_large, background_pdf_pages, background_pdf_encrypted); PDF çizilemedi (render_failed)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Şablonu yazma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Şablon yok ya da Etkinlik şablonunun etkinliğini kişi göremiyor"
//	@Failure		503	{object}	openapi.Problem	"PDF çizici ya da pdf-tools cevap vermiyor (renderer_unavailable, pdf_tools_unavailable)"
//	@Router			/certificate-templates/{id}/publish [post]
func (h *CertificateHandler) PublishTemplate(c fiber.Ctx) error {
	p, id, err := certificateTemplateCaller(c)
	if err != nil {
		return certError(c, err)
	}
	result, err := h.svc.PublishTemplate(c.Context(), p, id)
	if err != nil {
		return certError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(result)
}

// PreviewTemplate is POST /v1/certificate-templates/{id}/preview.
//
//	@Summary		Sertifika şablonunun önizlemesini al
//	@Description	Taslak düzeni gövdedeki örnek verilerle PDF olarak çizer; hiçbir şey saklanmaz. Gövde isteğe bağlı: boş alanlar örnek değerle dolar (recipientName Ada Lovelace, eventName SKY LAB Etkinliği, ownerTeam şablonunki, serial ÖRNEK-2026, issueDate bugün). Yetki: certificate:manage (ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), şablonun Owner team'inin Lideri (üst ekibin Lideri dahil) ya da certificate:template:manage veya certificate:binding:manage rolüyle ekibin üyesi; kulüp şablonunu (ownerTeam boş) her ekip Lideri ve bu iki rolden birini taşıyan her ekip üyesi okur. Etkinlik şablonunu etkinliği düzenleyebilen ya da etkinliğin sertifika çalışma alanını okuyabilen okur.
//	@ID				previewCertificateTemplate
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Accept			json
//	@Produce		application/pdf
//	@Param			id	path	string	true	"Şablon"	format(uuid)
//	@Param			body	body	certificate.PreviewData	false	"Örnek veriler"
//	@Success		200	{file}	binary	"PDF önizleme"
//	@Failure		400	{object}	openapi.Problem	"id uuid değil ya da gövde geçersiz; düzen ya da varlık çizilemiyor (layout_…, asset_…, background_pdf_… kodları, render_failed)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Şablonu okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Şablon yok ya da Etkinlik şablonunun etkinliğini kişi göremiyor"
//	@Failure		503	{object}	openapi.Problem	"PDF çizici ya da pdf-tools cevap vermiyor (renderer_unavailable, pdf_tools_unavailable)"
//	@Router			/certificate-templates/{id}/preview [post]
func (h *CertificateHandler) PreviewTemplate(c fiber.Ctx) error {
	p, id, err := certificateTemplateCaller(c)
	if err != nil {
		return certError(c, err)
	}
	var sample certificate.PreviewData
	if c.Request().Header.ContentLength() > 0 {
		if err := c.Bind().Body(&sample); err != nil {
			return certError(c, certificate.ErrInvalid)
		}
	}
	pdf, err := h.svc.PreviewTemplate(c.Context(), p, id, sample)
	if err != nil {
		return certError(c, err)
	}
	c.Set(fiber.HeaderContentType, "application/pdf")
	return c.Send(pdf)
}

// SetBinding is PUT /v1/certificate-template-bindings.
//
//	@Summary		Sertifika şablonu bağla
//	@Description	Bir kapsamın (scope) sertifikalarının alacağı şablonu belirler, varsa öncekinin yerine. scope club (scopeKey yok sayılır, SKY_LAB), ownerTeam (scopeKey ekip kodu) ya da event (scopeKey etkinlik id'si). Şablonun yayımlanmış sürümü olmalı. Ekip şablonu yalnız kendi ekibinin kapsamına bağlanır; etkinliğe ayrıca panel dışında gösterilen Ortak düzenleyici ekibin şablonu da bağlanabilir (o ekibin şablonlarını okuyabilene). Etkinlik şablonu yalnız kendi etkinliğine (400 template_event_scoped). Gövdedeki id, updatedBy ve updatedAt yok sayılır. Yetki: certificate:manage (ya da ADMIN, YK grubu) her kapsamda, kulüp kapsamında yalnız o; ekip kapsamında ekibin Lideri (üst ekibin Lideri dahil) ya da certificate:binding:manage rolüyle ekibin üyesi; etkinlik kapsamında etkinliği düzenleyebilen (Ortak düzenleyiciler dahil), düzenleyici ekiplerden birinin Lideri ya da certificate:binding:manage rolüyle düzenleyici ekibin üyesi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				setCertificateTemplateBinding
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body	certificate.Binding	true	"scope, scopeKey ve templateId"
//	@Success		200	{object}	certificate.Binding
//	@Failure		400	{object}	openapi.Problem	"Gövde, scope, scopeKey ya da templateId geçersiz; şablon başka bir ekibin; Etkinlik şablonu başka kapsama (template_event_scoped)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bu kapsama bağlama yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Şablon yok ya da yayımlanmış sürümü yok; etkinlik yok ya da kişi göremiyor"
//	@Router			/certificate-template-bindings [put]
func (h *CertificateHandler) SetBinding(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	var input certificate.Binding
	if err := c.Bind().Body(&input); err != nil {
		return certError(c, certificate.ErrInvalid)
	}
	result, err := h.svc.SetBinding(c.Context(), p, input)
	if err != nil {
		return certError(c, err)
	}
	return c.JSON(result)
}

// ListBindings is GET /v1/certificate-template-bindings.
//
//	@Summary		Sertifika şablonu bağlamalarını listele
//	@Description	Kişinin değiştirebileceği bağlamalar (kulüp, ekip ve etkinlik kapsamları); değiştiremediği ve etkinliği görünmeyenler listede yok. Yetki: bağlamayı yazma kuralı (PUT ile aynı).
//	@ID				listCertificateTemplateBindings
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}	certificate.Binding
//	@Failure		400	{object}	openapi.Problem	"Şablon deposu kurulu değil ya da kayıtlı bir etkinlik bağlamasının anahtarı uuid değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Router			/certificate-template-bindings [get]
func (h *CertificateHandler) ListBindings(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	result, err := h.svc.ListBindings(c.Context(), p)
	if err != nil {
		return certError(c, err)
	}
	return c.JSON(result)
}

// ClearBinding is DELETE /v1/certificate-template-bindings/{scope}/{scopeKey}.
//
//	@Summary		Sertifika şablonu bağlamasını kaldır
//	@Description	Ekip ya da etkinlik kapsamının bağlamasını kaldırır; sertifikalar bir üst kapsamın şablonunu alır (etkinlik → Owner team → kulüp varsayılanı). Kulüp varsayılanı kaldırılamaz (400). Yetki: bağlamayı yazma kuralı (PUT ile aynı).
//	@ID				deleteCertificateTemplateBinding
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Param			scope	path	string	true	"Kapsam"	Enums(ownerTeam,event)
//	@Param			scopeKey	path	string	true	"Ekip kodu ya da etkinlik id'si"
//	@Success		204	"Bağlama kaldırıldı"
//	@Failure		400	{object}	openapi.Problem	"scope geçersiz ya da club; scopeKey geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bu kapsamın bağlamasını kaldırma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Kapsamın bağlaması yok; etkinlik yok ya da kişi göremiyor"
//	@Router			/certificate-template-bindings/{scope}/{scopeKey} [delete]
func (h *CertificateHandler) ClearBinding(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	if err := h.svc.ClearBinding(c.Context(), p, c.Params("scope"), c.Params("scopeKey")); err != nil {
		return certError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func certificateEventCaller(c fiber.Ctx) (authz.Principal, uuid.UUID, error) {
	p, err := caller(c)
	if err != nil {
		return authz.Principal{}, uuid.Nil, err
	}
	id, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return authz.Principal{}, uuid.Nil, certificate.ErrInvalid
	}
	return p, id, nil
}

func certificateTemplateCaller(c fiber.Ctx) (authz.Principal, uuid.UUID, error) {
	p, err := caller(c)
	if err != nil {
		return authz.Principal{}, uuid.Nil, err
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return authz.Principal{}, uuid.Nil, certificate.ErrInvalid
	}
	return p, id, nil
}

// ResendMail queues one certificate's mail again (docs/certificate-mail.md):
// 202 with what was queued; 409 for a revoked certificate.
func (h *CertificateHandler) ResendMail(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	result, err := h.svc.ResendMail(c.Context(), p, c.Params("serial"))
	if err != nil {
		return certError(c, err)
	}
	return c.Status(fiber.StatusAccepted).JSON(result)
}

type resendMailsBody struct {
	// Scope is "failed" (the certificates whose latest mail failed) or
	// "all" (every active certificate).
	Scope string `json:"scope"`
}

// ResendEventMails queues the Event's certificate mails again: 202 with
// how many were queued and how many already waited.
func (h *CertificateHandler) ResendEventMails(c fiber.Ctx) error {
	p, eventID, err := certificateEventCaller(c)
	if err != nil {
		return certError(c, err)
	}
	var body resendMailsBody
	if err := c.Bind().Body(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	result, err := h.svc.ResendEventMails(c.Context(), p, eventID, body.Scope)
	if err != nil {
		return certError(c, err)
	}
	return c.Status(fiber.StatusAccepted).JSON(result)
}
