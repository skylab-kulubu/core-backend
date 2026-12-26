package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
)

// RecipientsResolvePath is where SkyNotify asks, for the recipients a sender
// chose, which are a person and whether the mail may go to each (ADR 0072
// karar 3, docs/news-audience.md "Recipients").
const RecipientsResolvePath = "/v1/audiences/recipients/resolve"

// RecipientsResolveHandler serves POST /v1/audiences/recipients/resolve. Only
// a service account holding commpref.AudienceRole (SkyNotify's) may call it,
// an application permission: a person's token is refused whatever it
// carries.
type RecipientsResolveHandler struct {
	svc *commpref.Recipients
}

// NewRecipientsResolveHandler serves svc. A nil or disabled service answers
// 503.
func NewRecipientsResolveHandler(svc *commpref.Recipients) *RecipientsResolveHandler {
	return &RecipientsResolveHandler{svc: svc}
}

func recipientsResolveError(c fiber.Ctx, err error) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	switch {
	case errors.Is(err, commpref.ErrDisabled):
		// No link can be signed without COMMUNICATION_PREFERENCE_KEY.
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "communication_preferences_unavailable")
	case errors.Is(err, commpref.ErrTeamsUnavailable), errors.Is(err, commpref.ErrAddressDirectoryUnavailable):
		// The error names a status or what failed, never a person.
		obslog.Printf(c.Context(), log.Default(), "recipients resolve: %v", err)
		c.Set(fiber.HeaderRetryAfter, "30")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "recipients_resolve_directory_unavailable")
	case errors.Is(err, commpref.ErrUnknownTeam):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "recipients_resolve_category_unknown")
	case errors.Is(err, commpref.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "recipients_resolve_invalid")
	}
	obslog.Printf(c.Context(), log.Default(), "recipients resolve: %v", err)
	return problemCode(c, fiber.StatusInternalServerError, "Internal Server Error", "internal_error")
}

type recipientsResolveItem struct {
	Email *string `json:"email" example:"ayse@example.com"`
	Sub   *string `json:"sub" format:"uuid" example:"5f7c2a8e-0000-4000-8000-000000000001"`
} //	@name	RecipientsResolveItem

type recipientsResolveBody struct {
	Channel    string                   `json:"channel" validate:"required" enums:"email,push" example:"email"`
	Category   string                   `json:"category" validate:"required" example:"club:duyuru"`
	Recipients *[]recipientsResolveItem `json:"recipients" validate:"required"`
} //	@name	RecipientsResolveRequest

// recipientsResolveRow is recipientsResolveResult as it is sent, for the
// document: matched and yearMember on every recipient, the rest with matched
// true.
type recipientsResolveRow struct {
	Matched bool    `json:"matched"`
	Sub     *string `json:"sub,omitempty" format:"uuid" example:"5f7c2a8e-0000-4000-8000-000000000001"`
	// True when the address asked is the account's verified Primary e-mail, the
	// one its mail goes to; left out otherwise.
	Primary        bool    `json:"primary,omitempty"`
	Member         *bool   `json:"member,omitempty"`
	YearMember     bool    `json:"yearMember"`
	Allowed        bool    `json:"allowed,omitempty"`
	Reason         *string `json:"reason,omitempty" enums:"inactive,opted_out,ambiguous"`
	UnsubscribeURL string  `json:"unsubscribeUrl,omitempty" example:"https://api.example.com/v1/communication-preferences/unsubscribe?t=…"`
	// When the person last turned exactly this category on themselves in the
	// Account Center; left out when they never did.
	TurnedOnAt time.Time `json:"turnedOnAt,omitzero" example:"2026-12-25T09:00:00Z"`
} //	@name	RecipientsResolveResult

// recipientsResolveAnswer is POST /v1/audiences/recipients/resolve's
// answer, for the document.
type recipientsResolveAnswer struct {
	Results []recipientsResolveRow `json:"results"`
} //	@name	RecipientsResolveAnswer

// recipientsResolveResult is one answer: "yearMember" on every one, and
// nothing else with "matched": false for a recipient core does not know;
// "reason" null for an allowed person, as
// tracking/resolve answers it; "sub" and "member" left out for an ambiguous
// address and "unsubscribeUrl" for a person the mail may not go to and for a
// push; "turnedOnAt" only for a person who turned the category on themselves;
// "primary" only when true.
type recipientsResolveResult struct {
	Matched        bool
	Sub            *string
	Primary        bool
	Member         *bool
	YearMember     bool
	Allowed        bool
	Reason         *string
	UnsubscribeURL string
	TurnedOnAt     time.Time
}

