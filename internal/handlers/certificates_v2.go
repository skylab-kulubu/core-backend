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
//	@Description	Sertifikanın doğrulama bağlantısı (verifyUrl, https://skyl.app/c/{serial}) bu uca gelir; uç, kulüp sitesindeki sertifika sayfasına 302 ile yönlendirir (ör. https://yildizskylab.com/sertifika/{serial}). Seri numarası burada denetlenmez; bilinmeyen seri numarasını sitedeki sayfa bildirir.
//	@Description
//	@Description	Yetki: gerekmez. İstemci adresi başına dakikada 120 istek, sertifikanın herkese açık uçlarıyla ortak sayılır.
//	@ID				openCertificatePage
//	@Tags			Sertifikalar
//	@Security
//	@Produce		plain
//	@Param			serial	path		string	true	"Sertifikanın seri numarası"
//	@Success		302	{string}	string	"Sertifika sayfasına yönlendirme (gövde düz metin: Found)"
//	@Header			302	{string}	Location	"Sitenin sertifika sayfası: {origin}/{serial}"
//	@Failure		429	{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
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
// the API's root: not under /v1, so its document entry names its own server.
//
//	@Summary		Sertifika sayfasına yönlendir (kısa adres)
//	@Description	GET /go/c/{serial} ile aynı işi /v1 dışındaki kısa adreste yapar: https://api.yildizskylab.com/c/{serial}. Kulüp sitesindeki sertifika sayfasına 302 ile yönlendirir; seri numarası burada denetlenmez.
//	@Description
//	@Description	Yetki: gerekmez. İstemci adresi başına dakikada 120 istek, sertifikanın herkese açık uçlarıyla ortak sayılır.
//	@ID				openShortCertificatePage
//	@Tags			Sertifikalar
//	@Security
//	@x-servers		[{"url":"/"}]
//	@Produce		plain
//	@Param			serial	path		string	true	"Sertifikanın seri numarası"
//	@Success		302	{string}	string	"Sertifika sayfasına yönlendirme (gövde düz metin: Found)"
//	@Header			302	{string}	Location	"Sitenin sertifika sayfası: {origin}/{serial}"
//	@Failure		429	{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Router			/c/{serial} [get]
func (h *CertificateHandler) ShortPublicPage(c fiber.Ctx) error { return h.PublicPage(c) }

