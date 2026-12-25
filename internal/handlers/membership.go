package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/membership"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/teamaudit"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// Memberships are the yearly club memberships (docs/club-membership.md).
type Memberships interface {
	Years(ctx context.Context, p authz.Principal) ([]membership.YearSummary, error)
	SetYear(ctx context.Context, p authz.Principal, seasonID uuid.UUID, in membership.YearSettings) (membership.Year, membership.YearState, error)
	List(ctx context.Context, p authz.Principal, q membership.ListQuery) (membership.ListPage, error)
	People(ctx context.Context, p authz.Principal, query string) ([]membership.Person, error)
	Record(ctx context.Context, p authz.Principal, in membership.Entry) (membership.Membership, bool, error)
	Cancel(ctx context.Context, p authz.Principal, id uuid.UUID) (membership.Membership, error)
	Of(ctx context.Context, p authz.Principal, userID uuid.UUID) (membership.PersonRecords, error)
	Mine(ctx context.Context, p authz.Principal) (membership.Mine, error)
}

// MembershipHandler serves the desk that takes the payments, those who
// manage the years, and a person's own membership.
type MembershipHandler struct {
	svc    Memberships
	logger *log.Logger
}

func NewMembershipHandler(svc Memberships, logger *log.Logger) *MembershipHandler {
	return &MembershipHandler{svc: svc, logger: logger}
}

// membershipYear is a year as it is set.
type membershipYear struct {
	SeasonID uuid.UUID `json:"seasonId" validate:"required"`
	// Label is the year's name on screen.
	Label string `json:"label" validate:"required" example:"2026–2027"`
	// StartsOn and EndsOn are the first and the last day, in Istanbul.
	StartsOn string `json:"startsOn" validate:"required" format:"date" example:"2026-10-01"`
	EndsOn   string `json:"endsOn" validate:"required" format:"date" example:"2027-09-30"`
	FeeKurus int    `json:"feeKurus" validate:"required" example:"2000"`
	// PaymentNote tells how to pay.
	PaymentNote string               `json:"paymentNote,omitempty"`
	State       membership.YearState `json:"state" validate:"required" enums:"upcoming,current,past"`
} //	@name	ClubMembershipYear

func newMembershipYear(y membership.Year, state membership.YearState) membershipYear {
	return membershipYear{SeasonID: y.SeasonID, Label: y.Label(), StartsOn: string(y.StartsOn), EndsOn: string(y.EndsOn),
		FeeKurus: y.FeeKurus, PaymentNote: y.PaymentNote, State: state}
}

// membershipActor is an account that took a payment, recorded or cancelled
// one; absent once it is erased.
type membershipActor struct {
	ID   uuid.UUID `json:"id" validate:"required"`
	Name string    `json:"name" validate:"required"`
} //	@name	ClubMembershipActor

func newMembershipActor(a *membership.Actor) *membershipActor {
	if a == nil {
		return nil
	}
	return &membershipActor{ID: a.ID, Name: a.Name}
}

// membershipReceiver is what one account took in a year.
type membershipReceiver struct {
	// Receiver is absent for the erased accounts together.
	Receiver    *membershipActor `json:"receiver,omitempty"`
	Payments    int              `json:"payments" validate:"required"`
	AmountKurus int64            `json:"amountKurus" validate:"required"`
} //	@name	ClubMembershipReceiver

// membershipYearSummary is a year with its numbers.
type membershipYearSummary struct {
	membershipYear
	// Members are the records that stand, those without an account and the
	// duplicates included.
	Members    int `json:"members" validate:"required"`
	Unlinked   int `json:"unlinked" validate:"required"`
	Duplicates int `json:"duplicates" validate:"required"`
	Cancelled  int `json:"cancelled" validate:"required"`
	// AmountKurus is the money of the records not cancelled, an erased
	// person's included.
	AmountKurus int64                `json:"amountKurus" validate:"required"`
	Receivers   []membershipReceiver `json:"receivers" validate:"required"`
} //	@name	ClubMembershipYearSummary

