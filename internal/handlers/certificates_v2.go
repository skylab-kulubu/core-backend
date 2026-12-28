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
//	@Description	Sertifika bağlantısı (verifyUrl, https://skyl.app/c/{serial}; kısa bağlantı alanı /v1/go'ya aktarır): kulüp sitesinin sertifika sayfasına 302 ile yönlendirir (CERTIFICATE_PUBLIC_PAGE_ORIGIN, yoksa https://yildizskylab.com/sertifika, ardından seri numarası). Seri numarası denetlenmez; bilinmeyen seriyi sayfa söyler. Giriş yok. Bütçe sertifikanın herkese açık rotalarıyla ortak, istemci adresi başına dakikada 120 istek (aşılınca 429 rate_limited, Retry-After).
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
//	@Description	/go/c/{serial} ile aynı, /v1 dışında kısa adres: https://api.yildizskylab.com/c/{serial}. Kulüp sitesinin sertifika sayfasına 302 ile yönlendirir (CERTIFICATE_PUBLIC_PAGE_ORIGIN, yoksa https://yildizskylab.com/sertifika, ardından seri numarası). Seri numarası denetlenmez; bilinmeyen seriyi sayfa söyler. Giriş yok. Bütçe sertifikanın herkese açık rotalarıyla ortak, istemci adresi başına dakikada 120 istek (aşılınca 429 rate_limited, Retry-After).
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
//	@Description	Sertifika çalışma alanının özeti: kurala uyan (eligibleCount), verilmiş, iptal edilmiş, kuyrukta ve başarısız iş sayıları; sayılan canlı oturum sayısı (countedTotal), kuralın istediği en az yoklama (effectiveMin), eşiğin altındakiler (belowCount), oturumsuz etkinlik (sessionless); yoklama kapandıysa anı ve kim kapattığı (finalizedSource: manual ya da auto), kendiliğinden kapanacaksa anı (autoFinalizeAt); son postası bekleyen ve başarısız sertifika sayıları; etkinliğin kullandığı şablon (resolution: kaynak event, ownerTeam ya da clubDefault). Şablonu okuyamayan kişiye şablonun yalnız adı, ekibi ve sürümü gelir (taslak düzen ve sürümün düzeni gelmez). Etkinliğe, ekibine ya da kulübe bağlı yayımlanmış şablon yoksa 404. Yetki: sertifika listesini okuyabilen (certificate:manage ya da ADMIN, YK grubu, Privileged okuyucu DK ya da global:read, düzenleyici ekiplerden birinin Lideri, Ortak düzenleyici kişi, Owner team'in ya da üyeleriyle Ortak düzenleyen ekibin certificate:issue ya da certificate:revoke taşıyan üyesi) ya da etkinliğin şablonlarını okuyabilen (düzenleyici ekipte certificate:template:manage ya da certificate:binding:manage taşıyan üye). Taslağı göremeyen kişiye taslak etkinlik 404.
//	@ID				getEventCertificateSummary
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	certificate.EventSummary
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz (invalid_id)"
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
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz (invalid_id)"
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
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz (invalid_id) ya da etkinliğin sertifika kuralı none (attendance_rule_required)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikasını veremez"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, kişi taslağı göremiyor ya da bağlı yayımlanmış şablon yok"
//	@Failure		409	{object}	openapi.Problem	"Yoklama henüz kapanamaz ya da kapandı (kodsuz), etkinlik taslak (event_not_published) ya da iptal edilmiş (event_cancelled)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Sertifika kuyruğu kurulu değil (certificate_queue_unavailable); şablon deposu kurulu değil (certificate_templates_unavailable)"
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
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikasını veremez"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok, kişi taslağı göremiyor ya da bağlı yayımlanmış şablon yok"
//	@Failure		409	{object}	openapi.Problem	"Yoklama kapanmadı (kodsuz), etkinlik taslak (event_not_published) ya da iptal edilmiş (event_cancelled)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Sertifika kuyruğu kurulu değil (certificate_queue_unavailable); şablon deposu kurulu değil (certificate_templates_unavailable)"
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
//	@ID				resolveEventCertificateTemplate
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{object}	certificate.ResolvedTemplate
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz (invalid_id)"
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
//	@Description	Etkinliğin kullandığı şablonun yayımlanmış son sürümünü örnek verilerle (Örnek Katılımcı, etkinliğin adı ve tarihleri, bugünün tarihi, seri ÖRNEK-2026) PDF olarak çizer; gövde okunmaz, hiçbir şey saklanmaz. Şablon ya da varlığı çizilemiyorsa 400 ve nedenin kodu (docs/certificate-template-errors.md: layout_…, background_pdf_…, render_failed …). Çizici ya da pdf-tools yoksa veya cevap vermiyorsa 503 (renderer_unavailable, pdf_tools_unavailable). Bağlı yayımlanmış şablon yoksa 404. Yetki: sertifika çalışma alanını okuyabilen (certificate:manage ya da ADMIN, YK grubu, Privileged okuyucu DK ya da global:read, düzenleyici ekiplerden birinin Lideri, Ortak düzenleyici kişi, düzenleyici ekipte certificate:issue, certificate:revoke, certificate:template:manage ya da certificate:binding:manage taşıyan üye) ya da etkinliği düzenleyebilen. Taslağı göremeyen kişiye taslak etkinlik 404.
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
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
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
//	@Failure		400	{object}	openapi.Problem	"eventId uuid değil (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikalarını okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da kişi göremiyor (taslak)"
//	@Failure		503	{object}	openapi.Problem	"Sertifika kuyruğu kurulu değil (certificate_queue_unavailable)"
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
//	@Description	Bir sertifika üretim partisi, sayıları ve işleriyle (jobs). Yetki: partinin etkinliğinde certificate:manage (ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), etkinliğin düzenleyici ekiplerinden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da certificate:issue veya certificate:revoke rolüyle düzenleyici ekibin üyesi. Panel partileri etkinliğin parti listesinden okur ve yeniden dener; bu tekli okumayı bugün çağıran istemci yok, API kullanıcıları için açık.
//	@ID				getCertificateBatch
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Parti"	format(uuid)
//	@Success		200	{object}	certificate.Batch
//	@Failure		400	{object}	openapi.Problem	"id uuid değil (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikalarını okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Parti yok ya da etkinliğini kişi göremiyor"
//	@Failure		503	{object}	openapi.Problem	"Sertifika kuyruğu kurulu değil (certificate_queue_unavailable)"
//	@Router			/certificate-batches/{id} [get]
func (h *CertificateHandler) GetBatch(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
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
//	@Description	Partinin başarısız (failed) işlerini yeniden kuyruğa alır ve partiyi 202 ile döner; partiden sonra sertifikası elle iptal edilmiş iş ile, yeniden verme ya da derece işiyse sertifikası sonradan başka bir istekle verilmiş iş alınmaz, cancelled olur ve başarısız sayılmaz. Yeniden verme ya da derece işinin yenisi kuyruktaysa iş failed kalır. Kuyruğa alınacak işi olmayan parti 409; cancelled olanlar öyle kalır. Yetki: partiyi okuyabilen ve etkinlikte sertifika verebilen: certificate:manage (ya da ADMIN, YK grubu), düzenleyici ekiplerden birinin Lideri (üst ekibin Lideri dahil), Ortak düzenleyici kişi ya da certificate:issue rolüyle düzenleyici ekibin üyesi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				retryCertificateBatch
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Parti"	format(uuid)
//	@Success		202	{object}	certificate.Batch
//	@Failure		400	{object}	openapi.Problem	"id uuid değil (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Partiyi okuma ya da etkinlikte sertifika verme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Parti yok ya da etkinliğini kişi göremiyor"
//	@Failure		409	{object}	openapi.Problem	"Partide yeniden denenecek iş yok"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/certificate-batches/{id}/retry [post]
func (h *CertificateHandler) RetryBatch(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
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
//	@Description	Sertifikanın biletini, etkinliğin bugünkü şablonuyla yeni sertifika için kuyruğa yazar (reason reissue); 202 ile toplu iş. İşçi yeni sertifikayı yeni seri numarasıyla yazar, etkin eskisinin yerine geçer; posta yeniden gider. Yetki: sertifikayı verebilen ve, sertifika etkinse, iptal de edebilen: certificate:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Ortak düzenleyici kişi ya da Owner team'in (ya da üyeleriyle Ortak düzenleyen ekibin) certificate:issue (etkin sertifikada certificate:revoke da) taşıyan üyesi; Privileged okuyucu (DK, global:read) yazamaz. Bağlı yayımlanmış şablon yoksa 404. Derece sertifikası, ilan edilmiş son sonuçtaki ödülüyle yeniden verilir; ödülü kalmadıysa 409. Gövde isteğe bağlıdır: unlessReplaced true ise istek yalnız adresteki sertifika biletin (ve ödülün) hâlâ son sertifikasıysa yazılır; yenisi kuyruktaysa 409 (kodsuz), verildiyse 409 certificate_replaced. Böylece yanıtı kaybolan ya da iki kişinin gönderdiği istek ikinci sertifika ve posta üretmez. Gövdesiz istekte katılım sertifikası için bu denetimlerin hiçbiri, derece sertifikası için yalnız kuyruk denetimi yapılır.
//	@ID				reissueCertificate
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			serial	path		string						true	"Sertifikanın seri numarası"
//	@Param			body	body		certificate.ReissueInput	false	"Yalnız hâlâ son sertifikaysa"
//	@Success		202	{object}	certificate.Batch
//	@Failure		400	{object}	openapi.Problem	"Gövde geçersiz (invalid_body)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Sertifikayı yeniden veremez"
//	@Failure		404	{object}	openapi.Problem	"Seri numarası bilinmiyor, etkinliği yok ya da kişi göremiyor (taslak) veya bağlı yayımlanmış şablon yok"
//	@Failure		409	{object}	openapi.Problem	"Yenisi verilmiş (certificate_replaced, yalnız unlessReplaced ile) ya da zaten kuyrukta (kodsuz). Yalnız derece sertifikası: son sonuç bu ödülü vermiyor (award_not_granted), yarışma iptal edilmiş (competition_status), etkinlik yayında değil (event_not_published, event_cancelled)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/certificates/{serial}/reissue [post]
func (h *CertificateHandler) Reissue(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	// The body is optional.
	var in certificate.ReissueInput
	if len(c.Body()) > 0 {
		if err := c.Bind().Body(&in); err != nil {
			return badBody(c)
		}
	}
	result, err := h.svc.Reissue(c.Context(), p, c.Params("serial"), in)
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
//	@Failure		400	{object}	openapi.Problem	"eventId uuid değil (invalid_query; param)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"eventId'deki etkinliğin şablonlarını okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"eventId'deki etkinlik yok ya da kişi göremiyor"
//	@Failure		503	{object}	openapi.Problem	"Şablon deposu kurulu değil (certificate_templates_unavailable)"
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
			return badQuery(c, "eventId")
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
//	@Failure		400	{object}	openapi.Problem	"eventId uuid değil (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifika şablonlarını okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da kişi göremiyor (taslak)"
//	@Failure		503	{object}	openapi.Problem	"Şablon deposu kurulu değil (certificate_templates_unavailable)"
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
//	@Failure		400	{object}	openapi.Problem	"eventId uuid değil (invalid_id), gövde (invalid_body) ya da from (template_from_invalid) geçersiz; başlangıç düzeninde görsel yerinde yazı tipi dosyası (asset_type_unsupported)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinlik şablonu oluşturma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da kişi göremiyor; from'daki şablon yok, yayımlanmamış ya da etkinliğe bağlanamaz"
//	@Failure		409	{object}	openapi.Problem	"Etkinliğin zaten Etkinlik şablonu var (template_event_exists: templateId)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 1 MiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Media bu rol için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Failure		503	{object}	openapi.Problem	"Şablon deposu kurulu değil (certificate_templates_unavailable)"
//	@Router			/events/{eventId}/certificate-template [post]
func (h *CertificateHandler) CreateEventTemplate(c fiber.Ctx) error {
	p, eventID, err := certificateEventCaller(c)
	if err != nil {
		return certError(c, err)
	}
	var input certificate.EventTemplateInput
	if err := c.Bind().Body(&input); err != nil {
		return badBody(c)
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
//	@Failure		400	{object}	openapi.Problem	"id uuid değil (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Şablonu okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Şablon yok ya da Etkinlik şablonunun etkinliğini kişi göremiyor"
//	@Failure		503	{object}	openapi.Problem	"Şablon deposu kurulu değil (certificate_templates_unavailable)"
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
//	@Failure		400	{object}	openapi.Problem	"Gövde geçersiz; ad boş ya da 160 bayttan uzun (template_name_invalid); sourceKind, sourceRef ya da sourceEditUrl geçersiz (template_source_invalid); düzen geçersiz (layout_size_invalid, layout_orientation_invalid, layout_color_invalid, layout_element_count, layout_element_id_invalid, layout_element_kind_unknown, layout_element_out_of_bounds, layout_element_style_invalid, layout_text_too_long, layout_image_missing, layout_recipient_name_missing, layout_not_verifiable, layout_background_placement_invalid); yazı tipi şablonun ekibinin ya da kulübün değil (layout_font_out_of_scope); görsel yerinde yazı tipi dosyası (asset_type_unsupported); sahip ekip ekip değil (owner_team_invalid, reason: privileged_team yönetim kökünün altındaki grup, ör. BASKAN; unknown_team ekip olmayan ya da bulunamayan grup, ör. LIDERLER; invalid_code yol)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bu Owner team'de şablon oluşturma yetkisi yok"
//	@Failure		413	{object}	openapi.Problem	"Gövde 1 MiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Media bu rol için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Failure		503	{object}	openapi.Problem	"Şablon deposu kurulu değil (certificate_templates_unavailable); sahip ekip denetlenemedi, Keycloak grupları okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/certificate-templates [post]
func (h *CertificateHandler) CreateTemplate(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	var input certificate.TemplateDraft
	if err := c.Bind().Body(&input); err != nil {
		return badBody(c)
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
//	@Failure		400	{object}	openapi.Problem	"id uuid değil; Gövde geçersiz; ad boş ya da 160 bayttan uzun (template_name_invalid); sourceKind, sourceRef ya da sourceEditUrl geçersiz (template_source_invalid); düzen geçersiz (layout_size_invalid, layout_orientation_invalid, layout_color_invalid, layout_element_count, layout_element_id_invalid, layout_element_kind_unknown, layout_element_out_of_bounds, layout_element_style_invalid, layout_text_too_long, layout_image_missing, layout_recipient_name_missing, layout_not_verifiable, layout_background_placement_invalid); yazı tipi şablonun ekibinin ya da kulübün değil (layout_font_out_of_scope); görsel yerinde yazı tipi dosyası (asset_type_unsupported); sahip ekip ekip değil (owner_team_invalid, reason: privileged_team yönetim kökünün altındaki grup, ör. BASKAN; unknown_team ekip olmayan ya da bulunamayan grup, ör. LIDERLER; invalid_code yol)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Şablonu ya da yeni Owner team'i yazma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Şablon yok ya da Etkinlik şablonunun etkinliğini kişi göremiyor"
//	@Failure		413	{object}	openapi.Problem	"Gövde 1 MiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Media bu rol için yüklenmemiş (media_purpose_mismatch) ya da bağlanamaz: yok, arşivde, süresi dolmuş ya da kişinin değil (media_not_linkable); mediaId ve role ile"
//	@Failure		503	{object}	openapi.Problem	"Şablon deposu kurulu değil (certificate_templates_unavailable); sahip ekip denetlenemedi, Keycloak grupları okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/certificate-templates/{id} [put]
func (h *CertificateHandler) UpdateTemplate(c fiber.Ctx) error {
	p, id, err := certificateTemplateCaller(c)
	if err != nil {
		return certError(c, err)
	}
	var input certificate.TemplateDraft
	if err := c.Bind().Body(&input); err != nil {
		return badBody(c)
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
//	@Failure		400	{object}	openapi.Problem	"id uuid değil; düzen geçersiz (layout_… kodları); varlık boş, çok büyük ya da okunamıyor (asset_empty, asset_too_large, background_pdf_unreadable, background_pdf_too_large, background_pdf_pages, background_pdf_encrypted); PDF çizilemedi (render_failed)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Şablonu yazma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Şablon yok ya da Etkinlik şablonunun etkinliğini kişi göremiyor"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"PDF çizici ya da pdf-tools cevap vermiyor (renderer_unavailable, pdf_tools_unavailable); varlık deposu kurulu değil (asset_storage_unavailable)"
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
//	@Description	Taslak düzeni gövdedeki örnek verilerle PDF olarak çizer; hiçbir şey saklanmaz. Gövde isteğe bağlı: boş alanlar örnek değerle dolar (recipientName Ada Lovelace, eventName SKY LAB Etkinliği, ownerTeam şablonunki, serial ÖRNEK-2026, issueDate bugün; derece katmanları awardTitle Birincilik, competitionName SKY LAB Yarışması, rank 1, teamName Örnek Takım). Yetki: certificate:manage (ya da ADMIN, YK grubu; okumada DK grubu ve global:read de), şablonun Owner team'inin Lideri (üst ekibin Lideri dahil) ya da certificate:template:manage veya certificate:binding:manage rolüyle ekibin üyesi; kulüp şablonunu (ownerTeam boş) her ekip Lideri ve bu iki rolden birini taşıyan her ekip üyesi okur. Etkinlik şablonunu etkinliği düzenleyebilen ya da etkinliğin sertifika çalışma alanını okuyabilen okur.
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
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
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
			return badBody(c)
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
//	@Description	Bir kapsamın (scope) sertifikalarının alacağı şablonu belirler, varsa öncekinin yerine. scope club (scopeKey yok sayılır, SKY_LAB), ownerTeam (scopeKey ekip kodu), event (scopeKey etkinlik id'si), derece sertifikaları için competition (scopeKey yarışma id'si) ya da award (scopeKey ödül id'si). Son ikisinin şablonu ödülün adını (awardTitle) basmalı; kuralları yarışmanın etkinliğininkilerdir. Şablonun yayımlanmış sürümü olmalı. Ekip şablonu yalnız kendi ekibinin kapsamına bağlanır; etkinliğe ayrıca panel dışında gösterilen Ortak düzenleyici ekibin şablonu da bağlanabilir (o ekibin şablonlarını okuyabilene). Etkinlik şablonu yalnız kendi etkinliğine (400 template_event_scoped). Gövdedeki id, updatedBy ve updatedAt yok sayılır. Yetki: certificate:manage (ya da ADMIN, YK grubu) her kapsamda, kulüp kapsamında yalnız o; ekip kapsamında ekibin Lideri (üst ekibin Lideri dahil) ya da certificate:binding:manage rolüyle ekibin üyesi; etkinlik kapsamında etkinliği düzenleyebilen (Ortak düzenleyiciler dahil), düzenleyici ekiplerden birinin Lideri ya da certificate:binding:manage rolüyle düzenleyici ekibin üyesi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				setCertificateTemplateBinding
//	@Tags			Sertifika şablonları
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body	certificate.Binding	true	"scope, scopeKey ve templateId"
//	@Success		200	{object}	certificate.Binding
//	@Failure		400	{object}	openapi.Problem	"Gövde (invalid_body), scope (binding_scope_invalid), scopeKey (binding_scope_key_invalid) ya da templateId (template_id_required) geçersiz; şablon burada bağlanamaz, ör. başka bir ekibin (template_binding_invalid); yarışmaya ya da ödüle bağlanan şablonda ödülün adı yok (template_award_title_missing); Etkinlik şablonu başka kapsama (template_event_scoped); sahip ekip ekip değil (owner_team_invalid, reason: privileged_team yönetim kökünün altındaki grup, ör. BASKAN; unknown_team ekip olmayan ya da bulunamayan grup, ör. LIDERLER; invalid_code yol)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bu kapsama bağlama yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Şablon yok ya da yayımlanmış sürümü yok; etkinlik yok ya da kişi göremiyor"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Şablon deposu kurulu değil (certificate_templates_unavailable); sahip ekip denetlenemedi, Keycloak grupları okunamadı (directory_unavailable; Retry-After 30)"
//	@Router			/certificate-template-bindings [put]
func (h *CertificateHandler) SetBinding(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	var input certificate.Binding
	if err := c.Bind().Body(&input); err != nil {
		return badBody(c)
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
//	@Failure		400	{object}	openapi.Problem	"Kayıtlı bir etkinlik bağlamasının anahtarı uuid değil"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		503	{object}	openapi.Problem	"Şablon deposu kurulu değil (certificate_templates_unavailable)"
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
//	@Failure		400	{object}	openapi.Problem	"scope geçersiz ya da club (binding_scope_invalid); scopeKey geçersiz (binding_scope_key_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Bu kapsamın bağlamasını kaldırma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Kapsamın bağlaması yok; etkinlik yok ya da kişi göremiyor"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Şablon deposu kurulu değil (certificate_templates_unavailable)"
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
		return authz.Principal{}, uuid.Nil, errCertBadEventID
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
		return authz.Principal{}, uuid.Nil, errCertBadID
	}
	return p, id, nil
}

// ResendMail queues one certificate's mail again (docs/certificate-mail.md):
// 202 with what was queued; 409 for a revoked certificate. An Idempotency-Key
// header makes a repeated request answer as the first, with nothing queued
// again.
//
//	@Summary		Sertifika postasını yeniden gönder
//	@Description	Tek sertifikanın postasını yeniden kuyruğa yazar, son postası ne olursa olsun; 202 ile kuyruğa yazılan (queued) ve zaten bekleyen (alreadyQueued) sayısı: bekleyen posta ikilenmez. Idempotency-Key başlığı (en çok 128 karakter) aynı isteğin tekrarını ilk yanıtla karşılar, yeniden yazmaz (replayed true). Sertifika başına saatte 3, günde 6 gönderim, anahtarlı ya da anahtarsız; aşılınca 429 certificate_resend_rate_limited (Retry-After: yeniden gönderilebileceği ana kadar saniye). İptal edilmiş sertifika kodsuz 409. Sertifika postası kuyruğu kapalıysa 503 certificate_mail_unavailable. Yetki: certificate:manage (ya da ADMIN, YK grubu), düzenleyici ekiplerden birinin Lideri, Ortak düzenleyici kişi ya da Owner team'in (ya da üyeleriyle Ortak düzenleyen ekibin) certificate:issue taşıyan üyesi; Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				resendCertificateMail
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			serial			path		string	true	"Sertifikanın seri numarası"
//	@Param			Idempotency-Key	header		string	false	"İsteğin tekrar anahtarı, en çok 128 karakter"
//	@Success		202	{object}	certificate.MailResend
//	@Failure		400	{object}	openapi.Problem	"Idempotency-Key 128 karakterden uzun (request_key_too_long)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikasını veremez"
//	@Failure		404	{object}	openapi.Problem	"Seri numarası bilinmiyor ya da etkinliği yok veya kişi göremiyor (taslak)"
//	@Failure		409	{object}	openapi.Problem	"Sertifika iptal edilmiş"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"Sertifikanın gönderim sınırı aşıldı (certificate_resend_rate_limited)"
//	@Failure		503	{object}	openapi.Problem	"Sertifika postası kuyruğu kapalı (certificate_mail_unavailable)"
//	@Router			/certificates/{serial}/mail/resend [post]
func (h *CertificateHandler) ResendMail(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	result, err := h.svc.ResendMail(c.Context(), p, c.Params("serial"), c.Get("Idempotency-Key"))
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
//	@Description	Etkinliğin sertifika postalarını yeniden kuyruğa yazar: scope failed son postası başarısız olan etkin sertifikaları, all adresi olan her etkin sertifikayı alır; başka scope 400. 202 ile kuyruğa yazılan (queued) ve zaten bekleyen (alreadyQueued) sayısı: bekleyen posta ikilenmez. all bir etkinlik için 10 dakikada bir çalışır: arada ikincisi 429 resend_too_soon; failed beklemesizdir. Sertifika postası kuyruğu kapalıysa 503 certificate_mail_unavailable. Yetki: certificate:manage (ya da ADMIN, YK grubu), düzenleyici ekiplerden birinin Lideri, Ortak düzenleyici kişi ya da Owner team'in (ya da üyeleriyle Ortak düzenleyen ekibin) certificate:issue taşıyan üyesi; Privileged okuyucu (DK, global:read) yazamaz. Taslağı göremeyen kişiye taslak etkinlik 404.
//	@ID				resendEventCertificateMails
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			eventId	path		string							true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		CertificateMailResendRequest	true	"Hangi postalar"
//	@Success		202	{object}	certificate.MailResend
//	@Failure		400	{object}	openapi.Problem	"eventId (invalid_id), gövde (invalid_body) ya da scope (resend_scope_invalid) geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikasını veremez"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da kişi göremiyor (taslak)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"scope all 10 dakika dolmadan yeniden istendi (resend_too_soon)"
//	@Failure		503	{object}	openapi.Problem	"Sertifika postası kuyruğu kapalı (certificate_mail_unavailable)"
//	@Router			/events/{eventId}/certificates/mail/resend [post]
func (h *CertificateHandler) ResendEventMails(c fiber.Ctx) error {
	p, eventID, err := certificateEventCaller(c)
	if err != nil {
		return certError(c, err)
	}
	var body resendMailsBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	result, err := h.svc.ResendEventMails(c.Context(), p, eventID, body.Scope)
	if err != nil {
		return certError(c, err)
	}
	return c.Status(fiber.StatusAccepted).JSON(result)
}
