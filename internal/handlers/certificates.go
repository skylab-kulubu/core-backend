package handlers

import (
	"errors"
	"log"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/ownerteam"
	"github.com/skylab-kulubu/core-backend/internal/qr"
)

type CertificateHandler struct {
	svc certificate.Service
}

func NewCertificateHandler(svc certificate.Service) *CertificateHandler {
	return &CertificateHandler{svc: svc}
}

// Only the caller helpers report these path errors. A service refusal
// keeps its own code, even on a route with the same parameter.
var (
	errCertBadEventID = errors.New("certificate: malformed eventId")
	errCertBadID      = errors.New("certificate: malformed id")
)

func certError(c fiber.Ctx, err error) error {
	if handled, problemErr := linkProblem(c, err); handled {
		return problemErr
	}
	// Caller-correctable issuance and template problems.
	var refused *certificate.InvalidError
	var unavailable *certificate.UnavailableError
	var conflicts *certificate.ConflictError
	var eventTemplateExists *certificate.EventTemplateExistsError
	var fontExists *certificate.FontExistsError
	var owner *ownerteam.Error
	switch {
	case errors.As(err, &owner):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", "owner_team_invalid",
			fiber.Map{"reason": owner.Reason})
	case errors.Is(err, ownerteam.ErrUnavailable):
		return directoryUnavailable(c)
	case errors.As(err, &fontExists):
		return problemWithFields(c, fiber.StatusConflict, "Conflict", "Conflict", certificate.CodeFontExists,
			fiber.Map{"fontId": fontExists.FontID})
	case errors.As(err, &eventTemplateExists):
		return problemWithFields(c, fiber.StatusConflict, "Conflict", "Conflict", certificate.CodeTemplateEventExists,
			fiber.Map{"templateId": eventTemplateExists.TemplateID})
	case errors.Is(err, fiber.ErrUnauthorized):
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	case errors.Is(err, errCertBadEventID):
		return badID(c, "eventId")
	case errors.Is(err, errCertBadID):
		return badID(c, "id")
	case errors.Is(err, certificate.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, certificate.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.As(err, &conflicts):
		return problemCode(c, fiber.StatusConflict, "Conflict", conflicts.Code)
	case errors.Is(err, certificate.ErrConflict):
		return problemCode(c, fiber.StatusConflict, "Conflict", eventStatusCode(err))
	case errors.Is(err, certificate.ErrResendTooSoon):
		return problemCode(c, fiber.StatusTooManyRequests, "Too Many Requests", "resend_too_soon")
	case errors.Is(err, certificate.ErrResendLimited):
		c.Set(fiber.HeaderRetryAfter, "3600")
		return problemDetailCode(c, fiber.StatusTooManyRequests, "Too Many Requests",
			"Bu sertifika son bir saatte 3 kez gönderildi.", certificate.CodeResendRateLimited)
	case errors.Is(err, certificate.ErrResendDailyLimited):
		c.Set(fiber.HeaderRetryAfter, "3600")
		return problemDetailCode(c, fiber.StatusTooManyRequests, "Too Many Requests",
			"Bu sertifika son 24 saatte 6 kez gönderildi.", certificate.CodeResendRateLimited)
	case errors.Is(err, certificate.ErrJustificationRequired):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "justification_required")
	case errors.Is(err, certificate.ErrJustificationTooLong):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "justification_too_long")
	case errors.As(err, &unavailable):
		obslog.Printf(c.Context(), log.Default(), "certificate unavailable: %s %s: %v", c.Method(), loggedPath(c.Path()), err)
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", unavailable.Code)
	case errors.As(err, &refused):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", refused.Code)
	case errors.Is(err, certificate.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "certificate_invalid")
	default:
		return err
	}
}

// Verify is GET /v1/certificates/verify/{serial}: a certificate's public
// verification.
//
//	@Summary		Sertifikayı doğrula
//	@Description	Sertifikanın herkese açık doğrulaması (eski adres; aynı yanıt GET /public/certificates/{serial}'da): türü (kind: participation katılım, award derece; derecede award: ödülün ve yarışmanın adı, varsa takım adı), seri numarası, alanın adı, etkinlik, düzenleyen ekip ve adı (organizerName), varsa sertifika verildiğindeki Ortak düzenleyen ekiplerin adları (coOrganizerNames), durum (status: valid ya da revoked), doğrulama ve PDF adresleri, veriliş ve varsa iptal anı; varsa verildiği yoklama (attendance: attended, total, programMinutes; oturum adı, yoklama anı ya da elle verilişi söylemez). İptal edilmiş sertifikada pdfUrl gelmez. Kişinin e-postası gelmez. Giriş yok: seri numarası okuma hakkıdır. Bilinmeyen seri 404. Bütçe sertifikanın herkese açık rotalarıyla ortak, istemci adresi başına dakikada 120 istek (aşılınca 429 rate_limited, Retry-After). Site ve panel GET /public/certificates/{serial} kullanır; bu adres eski bağlantılar için tutulur.
//	@ID				verifyCertificate
//	@Tags			Sertifikalar
//	@Security
//	@Produce		json
//	@Param			serial	path		string	true	"Sertifikanın seri numarası"
//	@Success		200	{object}	certificate.PublicCertificate
//	@Failure		404	{object}	openapi.Problem	"Seri numarası bilinmiyor"
//	@Failure		429	{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Router			/certificates/verify/{serial} [get]
func (h *CertificateHandler) Verify(c fiber.Ctx) error {
	got, err := h.svc.Verify(c.Context(), c.Params("serial"))
	if err != nil {
		return certError(c, err)
	}
	return c.JSON(got)
}