// clubMembership is one record: a payment and the person it was for.
type clubMembership struct {
	ID       uuid.UUID        `json:"id" validate:"required"`
	SeasonID uuid.UUID        `json:"seasonId" validate:"required"`
	State    membership.State `json:"state" validate:"required" enums:"active,unlinked,duplicate,cancelled,erased"`
	// UserID is absent for a person without an account.
	UserID *uuid.UUID `json:"userId,omitempty"`
	Name   string     `json:"name,omitempty"`
	// Email is masked for an account. A person without one has what was typed
	// at the desk, whole for who may record, to be checked.
	Email       string            `json:"email,omitempty" example:"a***@example.com"`
	AmountKurus int               `json:"amountKurus" validate:"required" example:"2000"`
	Method      membership.Method `json:"method" validate:"required" enums:"cash,transfer"`
	ReceivedBy  *membershipActor  `json:"receivedBy,omitempty"`
	ReceivedOn  string            `json:"receivedOn" validate:"required" format:"date"`
	RecordedBy  *membershipActor  `json:"recordedBy,omitempty"`
	RecordedAt  time.Time         `json:"recordedAt" validate:"required"`
	CancelledAt *time.Time        `json:"cancelledAt,omitempty"`
	CancelledBy *membershipActor  `json:"cancelledBy,omitempty"`
	// DuplicateOf is the record this one repeats (state duplicate).
	DuplicateOf *uuid.UUID `json:"duplicateOf,omitempty"`
} //	@name	ClubMembership

func newClubMembership(m membership.Membership) clubMembership {
	email := m.Email
	if m.UserID != nil && email != "" {
		email = identity.MaskEmail(email)
	}
	return clubMembership{
		ID: m.ID, SeasonID: m.SeasonID, State: m.State, UserID: m.UserID, Name: m.Name, Email: email,
		AmountKurus: m.AmountKurus, Method: m.Method, ReceivedBy: newMembershipActor(m.ReceivedBy), ReceivedOn: string(m.ReceivedOn),
		RecordedBy: newMembershipActor(m.RecordedBy), RecordedAt: m.RecordedAt,
		CancelledAt: m.CancelledAt, CancelledBy: newMembershipActor(m.CancelledBy), DuplicateOf: m.DuplicateOf,
	}
}

// Years answers GET /v1/memberships/years.
//
//	@Summary		Üyelik yılları ve sayıları
//	@Description	Ayarlanmış yıllar, en yeni önce: tarihler, ücret, ödeme notu, durum ve sayılar. members iptal edilmemiş kayıtlardır; hesabı olmayanlar ve çift kayıtlar içindedir. amountKurus iptal edilmeyen kayıtların tutarı, receivers aynı tutarın parayı alana göre dağılımıdır. Başlamamış yıl (state upcoming) yalnız yılı ayarlayabilene (membership.manage) gelir. Yetki: membership:record, membership:manage, ADMIN ya da YK; Privileged okuyucu (DK) okur.
//	@ID				listClubMembershipYears
//	@Tags			Kulüp üyeliği
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}		ClubMembershipYearSummary
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Üyelikleri okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"CLUB_MEMBERSHIP kapalı"
//	@Router			/memberships/years [get]
func (h *MembershipHandler) Years(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return membershipError(c, err)
	}
	years, err := h.svc.Years(c.Context(), p)
	if err != nil {
		return membershipError(c, err)
	}
	out := make([]membershipYearSummary, 0, len(years))
	for _, y := range years {
		receivers := make([]membershipReceiver, 0, len(y.Receivers))
		for _, r := range y.Receivers {
			receivers = append(receivers, membershipReceiver{Receiver: newMembershipActor(r.Receiver), Payments: r.Payments, AmountKurus: r.AmountKurus})
		}
		out = append(out, membershipYearSummary{membershipYear: newMembershipYear(y.Year, y.State), Members: y.Members,
			Unlinked: y.Unlinked, Duplicates: y.Duplicates, Cancelled: y.Cancelled, AmountKurus: y.AmountKurus, Receivers: receivers})
	}
	return c.JSON(out)
}

