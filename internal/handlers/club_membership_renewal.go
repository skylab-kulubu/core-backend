package handlers

import (
	"context"
	"log"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/membership"
)

// ClubMembershipRenewals is the mail that asks last year's members to renew
// (membership.Renewals).
type ClubMembershipRenewals interface {
	Preview(ctx context.Context, p authz.Principal) (membership.Renewal, error)
	Send(ctx context.Context, p authz.Principal, in membership.RenewalRequest) (membership.RenewalSent, bool, error)
}

// ClubMembershipRenewalHandler serves that mail to who manages the
// memberships (docs/club-membership.md "The renewal mail").
type ClubMembershipRenewalHandler struct {
	svc    ClubMembershipRenewals
	logger *log.Logger
}

func NewClubMembershipRenewalHandler(svc ClubMembershipRenewals, logger *log.Logger) *ClubMembershipRenewalHandler {
	return &ClubMembershipRenewalHandler{svc: svc, logger: logger}
}

// membershipRenewalSent is a sending.
type membershipRenewalSent struct {
	SentAt time.Time `json:"sentAt" validate:"required"`
	// People is how many it was sent to, not how many got it: whoever renewed
	// or turned the announcements off before their mail left is counted.
	People int `json:"people" validate:"required" example:"87"`
} //	@name	ClubMembershipRenewalSent

func newMembershipRenewalSent(s membership.RenewalSent) membershipRenewalSent {
	return membershipRenewalSent{SentAt: s.At, People: s.People}
}

// membershipRenewalSkipped are last year's members the mail does not go to.
type membershipRenewalSkipped struct {
	// Renewed have a membership this year.
	Renewed int `json:"renewed" validate:"required" example:"41"`
	// OptedOut turned the announcements off on their account. Who did so
	// without one is known to SkyNotify alone and counts among the recipients.
	OptedOut int `json:"optedOut" validate:"required" example:"3"`
	// Waiting are those whose mail of the last sending has not left yet.
	Waiting int `json:"waiting" validate:"required" example:"0"`
	// Unreachable have a closed account, or an address that is not theirs alone.
	Unreachable int `json:"unreachable" validate:"required" example:"1"`
} //	@name	ClubMembershipRenewalSkipped

// membershipRenewal is the mail as it would be sent now.
type membershipRenewal struct {
	Year         membershipYear `json:"year" validate:"required"`
	PreviousYear membershipYear `json:"previousYear" validate:"required"`
	// Type is the mail's template in SkyNotify, which holds its subject and
	// text. What it says of the year is in year: its label, fee and note.
	Type string `json:"type" validate:"required" example:"club.membership-renewal"`
	// Recipients is how many people it would go to, WithoutAccount how many of
	// them have no account.
	Recipients     int                      `json:"recipients" validate:"required" example:"74"`
	WithoutAccount int                      `json:"withoutAccount" validate:"required" example:"2"`
	Skipped        membershipRenewalSkipped `json:"skipped" validate:"required"`
	// LastSent is absent until the mail is sent for this year.
	LastSent *membershipRenewalSent `json:"lastSent,omitempty"`
} //	@name	ClubMembershipRenewal

// Preview answers GET /v1/memberships/renewal-mail.
//
//	@Summary		Üyelik yenileme postasını önizle
//	@Description	Yenileme postası şimdi gönderilse kaç kişiye gideceği: geçen üyelik yılının bu yıl üye olmamış üyeleri, hesabını açmamış olanlar dahil (withoutAccount). Gitmeyecekler skipped içinde: yenileyen, duyuruları kapatan, son gönderimdeki postası hâlâ sırada olan, ulaşılamayan. Daha önce alan ve yenilemeyen kişi gideceklerin içindedir; lastSent son gönderimin zamanı ve alıcı sayısıdır (ulaşan sayısı değil). Kişi adı ve adres yanıtta yoktur. Posta kendiliğinden gitmez.
//	@Description	Yetki: membership:manage, ADMIN ya da YK; servis hesabı kullanamaz.
//	@ID				previewClubMembershipRenewalMail
//	@Tags			Kulüp üyeliği
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{object}	ClubMembershipRenewal
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Üyelikleri yönetme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Yenileme postası kapalı"
//	@Failure		422	{object}	openapi.Problem	"Bugün bir üyelik yılının içinde değil (membership_renewal_no_year) ya da ondan önce yıl yok (membership_renewal_no_previous_year)"
//	@Failure		503	{object}	openapi.Problem	"Hesapların adresleri şu an okunamadı (membership_unavailable; Retry-After)"
//	@Router			/memberships/renewal-mail [get]
func (h *ClubMembershipRenewalHandler) Preview(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return membershipError(c, err)
	}
	r, err := h.svc.Preview(c.Context(), p)
	if err != nil {
		return membershipError(c, err)
	}
	out := membershipRenewal{
		Year: newMembershipYear(r.Year, membership.YearCurrent), PreviousYear: newMembershipYear(r.Previous, membership.YearPast),
		Type: mail.ClubMembershipRenewalType, Recipients: r.Recipients, WithoutAccount: r.WithoutAccount,
		Skipped: membershipRenewalSkipped{Renewed: r.Renewed, OptedOut: r.OptedOut, Waiting: r.Waiting, Unreachable: r.Unreachable},
	}
	if r.Last != nil {
		last := newMembershipRenewalSent(*r.Last)
		out.LastSent = &last
	}
	return c.JSON(out)
}