// PublicVerify is Verify under its other name, GET
// /v1/public/certificates/{serial}, the address verifyUrl's page reads.
//
//	@Summary		Sertifikanın herkese açık doğrulamasını al
//	@Description	Sertifikanın herkese açık doğrulaması; kulüp sitesinin doğrulama sayfası bunu okur (aynı yanıt GET /certificates/verify/{serial}'da): türü (kind: participation katılım, award derece; derecede award: ödülün ve yarışmanın adı, varsa takım adı), seri numarası, alanın adı, etkinlik, düzenleyen ekip ve adı (organizerName), varsa sertifika verildiğindeki Ortak düzenleyen ekiplerin adları (coOrganizerNames), durum (status: valid ya da revoked), doğrulama ve PDF adresleri, veriliş ve varsa iptal anı; varsa verildiği yoklama (attendance: attended, total, programMinutes; oturum adı, yoklama anı ya da elle verilişi söylemez). İptal edilmiş sertifikada pdfUrl gelmez. Kişinin e-postası gelmez. Giriş yok: seri numarası okuma hakkıdır. Bilinmeyen seri 404. Bütçe sertifikanın herkese açık rotalarıyla ortak, istemci adresi başına dakikada 120 istek (aşılınca 429 rate_limited, Retry-After).
//	@ID				getPublicCertificate
//	@Tags			Sertifikalar
//	@Security
//	@Produce		json
//	@Param			serial	path		string	true	"Sertifikanın seri numarası"
//	@Success		200	{object}	certificate.PublicCertificate
//	@Failure		404	{object}	openapi.Problem	"Seri numarası bilinmiyor"
//	@Failure		429	{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Router			/public/certificates/{serial} [get]
func (h *CertificateHandler) PublicVerify(c fiber.Ctx) error { return h.Verify(c) }

// Download is GET /v1/certificates/verify/{serial}/pdf: the certificate's
// PDF.
//
//	@Summary		Sertifikanın PDF'ini al
//	@Description	Sertifikanın PDF'i; verildiğinde çizilip saklanan dosya, her istekte yeniden çizilmez. Kulüp sitesinin /sertifika/{serial}.pdf adresi bunu okuyup aktarır; pdfUrl sitenin adresini gösterse de bu rota daha önce gönderilmiş bağlantılar için cevap vermeyi sürdürür. İptal edilmiş sertifika 404. Giriş yok: seri numarası okuma hakkıdır. Bilinmeyen seri 404. Bütçe sertifikanın herkese açık rotalarıyla ortak, istemci adresi başına dakikada 120 istek (aşılınca 429 rate_limited, Retry-After).
//	@ID				getCertificatePDF
//	@Tags			Sertifikalar
//	@Security
//	@Produce		application/pdf
//	@Param			serial	path		string	true	"Sertifikanın seri numarası"
//	@Success		200	{file}		binary			"PDF sertifika"
//	@Failure		404	{object}	openapi.Problem	"Seri numarası bilinmiyor ya da sertifika iptal edilmiş"
//	@Failure		429	{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Failure		503	{object}	openapi.Problem	"Sertifika dosyalarının deposu kurulu değil (certificate_storage_unavailable)"
//	@Router			/certificates/verify/{serial}/pdf [get]
func (h *CertificateHandler) Download(c fiber.Ctx) error {
	pdf, err := h.svc.PDF(c.Context(), c.Params("serial"))
	if err != nil {
		return certError(c, err)
	}
	c.Set(fiber.HeaderContentType, "application/pdf")
	return c.Send(pdf)
}