type membershipYearBody struct {
	StartsOn string `json:"startsOn" validate:"required" format:"date" example:"2026-10-01"`
	EndsOn   string `json:"endsOn" validate:"required" format:"date" example:"2027-09-30"`
	// FeeKurus is the fee in kuruş: 2000 is 20 TL.
	FeeKurus int `json:"feeKurus" validate:"required" minimum:"1" example:"2000"`
	// PaymentNote tells members how to pay, in plain text.
	PaymentNote string `json:"paymentNote,omitempty" maxLength:"300"`
} //	@name	ClubMembershipYearRequest

// SetYear answers PUT /v1/seasons/{id}/membership.
//
//	@Summary		Dönemin üyelik yılını ayarla
//	@Description	Yılın ilk ve son gününü, ücretini ve nasıl ödeneceğini yazar. Yıl önceden hazırlanabilir; ilk gününe kadar kimse o yıla yazılamaz. Ücret değişince eski kayıtların tutarı değişmez. Bitmiş yıl değişmez, kaydı olan yılın ilk günü ileri alınamaz, iki yıl aynı günü paylaşamaz. paymentNote üyelere gösterilir. Ekip denetim kaydına yazılır; kayıt açılamazsa 503 audit_unavailable ve hiçbir şey değişmez. Yetki: membership:manage, ADMIN ya da YK.
//	@ID				setClubMembershipYear
//	@Tags			Kulüp üyeliği
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Dönem kimliği"	format(uuid)
//	@Param			body	body		ClubMembershipYearRequest	true	"Yılın ayarı"
//	@Success		200		{object}	ClubMembershipYear
//	@Failure		400		{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz, bir alan yazılamaz (membership_invalid; field, reason)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yılı ayarlama yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Dönem yok ya da arşivde, ya da CLUB_MEMBERSHIP kapalı"
//	@Failure		409		{object}	openapi.Problem	"Yıl bitmiş (membership_year_closed), kaydı olan yıl daha geç başlatılıyor (membership_year_has_payments), başka yılla gün paylaşıyor (membership_year_overlap)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503		{object}	openapi.Problem	"Denetim kaydı açılamadı (audit_unavailable)"
//	@Router			/seasons/{id}/membership [put]
func (h *MembershipHandler) SetYear(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return membershipError(c, err)
	}
	seasonID, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	var body membershipYearBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	year, state, err := h.svc.SetYear(auditContext(c, p), p, seasonID, membership.YearSettings{
		StartsOn: membership.Day(body.StartsOn), EndsOn: membership.Day(body.EndsOn), FeeKurus: body.FeeKurus, PaymentNote: body.PaymentNote,
	})
	if err != nil {
		return membershipError(c, err)
	}
	return c.JSON(newMembershipYear(year, state))
}

// membershipPage is a page of a year's records.
type membershipPage struct {
	Items []clubMembership `json:"items" validate:"required"`
	Total int              `json:"total" validate:"required"`
	Page  int              `json:"page" validate:"required"`
	Size  int              `json:"size" validate:"required"`
} //	@name	ClubMembershipPage

const (
	membershipPageSize = 50
	membershipPageMax  = 100
)