// membershipRenewalBody is the sending asked for.
type membershipRenewalBody struct {
	// LastSentAt is lastSent.sentAt of the preview the sender saw, as it came;
	// absent when it had none.
	LastSentAt *time.Time `json:"lastSentAt"`
} //	@name	ClubMembershipRenewalRequest

type membershipRenewalAnswer struct {
	membershipRenewalSent
	// Replayed is true when this Idempotency-Key had sent it before.
	Replayed bool `json:"replayed" validate:"required"`
} //	@name	ClubMembershipRenewalAnswer

// Send answers POST /v1/memberships/renewal-mail.
//
//	@Summary		Üyelik yenileme postasını gönder
//	@Description	Postayı, geçen üyelik yılının bu yıl üye olmamış üyeleri için sıraya koyar. Yıl içinde yeniden gönderilebilir: yenilemeyen kişi her gönderimde bir posta alır. Kişinin yenileyip yenilemediğine ve duyuruları kapatıp kapatmadığına postası çıkarken yeniden bakılır.
//	@Description	Gövdedeki lastSentAt, önizlemede görülen son gönderimdir (lastSent.sentAt). Arada başkası gönderdiyse 409 membership_renewal_already_sent döner (lastSent). Aynı Idempotency-Key yeniden göndermez, ilk yanıtı verir. Gönderen yönetim kaydına yazılır.
//	@Description	Yetki: membership:manage, ADMIN ya da YK; servis hesabı kullanamaz.
//	@ID				sendClubMembershipRenewalMail
//	@Tags			Kulüp üyeliği
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			Idempotency-Key	header		string							false	"İsteğin tekrar anahtarı, en çok 128 karakter"
//	@Param			body			body		ClubMembershipRenewalRequest	true	"Görülen son gönderim"
//	@Success		200				{object}	ClubMembershipRenewalAnswer	"Aynı anahtarla önce gönderilmiş"
//	@Success		202				{object}	ClubMembershipRenewalAnswer
//	@Failure		400				{object}	openapi.Problem	"Gövde geçersiz (invalid_body), Idempotency-Key 128 karakterden uzun (request_key_too_long)"
//	@Failure		401				{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403				{object}	openapi.Problem	"Üyelikleri yönetme yetkisi yok"
//	@Failure		404				{object}	openapi.Problem	"Yenileme postası kapalı"
//	@Failure		409				{object}	openapi.Problem	"Görülenden sonra gönderilmiş (membership_renewal_already_sent, lastSent)"
//	@Failure		413				{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422				{object}	openapi.Problem	"Bugün bir üyelik yılının içinde değil (membership_renewal_no_year), ondan önce yıl yok (membership_renewal_no_previous_year), gidecek kimse yok (membership_renewal_no_recipients)"
//	@Failure		503				{object}	openapi.Problem	"Hesapların adresleri şu an okunamadı (membership_unavailable; Retry-After) ya da yönetim kaydı yazılamadı (audit_unavailable)"
//	@Router			/memberships/renewal-mail [post]
func (h *ClubMembershipRenewalHandler) Send(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return membershipError(c, err)
	}
	var body membershipRenewalBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	sent, replayed, err := h.svc.Send(auditContext(c, p), p, membership.RenewalRequest{SeenLast: body.LastSentAt, RequestKey: c.Get("Idempotency-Key")})
	if err != nil {
		return membershipError(c, err)
	}
	status := fiber.StatusOK
	if !replayed {
		status = fiber.StatusAccepted
		h.logger.Printf(`{"event":"club_membership_renewal_mail","people":%d}`, sent.People)
	}
	return c.Status(status).JSON(membershipRenewalAnswer{membershipRenewalSent: newMembershipRenewalSent(sent), Replayed: replayed})
}