// QR is GET /v1/certificates/verify/{serial}/qr: the certificate's
// verification address as a QR image.
//
//	@Summary		Sertifikanın doğrulama QR'ını al
//	@Description	Sertifikanın doğrulama adresini (verifyUrl) taşıyan QR, PNG. size piksel cinsinden kenar uzunluğudur: 64–1024 dışı ya da sayı olmayan değer varsayılan 256'ya döner. İptal edilmiş sertifikanın QR'ı da gelir (doğrulama sayfası iptali gösterir). Giriş yok: seri numarası okuma hakkıdır. Bilinmeyen seri 404. Bütçe sertifikanın herkese açık rotalarıyla ortak, istemci adresi başına dakikada 120 istek (aşılınca 429 rate_limited, Retry-After). Bugün çağıran istemci yok (site doğrulama sayfası kendi QR'ını üretmez); doğrulama adresinin QR'ını isteyen dış kullanım için açık.
//	@ID				getCertificateQR
//	@Tags			Sertifikalar
//	@Security
//	@Produce		image/png
//	@Param			serial	path		string	true	"Sertifikanın seri numarası"
//	@Param			size	query		int		false	"Kenar uzunluğu, piksel (64–1024)"	default(256)
//	@Success		200	{file}		binary			"PNG görsel"
//	@Failure		404	{object}	openapi.Problem	"Seri numarası bilinmiyor"
//	@Failure		429	{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Router			/certificates/verify/{serial}/qr [get]
func (h *CertificateHandler) QR(c fiber.Ctx) error {
	got, err := h.svc.Verify(c.Context(), c.Params("serial"))
	if err != nil {
		return certError(c, err)
	}
	png, err := qr.PNG(got.VerifyURL, qr.SizeFromQuery(c.Query("size")))
	if err != nil {
		return err
	}
	c.Set(fiber.HeaderContentType, "image/png")
	return c.Send(png)
}

// Mine is GET /v1/certificates/me: the caller's own certificates.
//
//	@Summary		Kendi sertifikalarımı listele
//	@Description	Girişli kişinin kendi sertifikaları, iptal edilmişler dahil: türü (kind: participation ya da award; award'da ödülün ve yarışmanın adı, varsa takım adı), seri numarası, etkinlik (kimlik, ad, düzenleyen ekip ve adı), durum (status: valid ya da revoked), veriliş ve varsa iptal anı, PDF ve doğrulama adresleri ile paylaşım metni (share). İptal edilmiş sertifikada pdfUrl gelmez. Sayfalama yok. Yetki: girişli her kişi, yalnız kendi sertifikaları.
//	@ID				listMyCertificates
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}		certificate.MineCertificate
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Router			/certificates/me [get]
func (h *CertificateHandler) Mine(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	listed, err := h.svc.Mine(c.Context(), p)
	if err != nil {
		return certError(c, err)
	}
	return c.JSON(listed)
}

// ListByEvent is GET /v1/events/{eventId}/certificates: the Event's
// certificates.
//
//	@Summary		Etkinliğin sertifikalarını listele
//	@Description	Etkinliğin bütün katılım sertifikaları, iptal edilmişler dahil (derece sertifikaları: GET /competitions/{id}/certificates): alanın adı ve e-postası, bilet, şablon sürümü ve kaynağı, toplu iş, veriliş ve varsa iptal anı; varsa son postasının durumu (mail). Sayfalama yok. Yetki: certificate:manage (ya da ADMIN, YK grubu) ya da Privileged okuyucu (DK, global:read), düzenleyici ekiplerden birinin Lideri, Ortak düzenleyici kişi ya da Owner team'in (ya da üyeleriyle Ortak düzenleyen ekibin) certificate:issue ya da certificate:revoke taşıyan üyesi. Taslağı göremeyen kişiye taslak etkinlik 404.
//	@ID				listEventCertificates
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{array}		certificate.Certificate
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikalarını okuyamaz"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da kişi göremiyor (taslak)"
//	@Router			/events/{eventId}/certificates [get]
func (h *CertificateHandler) ListByEvent(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	listed, err := h.svc.ListByEvent(c.Context(), p, eventID)
	if err != nil {
		return certError(c, err)
	}
	return c.JSON(listed)
}

// issueBody is a manual issue: the Ticket and, below the rule's threshold,
// why (required there, optional otherwise; docs/certificate-rule.md).
type issueBody struct {
	TicketID      uuid.UUID `json:"ticketId" validate:"required" example:"5f7c2a8e-0000-4000-8000-000000000001"`
	Justification string    `json:"justification" example:"Son oturuma görevli olarak katıldı"`
} //	@name	CertificateIssueRequest