// List answers GET /v1/memberships.
//
//	@Summary		Bir yılın üyelik kayıtları
//	@Description	Kayıtlar, son işlenen önce. state: active iptal edilmemiş hepsi (yılın üyeleri), unlinked bunlardan hesabı olmayanlar, duplicate çift kayıtlar, cancelled iptal edilenler; boşsa hepsi, hesabı silinmiş kişininkiler (erased) dahil. q ad içinde arar (harf işaretleri ve büyük küçük harf fark etmez); e-posta tam yazılırsa bulunur. Adresler maskelidir; yalnız kaydedebilen (membership.record) hesabı olmayanın adresini açık görür ve parçasıyla da arayabilir. Yetki: membership:record, membership:manage, ADMIN ya da YK; Privileged okuyucu (DK) okur.
//	@ID				listClubMemberships
//	@Tags			Kulüp üyeliği
//	@Security		keycloak
//	@Produce		json
//	@Param			seasonId	query		string	true	"Yılın dönemi"	format(uuid)
//	@Param			q			query		string	false	"Ad ya da adres"
//	@Param			state		query		string	false	"Görünüm"	Enums(active,unlinked,duplicate,cancelled)
//	@Param			page		query		int		false	"Sayfa, 1'den"	default(1)	minimum(1)	maximum(1000000)
//	@Param			size		query		int		false	"Sayfa boyu; 100'den büyüğü 100 sayılır"	default(50)	minimum(1)
//	@Success		200			{object}	ClubMembershipPage
//	@Failure		400			{object}	openapi.Problem	"Sorgu geçersiz (invalid_query, param)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Üyelikleri okuma yetkisi yok"
//	@Failure		404			{object}	openapi.Problem	"Dönemin üyelik yılı yok ya da başlamadı, ya da CLUB_MEMBERSHIP kapalı"
//	@Router			/memberships [get]
func (h *MembershipHandler) List(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return membershipError(c, err)
	}
	q := membership.ListQuery{Query: c.Query("q"), State: membership.State(c.Query("state"))}
	if q.SeasonID, err = uuid.Parse(c.Query("seasonId")); err != nil {
		return badQuery(c, "seasonId")
	}
	if q.State != "" && !slices.Contains([]membership.State{membership.StateActive, membership.StateUnlinked, membership.StateDuplicate, membership.StateCancelled}, q.State) {
		return badQuery(c, "state")
	}
	page, size := 1, membershipPageSize
	if raw := c.Query("page"); raw != "" {
		if page, err = strconv.Atoi(raw); err != nil || page < 1 || page > identity.DirectoryMaxPage {
			return badQuery(c, "page")
		}
	}
	if raw := c.Query("size"); raw != "" {
		if size, err = strconv.Atoi(raw); err != nil || size < 1 {
			return badQuery(c, "size")
		}
		size = min(size, membershipPageMax)
	}
	q.Offset, q.Limit = (page-1)*size, size
	found, err := h.svc.List(c.Context(), p, q)
	if err != nil {
		return membershipError(c, err)
	}
	out := membershipPage{Items: make([]clubMembership, 0, len(found.Items)), Total: found.Total, Page: page, Size: size}
	for _, m := range found.Items {
		out.Items = append(out.Items, newClubMembership(m))
	}
	return c.JSON(out)
}

// membershipCandidate is a person a payment can be recorded for.
type membershipCandidate struct {
	ID    uuid.UUID `json:"id" validate:"required"`
	Name  string    `json:"name" validate:"required"`
	Email string    `json:"email" validate:"required" example:"a***@example.com"`
	// YearMember is whether they are a member of the current year already.
	YearMember bool `json:"yearMember" validate:"required"`
} //	@name	ClubMembershipCandidate

// People answers GET /v1/memberships/people.
//
//	@Summary		Üye kaydı için kişi ara
//	@Description	Hesabı açık kişiler, en çok 10. q en az 3 harftir ve ad içinde arar; e-posta yalnız tam yazılırsa bulunur. Adres maskelidir. yearMember kişinin bugünün yılında üye olup olmadığıdır. Yetki: membership:record, membership:manage, ADMIN ya da YK. Privileged okuyucu (DK) arayamaz.
//	@ID				searchClubMembershipPeople
//	@Tags			Kulüp üyeliği
//	@Security		keycloak
//	@Produce		json
//	@Param			q	query		string	true	"Ad ya da tam e-posta"	minLength(3)
//	@Success		200	{array}		ClubMembershipCandidate
//	@Failure		400	{object}	openapi.Problem	"q 3 harften kısa (query_too_short, min)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Üye kaydetme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"CLUB_MEMBERSHIP kapalı"
//	@Router			/memberships/people [get]
func (h *MembershipHandler) People(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return membershipError(c, err)
	}
	people, err := h.svc.People(c.Context(), p, c.Query("q"))
	if err != nil {
		return membershipError(c, err)
	}
	out := make([]membershipCandidate, 0, len(people))
	for _, person := range people {
		out = append(out, membershipCandidate{ID: person.ID, Name: person.Name, Email: identity.MaskEmail(person.Email), YearMember: person.YearMember})
	}
	return c.JSON(out)
}

