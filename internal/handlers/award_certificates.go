package handlers

import (
	"strconv"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

// IssueAwards is POST /v1/competitions/{id}/results/{version}/certificates:
// the Award certificates of the published version are queued.
//
//	@Summary		Derece sertifikalarını ver
//	@Description	Yarışmanın ilan edilmiş son sonucundaki ödüllerin sertifikalarını kuyruğa yazar; gövde yok. Ödülü alan yarışmacının, takımda her üyenin, biletine ödül başına bir sertifika; her ödül bir toplu iş (reason award). Yanıt 202: queued kuyruğa yazılan, pending zaten bekleyen, unchanged değişmeyen, revoked bu sonuçta ödülü kalmadığı için iptal edilen, withoutRecipient etkin bileti, adı ya da adresi olmayan, revokedByHand elle iptal edildiği için yeniden verilmeyen, mailsQueued yeniden gönderilen başarısız posta. İstek tekrarlanabilir: yalnız eksik, başarısız ya da değişen sertifika verilir; ödülü, derecesi, takım adı ya da kişinin adı değişen sertifika yenisi hazır olunca iptal edilir. Daha sonra yeni sürüm ilan edilirse core aynı işi kendiliğinden yapar. Şablon sırası: ödülün, yarışmanın, etkinliğin, Owner team'in, kulübün; ödülün adını (awardTitle) basmayan şablon atlanır. Yetki etkinliğin sertifikasını verme yetkisidir: certificate:manage (ya da ADMIN, YK grubu), düzenleyici ekiplerden birinin Lideri, Ortak düzenleyici kişi ya da Owner team'in (ya da üyeleriyle Ortak düzenleyen ekibin) certificate:issue taşıyan üyesi; Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				issueAwardCertificates
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id		path		string	true	"Yarışma kimliği"	format(uuid)
//	@Param			version	path		int		true	"İlan edilmiş son sürüm"
//	@Success		202		{object}	certificate.AwardIssue
//	@Failure		400		{object}	openapi.Problem	"id ya da version geçersiz (invalid_id, param)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliğin sertifikasını veremez"
//	@Failure		404		{object}	openapi.Problem	"Yarışma ya da sürüm yok, yarışma arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		409		{object}	openapi.Problem	"Daha yeni bir sürüm ilan edilmiş (result_outdated), yarışma iptal edilmiş (competition_status), etkinlik taslak (event_not_published) ya da iptal edilmiş (event_cancelled)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503		{object}	openapi.Problem	"Sertifika kuyruğu kurulu değil (certificate_queue_unavailable)"
//	@Router			/competitions/{id}/results/{version}/certificates [post]
func (h *CertificateHandler) IssueAwards(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	version, err := strconv.ParseInt(c.Params("version"), 10, 32)
	if err != nil || version < 1 {
		return badID(c, "version")
	}
	result, err := h.svc.IssueAwards(c.Context(), p, id, int(version))
	if err != nil {
		return certError(c, err)
	}
	return c.Status(fiber.StatusAccepted).JSON(result)
}

// AwardCertificates is GET /v1/competitions/{id}/certificates: the state of
// the Competition's Award certificates.
//
//	@Summary		Yarışmanın derece sertifikalarını al
//	@Description	Yarışmanın derece sertifikaları: ilan edilmiş son sürüm (latestVersion) ve sertifikaların dayandığı sürüm (issuedVersion; ikisi ayrıysa core kısa sürede yenisine geçirir), kişinin sertifika verip veremeyeceği (canIssue), postaların açık olup olmadığı (mailOn; kapalıyken posta kuyrukta award_mail_off koduyla bekler), arşivde olmayan her ödülün şimdi kullanacağı şablon (source: award, competition, event, ownerTeam ya da clubDefault), toplu işler (en yenisi önce) ve iptal edilmişler dahil sertifikalar, son postalarıyla. E-posta adresi gelmez. Sayfalama yok. Yetki etkinliğin sertifikalarını okuma yetkisidir: certificate:manage (ya da ADMIN, YK grubu) ya da Privileged okuyucu (DK, global:read), düzenleyici ekiplerden birinin Lideri, Ortak düzenleyici kişi ya da Owner team'in (ya da üyeleriyle Ortak düzenleyen ekibin) certificate:issue ya da certificate:revoke taşıyan üyesi.
//	@ID				getCompetitionCertificates
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Yarışma kimliği"	format(uuid)
//	@Success		200	{object}	certificate.AwardCertificates
//	@Failure		400	{object}	openapi.Problem	"id geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Etkinliğin sertifikalarını okuyamaz"
//	@Failure		404	{object}	openapi.Problem	"Yarışma yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		503	{object}	openapi.Problem	"Sertifika kuyruğu kurulu değil (certificate_queue_unavailable)"
//	@Router			/competitions/{id}/certificates [get]
func (h *CertificateHandler) AwardCertificates(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	result, err := h.svc.AwardCertificates(c.Context(), p, id)
	if err != nil {
		return certError(c, err)
	}
	return c.JSON(result)
}

// PreviewAward is GET
// /v1/competitions/{id}/awards/{awardId}/certificate-preview: the Award's
// certificate drawn with sample data.
//
//	@Summary		Derece sertifikasını önizle
//	@Description	Ödülün sertifikasını, şimdi kullanacağı şablonun yayımlanmış son sürümü ve örnek verilerle (Örnek Katılımcı, ödülün ve yarışmanın adı, 1. derece, Örnek Takım, seri ÖRNEK-2026) PDF olarak çizer; hiçbir şey saklanmaz. Şablon ya da varlığı çizilemiyorsa 400 ve nedenin kodu (docs/certificate-template-errors.md). Yetki: sertifika çalışma alanını okuyabilen (certificate:manage ya da ADMIN, YK grubu, Privileged okuyucu DK ya da global:read, düzenleyici ekiplerden birinin Lideri, Ortak düzenleyici kişi, düzenleyici ekipte certificate:issue, certificate:revoke, certificate:template:manage ya da certificate:binding:manage taşıyan üye) ya da etkinliği düzenleyebilen.
//	@ID				previewAwardCertificate
//	@Tags			Sertifikalar
//	@Security		keycloak
//	@Produce		application/pdf
//	@Param			id		path		string	true	"Yarışma kimliği"	format(uuid)
//	@Param			awardId	path		string	true	"Ödül kimliği"		format(uuid)
//	@Success		200		{file}		binary			"Örnek PDF sertifika"
//	@Failure		400		{object}	openapi.Problem	"id ya da awardId geçersiz (invalid_id, param) ya da şablon çizilemiyor (code nedeni söyler)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliğin şablonlarını okuyamaz"
//	@Failure		404		{object}	openapi.Problem	"Yarışma ya da ödül yok, arşivde ya da kişi etkinliği göremiyor (taslak)"
//	@Failure		503		{object}	openapi.Problem	"Çizici ya da pdf-tools yok veya cevap vermiyor (renderer_unavailable, pdf_tools_unavailable)"
//	@Router			/competitions/{id}/awards/{awardId}/certificate-preview [get]
func (h *CertificateHandler) PreviewAward(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return certError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	awardID, err := uuid.Parse(c.Params("awardId"))
	if err != nil {
		return badID(c, "awardId")
	}
	pdf, err := h.svc.PreviewAward(c.Context(), p, id, awardID)
	if err != nil {
		return certError(c, err)
	}
	c.Set(fiber.HeaderContentType, "application/pdf")
	return c.Send(pdf)
}
