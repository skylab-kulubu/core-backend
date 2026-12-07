package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strconv"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/identity"
)

// The club membership question (docs/club-members.md): SkyMail's service
// account asks who of the people it names is a Member, in YK and enabled,
// lists YK, and searches the Members by name.
const (
	ClubMembersResolvePath = "/v1/members/resolve"
	ClubMembersYKPath      = "/v1/members/yk"
	ClubMembersSearchPath  = "/v1/members"
)

// defaultClubMembersSearch is a search's size when none is asked.
const defaultClubMembersSearch = 10

// ClubMembersPerClientMinute is each service client's budget for both
// routes together: 60 requests a minute, 6 000 subjects.
const ClubMembersPerClientMinute = 60

// defaultClubMembersPage is a YK page's size when none is asked.
const defaultClubMembersPage = 100

// ClubMembersHandler serves the club membership routes. Only a service
// account holding identity.ClubMembersRole may call them, an application
// permission: a person's token is refused whatever it carries.
type ClubMembersHandler struct {
	svc *identity.ClubMembers
}

// NewClubMembersHandler serves svc. A nil or unconfigured service answers
// 503.
func NewClubMembersHandler(svc *identity.ClubMembers) *ClubMembersHandler {
	return &ClubMembersHandler{svc: svc}
}

// clubMembersCaller is the caller when it may ask, else the refusal sent.
func clubMembersCaller(c fiber.Ctx) (authn.Identity, bool, error) {
	ident, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
	if !ok {
		return ident, false, problem(c, fiber.StatusUnauthorized, "Unauthorized")
	}
	// A person's token is refused whatever it carries; a service account
	// needs the role.
	if !ident.ServiceAccount {
		return ident, false, problemCode(c, fiber.StatusForbidden, "Forbidden", "members_service_only")
	}
	if !slices.Contains(ident.Roles, identity.ClubMembersRole) {
		return ident, false, problemCode(c, fiber.StatusForbidden, "Forbidden", "members_role_missing")
	}
	return ident, true, nil
}

func clubMembersError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, identity.ErrClubMembersInvalid):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request",
			"Name 1 to maxSubs subjects, each once, as lower-case ids; a page takes 1 to maxPage.", "members_invalid",
			fiber.Map{"maxSubs": identity.MaxClubMemberSubs, "maxPage": identity.MaxClubMembersPage})
	case errors.Is(err, identity.ErrClubMembersUnavailable):
		// The error names what failed (a person read carries no Keycloak
		// text, which can quote the subject), never a person.
		log.Printf("club members: %v", err)
		c.Set(fiber.HeaderRetryAfter, "30")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "members_directory_unavailable")
	}
	log.Printf("club members: %v", err)
	return problem(c, fiber.StatusInternalServerError, "Internal Server Error")
}

// clubMemberSub parses a subject as Keycloak writes it: a lower-case
// hyphenated id. Another spelling is refused, not matched.
func clubMemberSub(raw string) (uuid.UUID, bool) {
	parsed, err := uuid.Parse(raw)
	if err != nil || parsed.String() != raw || parsed == uuid.Nil {
		return uuid.Nil, false
	}
	return parsed, true
}

// clubMemberResult is one answer: {"sub", "found": false} alone for a person
// core does not answer for; "erasing" true with every flag false and no
// names for a person core is erasing; the names only for a Member or YK.
type clubMemberResult identity.ClubMemberStatus

func (r clubMemberResult) MarshalJSON() ([]byte, error) {
	if !r.Found {
		return json.Marshal(struct {
			Sub   string `json:"sub"`
			Found bool   `json:"found"`
		}{r.Sub.String(), false})
	}
	return json.Marshal(struct {
		Sub       string `json:"sub"`
		Found     bool   `json:"found"`
		Erasing   bool   `json:"erasing"`
		Member    bool   `json:"member"`
		YK        bool   `json:"yk"`
		Enabled   bool   `json:"enabled"`
		FirstName string `json:"firstName,omitempty"`
		LastName  string `json:"lastName,omitempty"`
	}{r.Sub.String(), true, r.Erasing, r.Member, r.YK, r.Enabled, r.FirstName, r.LastName})
}

// clubMembersResolveBody is POST /v1/members/resolve's body, for the
// document.
type clubMembersResolveBody struct {
	Subs []string `json:"subs" validate:"required" example:"5f7c2a8e-0000-4000-8000-000000000001"`
} //	@name	MemberResolveRequest

