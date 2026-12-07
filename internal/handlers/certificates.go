package handlers

import (
	"errors"
	"log"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/qr"
)

type CertificateHandler struct {
	svc certificate.Service
}

func NewCertificateHandler(svc certificate.Service) *CertificateHandler {
	return &CertificateHandler{svc: svc}
}

func certError(c fiber.Ctx, err error) error {
	if handled, problemErr := linkProblem(c, err); handled {
		return problemErr
	}
	// A template's layout, asset or rendering refused, with what to change
	// (docs/certificate-template-errors.md).
	var refused *certificate.InvalidError
	var unavailable *certificate.UnavailableError
	var eventTemplateExists *certificate.EventTemplateExistsError
	var fontExists *certificate.FontExistsError
	switch {
	case errors.As(err, &fontExists):
		return problemWithFields(c, fiber.StatusConflict, "Conflict", "Conflict", certificate.CodeFontExists,
			fiber.Map{"fontId": fontExists.FontID})
	case errors.As(err, &eventTemplateExists):
		return problemWithFields(c, fiber.StatusConflict, "Conflict", "Conflict", certificate.CodeTemplateEventExists,
			fiber.Map{"templateId": eventTemplateExists.TemplateID})
	case errors.Is(err, fiber.ErrUnauthorized):
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	case errors.Is(err, certificate.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, certificate.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, certificate.ErrConflict):
		return problemCode(c, fiber.StatusConflict, "Conflict", eventStatusCode(err))
	case errors.Is(err, certificate.ErrResendTooSoon):
		return problemCode(c, fiber.StatusTooManyRequests, "Too Many Requests", "resend_too_soon")
	case errors.Is(err, certificate.ErrJustificationRequired):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "justification_required")
	case errors.Is(err, certificate.ErrJustificationTooLong):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "justification_too_long")
	case errors.As(err, &unavailable):
		log.Printf("certificate unavailable: %s %s: %v", c.Method(), loggedPath(c.Path()), err)
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", unavailable.Code)
	case errors.As(err, &refused):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", refused.Code)
	case errors.Is(err, certificate.ErrInvalid):
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	default:
		return err
	}
}

// Verify is GET /v1/certificates/verify/{serial}: a certificate's public
// verification.
//
//	@Summary		Sertifikayı doğrula (kullanımdan kalktı)
//	@Description	Kullanımdan kalktı; GET /public/certificates/{serial} ile aynı yanıtı döndürür.
//	@Description
//	@Description	Yetki: gerekmez; seri numarasını bilen okur. İstemci adresi başına dakikada 120 istek, sertifikanın herkese açık uçlarıyla ortak sayılır.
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
//	@Description	Sertifikayı doğrular: seri numarası, alanın adı, etkinlik, düzenleyen ekip (organizerName), verildiği andaki ortak düzenleyen ekipler (coOrganizerNames), durum (status: valid ya da revoked), doğrulama ve PDF adresleri, veriliş ve varsa iptal anı. Varsa yoklama özeti de gelir (attendance: attended, total, programMinutes). İptal edilmiş sertifikada pdfUrl gelmez; alanın e-postası hiç gelmez.
//	@Description
//	@Description	Yetki: gerekmez; seri numarasını bilen okur. İstemci adresi başına dakikada 120 istek, sertifikanın herkese açık uçlarıyla ortak sayılır.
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
//	@Description	Sertifika verildiğinde çizilip saklanan PDF dosyasını döndürür; dosya her istekte yeniden çizilmez. İptal edilmiş sertifikanın PDF'i gelmez.
//	@Description
//	@Description	Yetki: gerekmez; seri numarasını bilen okur. İstemci adresi başına dakikada 120 istek, sertifikanın herkese açık uçlarıyla ortak sayılır.
//	@ID				getCertificatePDF
//	@Tags			Sertifikalar
//	@Security
//	@Produce		application/pdf
//	@Param			serial	path		string	true	"Sertifikanın seri numarası"
//	@Success		200	{file}		binary			"PDF sertifika"
//	@Failure		404	{object}	openapi.Problem	"Seri numarası bilinmiyor ya da sertifika iptal edilmiş"
//	@Failure		429	{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Failure		503	{object}	openapi.Problem	"Sertifika dosyaları bu ortamda kullanılamıyor (certificate_storage_unavailable)"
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
//	@Description	Sertifikanın doğrulama adresini (verifyUrl) taşıyan QR görselini PNG olarak döndürür. size kenar uzunluğudur; 64–1024 dışındaki ya da sayı olmayan değer yerine 256 kullanılır. İptal edilmiş sertifikanın QR'ı da gelir; doğrulama iptali gösterir.
//	@Description
//	@Description	Yetki: gerekmez; seri numarasını bilen okur. İstemci adresi başına dakikada 120 istek, sertifikanın herkese açık uçlarıyla ortak sayılır.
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
//	@Summary		Kendi sertifikalarını listele
//	@Description	Çağıran kişinin iptal edilmişler dahil bütün sertifikalarını döndürür: seri numarası, etkinlik (kimlik, ad, düzenleyen ekip), durum (status: valid ya da revoked), veriliş ve varsa iptal anı, PDF ve doğrulama adresleri, paylaşım metni (share). İptal edilmiş sertifikada pdfUrl gelmez. Sayfalama yoktur.
//	@Description
//	@Description	Yetki: kişi token'ı; ek rol gerekmez, yalnız kendi sertifikaları için.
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
//	@Description	Etkinliğin iptal edilmişler dahil bütün sertifikalarını döndürür: alanın adı ve e-postası, bilet, şablon sürümü ve kaynağı, parti, veriliş ve varsa iptal anı; varsa son e-postasının durumu (mail). Sayfalama yoktur.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; DK grubu ya da global:read rolü (yalnız okur); etkinliğin düzenleyen ekiplerinden birinin lideri ya da ortak düzenleyen kişi; sahip ekibin ya da ortak düzenleyen ekibin certificate:issue ya da certificate:revoke rolü olan üyesi.
//	@ID				listEventCertificates
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			eventId	path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Success		200	{array}		certificate.Certificate
//	@Failure		400	{object}	openapi.Problem	"eventId geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikalarını okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik yok ya da kişi göremiyor (taslak)"
//	@Router			/events/{eventId}/certificates [get]
func (h *CertificateHandler) ListByEvent(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	listed, err := h.svc.ListByEvent(c.Context(), p, eventID)
	if err != nil {
		return certError(c, err)
	}
	return c.JSON(listed)
}