// Summary is GET /v1/events/{eventId}/certificates/summary: the Event's
// certificate counts.
//
//	@Summary		Etkinliğin sertifika özetini al
//	@Description	Etkinliğin sertifika durumunu sayılarla döndürür: kurala uyan (eligibleCount), verilmiş, iptal edilmiş, kuyrukta ve başarısız sertifikalar; sayılan oturum sayısı (countedTotal), kuralın istediği en az yoklama (effectiveMin), eşiğin altında kalanlar (belowCount), oturumsuz etkinlik (sessionless). Yoklama kapandıysa kapanış anı ve biçimi (finalizedSource: manual ya da auto), kendiliğinden kapanacaksa anı (autoFinalizeAt); e-postası bekleyen ve başarısız sertifika sayıları; etkinliğin kullandığı şablon (resolution, kaynağı event, ownerTeam ya da clubDefault) da gelir. Şablonu okuyamayan kişiye şablonun yalnız adı, ekibi ve sürümü gelir, düzeni gelmez.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur); etkinliğin düzenleyen ekiplerinden birinin lideri ya da ortak düzenleyen kişi; sahip ekibin ya da ortak düzenleyen ekibin certificate:issue ya da certificate:revoke rolü olan üyesi; düzenleyen ekipte certificate:template:manage ya da certificate:binding:manage rolü olan üye.
//	@ID				getEventCertificateSummary
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	certificate.EventSummary
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikalarını okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, kişi taslağı göremiyor ya da etkinliğin kullanabileceği yayımlanmış şablon yok"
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
//	@Description	Etkinliğin her biletinin yoklamasını sertifika kuralına göre döndürür: sayılan oturum sayısı (countedTotal), kuralın istediği en az yoklama (effectiveMin), kural (rule), oturumsuz etkinlik (sessionless; o durumda attended 1, mekâna giriş demektir) ve zorunlu oturumlar (required). Her bilet için ad, bilet türü, sayılan yoklama, eksik zorunlu oturumlar, durum ve varsa sertifikası ile son e-postası gelir; status birden çok duruma uyarsa öncelik issued, queued, failed, revoked, eligible, below sırasıdır. Liste ada göre sıralıdır, sayfalama yoktur; e-posta adresi gelmez.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur); etkinliğin düzenleyen ekiplerinden birinin lideri ya da ortak düzenleyen kişi; sahip ekibin ya da ortak düzenleyen ekibin certificate:issue ya da certificate:revoke rolü olan üyesi; düzenleyen ekipte certificate:template:manage ya da certificate:binding:manage rolü olan üye.
//	@ID				getEventCertificateAttendance
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	certificate.AttendanceList
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikalarını okuma yetkisi yok"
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
//	@Description	Etkinliğin yoklamasını elle kapatır ve kurala uyan biletlerin sertifikalarını tek partide kuyruğa yazar; 202 ile parti döner (reason: finalization). Sertifikalar arka planda çizilir, e-postaları sonra gider. Etkinlik bittikten, son oturumu bittikten sonra ya da etkinliğin tarihi yoksa çağrılabilir; kendiliğinden kapanışı beklemez. Yoklama bir kez kapanır.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; etkinliğin düzenleyen ekiplerinden birinin lideri ya da ortak düzenleyen kişi; sahip ekibin ya da ortak düzenleyen ekibin certificate:issue rolü olan üyesi.
//	@ID				finalizeEventCertificates
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		202	{object}	certificate.Batch
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz ya da etkinliğin sertifika kuralı none"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikasını verme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, kişi taslağı göremiyor ya da etkinliğin kullanabileceği yayımlanmış şablon yok"
//	@Failure		409	{object}	openapi.Problem	"Yoklama henüz kapanamaz ya da kapandı (kodsuz), etkinlik taslak (event_not_published) ya da iptal edilmiş (event_cancelled)"
//	@Failure		503	{object}	openapi.Problem	"Sertifika kuyruğu (certificate_queue_unavailable) ya da şablon deposu (certificate_templates_unavailable) bu ortamda kullanılamıyor"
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
//	@Description	Yoklama kapandıktan sonra kurala yeni uyan ve hiç sertifikası olmamış biletlerin sertifikalarını tek partide kuyruğa yazar (reason: rescan). Etkin ya da iptal edilmiş sertifikası olan bilet ve sertifikası kuyrukta ya da çizilmekte olan bilet alınmaz. Uyan bilet yoksa 200 ile queued 0 döner ve parti açılmaz; varsa 202 ile sayı ve parti döner.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; etkinliğin düzenleyen ekiplerinden birinin lideri ya da ortak düzenleyen kişi; sahip ekibin ya da ortak düzenleyen ekibin certificate:issue rolü olan üyesi.
//	@ID				rescanEventCertificates
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	certificate.RescanResult	"Kuyruğa yazılacak kimse yok (queued 0)"
//	@Success		202	{object}	certificate.RescanResult	"Toplu iş açıldı"
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikasını verme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, kişi taslağı göremiyor ya da etkinliğin kullanabileceği yayımlanmış şablon yok"
//	@Failure		409	{object}	openapi.Problem	"Yoklama kapanmadı (kodsuz), etkinlik taslak (event_not_published) ya da iptal edilmiş (event_cancelled)"
//	@Failure		503	{object}	openapi.Problem	"Sertifika kuyruğu (certificate_queue_unavailable) ya da şablon deposu (certificate_templates_unavailable) bu ortamda kullanılamıyor"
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
//	@Description	Etkinliğin sertifikalarında kullanılacak şablonu ve son yayımlanmış sürümünü döndürür. Şablon şu sırayla aranır: etkinliğe bağlı şablon (source: event), sahip ekibe bağlı şablon (ownerTeam), kulübün varsayılanı (clubDefault). Şablonu okuyamayan kişiye şablonun kimliği, adı, ekibi, etkinliği, kaynak türü ve sürümün kimliği, numarası, sağlaması ve anı gelir; düzen gelmez.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur); etkinliğin düzenleyen ekiplerinden birinin lideri ya da ortak düzenleyen kişi; düzenleyen ekipte certificate:issue, certificate:revoke, certificate:template:manage ya da certificate:binding:manage rolü olan üye; etkinliği düzenleyebilen kişi.
//	@ID				resolveEventCertificateTemplate
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	certificate.ResolvedTemplate
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin şablonlarını okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, kişi taslağı göremiyor ya da etkinliğin kullanabileceği yayımlanmış şablon yok"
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
//	@Description	Etkinliğin kullandığı şablonun son yayımlanmış sürümünü örnek verilerle PDF olarak çizer: alıcı "Örnek Katılımcı", etkinliğin adı ve tarihleri, bugünün tarihi, seri numarası ÖRNEK-2026. İstek gövdesi okunmaz, hiçbir şey saklanmaz. Şablon çizilemezse 400 yanıtının code alanı nedeni söyler (layout_…, background_pdf_…, render_failed gibi).
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur); etkinliğin düzenleyen ekiplerinden birinin lideri ya da ortak düzenleyen kişi; düzenleyen ekipte certificate:issue, certificate:revoke, certificate:template:manage ya da certificate:binding:manage rolü olan üye; etkinliği düzenleyebilen kişi.
//	@ID				previewEventCertificate
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		application/pdf
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{file}		binary			"Örnek PDF sertifika"
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz ya da şablon çizilemiyor (code nedeni söyler)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin şablonlarını okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, kişi taslağı göremiyor ya da etkinliğin kullanabileceği yayımlanmış şablon yok"
//	@Failure		503	{object}	openapi.Problem	"PDF hizmetleri cevap vermiyor (renderer_unavailable, pdf_tools_unavailable)"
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