// Issue is POST /v1/events/{eventId}/certificates/issue: a manual issue,
// queued.
//
//	@Summary		Sertifikayı elle ver
//	@Description	Bir biletin sertifikasını elle kuyruğa yazar: 202 ile toplu iş (reason manual); sertifikayı verme işçisi çizer, posta sonra gider. Kuralın eşiğinin altındaki bilet gerekçe (justification) ister (yoksa 400 justification_required), eşiği geçen bilet isteğe bağlı taşır; gerekçe en çok 500 karakter (justification_too_long). Gerekçe, isteyen ve anı elle verilişin denetim kaydıdır. Bilet başka etkinliğin ise 400; iptal edilmiş ya da bekleme listesindeki bilet 404; etkin sertifikası olan bilet kodsuz 409. Taslak etkinlik 409 event_not_published, iptal edilmiş etkinlik 409 event_cancelled. Etkinliğe, ekibine ya da kulübe bağlı yayımlanmış şablon yoksa 404. Yetki: certificate:manage (ya da ADMIN, YK grubu), düzenleyici ekiplerden birinin Lideri, Ortak düzenleyici kişi ya da Owner team'in (ya da üyeleriyle Ortak düzenleyen ekibin) certificate:issue taşıyan üyesi; Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				issueCertificate
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			eventId	path		string					true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		CertificateIssueRequest	true	"Bilet ve gerekirse gerekçe"
//	@Success		202	{object}	certificate.Batch
//	@Failure		400	{object}	openapi.Problem	"eventId (invalid_id) ya da gövde (invalid_body; bozuk ticketId dahil) geçersiz, ticketId yok (ticket_id_required), bilet bu istekte kullanılamaz, ör. başka etkinliğin (ticket_invalid), gerekçe eksik (justification_required) ya da uzun (justification_too_long)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikasını veremez"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik ya da etkin bilet yok, kişi taslağı göremiyor ya da bağlı yayımlanmış şablon yok"
//	@Failure		409	{object}	openapi.Problem	"Biletin etkin sertifikası var (kodsuz), etkinlik taslak (event_not_published) ya da iptal edilmiş (event_cancelled)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/events/{eventId}/certificates/issue [post]
func (h *CertificateHandler) Issue(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	var body issueBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	if body.TicketID == uuid.Nil {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "ticket_id_required")
	}
	created, err := h.svc.QueueManual(c.Context(), p, eventID, body.TicketID, body.Justification)
	if err != nil {
		return certError(c, err)
	}
	return c.Status(fiber.StatusAccepted).JSON(created)
}

// Recompute is POST /v1/events/{eventId}/certificates/recompute: the
// attendance finalization under its older name.
//
//	@Summary		Yoklamayı kapat (eski ad)
//	@Description	POST /events/{eventId}/certificates/finalize ile aynı iş, eski adıyla: etkinliğin yoklamasını kapatır ve kurala uyan biletlerin sertifikalarını tek toplu işte (reason finalization) kuyruğa yazar; 202 ile toplu iş. Etkinlik bittiğinde, tarihsizse ya da son canlı oturumu bittiyse açılır; daha erken kodsuz 409. Yoklama bir kez kapanır: ikincisi kodsuz 409. Kural none ise 400. Taslak etkinlik 409 event_not_published, iptal edilmiş etkinlik 409 event_cancelled. Bağlı yayımlanmış şablon yoksa 404. Yetki: certificate:manage (ya da ADMIN, YK grubu), düzenleyici ekiplerden birinin Lideri, Ortak düzenleyici kişi ya da Owner team'in (ya da üyeleriyle Ortak düzenleyen ekibin) certificate:issue taşıyan üyesi; Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				recomputeEventCertificates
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
//	@Router			/events/{eventId}/certificates/recompute [post]
func (h *CertificateHandler) Recompute(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return badID(c, "eventId")
	}
	issued, err := h.svc.Finalize(c.Context(), p, eventID)
	if err != nil {
		return certError(c, err)
	}
	return c.Status(fiber.StatusAccepted).JSON(issued)
}

// Revoke is POST /v1/certificates/{serial}/revoke: the certificate is
// revoked.
//
//	@Summary		Sertifikayı iptal et
//	@Description	Sertifikayı iptal eder; gövde yok. Doğrulama iptali gösterir (status revoked), PDF 404 olur. Yerine geçecek sertifika kuyrukta bekliyorsa (yeniden verme, düzeltilen sonuç) o iş de iptal edilir. Zaten iptal edilmiş sertifika da 204 alır. Yetki: certificate:manage (ya da ADMIN, YK grubu), sertifikanın etkinliğinin düzenleyici ekiplerinden birinin Lideri, Ortak düzenleyici kişi ya da Owner team'in (ya da üyeleriyle Ortak düzenleyen ekibin) certificate:revoke taşıyan üyesi; etkinlik okunamıyorsa sertifikanın verildiği Owner team'e göre. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				revokeCertificate
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Param			serial	path		string	true	"Sertifikanın seri numarası"
//	@Success		204	"İptal edildi"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Sertifikayı iptal edemez"
//	@Failure		404	{object}	openapi.Problem	"Seri numarası bilinmiyor"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/certificates/{serial}/revoke [post]
func (h *CertificateHandler) Revoke(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	if err := h.svc.Revoke(c.Context(), p, c.Params("serial")); err != nil {
		return certError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}