// membershipBody names the person by userId, or by name and email when they
// have no account.
type membershipBody struct {
	SeasonID string `json:"seasonId" validate:"required" format:"uuid"`
	UserID   string `json:"userId,omitempty" format:"uuid"`
	Name     string `json:"name,omitempty" maxLength:"200"`
	Email    string `json:"email,omitempty" format:"email"`
	Method   string `json:"method" validate:"required" enums:"cash,transfer"`
	// ReceivedBy is who took the money; left out, the caller.
	ReceivedBy string `json:"receivedBy,omitempty" format:"uuid"`
	// ReceivedOn is the day it was taken; left out, today.
	ReceivedOn string `json:"receivedOn,omitempty" format:"date"`
} //	@name	NewClubMembership

func (b membershipBody) entry(key string) (membership.Entry, error) {
	in := membership.Entry{Name: b.Name, Email: b.Email, Method: membership.Method(b.Method),
		ReceivedOn: membership.Day(b.ReceivedOn), RequestKey: key}
	if b.SeasonID == "" {
		return in, &membership.InvalidError{Field: "seasonId", Reason: membership.ReasonRequired}
	}
	for _, id := range []struct {
		field, raw string
		into       *uuid.UUID
	}{{"seasonId", b.SeasonID, &in.SeasonID}, {membership.FieldUserID, b.UserID, &in.UserID}, {membership.FieldReceivedBy, b.ReceivedBy, &in.ReceivedBy}} {
		if id.raw == "" {
			continue
		}
		parsed, err := uuid.Parse(id.raw)
		if err != nil || parsed == uuid.Nil {
			return in, &membership.InvalidError{Field: id.field, Reason: membership.ReasonFormat}
		}
		*id.into = parsed
	}
	return in, nil
}

// recordedMembership is what a record request wrote, or had written before.
type recordedMembership struct {
	Membership clubMembership `json:"membership" validate:"required"`
	// Replayed: the Idempotency-Key wrote this record before, nothing is
	// written now. Its state may be cancelled since: the person is then no
	// member by it.
	Replayed bool `json:"replayed" validate:"required"`
} //	@name	RecordedClubMembership