// ListBatches is GET /v1/events/{eventId}/certificate-batches.
//
//	@Summary		Etkinliğin sertifika partilerini listele
//	@Description	Etkinliğin sertifika partilerini sayılarıyla döndürür: yoklamanın kapanışı, yeniden tarama, elle verme ve yeniden verme partileri. status queued, running ya da completed olur.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur); etkinliğin düzenleyen ekiplerinden birinin ya da üst ekibinin lideri; ortak düzenleyen kişi; düzenleyen ekipte certificate:issue ya da certificate:revoke rolü olan üye.
//	@ID				listEventCertificateBatches
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path	string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{array}	certificate.Batch
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikalarını okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da kişi göremiyor (taslak)"
//	@Failure		503	{object}	openapi.Problem	"Sertifika kuyruğu bu ortamda kullanılamıyor (certificate_queue_unavailable)"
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
//	@Description	Sertifika partisini sayıları ve içindeki işlerle (jobs) döndürür.
//	@Description
//	@Description	Yetki: partinin etkinliğinde certificate:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur); etkinliğin düzenleyen ekiplerinden birinin ya da üst ekibinin lideri; ortak düzenleyen kişi; düzenleyen ekipte certificate:issue ya da certificate:revoke rolü olan üye.
//	@ID				getCertificateBatch
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Parti kimliği"	format(uuid)
//	@Success		200	{object}	certificate.Batch
//	@Failure		400	{object}	openapi.Problem	"id geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikalarını okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Parti yok ya da etkinliğini kişi göremiyor"
//	@Failure		503	{object}	openapi.Problem	"Sertifika kuyruğu bu ortamda kullanılamıyor (certificate_queue_unavailable)"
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
//	@Description	Partinin başarısız (failed) işlerini yeniden kuyruğa yazar ve partiyi 202 ile döndürür. Partide başarısız iş olmalı.
//	@Description
//	@Description	Yetki: partinin etkinliğinde certificate:manage rolü, ADMIN ya da YK grubu; etkinliğin düzenleyen ekiplerinden birinin ya da üst ekibinin lideri; ortak düzenleyen kişi; düzenleyen ekipte certificate:issue rolü olan üye.
//	@ID				retryCertificateBatch
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Parti kimliği"	format(uuid)
//	@Success		202	{object}	certificate.Batch
//	@Failure		400	{object}	openapi.Problem	"id geçersiz"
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

