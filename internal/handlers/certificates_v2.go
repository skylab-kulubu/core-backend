package handlers

import (
	"net/url"
	"os"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
)

// PublicPage is GET /v1/go/c/{serial}: the certificate link, sent on to
// the certificate's page on the club's site.
//
//	@Summary		Sertifika sayfasına yönlendir
//	@Description	Sertifika bağlantısı (verifyUrl, https://skyl.app/c/{serial}; kısa bağlantı alanı /v1/go'ya aktarır): kulüp sitesinin sertifika sayfasına 302 ile yönlendirir (CERTIFICATE_PUBLIC_PAGE_ORIGIN, yoksa https://yildizskylab.com/sertifika, ardından seri numarası). Seri numarası denetlenmez; bilinmeyen seriyi sayfa söyler. Giriş yok. Bütçe sertifikanın herkese açık rotalarıyla ortak, istemci adresi başına dakikada 120 istek (aşılınca düz metin 429).
//	@ID				openCertificatePage
//	@Tags			Sertifikalar
//	@Security
//	@Produce		plain
//	@Param			serial	path		string	true	"Sertifikanın seri numarası"
//	@Success		302	{string}	string	"Sertifika sayfasına yönlendirme (gövde düz metin: Found)"
//	@Header			302	{string}	Location	"Sitenin sertifika sayfası: {origin}/{serial}"
//	@Failure		429	"İstemci adresi başına dakikada 120 istek aşıldı (gövde düz metin: Too Many Requests)"
//	@Router			/go/c/{serial} [get]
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

// ShortPublicPage is PublicPage under its other name, GET /c/{serial} at
// the API's root; its document entry waits for a path-level server (the
// route is not under /v1).
func (h *CertificateHandler) ShortPublicPage(c fiber.Ctx) error { return h.PublicPage(c) }

// Summary is GET /v1/events/{eventId}/certificates/summary: the Event's
// certificate counts.
//
//	@Summary		Etkinliğin sertifika özetini al
//	@Description	Sertifika çalışma alanının özeti: kurala uyan (eligibleCount), verilmiş, iptal edilmiş, kuyrukta ve başarısız iş sayıları; sayılan canlı oturum sayısı (countedTotal), kuralın istediği en az yoklama (effectiveMin), eşiğin altındakiler (belowCount), oturumsuz etkinlik (sessionless); yoklama kapandıysa anı ve kim kapattığı (finalizedSource: manual ya da auto), kendiliğinden kapanacaksa anı (autoFinalizeAt); son postası bekleyen ve başarısız sertifika sayıları; etkinliğin kullandığı şablon (resolution: kaynak event, ownerTeam ya da clubDefault). Şablonu okuyamayan kişiye şablonun yalnız adı, ekibi ve sürümü gelir (taslak düzen ve sürümün düzeni gelmez). Etkinliğe, ekibine ya da kulübe bağlı yayımlanmış şablon yoksa 404. Yetki: sertifika listesini okuyabilen (certificate:manage ya da ADMIN, YK grubu, Privileged okuyucu DK ya da global:read, düzenleyici ekiplerden birinin Lideri, Ortak düzenleyici kişi, Owner team'in ya da üyeleriyle Ortak düzenleyen ekibin certificate:issue ya da certificate:revoke taşıyan üyesi) ya da etkinliğin şablonlarını okuyabilen (düzenleyici ekipte certificate:template:manage ya da certificate:binding:manage taşıyan üye). Taslağı göremeyen kişiye taslak etkinlik 404.
//	@ID				getEventCertificateSummary
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	certificate.EventSummary
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifika çalışma alanını okuyamaz"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, kişi taslağı göremiyor ya da bağlı yayımlanmış şablon yok"
//	@Router			/events/{eventId}/certificates/summary [get]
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
//
//	@Summary		Etkinliğin yoklama listesini al
//	@Description	Sertifika çalışma alanının yoklama listesi: sayılan canlı oturum sayısı (countedTotal), kuralın istediği en az yoklama (effectiveMin), kural (rule), oturumsuz etkinlik (sessionless; attended 1 mekâna giriştir), zorunlu oturumlar (required) ve her bilet için ad, bilet türü, sayılan yoklama, eksik zorunlu oturumlar, durum (status: issued > queued > failed > revoked > eligible > below öncelikle) ve varsa sertifikası (etkin olanın son postasıyla). Ada göre sıralı, sayfalama yok; e-posta gelmez. Yetki: sertifika listesini okuyabilen (certificate:manage ya da ADMIN, YK grubu, Privileged okuyucu DK ya da global:read, düzenleyici ekiplerden birinin Lideri, Ortak düzenleyici kişi, Owner team'in ya da üyeleriyle Ortak düzenleyen ekibin certificate:issue ya da certificate:revoke taşıyan üyesi) ya da etkinliğin şablonlarını okuyabilen (düzenleyici ekipte certificate:template:manage ya da certificate:binding:manage taşıyan üye). Taslağı göremeyen kişiye taslak etkinlik 404.
//	@ID				getEventCertificateAttendance
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	certificate.AttendanceList
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifika çalışma alanını okuyamaz"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da kişi göremiyor (taslak)"
//	@Router			/events/{eventId}/certificates/attendance [get]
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