// Record answers POST /v1/memberships.
//
//	@Summary		Üyelik ödemesi işle
//	@Description	Alınan ücreti kişiye işler; kişi o an yılın üyesidir. Hesabı olan userId ile, olmayan name ve email ile yazılır. Tutar yılın ücretidir. receivedBy boşsa parayı alan işleyendir, receivedOn boşsa bugün.
//	@Description	Paranın alındığı gün yılın içinde ve bugünden sonra olmamalıdır: başlamamış yıla kimse yazılamaz, geçmiş yıla yalnız o yıl alınmış ödeme yazılır. Kişi başına günde 300 kayıt.
//	@Description	Adres açık bir hesabın doğrulanmış adresiyse kayıt yazılmaz: 409 membership_address_has_account (person: id ve ad), ödeme o hesaba işlenir. Kişinin o yıl kaydı varsa, hesabıyla ya da doğrulanmış adresiyle, 409 membership_exists (membership: id, ad, gün, işleyen).
//	@Description	Aynı Idempotency-Key ile tekrar yeni kayıt yazmaz: 200, replayed true ve ilk kayıt. O kayıt sonradan iptal edilmişse state cancelled gelir; kişi üye değildir. Yetki: membership:record, membership:manage, ADMIN ya da YK. Privileged okuyucu (DK) kaydedemez.
//	@ID				recordClubMembership
//	@Tags			Kulüp üyeliği
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			Idempotency-Key	header		string				false	"İsteğin tekrar anahtarı, en çok 128 karakter"
//	@Param			body			body		NewClubMembership	true	"Kişi ve ödeme"
//	@Success		200				{object}	RecordedClubMembership	"Aynı anahtarla önce yazılmış kayıt"
//	@Success		201				{object}	RecordedClubMembership
//	@Failure		400				{object}	openapi.Problem	"Gövde geçersiz (invalid_body), bir alan yazılamaz (membership_invalid; field, reason), Idempotency-Key 128 karakterden uzun (request_key_too_long)"
//	@Failure		401				{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403				{object}	openapi.Problem	"Üye kaydetme yetkisi yok"
//	@Failure		404				{object}	openapi.Problem	"Dönem yok ya da arşivde, ya da CLUB_MEMBERSHIP kapalı"
//	@Failure		409				{object}	openapi.Problem	"Kişinin o yıl kaydı var (membership_exists, membership), adresin hesabı var (membership_address_has_account, person), anahtar başka bir kayıtta kullanılmış (idempotency_conflict)"
//	@Failure		413				{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422				{object}	openapi.Problem	"Yıl başlamadı (membership_year_not_started), gün yılın dışında ya da bugünden sonra (membership_received_outside_year), dönemin üyelik yılı yok (membership_year_not_set), adres kulübün alan adında (membership_address_refused)"
//	@Failure		429				{object}	openapi.Problem	"İşleyen 24 saatte 300 kayda ulaştı (membership_record_limit)"
//	@Failure		503				{object}	openapi.Problem	"Hesapların adresleri şu an okunamadı (membership_unavailable; Retry-After)"
//	@Router			/memberships [post]
func (h *MembershipHandler) Record(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return membershipError(c, err)
	}
	var body membershipBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	in, err := body.entry(c.Get("Idempotency-Key"))
	if err != nil {
		return membershipError(c, err)
	}
	m, replayed, err := h.svc.Record(c.Context(), p, in)
	if err != nil {
		return membershipError(c, err)
	}
	status := fiber.StatusOK
	if !replayed {
		status = fiber.StatusCreated
		h.log(c, "club_membership_recorded", m)
	}
	return c.Status(status).JSON(recordedMembership{Membership: newClubMembership(m), Replayed: replayed})
}

// Cancel answers POST /v1/memberships/{id}/cancel.
//
//	@Summary		Yanlış girilmiş üyelik kaydını iptal et
//	@Description	Yalnız yanlış girilmiş kayıt içindir: kişi o an yılın üyesi olmaktan çıkar, tutar toplamdan düşer, satır kalır. İptal geri alınmaz; kişi gerekirse yeniden kaydedilir. Gövde yoktur. Yetki: membership:manage, ADMIN ya da YK.
//	@ID				cancelClubMembership
//	@Tags			Kulüp üyeliği
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Kayıt kimliği"	format(uuid)
//	@Success		200	{object}	ClubMembership
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id, param)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"İptal yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Kayıt yok ya da CLUB_MEMBERSHIP kapalı"
//	@Failure		409	{object}	openapi.Problem	"Kayıt zaten iptal (membership_already_cancelled)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/memberships/{id}/cancel [post]
func (h *MembershipHandler) Cancel(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return membershipError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	m, err := h.svc.Cancel(c.Context(), p, id)
	if err != nil {
		return membershipError(c, err)
	}
	h.log(c, "club_membership_cancelled", m)
	return c.JSON(newClubMembership(m))
}

// personMembership is a record of a person with its year.
type personMembership struct {
	clubMembership
	Year membershipYear `json:"year" validate:"required"`
} //	@name	PersonClubMembership

// personMemberships are a person's records and their place in the current
// year.
type personMemberships struct {
	Status membership.Status `json:"status" validate:"required" enums:"member,not_member,no_year"`
	// Year is the current one; absent with no_year.
	Year  *membershipYear    `json:"year,omitempty"`
	Items []personMembership `json:"items" validate:"required"`
} //	@name	PersonClubMemberships