// Reissue is POST /v1/certificates/{serial}/reissue: the certificate's
// Ticket is queued for a new one.
//
//	@Summary		Sertifikayı yeniden ver
//	@Description	Sertifikanın biletine etkinliğin bugünkü şablonuyla yeni sertifika verir: iş kuyruğa yazılır ve 202 ile parti döner (reason: reissue). Yeni sertifika yeni seri numarası alır ve etkin olan eskisinin yerine geçer; e-posta yeniden gider.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; etkinliğin düzenleyen ekiplerinden birinin lideri ya da ortak düzenleyen kişi; sahip ekibin ya da ortak düzenleyen ekibin certificate:issue rolü olan üyesi. Sertifika etkinse bu üyenin certificate:revoke rolü de olmalı.
//	@ID				reissueCertificate
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			serial	path		string	true	"Sertifikanın seri numarası"
//	@Success		202	{object}	certificate.Batch
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Sertifikayı yeniden verme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Seri numarası bilinmiyor, etkinliği yok ya da kişi göremiyor (taslak) ya da etkinliğin kullanabileceği yayımlanmış şablon yok"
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

// ListTemplates is GET /v1/certificate-templates.
//
//	@Summary		Sertifika şablonlarını listele
//	@Description	eventId verilmezse çağıran kişinin okuyabildiği ekip ve kulüp şablonlarını döndürür; etkinlik şablonları bu listeye girmez. eventId verilirse yalnız o etkinliğin etkinlik şablonu gelir, yoksa liste boştur. Arşivdeki şablonlar listelenmez; her şablon ayrı denetlenir, okunamayan şablon listede yer almaz.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur); şablonun sahip ekibinin ya da üst ekibinin lideri; sahip ekipte certificate:template:manage ya da certificate:binding:manage rolü olan üye. Kulüp şablonunu (ownerTeam boş) her ekibin lideri ve bu iki rolden birini taşıyan her ekip üyesi okur. Etkinlik şablonunu etkinliği düzenleyebilen ya da etkinliğin sertifikalarını okuyabilen kişi okur.
//	@ID				listCertificateTemplates
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	query	string	false	"Etkinlik kimliği; verilirse yalnız o etkinliğin etkinlik şablonu gelir"	format(uuid)
//	@Success		200	{array}	certificate.Template
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"eventId'deki etkinliğin şablonlarını okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"eventId'deki etkinlik yok ya da kişi göremiyor"
//	@Failure		503	{object}	openapi.Problem	"Şablon deposu bu ortamda kullanılamıyor (certificate_templates_unavailable)"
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
//	@Description	Etkinliğin şablon durumunu döndürür: sertifikaların şu anda kullandığı şablon (resolution: etkinliğe bağlı şablon, sahip ekibe bağlı şablon ya da kulübün varsayılanı; hiçbiri yoksa null), etkinliğin kendi etkinlik şablonu (eventTemplate; publishedVersion yalnız yayımlanmışsa gelir) ve etkinliğe bağlanabilecek yayımlanmış ekip ve kulüp şablonları (choices; yalnız ad ve sürüm). Şablonu okuyamayan kişiye resolution yalnız adlar ve sürümle, düzen olmadan gelir.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur); etkinliğin düzenleyen ekiplerinden birinin ya da üst ekibinin lideri; ortak düzenleyen kişi; düzenleyen ekipte certificate:issue, certificate:revoke, certificate:template:manage ya da certificate:binding:manage rolü olan üye; etkinliği düzenleyebilen kişi.
//	@ID				getEventCertificateTemplate
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path	string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	certificate.EventTemplateState
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifika şablonlarını okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da kişi göremiyor (taslak)"
//	@Failure		503	{object}	openapi.Problem	"Şablon deposu bu ortamda kullanılamıyor (certificate_templates_unavailable)"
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
//	@Description	Etkinliğin kendi etkinlik şablonunu taslak olarak oluşturur; adı "<etkinlik adı> sertifikası", sahip ekibi etkinliğin sahip ekibidir. from başlangıcı seçer: current (ya da boş) etkinliğin şu anda kullandığı düzen (kullandığı şablon yoksa boş sayfa), blank alıcı adı, etkinlik adı ve doğrulama QR'ı olan boş A4 yatay sayfa, ya da etkinliğe bağlanabilecek yayımlanmış bir ekip veya kulüp şablonunun kimliği. Kaynak şablonun sourceRef ve sourceEditUrl alanları yalnız o şablonu okuyabilen kişiye kopyalanır. Şablon yayımlanınca etkinliğe kendiliğinden bağlanır; etkinliğin tek bir etkinlik şablonu olabilir.
//	@Description
//	@Description	Yetki: etkinliği düzenleyebilen kişi (ortak düzenleyenler dahil); certificate:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da üst ekibinin lideri; sahip ekipte certificate:template:manage rolü olan üye.
//	@ID				createEventCertificateTemplate
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			eventId	path	string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body	certificate.EventTemplateInput	true	"Başlangıç: current, blank ya da şablon kimliği"
//	@Success		201	{object}	certificate.Template
//	@Failure		400	{object}	openapi.Problem	"eventId, gövde ya da from geçersiz; başlangıç düzeninde görsel yerine yazı tipi dosyası var (asset_type_unsupported)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinlik şablonu oluşturma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da kişi göremiyor; from'daki şablon yok, yayımlanmamış ya da etkinliğe bağlanamaz"
//	@Failure		409	{object}	openapi.Problem	"Etkinliğin zaten etkinlik şablonu var (template_event_exists; templateId)"
//	@Failure		422	{object}	openapi.Problem	"Medya bu rol için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Failure		503	{object}	openapi.Problem	"Şablon deposu bu ortamda kullanılamıyor (certificate_templates_unavailable)"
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
//	@Description	Şablonu taslak düzeniyle (draftLayout) ve son yayımlanmış sürümüyle (publishedVersion) döndürür.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur); şablonun sahip ekibinin ya da üst ekibinin lideri; sahip ekipte certificate:template:manage ya da certificate:binding:manage rolü olan üye. Kulüp şablonunu (ownerTeam boş) her ekibin lideri ve bu iki rolden birini taşıyan her ekip üyesi okur. Etkinlik şablonunu etkinliği düzenleyebilen ya da etkinliğin sertifikalarını okuyabilen kişi okur.
//	@ID				getCertificateTemplate
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Şablon kimliği"	format(uuid)
//	@Success		200	{object}	certificate.Template
//	@Failure		400	{object}	openapi.Problem	"id geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Şablonu okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Şablon yok ya da etkinlik şablonunun etkinliğini kişi göremiyor"
//	@Failure		503	{object}	openapi.Problem	"Şablon deposu bu ortamda kullanılamıyor (certificate_templates_unavailable)"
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
//	@Description	Ekip şablonunu ya da kulüp şablonunu (ownerTeam boş) taslak olarak oluşturur; şablon yayımlanana dek sertifikada kullanılmaz. name 1–160 bayt; sourceKind upload, canva, figma ya da sky; sourceRef en çok 500, sourceEditUrl en çok 2000 karakter ve http(s) adresi olur. Düzene bağlanan her medya purpose değeri certificate_asset ya da legacy olan, bağlanabilir bir medya olmalı; her yazı tipi şablonun ekibinin ya da kulübün güncel sertifika yazı tipi olmalı.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da üst ekibinin lideri; sahip ekipte certificate:template:manage rolü olan üye. Kulüp şablonunu yalnız certificate:manage rolü, ADMIN ya da YK grubu oluşturur.
//	@ID				createCertificateTemplate
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body	certificate.TemplateDraft	true	"Şablon taslağı"
//	@Success		201	{object}	certificate.Template
//	@Failure		400	{object}	openapi.Problem	"Gövde geçersiz; ad boş ya da 160 bayttan uzun (template_name_invalid); sourceKind, sourceRef ya da sourceEditUrl geçersiz (template_source_invalid); düzen geçersiz (layout_size_invalid, layout_orientation_invalid, layout_color_invalid, layout_element_count, layout_element_id_invalid, layout_element_kind_unknown, layout_element_out_of_bounds, layout_element_style_invalid, layout_text_too_long, layout_image_missing, layout_recipient_name_missing, layout_not_verifiable, layout_background_placement_invalid); yazı tipi şablonun ekibinin ya da kulübün değil (layout_font_out_of_scope); görsel yerine yazı tipi dosyası var (asset_type_unsupported)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bu sahip ekipte şablon oluşturma yetkisi yok"
//	@Failure		422	{object}	openapi.Problem	"Medya bu rol için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Failure		503	{object}	openapi.Problem	"Şablon deposu bu ortamda kullanılamıyor (certificate_templates_unavailable)"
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
//	@Description	Şablonun adını, kaynağını, sahip ekibini ve taslak düzenini gövdedeki değerlerle değiştirir; yayımlanmış sürümler değişmez. Etkinlik şablonunun sahip ekibi etkinliğinkidir, gövdedeki değer yok sayılır. Ekip şablonunu başka ekibe taşımak iki ekipte de yazma yetkisi ister. Sınırlar oluşturmadakiyle aynıdır; taslakta zaten bağlı olan medya ve yazı tipleri yeniden denetlenmez.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da üst ekibinin lideri; sahip ekipte certificate:template:manage rolü olan üye. Kulüp şablonunu yalnız certificate:manage rolü, ADMIN ya da YK grubu değiştirir. Etkinlik şablonunu ayrıca etkinliği düzenleyebilen kişi (ortak düzenleyenler dahil) değiştirir.
//	@ID				updateCertificateTemplate
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id	path	string	true	"Şablon kimliği"	format(uuid)
//	@Param			body	body	certificate.TemplateDraft	true	"Şablonun yeni taslağı"
//	@Success		200	{object}	certificate.Template
//	@Failure		400	{object}	openapi.Problem	"id ya da gövde geçersiz; ad boş ya da 160 bayttan uzun (template_name_invalid); sourceKind, sourceRef ya da sourceEditUrl geçersiz (template_source_invalid); düzen geçersiz (layout_size_invalid, layout_orientation_invalid, layout_color_invalid, layout_element_count, layout_element_id_invalid, layout_element_kind_unknown, layout_element_out_of_bounds, layout_element_style_invalid, layout_text_too_long, layout_image_missing, layout_recipient_name_missing, layout_not_verifiable, layout_background_placement_invalid); yazı tipi şablonun ekibinin ya da kulübün değil (layout_font_out_of_scope); görsel yerine yazı tipi dosyası var (asset_type_unsupported)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Şablonu ya da yeni sahip ekibi yazma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Şablon yok ya da etkinlik şablonunun etkinliğini kişi göremiyor"
//	@Failure		422	{object}	openapi.Problem	"Medya bu rol için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Failure		503	{object}	openapi.Problem	"Şablon deposu bu ortamda kullanılamıyor (certificate_templates_unavailable)"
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
//	@Description	Taslak düzeni yeni bir sürüm olarak yayımlar ve sürümü 201 ile döndürür; düzenin kullandığı varlıkların kopyası sürümle saklanır. Yayımdan önce örnek verilerle bir PDF çizilir; çizilemezse sürüm oluşmaz. Etkinlik şablonu yayımlanınca kendi etkinliğine bağlanır.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; sahip ekibin ya da üst ekibinin lideri; sahip ekipte certificate:template:manage rolü olan üye. Kulüp şablonunu yalnız certificate:manage rolü, ADMIN ya da YK grubu yayımlar. Etkinlik şablonunu ayrıca etkinliği düzenleyebilen kişi (ortak düzenleyenler dahil) yayımlar.
//	@ID				publishCertificateTemplate
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Şablon kimliği"	format(uuid)
//	@Success		201	{object}	certificate.TemplateVersion
//	@Failure		400	{object}	openapi.Problem	"id geçersiz; düzen geçersiz (layout_… kodları); varlık boş, çok büyük ya da okunamıyor (asset_empty, asset_too_large, background_pdf_unreadable, background_pdf_too_large, background_pdf_pages, background_pdf_encrypted); PDF çizilemedi (render_failed)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Şablonu yazma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Şablon yok ya da etkinlik şablonunun etkinliğini kişi göremiyor"
//	@Failure		503	{object}	openapi.Problem	"PDF hizmetleri cevap vermiyor (renderer_unavailable, pdf_tools_unavailable) ya da varlık deposu bu ortamda kullanılamıyor (asset_storage_unavailable)"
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
//	@Description	Taslak düzeni gövdedeki örnek verilerle PDF olarak çizer; hiçbir şey saklanmaz. Gövde isteğe bağlıdır; boş alanlar örnek değerle dolar: recipientName "Ada Lovelace", eventName "SKY LAB Etkinliği", ownerTeam şablonun ekibi, serial ÖRNEK-2026, issueDate bugün.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur); şablonun sahip ekibinin ya da üst ekibinin lideri; sahip ekipte certificate:template:manage ya da certificate:binding:manage rolü olan üye. Kulüp şablonunu (ownerTeam boş) her ekibin lideri ve bu iki rolden birini taşıyan her ekip üyesi önizler. Etkinlik şablonunu etkinliği düzenleyebilen ya da etkinliğin sertifikalarını okuyabilen kişi önizler.
//	@ID				previewCertificateTemplate
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Accept			json
//	@Produce		application/pdf
//	@Param			id	path	string	true	"Şablon kimliği"	format(uuid)
//	@Param			body	body	certificate.PreviewData	false	"Örnek veriler"
//	@Success		200	{file}	binary	"PDF önizleme"
//	@Failure		400	{object}	openapi.Problem	"id ya da gövde geçersiz; düzen ya da varlık çizilemiyor (layout_…, asset_…, background_pdf_… kodları, render_failed)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Şablonu okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Şablon yok ya da etkinlik şablonunun etkinliğini kişi göremiyor"
//	@Failure		503	{object}	openapi.Problem	"PDF hizmetleri cevap vermiyor (renderer_unavailable, pdf_tools_unavailable)"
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
//	@Description	Bir kapsamdaki sertifikaların kullanacağı şablonu belirler; kapsamın önceki bağlamasının yerine geçer. scope club (scopeKey yok sayılır, SKY_LAB olur), ownerTeam (scopeKey ekip kodu) ya da event (scopeKey etkinlik kimliği) olur. Şablonun yayımlanmış bir sürümü olmalı. Ekip şablonu yalnız kendi ekibinin kapsamına bağlanır; bir etkinliğe ayrıca ortak düzenleyen ekibin şablonu da bağlanabilir, bunu o ekibin şablonlarını okuyabilen kişi yapar. Etkinlik şablonu yalnız kendi etkinliğine bağlanır. Gövdedeki id, updatedBy ve updatedAt yok sayılır.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu her kapsamda; kulüp kapsamında yalnız bunlar. Ekip kapsamında ekibin ya da üst ekibinin lideri ve ekipte certificate:binding:manage rolü olan üye. Etkinlik kapsamında etkinliği düzenleyebilen kişi (ortak düzenleyenler dahil), düzenleyen ekiplerden birinin lideri ve düzenleyen ekipte certificate:binding:manage rolü olan üye.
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
//	@Failure		503	{object}	openapi.Problem	"Şablon deposu bu ortamda kullanılamıyor (certificate_templates_unavailable)"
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
//	@Description	Çağıran kişinin değiştirebileceği kulüp, ekip ve etkinlik bağlamalarını döndürür. Değiştiremediği ya da etkinliğini göremediği bağlamalar listede yer almaz.
//	@Description
//	@Description	Yetki: PUT /certificate-template-bindings ile aynı; her bağlama ayrı denetlenir.
//	@ID				listCertificateTemplateBindings
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}	certificate.Binding
//	@Failure		400	{object}	openapi.Problem	"Kayıtlı bir etkinlik bağlamasının anahtarı geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		503	{object}	openapi.Problem	"Şablon deposu bu ortamda kullanılamıyor (certificate_templates_unavailable)"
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
//	@Description	Ekip ya da etkinlik kapsamının bağlamasını kaldırır; sertifikalar bundan sonra bir üst kapsamın şablonunu kullanır (etkinlik, sahip ekip, kulüp varsayılanı sırasıyla). Kulübün varsayılan bağlaması kaldırılamaz.
//	@Description
//	@Description	Yetki: PUT /certificate-template-bindings ile aynı.
//	@ID				deleteCertificateTemplateBinding
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Param			scope	path	string	true	"Kapsam"	Enums(ownerTeam,event)
//	@Param			scopeKey	path	string	true	"Ekip kodu ya da etkinlik kimliği"
//	@Success		204	"Bağlama kaldırıldı"
//	@Failure		400	{object}	openapi.Problem	"scope geçersiz ya da club; scopeKey geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bu kapsamın bağlamasını kaldırma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Kapsamın bağlaması yok; etkinlik yok ya da kişi göremiyor"
//	@Failure		503	{object}	openapi.Problem	"Şablon deposu bu ortamda kullanılamıyor (certificate_templates_unavailable)"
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
//
//	@Summary		Sertifika e-postasını yeniden gönder
//	@Description	Sertifikanın e-postasını, son e-postasının durumundan bağımsız olarak yeniden kuyruğa yazar. 202 yanıtı kuyruğa yazılan (queued) ve zaten bekleyen (alreadyQueued) sayısını verir; bekleyen e-posta ikinci kez yazılmaz. İptal edilmiş sertifikanın e-postası gönderilmez.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; etkinliğin düzenleyen ekiplerinden birinin lideri ya da ortak düzenleyen kişi; sahip ekibin ya da ortak düzenleyen ekibin certificate:issue rolü olan üyesi.
//	@ID				resendCertificateMail
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			serial	path		string	true	"Sertifikanın seri numarası"
//	@Success		202	{object}	certificate.MailResend
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikasını verme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Seri numarası bilinmiyor ya da etkinliği yok veya kişi göremiyor (taslak)"
//	@Failure		409	{object}	openapi.Problem	"Sertifika iptal edilmiş"
//	@Failure		503	{object}	openapi.Problem	"Sertifika e-postaları bu ortamda kapalı (certificate_mail_unavailable)"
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
	// Which e-mails: "failed" (the active certificates whose latest
	// e-mail failed) or "all" (every active certificate with an e-mail
	// address).
	Scope string `json:"scope" validate:"required" enums:"failed,all" example:"failed"`
} //	@name	CertificateMailResendRequest