// Finalize is POST /v1/events/{eventId}/certificates/finalize: the
// attendance closes and the eligible Tickets' certificates are queued.
//
//	@Summary		Yoklamayı kapat ve sertifikaları kuyruğa yaz
//	@Description	Etkinliğin yoklamasını elle kapatır ve kurala uyan biletlerin sertifikalarını tek toplu işte (reason finalization) kuyruğa yazar; 202 ile toplu iş. Sertifikayı verme işçisi çizer, posta sonra gider. Etkinlik bittiğinde, tarihsizse ya da son canlı oturumu bittiyse açılır (kendiliğinden kapanışı beklemeden); daha erken kodsuz 409. Yoklama bir kez kapanır: elle ya da kendiliğinden kapandıysa kodsuz 409. Sertifika kuralı none ise 400. Taslak etkinlik 409 event_not_published, iptal edilmiş etkinlik 409 event_cancelled. Etkinliğe, ekibine ya da kulübe bağlı yayımlanmış şablon yoksa 404. Yetki: certificate:manage (ya da ADMIN, YK grubu), düzenleyici ekiplerden birinin Lideri, Ortak düzenleyici kişi ya da Owner team'in (ya da üyeleriyle Ortak düzenleyen ekibin) certificate:issue taşıyan üyesi; Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				finalizeEventCertificates
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		202	{object}	certificate.Batch
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz ya da etkinliğin sertifika kuralı none"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikasını veremez"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, kişi taslağı göremiyor ya da bağlı yayımlanmış şablon yok"
//	@Failure		409	{object}	openapi.Problem	"Yoklama henüz kapanamaz ya da kapandı (kodsuz), etkinlik taslak (event_not_published) ya da iptal edilmiş (event_cancelled)"
//	@Router			/events/{eventId}/certificates/finalize [post]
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
//
//	@Summary		Uygunları yeniden tara
//	@Description	Yoklama kapandıktan sonra kurala yeni uyan ve hiç sertifikası olmamış biletleri tek toplu işte (reason rescan) kuyruğa yazar: etkin ya da iptal edilmiş sertifikası olan (iptal bilinçlidir) ve işi kuyrukta ya da sürmekte olan bilet alınmaz. Kimse yoksa 200 ile queued 0 ve toplu iş yok; varsa 202 ile sayı ve toplu iş. Yoklama kapanmadıysa kodsuz 409. Taslak etkinlik 409 event_not_published, iptal edilmiş etkinlik 409 event_cancelled. Bağlı yayımlanmış şablon yoksa 404. Yetki: certificate:manage (ya da ADMIN, YK grubu), düzenleyici ekiplerden birinin Lideri, Ortak düzenleyici kişi ya da Owner team'in (ya da üyeleriyle Ortak düzenleyen ekibin) certificate:issue taşıyan üyesi; Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				rescanEventCertificates
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	certificate.RescanResult	"Kuyruğa yazılacak kimse yok (queued 0)"
//	@Success		202	{object}	certificate.RescanResult	"Toplu iş açıldı"
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikasını veremez"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, kişi taslağı göremiyor ya da bağlı yayımlanmış şablon yok"
//	@Failure		409	{object}	openapi.Problem	"Yoklama kapanmadı (kodsuz), etkinlik taslak (event_not_published) ya da iptal edilmiş (event_cancelled)"
//	@Router			/events/{eventId}/certificates/rescan [post]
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