// issueBody is a manual issue: the Ticket and, below the rule's threshold,
// why (required there, optional otherwise).
type issueBody struct {
	// The Ticket the certificate is issued for.
	TicketID uuid.UUID `json:"ticketId" validate:"required" example:"5f7c2a8e-0000-4000-8000-000000000001"`
	// Why the certificate is issued: required when the Ticket is below the
	// rule's attendance threshold, optional otherwise; at most 500
	// characters.
	Justification string `json:"justification" example:"Son oturuma görevli olarak katıldı"`
} //	@name	CertificateIssueRequest

// Issue is POST /v1/events/{eventId}/certificates/issue: a manual issue,
// queued.
//
//	@Summary		Sertifikayı elle ver
//	@Description	Bir biletin sertifikasını elle verir: sertifika kuyruğa yazılır ve 202 ile parti döner (reason: manual); sertifika arka planda çizilir, e-postası sonra gider. Yoklama eşiğinin altındaki bilet için gerekçe (justification) zorunludur, eşiği geçen bilette isteğe bağlıdır; en çok 500 karakter. Bilet etkin olmalı ve etkin sertifikası bulunmamalı; etkinliğin, ekibinin ya da kulübün yayımlanmış bir sertifika şablonu olmalı.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; etkinliğin düzenleyen ekiplerinden birinin lideri ya da ortak düzenleyen kişi; sahip ekibin ya da ortak düzenleyen ekibin certificate:issue rolü olan üyesi.
//	@ID				issueCertificate
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			eventId	path		string					true	"Etkinlik kimliği"	format(uuid)
//	@Param			body	body		CertificateIssueRequest	true	"Bilet ve gerekirse gerekçe"
//	@Success		202	{object}	certificate.Batch
//	@Failure		400	{object}	openapi.Problem	"eventId, gövde ya da ticketId geçersiz, bilet başka etkinliğin, gerekçe eksik (justification_required) ya da uzun (justification_too_long)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikasını verme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Etkinlik ya da etkin bilet yok, kişi taslağı göremiyor ya da etkinliğin kullanabileceği yayımlanmış şablon yok"
//	@Failure		409	{object}	openapi.Problem	"Biletin etkin sertifikası var (kodsuz), etkinlik taslak (event_not_published) ya da iptal edilmiş (event_cancelled)"
//	@Router			/events/{eventId}/certificates/issue [post]
func (h *CertificateHandler) Issue(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	var body issueBody
	if err := c.Bind().Body(&body); err != nil || body.TicketID == uuid.Nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Summary		Yoklamayı kapat (kullanımdan kalktı)
//	@Description	Kullanımdan kalktı; POST /events/{eventId}/certificates/finalize ile aynı işi yapar ve aynı yanıtı döndürür.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; etkinliğin düzenleyen ekiplerinden birinin lideri ya da ortak düzenleyen kişi; sahip ekibin ya da ortak düzenleyen ekibin certificate:issue rolü olan üyesi.
//	@ID				recomputeEventCertificates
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
//	@Router			/events/{eventId}/certificates/recompute [post]
func (h *CertificateHandler) Recompute(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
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
//	@Description	Sertifikayı iptal eder; istek gövdesi yoktur. İptalden sonra doğrulama status: revoked gösterir, PDF artık gelmez. Zaten iptal edilmiş sertifika için de 204 döner.
//	@Description
//	@Description	Yetki: certificate:manage rolü, ADMIN ya da YK grubu; sertifikanın etkinliğini düzenleyen ekiplerden birinin lideri ya da ortak düzenleyen kişi; sahip ekibin ya da ortak düzenleyen ekibin certificate:revoke rolü olan üyesi. Etkinlik artık okunamıyorsa sertifikanın verildiği sahip ekibe bakılır.
//	@ID				revokeCertificate
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Param			serial	path		string	true	"Sertifikanın seri numarası"
//	@Success		204	"İptal edildi"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Sertifikayı iptal etme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Seri numarası bilinmiyor"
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