// ResendEventMails queues the Event's certificate mails again: 202 with
// how many were queued and how many already waited.
//
//	@Summary		Etkinliğin sertifika e-postalarını yeniden gönder
//	@Description	Etkinliğin sertifika e-postalarını yeniden kuyruğa yazar. scope failed, son e-postası başarısız olan etkin sertifikaları; all, e-posta adresi olan her etkin sertifikayı alır. 202 yanıtı kuyruğa yazılan (queued) ve zaten bekleyen (alreadyQueued) sayısını verir; bekleyen e-posta ikinci kez yazılmaz. all bir etkinlik için 10 dakikada en çok bir kez çalışır; failed için bekleme yoktur.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; etkinliğin düzenleyen ekiplerinden birinin lideri ya da ortak düzenleyen kişi; sahip ekibin ya da ortak düzenleyen ekibin certificate:issue rolü olan üyesi.
//	@ID				resendEventCertificateMails
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			eventId	path		string							true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		CertificateMailResendRequest	true	"Hangi e-postalar: failed ya da all"
//	@Success		202	{object}	certificate.MailResend
//	@Failure		400	{object}	openapi.Problem	"eventId, gövde ya da scope geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikasını verme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da kişi göremiyor (taslak)"
//	@Failure		429	{object}	openapi.Problem	"scope all 10 dakika dolmadan yeniden istendi (resend_too_soon)"
//	@Failure		503	{object}	openapi.Problem	"Sertifika e-postaları bu ortamda kapalı (certificate_mail_unavailable)"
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