// Resolve is GET /v1/events/{eventId}/certificates/template: the template
// the Event's certificates use.
//
//	@Summary		Etkinliğin kullandığı şablonu al
//	@Description	Etkinliğin sertifikalarının kullandığı şablon ve yayımlanmış son sürümü; sıra etkinliğe bağlı şablon (source event), Owner team'e bağlı (ownerTeam), kulübün varsayılanı (clubDefault). Şablonu okuyamayan kişiye şablonun yalnız kimliği, adı, ekibi, etkinliği, kaynak türü ve sürümün kimliği, numarası, sağlaması ve anı gelir (düzen gelmez). Bağlı yayımlanmış şablon yoksa 404. Yetki: sertifika çalışma alanını okuyabilen (certificate:manage ya da ADMIN, YK grubu, Privileged okuyucu DK ya da global:read, düzenleyici ekiplerden birinin Lideri, Ortak düzenleyici kişi, düzenleyici ekipte certificate:issue, certificate:revoke, certificate:template:manage ya da certificate:binding:manage taşıyan üye) ya da etkinliği düzenleyebilen. Taslağı göremeyen kişiye taslak etkinlik 404.
//	@ID				getEventCertificateTemplate
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	certificate.ResolvedTemplate
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin şablonlarını okuyamaz"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, kişi taslağı göremiyor ya da bağlı yayımlanmış şablon yok"
//	@Router			/events/{eventId}/certificates/template [get]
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

// PreviewEvent is POST /v1/events/{eventId}/certificates/preview: the
// Event's certificate drawn with sample data.
//
//	@Summary		Etkinliğin sertifikasını önizle
//	@Description	Etkinliğin kullandığı şablonun yayımlanmış son sürümünü örnek verilerle (Örnek Katılımcı, etkinliğin adı ve tarihleri, bugünün tarihi, seri ÖRNEK-2026) PDF olarak çizer; gövde okunmaz, hiçbir şey saklanmaz. Şablon ya da varlığı çizilemiyorsa 400 ve nedenin kodu (docs/certificate-template-errors.md: layout_…, background_pdf_…, asset_storage_unavailable, render_failed …). Çizici ya da pdf-tools yoksa veya cevap vermiyorsa 503 (renderer_unavailable, pdf_tools_unavailable). Bağlı yayımlanmış şablon yoksa 404. Yetki: sertifika çalışma alanını okuyabilen (certificate:manage ya da ADMIN, YK grubu, Privileged okuyucu DK ya da global:read, düzenleyici ekiplerden birinin Lideri, Ortak düzenleyici kişi, düzenleyici ekipte certificate:issue, certificate:revoke, certificate:template:manage ya da certificate:binding:manage taşıyan üye) ya da etkinliği düzenleyebilen. Taslağı göremeyen kişiye taslak etkinlik 404.
//	@ID				previewEventCertificate
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		application/pdf
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{file}		binary			"Örnek PDF sertifika"
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz ya da şablon çizilemiyor (code nedeni söyler)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin şablonlarını okuyamaz"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, kişi taslağı göremiyor ya da bağlı yayımlanmış şablon yok"
//	@Failure		503	{object}	openapi.Problem	"Çizici ya da pdf-tools yok veya cevap vermiyor (renderer_unavailable, pdf_tools_unavailable)"
//	@Router			/events/{eventId}/certificates/preview [post]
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