// Of answers GET /v1/users/{id}/memberships.
//
//	@Summary		Kişinin üyelikleri
//	@Description	Kişinin bugünün yılındaki durumu ve kayıtları, en yeni yıl önce, iptal edilenler dahil; tutar ve parayı alanla. status no_year ise bugün hiçbir yılın içinde değildir. Ödemesi doğruladığı bir adrese yazılmış ve henüz hesabına bağlanmamış kişi de member'dır; o kayıt items'a bağlanınca girer. Yetki: membership:record, membership:manage, ADMIN ya da YK; Privileged okuyucu (DK) okur.
//	@ID				listUserClubMemberships
//	@Tags			Kulüp üyeliği
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Kişinin kimliği (Keycloak sub)"	format(uuid)
//	@Success		200	{object}	PersonClubMemberships
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz (invalid_id, param)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Üyelikleri okuma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Açık hesap yok ya da CLUB_MEMBERSHIP kapalı"
//	@Router			/users/{id}/memberships [get]
func (h *MembershipHandler) Of(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return membershipError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	records, err := h.svc.Of(c.Context(), p, id)
	if err != nil {
		return membershipError(c, err)
	}
	out := personMemberships{Status: records.Status, Items: make([]personMembership, 0, len(records.Items))}
	if records.Year != nil {
		year := newMembershipYear(*records.Year, membership.YearCurrent)
		out.Year = &year
	}
	for _, m := range records.Items {
		out.Items = append(out.Items, personMembership{clubMembership: newClubMembership(m.Membership), Year: newMembershipYear(m.Year, m.Year.StateOn(records.Today))})
	}
	return c.JSON(out)
}

// myMembershipYear is the current year as a person is told of it.
type myMembershipYear struct {
	Label    string `json:"label" validate:"required" example:"2026–2027"`
	StartsOn string `json:"startsOn" validate:"required" format:"date"`
	EndsOn   string `json:"endsOn" validate:"required" format:"date"`
	FeeKurus int    `json:"feeKurus" validate:"required" example:"2000"`
	// PaymentNote tells how to pay.
	PaymentNote string `json:"paymentNote,omitempty"`
} //	@name	MyClubMembershipYear

// myMembershipPayment is a person's own payment, without who took it.
type myMembershipPayment struct {
	AmountKurus int               `json:"amountKurus" validate:"required" example:"2000"`
	Method      membership.Method `json:"method" validate:"required" enums:"cash,transfer"`
	ReceivedOn  string            `json:"receivedOn" validate:"required" format:"date"`
} //	@name	MyClubMembershipPayment

type myMembership struct {
	Status membership.Status `json:"status" validate:"required" enums:"member,not_member,no_year"`
	// Year is the current one; absent with no_year.
	Year *myMembershipYear `json:"year,omitempty"`
	// Payment is only a member's; absent while it is not linked to their
	// account yet.
	Payment *myMembershipPayment `json:"payment,omitempty"`
	// Reminder: tell the person to become a member. Only a team member who
	// is not one is told.
	Reminder bool `json:"reminder" validate:"required"`
	// Past are the past years they were a member of, the newest first.
	Past []string `json:"past" validate:"required" example:"2025–2026"`
} //	@name	MyClubMembership