// clubMemberResolveRow is clubMemberResult as it is sent, for the document:
// sub and found alone for a person core does not answer for.
type clubMemberResolveRow struct {
	Sub       string `json:"sub" format:"uuid" example:"5f7c2a8e-0000-4000-8000-000000000001"`
	Found     bool   `json:"found"`
	Erasing   bool   `json:"erasing,omitempty"`
	Member    bool   `json:"member,omitempty"`
	YK        bool   `json:"yk,omitempty"`
	Enabled   bool   `json:"enabled,omitempty"`
	FirstName string `json:"firstName,omitempty" example:"Ayşe"`
	LastName  string `json:"lastName,omitempty" example:"Işık"`
} //	@name	MemberResolveResult

// clubMembersResolveAnswer is POST /v1/members/resolve's answer, for the
// document.
type clubMembersResolveAnswer struct {
	Results []clubMemberResolveRow `json:"results"`
} //	@name	MemberResolveAnswer

// Resolve is POST /v1/members/resolve {"subs": [1–100 ids, each
// once]} → {"results": [{"sub", "found": false} | {"sub", "found": true,
// "erasing", "member", "yk", "enabled", "firstName"?, "lastName"?}]}, in the
// order asked.
//
//	@Summary		Üyeleri çöz
//	@Description	Verilen kişilerin (Keycloak sub, küçük harfli UUID, her biri bir kez, en çok 100) üye olup olmadığını, YK'da olup olmadığını ve hesabının açık olup olmadığını sorulan sırayla döner. Bilinmeyen kişi, servis hesabı ya da silinmiş kişi için yalnız sub ve found false gelir; silinmekte olan kişide erasing true olur, öteki bayraklar false döner ve ad gelmez. Ad yalnız üye ya da YK üyesi için döner; e-posta adresi ve grup yolu dönmez. GET /members, GET /members/yk ve POST /members/resolve istemci başına dakikada 60 isteklik ortak bir sınırı paylaşır.
//	@Description
//	@Description	Yetki: members:read rolü taşıyan servis hesabı. Kişinin token'ı rolü taşısa da 403 alır.
//	@ID				resolveMembers
//	@Tags			Üyeler
//	@Security		keycloakApp[members:read]
//	@x-badges		[{"name":"Uygulama izni (yalnız servis hesabı)"}]
//	@Accept			json
//	@Produce		json
//	@Param			body	body		clubMembersResolveBody		true	"Sorulan kişilerin kimlikleri"
//	@Success		200		{object}	clubMembersResolveAnswer
//	@Failure		400		{object}	openapi.Problem				"Gövde geçersiz: subs yok, 100'den çok, tekrarlı ya da küçük harfli UUID değil (members_invalid; maxSubs, maxPage)"
//	@Failure		401		{object}	openapi.Problem				"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem				"Servis hesabı değil (members_service_only) ya da members:read rolü yok (members_role_missing)"
//	@Failure		429		{object}	openapi.Problem				"İstemci başına sınır aşıldı (members_rate_limited; maxRequests, windowSeconds, retryAfterSeconds)"
//	@Failure		503		{object}	openapi.Problem				"Üye sorgusu kurulu değil (members_unavailable) ya da üye dizini cevap vermiyor (members_directory_unavailable)"
//	@Router			/members/resolve [post]
func (h *ClubMembersHandler) Resolve(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	ident, ok, refused := clubMembersCaller(c)
	if !ok {
		return refused
	}
	var body struct {
		Subs *[]string `json:"subs"`
	}
	decoder := json.NewDecoder(bytes.NewReader(c.Body()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || body.Subs == nil {
		return clubMembersError(c, identity.ErrClubMembersInvalid)
	}
	if len(*body.Subs) > identity.MaxClubMemberSubs {
		return clubMembersError(c, identity.ErrClubMembersInvalid)
	}
	subs := make([]uuid.UUID, 0, len(*body.Subs))
	for _, raw := range *body.Subs {
		sub, ok := clubMemberSub(raw)
		if !ok {
			return clubMembersError(c, identity.ErrClubMembersInvalid)
		}
		subs = append(subs, sub)
	}
	if !h.svc.Enabled() {
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "members_unavailable")
	}
	statuses, err := h.svc.Resolve(c.Context(), subs)
	if err != nil {
		return clubMembersError(c, err)
	}
	results := make([]clubMemberResult, 0, len(statuses))
	found, erasingCount, members, yk, disabled := 0, 0, 0, 0, 0
	for _, s := range statuses {
		results = append(results, clubMemberResult(s))
		if !s.Found {
			continue
		}
		found++
		if s.Erasing {
			erasingCount++
			continue
		}
		if s.Member {
			members++
		}
		if s.YK {
			yk++
		}
		if !s.Enabled {
			disabled++
		}
	}
	// Counts only: never a subject or a name.
	log.Printf(`{"event":"members_resolve","client":%q,"asked":%d,"found":%d,"erasing":%d,"member":%d,"yk":%d,"disabled":%d}`,
		ident.Client, len(statuses), found, erasingCount, members, yk, disabled)
	return c.JSON(fiber.Map{"results": results})
}

type ykMemberRow struct {
	Sub       string `json:"sub" format:"uuid" example:"5f7c2a8e-0000-4000-8000-000000000001"`
	FirstName string `json:"firstName" example:"Ayşe"`
	LastName  string `json:"lastName" example:"Işık"`
	Enabled   bool   `json:"enabled"`
} //	@name	YKMember

// clubMembersYKPage is GET /v1/members/yk's answer, for the document: next
// is null on the last page.
type clubMembersYKPage struct {
	Members []ykMemberRow `json:"members"`
	Next    *string       `json:"next" format:"uuid"`
} //	@name	YKMemberPage

// YK is GET /v1/members/yk?after=<sub>&limit=<1–200, 100> →
// {"members": [{"sub", "firstName", "lastName", "enabled"}], "next":
// <sub>|null}, by subject; ask again with after=next until next is null.
//
//	@Summary		YK üyelerini listele
//	@Description	YK'daki kişileri kimlik sırasıyla sayfa sayfa döner; sonraki sayfa için next değeri after olarak gönderilir, son sayfada next null döner. Hesabı kapalı kişi enabled false ile listelenir; silinmekte olan YK üyesi listelenmez. E-posta adresi dönmez. GET /members, GET /members/yk ve POST /members/resolve istemci başına dakikada 60 isteklik ortak bir sınırı paylaşır.
//	@Description
//	@Description	Yetki: members:read rolü taşıyan servis hesabı. Kişinin token'ı rolü taşısa da 403 alır.
//	@ID				listYKMembers
//	@Tags			Üyeler
//	@Security		keycloakApp[members:read]
//	@x-badges		[{"name":"Uygulama izni (yalnız servis hesabı)"}]
//	@Produce		json
//	@Param			after	query		string	false	"Önceki yanıtın next değeri (küçük harfli UUID)"	format(uuid)
//	@Param			limit	query		int		false	"Sayfa boyutu, 1–200"	minimum(1)	maximum(200)	default(100)
//	@Success		200		{object}	clubMembersYKPage
//	@Failure		400		{object}	openapi.Problem	"after ya da limit geçersiz (members_invalid; maxSubs, maxPage)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı değil (members_service_only) ya da members:read rolü yok (members_role_missing)"
//	@Failure		429		{object}	openapi.Problem	"İstemci başına sınır aşıldı (members_rate_limited; maxRequests, windowSeconds, retryAfterSeconds)"
//	@Failure		503		{object}	openapi.Problem	"Üye sorgusu kurulu değil (members_unavailable) ya da üye dizini cevap vermiyor (members_directory_unavailable)"
//	@Router			/members/yk [get]
func (h *ClubMembersHandler) YK(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	ident, ok, refused := clubMembersCaller(c)
	if !ok {
		return refused
	}
	after := uuid.Nil
	if raw := c.Query("after"); raw != "" {
		sub, ok := clubMemberSub(raw)
		if !ok {
			return clubMembersError(c, identity.ErrClubMembersInvalid)
		}
		after = sub
	}
	limit := defaultClubMembersPage
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || strconv.Itoa(n) != raw {
			return clubMembersError(c, identity.ErrClubMembersInvalid)
		}
		limit = n
	}
	if !h.svc.Enabled() {
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "members_unavailable")
	}
	page, next, err := h.svc.YK(c.Context(), after, limit)
	if err != nil {
		return clubMembersError(c, err)
	}
	rows := make([]ykMemberRow, 0, len(page))
	for _, s := range page {
		rows = append(rows, ykMemberRow{Sub: s.Sub.String(), FirstName: s.FirstName, LastName: s.LastName, Enabled: s.Enabled})
	}
	var nextSub *string
	if next != uuid.Nil {
		s := next.String()
		nextSub = &s
	}
	// Counts only: never a subject or a name.
	log.Printf(`{"event":"members_yk","client":%q,"listed":%d,"more":%t}`, ident.Client, len(rows), nextSub != nil)
	return c.JSON(fiber.Map{"members": rows, "next": nextSub})
}