func (r recipientsResolveResult) MarshalJSON() ([]byte, error) {
	if !r.Matched {
		return json.Marshal(struct {
			Matched    bool `json:"matched"`
			YearMember bool `json:"yearMember"`
		}{false, r.YearMember})
	}
	return json.Marshal(struct {
		Matched        bool      `json:"matched"`
		Sub            *string   `json:"sub,omitempty"`
		Primary        bool      `json:"primary,omitempty"`
		Member         *bool     `json:"member,omitempty"`
		YearMember     bool      `json:"yearMember"`
		Allowed        bool      `json:"allowed"`
		Reason         *string   `json:"reason"`
		UnsubscribeURL string    `json:"unsubscribeUrl,omitempty"`
		TurnedOnAt     time.Time `json:"turnedOnAt,omitzero"`
	}{r.Matched, r.Sub, r.Primary, r.Member, r.YearMember, r.Allowed, r.Reason, r.UnsubscribeURL, r.TurnedOnAt})
}

// Resolve is POST /v1/audiences/recipients/resolve
// {"channel":"email","category":"club:duyuru"|"team:<groupId>:haber"|…, or
// {"channel":"push","category":"event:updates"|"event:reminders"|"event:messages",
// "recipients":[{"email":…}|{"sub":…}, 1–1000, each once]} → {"results":
// [{"matched":false,"yearMember"} | {"matched":true,"sub","primary","member",
// "yearMember","allowed","reason","unsubscribeUrl","turnedOnAt"}]}, in the order asked.
//
//	@Summary		Seçilen alıcıları çöz
//	@Description	SkyNotify, göndericinin seçtiği alıcılardan hangilerinin core'un tanıdığı bir kişi olduğunu ve e-postanın her birine gidip gidemeyeceğini sorar. recipients 1–1000 öğe, her biri ya email ya sub (küçük harfli UUID); category club:duyuru, team:<groupId>:haber gibi. channel push yalnız etkinlik bildirimlerini alır (category event:updates, event:reminders ya da event:messages); izinli kişide unsubscribeUrl yoktur. Yanıt sorulan sırayla: her alıcıda matched ve yearMember; tanınmayan alıcıda başka alan yok; tanınan kişide, sorulan adres hesabın doğrulanmış asıl adresiyse, primary true, ayrıca member (kulüp üyesi: bir ekibin, alt ekibin, lider grubunun ya da yönetimin üyesi; yalnız /UYELER kökünde duran, kendi kaydolmuş hesap değildir; en çok 5, Keycloak yanıt vermezken 15 dakika eski), allowed, izinliyse reason null ve unsubscribeUrl (abonelikten çıkış bağlantısı) ile, bu kategoriyi Hesap Merkezi'nde kendisi açtıysa, turnedOnAt (son açtığı zaman), değilse reason inactive (hesap kapalı ya da siliniyor), opted_out (kanal ya da kategori kapalı) ya da ambiguous (adres birden çok hesabın doğrulanmış adresi; sub ve member yok). yearMember, alıcının bugünün üyelik yılının üyesi olup olmadığıdır ve her soruda veritabanından okunur: kişinin o yılki kaydı geçerliyse ya da sorulan adres hesabı henüz olmayan bir üyenin kaydındaysa true (bu yüzden matched false iken de true olabilir); belirsiz adreste, bugün hiçbir üyelik yılında değilken ve üyelik yılı kapalıyken false. member ile yearMember birbirinden bağımsızdır, ikisi de allowed'ı değiştirmez. Yetki: audience:read taşıyan servis hesabı (SkyNotify). İstemci (azp) başına dakikada 600 istek; aşılınca 429 recipients_resolve_rate_limited. Kişinin token'ı rolü taşısa da 403 alır.
//	@ID				resolveRecipients
//	@Tags			Duyuru alıcıları
//	@Security		keycloakApp[audience:read]
//	@x-badges		[{"name":"Uygulama izni (yalnız servis hesabı)"}]
//	@Accept			json
//	@Produce		json
//	@Param			body	body		recipientsResolveBody	true	"Kanal, kategori ve alıcılar"
//	@Success		200		{object}	recipientsResolveAnswer
//	@Failure		400		{object}	openapi.Problem			"Gövde, kanal, kategori ya da alıcı geçersiz (recipients_resolve_invalid) ya da kategorinin ekibi bilinmiyor (recipients_resolve_category_unknown)"
//	@Failure		401		{object}	openapi.Problem			"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem			"Servis hesabı değil (recipients_resolve_service_only) ya da audience:read yok (recipients_resolve_role_missing)"
//	@Failure		413		{object}	openapi.Problem			"Gövde 1 MiB'den büyük (body_too_large, max)"
//	@Failure		429		{object}	openapi.Problem			"İstemci başına bütçe aşıldı (recipients_resolve_rate_limited; maxRequests, windowSeconds, retryAfterSeconds)"
//	@Failure		503		{object}	openapi.Problem			"Duyuru tercihleri kapalı (communication_preferences_unavailable) ya da kişi ya da adres dizini cevap vermiyor (recipients_resolve_directory_unavailable)"
//	@Router			/audiences/recipients/resolve [post]
func (h *RecipientsResolveHandler) Resolve(c fiber.Ctx) error {
	ident, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
	if !ok {
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	}
	// A person's token is refused whatever it carries; a service account
	// needs the role.
	if !ident.ServiceAccount {
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "recipients_resolve_service_only")
	}
	if !slices.Contains(ident.Roles, commpref.AudienceRole) {
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "recipients_resolve_role_missing")
	}
	if !h.svc.Enabled() {
		return recipientsResolveError(c, commpref.ErrDisabled)
	}
	var body recipientsResolveBody
	decoder := json.NewDecoder(bytes.NewReader(c.Body()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || body.Recipients == nil {
		return recipientsResolveError(c, commpref.ErrInvalid)
	}
	category, channel, err := commpref.ParseSwitch(body.Category, body.Channel)
	if err != nil {
		return recipientsResolveError(c, err)
	}
	items := *body.Recipients
	if len(items) == 0 || len(items) > commpref.MaxRecipients {
		return recipientsResolveError(c, commpref.ErrInvalid)
	}
	queries := make([]commpref.RecipientQuery, 0, len(items))
	for _, item := range items {
		switch {
		case item.Email != nil && item.Sub == nil:
			queries = append(queries, commpref.RecipientQuery{Email: *item.Email})
		case item.Sub != nil && item.Email == nil:
			// Keycloak subjects are lower-case hyphenated UUIDs; another
			// spelling is refused, not matched.
			parsed, err := uuid.Parse(*item.Sub)
			if err != nil || parsed.String() != *item.Sub || parsed == uuid.Nil {
				return recipientsResolveError(c, commpref.ErrInvalid)
			}
			queries = append(queries, commpref.RecipientQuery{Sub: parsed})
		default:
			return recipientsResolveError(c, commpref.ErrInvalid)
		}
	}
	decisions, err := h.svc.Resolve(c.Context(), channel, category, queries)
	if err != nil {
		return recipientsResolveError(c, err)
	}
	results := make([]recipientsResolveResult, 0, len(decisions))
	counts := map[commpref.RecipientReason]int{}
	matched, allowed, yearMembers := 0, 0, 0
	for _, d := range decisions {
		if d.YearMember {
			yearMembers++
		}
		if !d.Matched {
			results = append(results, recipientsResolveResult{YearMember: d.YearMember})
			continue
		}
		matched++
		r := recipientsResolveResult{Matched: true, Primary: d.Primary, YearMember: d.YearMember, Allowed: d.Allowed}
		if d.Sub != uuid.Nil {
			sub := d.Sub.String()
			member := d.Member
			r.Sub, r.Member = &sub, &member
		}
		if d.Allowed {
			allowed++
			r.UnsubscribeURL, r.TurnedOnAt = d.UnsubscribeURL, d.TurnedOnAt
		} else {
			reason := string(d.Reason)
			r.Reason = &reason
			counts[d.Reason]++
		}
		results = append(results, r)
	}
	// Counts only: never an address, a subject or a link.
	obslog.Printf(c.Context(), log.Default(), `{"event":"recipients_resolve","client":%q,"scope":%q,"kind":%q,"asked":%d,"matched":%d,"allowed":%d,"inactive":%d,"opted_out":%d,"ambiguous":%d,"year_members":%d}`,
		ident.Client, category.Scope, category.Kind, len(decisions), matched, allowed,
		counts[commpref.RecipientInactive], counts[commpref.RecipientOptedOut], counts[commpref.RecipientAmbiguous], yearMembers)
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(fiber.Map{"results": results})
}