// Mine answers GET /v1/users/me/membership.
//
//	@Summary		Kulüp üyeliğim
//	@Description	Kişinin bugünün yılındaki üyeliği. status: member (payment ile), not_member ya da no_year (bugünü kapsayan yıl yok; year gelmez). Ödemesi doğruladığı bir adrese yazılmış ve henüz hesabına bağlanmamış kişi de member'dır; payment bağlanınca, en çok birkaç dakika sonra gelir. reminder true ise kişi bir ekiptedir ve üye değildir; üye olması hatırlatılır. Ekipleri ya da doğrulanmış adresleri okunamazsa false. past üye olduğu geçmiş yılların adlarıdır. Gelecek yıl ve parayı alan gelmez.
//	@ID				getMyClubMembership
//	@Tags			Hesabım
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{object}	MyClubMembership
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Token bir kişinin değil"
//	@Failure		404	{object}	openapi.Problem	"CLUB_MEMBERSHIP kapalı"
//	@Router			/users/me/membership [get]
func (h *MembershipHandler) Mine(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return membershipError(c, err)
	}
	mine, err := h.svc.Mine(c.Context(), p)
	if err != nil {
		return membershipError(c, err)
	}
	out := myMembership{Status: mine.Status, Reminder: mine.Reminder, Past: mine.Past}
	if y := mine.Year; y != nil {
		out.Year = &myMembershipYear{Label: y.Label(), StartsOn: string(y.StartsOn), EndsOn: string(y.EndsOn), FeeKurus: y.FeeKurus, PaymentNote: y.PaymentNote}
	}
	if m := mine.Payment; m != nil {
		out.Payment = &myMembershipPayment{AmountKurus: m.AmountKurus, Method: m.Method, ReceivedOn: string(m.ReceivedOn)}
	}
	return c.JSON(out)
}

// log writes one line per write: the request, the record and its year,
// never who, whose or how much (the record keeps that).
func (h *MembershipHandler) log(c fiber.Ctx, event string, m membership.Membership) {
	if h.logger == nil {
		return
	}
	line, err := json.Marshal(struct {
		Event         string           `json:"event"`
		CorrelationID string           `json:"correlation_id"`
		MembershipID  string           `json:"membership_id"`
		SeasonID      string           `json:"season_id"`
		State         membership.State `json:"state"`
	}{event, obs.RequestID(c), m.ID.String(), m.SeasonID.String(), m.State})
	if err == nil {
		obslog.Print(c.Context(), h.logger, string(line))
	}
}

// membershipError answers the refusals of docs/club-membership.md.
func membershipError(c fiber.Ctx, err error) error {
	var exists *membership.ExistsError
	var hasAccount *membership.AddressHasAccountError
	var sent *membership.RenewalAlreadySentError
	var refused *membership.RefusalError
	var invalid *membership.InvalidError
	switch {
	case errors.As(err, &exists):
		m := exists.Existing
		record := fiber.Map{"id": m.ID, "name": m.Name, "receivedOn": string(m.ReceivedOn), "recordedAt": m.RecordedAt}
		if m.RecordedBy != nil {
			record["recordedBy"] = newMembershipActor(m.RecordedBy)
		}
		return problemWithFields(c, fiber.StatusConflict, "Conflict", "The person has a membership in this year.", membership.CodeExists, fiber.Map{"membership": record})
	case errors.As(err, &hasAccount):
		return problemWithFields(c, fiber.StatusConflict, "Conflict", "The address is an account's: record the payment on it.", membership.CodeAddressHasAccount,
			fiber.Map{"person": newMembershipActor(&hasAccount.Account)})
	case errors.As(err, &sent):
		return problemWithFields(c, fiber.StatusConflict, "Conflict", "The renewal mail was sent since.", membership.CodeRenewalAlreadySent,
			fiber.Map{"lastSent": newMembershipRenewalSent(sent.Last)})
	case errors.As(err, &refused):
		return problemCode(c, refused.Status, http.StatusText(refused.Status), refused.Code)
	case errors.As(err, &invalid):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", strings.TrimSpace(invalid.Field+" "+invalid.Reason), membership.CodeInvalid,
			fiber.Map{"field": invalid.Field, "reason": invalid.Reason})
	case errors.Is(err, membership.ErrQueryTooShort):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", "query_too_short", fiber.Map{"min": membership.PeopleQueryMin})
	case errors.Is(err, membership.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, membership.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, membership.ErrUnavailable):
		c.Set(fiber.HeaderRetryAfter, "5")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", membership.CodeUnavailable)
	case errors.Is(err, teamaudit.ErrUnavailable):
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", auditUnavailableCode)
	}
	return identityError(c, err)
}