type searchMemberRow struct {
	Sub       string `json:"sub" format:"uuid" example:"5f7c2a8e-0000-4000-8000-000000000001"`
	FirstName string `json:"firstName" example:"Ayşe"`
	LastName  string `json:"lastName" example:"Işık"`
	YK        bool   `json:"yk" example:"false"`
	// The person's school e-mail, masked (a***@std.yildiz.edu.tr); absent
	// when none is known.
	SchoolEmail string `json:"schoolEmail,omitempty" example:"a***@std.yildiz.edu.tr"`
} //	@name	MemberSearchHit

// clubMembersSearchResult is GET /v1/members' answer.
type clubMembersSearchResult struct {
	Members []searchMemberRow `json:"members"`
} //	@name	MemberSearchResult

// Search is GET /v1/members?q=<2–64 characters>&limit=<1–20, 10> →
// {"members": [{"sub", "firstName", "lastName", "yk", "schoolEmail"?}]}:
// the enabled Members whose names hold every word of q, by family name,
// given name and subject, for choosing whom to give a club address; the
// school e-mail masked.
//
//	@Summary		Üye ara
//	@Description	Adında q'nun her kelimesi geçen etkin üyeleri soyada, ada ve kimliğe göre sıralı döner; Türkçe harfler yazılsa da yazılmasa da bulunur. Okul e-postası maskelenmiş olarak gelir. GET /members, GET /members/yk ve POST /members/resolve istemci başına dakikada 60 isteklik ortak bir sınırı paylaşır.
//	@Description
//	@Description	Yetki: members:read rolü taşıyan servis hesabı. Kişinin token'ı rolü taşısa da 403 alır.
//	@ID				searchMembers
//	@Tags			Üyeler
//	@Security		keycloakApp[members:read]
//	@x-badges		[{"name":"Uygulama izni (yalnız servis hesabı)"}]
//	@Produce		json
//	@Param			q		query		string	true	"Aranan ad: en çok 64 karakter, en az bir kelimesi 2 karakter"
//	@Param			limit	query		int		false	"Sonuç sayısı, 1–20"	default(10)
//	@Success		200		{object}	clubMembersSearchResult
//	@Failure		400		{object}	openapi.Problem	"q ya da limit geçersiz (members_invalid; minQuery, maxQuery, maxLimit)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı değil (members_service_only) ya da members:read rolü yok (members_role_missing)"
//	@Failure		429		{object}	openapi.Problem	"İstemci başına sınır aşıldı (members_rate_limited; maxRequests, windowSeconds, retryAfterSeconds)"
//	@Failure		503		{object}	openapi.Problem	"Üye sorgusu kurulu değil (members_unavailable) ya da üye dizini cevap vermiyor (members_directory_unavailable)"
//	@Router			/members [get]
func (h *ClubMembersHandler) Search(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	ident, ok, refused := clubMembersCaller(c)
	if !ok {
		return refused
	}
	q := c.Query("q")
	limit := defaultClubMembersSearch
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || strconv.Itoa(n) != raw {
			return clubMembersSearchInvalid(c)
		}
		limit = n
	}
	if !h.svc.Enabled() {
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "members_unavailable")
	}
	found, err := h.svc.Search(c.Context(), q, limit)
	if errors.Is(err, identity.ErrClubMembersInvalid) {
		return clubMembersSearchInvalid(c)
	}
	if err != nil {
		return clubMembersError(c, err)
	}
	rows := make([]searchMemberRow, 0, len(found))
	for _, s := range found {
		rows = append(rows, searchMemberRow{Sub: s.Sub.String(), FirstName: s.FirstName, LastName: s.LastName, YK: s.YK, SchoolEmail: s.SchoolEmail})
	}
	// Counts only: never the search, a subject or a name.
	log.Printf(`{"event":"members_search","client":%q,"listed":%d}`, ident.Client, len(rows))
	return c.JSON(clubMembersSearchResult{Members: rows})
}

// clubMembersSearchInvalid is a search that cannot be asked: no word of at
// least minQuery characters, more than maxQuery, or a size out of range.
func clubMembersSearchInvalid(c fiber.Ctx) error {
	return problemWithFields(c, fiber.StatusBadRequest, "Bad Request",
		"q is at most maxQuery characters with a word of at least minQuery; limit takes 1 to maxLimit.", "members_invalid",
		fiber.Map{"minQuery": identity.MinClubMemberQuery, "maxQuery": identity.MaxClubMemberQuery, "maxLimit": identity.MaxClubMemberSearch})
}

// LimitClubMembers keeps each service client's budget for the club
// membership routes: perMinute a minute (ClubMembersPerClientMinute when not
// positive), counted for the client (`azp`) of a service account's token.
func LimitClubMembers(perMinute int) fiber.Handler {
	if perMinute <= 0 {
		perMinute = ClubMembersPerClientMinute
	}
	return LimitServiceClient(perMinute, "members_rate_limited")
}