// Reissue is POST /v1/certificates/{serial}/reissue: the certificate's
// Ticket is queued for a new one.
//
//	@Summary		Sertifikayı yeniden ver
//	@Description	Sertifikanın biletini, etkinliğin bugünkü şablonuyla yeni sertifika için kuyruğa yazar (reason reissue); 202 ile toplu iş. İşçi yeni sertifikayı yeni seri numarasıyla yazar, etkin eskisinin yerine geçer; posta yeniden gider. Yetki: sertifikayı verebilen ve, sertifika etkinse, iptal de edebilen: certificate:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Ortak düzenleyici kişi ya da Owner team'in (ya da üyeleriyle Ortak düzenleyen ekibin) certificate:issue (etkin sertifikada certificate:revoke da) taşıyan üyesi; Privileged okuyucu (DK, global:read) yazamaz. Bağlı yayımlanmış şablon yoksa 404.
//	@ID				reissueCertificate
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			serial	path		string	true	"Sertifikanın seri numarası"
//	@Success		202	{object}	certificate.Batch
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Sertifikayı yeniden veremez"
//	@Failure		404	{object}	openapi.Problem	"Seri numarası bilinmiyor, etkinliği yok ya da kişi göremiyor (taslak) veya bağlı yayımlanmış şablon yok"
//	@Router			/certificates/{serial}/reissue [post]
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
//
//	@Summary		Sertifika postasını yeniden gönder
//	@Description	Tek sertifikanın postasını yeniden kuyruğa yazar, son postası ne olursa olsun; 202 ile kuyruğa yazılan (queued) ve zaten bekleyen (alreadyQueued) sayısı: bekleyen posta ikilenmez. İptal edilmiş sertifika kodsuz 409. Sertifika postası kuyruğu kapalıysa 400. Yetki: certificate:manage (ya da ADMIN, YK grubu), düzenleyici ekiplerden birinin Lideri, Ortak düzenleyici kişi ya da Owner team'in (ya da üyeleriyle Ortak düzenleyen ekibin) certificate:issue taşıyan üyesi; Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				resendCertificateMail
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			serial	path		string	true	"Sertifikanın seri numarası"
//	@Success		202	{object}	certificate.MailResend
//	@Failure		400	{object}	openapi.Problem	"Sertifika postası kuyruğu kapalı"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikasını veremez"
//	@Failure		404	{object}	openapi.Problem	"Seri numarası bilinmiyor ya da etkinliği yok veya kişi göremiyor (taslak)"
//	@Failure		409	{object}	openapi.Problem	"Sertifika iptal edilmiş"
//	@Router			/certificates/{serial}/mail/resend [post]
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
	Scope string `json:"scope" validate:"required" enums:"failed,all" example:"failed"`
} //	@name	CertificateMailResendRequest

// ResendEventMails queues the Event's certificate mails again: 202 with
// how many were queued and how many already waited.
//
//	@Summary		Etkinliğin sertifika postalarını yeniden gönder
//	@Description	Etkinliğin sertifika postalarını yeniden kuyruğa yazar: scope failed son postası başarısız olan etkin sertifikaları, all adresi olan her etkin sertifikayı alır; başka scope 400. 202 ile kuyruğa yazılan (queued) ve zaten bekleyen (alreadyQueued) sayısı: bekleyen posta ikilenmez. all bir etkinlik için 10 dakikada bir çalışır: arada ikincisi 429 resend_too_soon; failed beklemesizdir. Sertifika postası kuyruğu kapalıysa 400. Yetki: certificate:manage (ya da ADMIN, YK grubu), düzenleyici ekiplerden birinin Lideri, Ortak düzenleyici kişi ya da Owner team'in (ya da üyeleriyle Ortak düzenleyen ekibin) certificate:issue taşıyan üyesi; Privileged okuyucu (DK, global:read) yazamaz. Taslağı göremeyen kişiye taslak etkinlik 404.
//	@ID				resendEventCertificateMails
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			eventId	path		string							true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		CertificateMailResendRequest	true	"Hangi postalar"
//	@Success		202	{object}	certificate.MailResend
//	@Failure		400	{object}	openapi.Problem	"eventId, gövde ya da scope geçersiz veya sertifika postası kuyruğu kapalı"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikasını veremez"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da kişi göremiyor (taslak)"
//	@Failure		429	{object}	openapi.Problem	"scope all 10 dakika dolmadan yeniden istendi (resend_too_soon)"
//	@Router			/events/{eventId}/certificates/mail/resend [post]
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
