package handlers

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/limiter"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/competition"
)

// CompetitionTeamSignupHandler serves the teams competitors make themselves
// (docs/competition-team-signup.md, COMPETITION_TEAM_SIGNUP).
type CompetitionTeamSignupHandler struct {
	svc *competition.TeamSignup
}

func NewCompetitionTeamSignupHandler(svc *competition.TeamSignup) *CompetitionTeamSignupHandler {
	return &CompetitionTeamSignupHandler{svc: svc}
}

// teamRefusals are how each refusal is answered.
var teamRefusals = map[competition.TeamRefusal]struct {
	status int
	detail string
}{
	competition.TeamRefusedStatus:     {fiber.StatusConflict, "Takımlar yalnız yarışmanın kaydı açıkken değişir."},
	competition.TeamRefusedMode:       {fiber.StatusConflict, "Bu yarışmaya takımla katılınmıyor."},
	competition.TeamRefusedTaken:      {fiber.StatusConflict, "Bu yarışmada zaten yer alıyorsunuz."},
	competition.TeamRefusedJudge:      {fiber.StatusConflict, "Bu yarışmanın jürisindesiniz, yarışamazsınız."},
	competition.TeamRefusedLimit:      {fiber.StatusConflict, fmt.Sprintf("Bir yarışmada en fazla %d takım açabilirsiniz.", competition.MaxTeamsOpened)},
	competition.TeamRefusedFull:       {fiber.StatusConflict, "Takım dolu."},
	competition.TeamRefusedScored:     {fiber.StatusConflict, "Puanı olan takıma davet koduyla katılınmaz. Düzenleyiciye başvurun."},
	competition.TeamRefusedInvite:     {fiber.StatusNotFound, "Davet kodu geçersiz ya da süresi dolmuş. Takım kaptanından yeni kod isteyin."},
	competition.TeamRefusedNoTeam:     {fiber.StatusConflict, "Bu yarışmada bir takımda değilsiniz."},
	competition.TeamRefusedOrganizers: {fiber.StatusConflict, "Bu takımı düzenleyici kurdu. Ayrılmak için düzenleyiciye başvurun."},
	competition.TeamRefusedInactive:   {fiber.StatusConflict, "Takım yarışmadan çıkmış."},
	competition.TeamRefusedCaptain:    {fiber.StatusForbidden, "Davet kodunu yalnız takım kaptanı yönetir."},
	competition.TeamRefusedOwn:        {fiber.StatusForbidden, "Bu yarışmayı yönetme ya da inceleme yetkiniz var. Takımınızdan sizi başka bir düzenleyici çıkarır."},
}

func teamSignupError(c fiber.Ctx, err error) error {
	if errors.Is(err, competition.TeamRefusedUnknown) {
		return directoryUnavailable(c)
	}
	var refusal competition.TeamRefusal
	if errors.As(err, &refusal) {
		answer := teamRefusals[refusal]
		title := map[int]string{fiber.StatusConflict: "Conflict", fiber.StatusNotFound: "Not Found", fiber.StatusForbidden: "Forbidden"}[answer.status]
		return problemDetailCode(c, answer.status, title, answer.detail, string(refusal))
	}
	return competitionError(c, err)
}

// TeamSignupsPerMinute is how many times a minute one person may ask for a
// change of their teams, each route on its own: enough for anybody's mistakes,
// too few to try codes.
const TeamSignupsPerMinute = 10

// LimitTeamSignup budgets a route by the caller, never by their address. A
// request without an identity passes through to the handler, which answers 401.
func LimitTeamSignup() fiber.Handler {
	return limiter.New(limiter.Config{
		Max:        TeamSignupsPerMinute,
		Expiration: time.Minute,
		Next: func(c fiber.Ctx) bool {
			_, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
			return !ok
		},
		KeyGenerator: func(c fiber.Ctx) string {
			ident, _ := c.Locals(authn.LocalsIdentity).(authn.Identity)
			return ident.ID.String()
		},
		LimitReached: func(c fiber.Ctx) error {
			c.Set(fiber.HeaderCacheControl, "no-store")
			seconds, _ := strconv.Atoi(string(c.Response().Header.Peek(fiber.HeaderRetryAfter)))
			return problemWithFields(c, fiber.StatusTooManyRequests, "Too Many Requests",
				"Kısa sürede çok fazla denediniz. Biraz sonra yeniden deneyin.", "team_signup_rate_limited", fiber.Map{"retryAfterSeconds": seconds})
		},
	})
}

// onCompetition runs do for the caller and the :id Competition; its answer is
// never cached.
func (h *CompetitionTeamSignupHandler) onCompetition(c fiber.Ctx, status int, do func(p authz.Principal, id uuid.UUID) (any, error)) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	p, err := caller(c)
	if err != nil {
		return teamSignupError(c, err)
	}
	id, ok := pathID(c, "id")
	if !ok {
		return badID(c, "id")
	}
	out, err := do(p, id)
	if err != nil {
		return teamSignupError(c, err)
	}
	if out == nil {
		return c.SendStatus(status)
	}
	return c.Status(status).JSON(out)
}

// Mine is GET /v1/competitions/my-teams.
//
//	@Summary		Takımla katılabileceğim yarışmaları ve takımlarımı al
//	@Description	Çağıranın etkin bileti olan etkinliklerin, kaydı açık (open) ve takım alan yarışmaları ile içinde olduğu takımlar; başlangıcı en geç olan etkinlik önce. canEnter şu an takım açıp katılabileceğini söyler; hayır ise enterRefusal nedenidir ve istek aynı kodu alır: competition_status, ticket_taken (yarışmada zaten yer alıyor), judge_assigned (yarışmanın jürisinde). team null ise kişi o yarışmada bir takımda değil. Kaptan, üyelerin kendi açtığı takımda en eski hesaplı üyedir; ayrılınca sıradaki olur. Düzenleyicinin kurduğu takımın kaptanı yoktur. canLeave şu an ayrılabileceğini söyler; hayır ise leaveRefusal nedenidir ve istek aynı kodu alır: competition_status, team_by_organizer, entrant_status, own_entrant, directory_unavailable (kişinin yetkisi şu an okunamıyor, birazdan yeniden sorun). inviteExpiresAt yalnız kaptana gelir; kodun kendisi yalnız üretildiğinde görünür. Taslak ve arşivdeki yarışmalar ile taslak etkinliğinkiler gelmez. Yanıt saklanmaz (no-store). Rota yalnız COMPETITION_TEAM_SIGNUP on iken var (off iken yol bir yarışma kimliği diye okunur: 400 invalid_id). Yetki: oturum açmış her kişi.
//	@ID				listMyCompetitionTeams
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}		competition.MyTeam
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Servis hesabı ya da hesabı silinmekte olan kişi"
//	@Router			/competitions/my-teams [get]
func (h *CompetitionTeamSignupHandler) Mine(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	p, err := caller(c)
	if err != nil {
		return teamSignupError(c, err)
	}
	teams, err := h.svc.Mine(c.Context(), p)
	if err != nil {
		return teamSignupError(c, err)
	}
	return c.JSON(teams)
}

// competitionTeamOpenBody is POST /v1/competitions/{id}/teams's body.
type competitionTeamOpenBody struct {
	TeamName string `json:"teamName" example:"Kediler"`
} //	@name	CompetitionTeamOpenRequest

// Open is POST /v1/competitions/{id}/teams.
//
//	@Summary		Yarışmada takım aç
//	@Description	Çağıranı tek üye ve kaptan olarak içine koyduğu yeni bir takım açar. teamName 1–100 karakterdir ve yarışmada tektir (büyük küçük harf farkı sayılmaz). Yarışmanın kaydı açık (open) olmalı, takım almalı ve kişi yarışmada başka bir yerde olmamalıdır. Bir kişi bir yarışmada, ayrıldıkları dahil en çok 5 takım açar. Açma yarışmanın geçmişine yazılır (member_joined; basis entrant, yarışmayı da düzenleyebilen kişide kendi dayanağı). Etkinlikte etkin bileti olmayan herkes yarışma yokmuş gibi 404 alır. Kişi başına dakikada 10 istek. Rota yalnız COMPETITION_TEAM_SIGNUP on iken var (off iken 404). Yetki: etkinlikte kendi adına etkin bileti olan kişi.
//	@ID				openCompetitionTeam
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Yarışma"	format(uuid)
//	@Param			body	body		CompetitionTeamOpenRequest	true	"Takımın adı"
//	@Success		201		{object}	competition.MyTeam
//	@Failure		400		{object}	openapi.Problem	"id (invalid_id) ya da gövde (invalid_body) geçersiz, ad geçersiz (competition_invalid; reason: team_name_required, team_name_too_long, team_name_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı ya da hesabı silinmekte olan kişi"
//	@Failure		404		{object}	openapi.Problem	"Yarışma yok, taslak ya da arşivde, ya da çağıranın etkinlikte etkin bileti yok"
//	@Failure		409		{object}	openapi.Problem	"Kayıt açık değil (competition_status), yarışma takım almıyor (entrant_mode), kişi yarışmada zaten yer alıyor (ticket_taken) ya da jürisinde (judge_assigned), 5 takım açtı (team_limit), ad alınmış (team_name_taken)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429		{object}	openapi.Problem	"Dakikada 10 istek aşıldı (team_signup_rate_limited; retryAfterSeconds)"
//	@Failure		503		{object}	openapi.Problem	"Kişinin yetkisi Keycloak'tan okunamadı, hiçbir şey yazılmadı (directory_unavailable; Retry-After)"
//	@Router			/competitions/{id}/teams [post]
func (h *CompetitionTeamSignupHandler) Open(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	var body competitionTeamOpenBody
	if err := decodeStrict(c.Body(), &body); err != nil {
		return badBody(c)
	}
	return h.onCompetition(c, fiber.StatusCreated, func(p authz.Principal, id uuid.UUID) (any, error) {
		return h.svc.Open(c.Context(), p, id, body.TeamName)
	})
}

// competitionTeamJoinBody is POST /v1/competitions/{id}/teams/join's body.
type competitionTeamJoinBody struct {
	Code string `json:"code" example:"7K2M-9QXT-4B8C-HJ5R"`
} //	@name	CompetitionTeamJoinRequest

// Join is POST /v1/competitions/{id}/teams/join.
//
//	@Summary		Davet koduyla takıma katıl
//	@Description	Çağıranı davet kodunun açtığı takıma ekler. Kodda büyük küçük harf, boşluk ve tire farkı sayılmaz. Yanlış, süresi dolmuş, geri alınmış, başka yarışmanın ya da yarışmadan çıkmış takımın kodu hep aynı 404 invite_not_found yanıtını alır. Kişi zaten o takımdaysa hiçbir şey değişmez, 200 döner. Takım, yarışmanın teamMax sayısında (yoksa 100 üyede) dolar; puanı ya da cezası olan takıma kodla katılınmaz. Katılma yarışmanın geçmişine yazılır (member_joined; basis entrant, yarışmayı da düzenleyebilen kişide kendi dayanağı). Etkinlikte etkin bileti olmayan herkes yarışma yokmuş gibi 404 not_found alır. Kişi başına dakikada 10 istek. Rota yalnız COMPETITION_TEAM_SIGNUP on iken var (off iken 404). Yetki: etkinlikte kendi adına etkin bileti olan kişi.
//	@ID				joinCompetitionTeam
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Yarışma"	format(uuid)
//	@Param			body	body		CompetitionTeamJoinRequest	true	"Davet kodu"
//	@Success		200		{object}	competition.MyTeam
//	@Failure		400		{object}	openapi.Problem	"id (invalid_id) ya da gövde (invalid_body) geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabı ya da hesabı silinmekte olan kişi"
//	@Failure		404		{object}	openapi.Problem	"Kod bu yarışmada takım açmıyor (invite_not_found); yarışma yok, taslak ya da arşivde, ya da çağıranın etkinlikte etkin bileti yok (not_found)"
//	@Failure		409		{object}	openapi.Problem	"Kayıt açık değil (competition_status), yarışma takım almıyor (entrant_mode), kişi yarışmada zaten yer alıyor (ticket_taken) ya da jürisinde (judge_assigned), takım dolu (team_full) ya da puanı var (team_scored)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429		{object}	openapi.Problem	"Dakikada 10 istek aşıldı (team_signup_rate_limited; retryAfterSeconds)"
//	@Failure		503		{object}	openapi.Problem	"Kişinin yetkisi Keycloak'tan okunamadı, hiçbir şey yazılmadı (directory_unavailable; Retry-After)"
//	@Router			/competitions/{id}/teams/join [post]
func (h *CompetitionTeamSignupHandler) Join(c fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	var body competitionTeamJoinBody
	if err := decodeStrict(c.Body(), &body); err != nil {
		return badBody(c)
	}
	return h.onCompetition(c, fiber.StatusOK, func(p authz.Principal, id uuid.UUID) (any, error) {
		return h.svc.Join(c.Context(), p, id, body.Code)
	})
}

// Leave is POST /v1/competitions/{id}/teams/mine/leave.
//
//	@Summary		Takımımdan ayrıl
//	@Description	Çağıranı takımından çıkarır; başka bir takım açabilir ya da katılabilir. Takımın davet kodu geçersiz olur. Kaptan ayrılırsa sıradaki en eski hesaplı üye kaptandır. Son üye ayrılınca takım yarışmadan çekilmiş (withdrawn) olur, adı alınmış kalır. Ayrılma yarışmanın geçmişine yazılır (member_left, basis entrant). Yalnız yarışmanın kaydı açıkken (open) ve üyelerin kendi açtığı takımda; düzenleyicinin kurduğu takımdan düzenleyici çıkarır. Yarışmayı düzenleyebilen ya da düzenleyicilerin gördüğünü okuyabilen kişi takımından kendisi ayrılamaz (403 own_entrant): ayrılsa yarışırken ona kapalı olanı okuyabilirdi. Yanıttaki team null'dır. Kişi başına dakikada 10 istek. Rota yalnız COMPETITION_TEAM_SIGNUP on iken var (off iken 404). Yetki: takımın kendi üyesi.
//	@ID				leaveCompetitionTeam
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Yarışma"	format(uuid)
//	@Success		200	{object}	competition.MyTeam
//	@Failure		400	{object}	openapi.Problem	"id geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Servis hesabı ya da hesabı silinmekte olan kişi, ya da çağıran yarışmayı düzenleyebiliyor ya da düzenleyici gibi okuyabiliyor (own_entrant)"
//	@Failure		404	{object}	openapi.Problem	"Yarışma yok, taslak ya da arşivde, ya da çağıranın etkinlikte etkin bileti yok"
//	@Failure		409	{object}	openapi.Problem	"Kişi bir takımda değil (not_in_team), kayıt açık değil (competition_status), takımı düzenleyici kurdu (team_by_organizer), takım yarışmadan çıkmış (entrant_status)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"Dakikada 10 istek aşıldı (team_signup_rate_limited; retryAfterSeconds)"
//	@Failure		503	{object}	openapi.Problem	"Kişinin yetkisi Keycloak'tan okunamadı, hiçbir şey yazılmadı (directory_unavailable; Retry-After)"
//	@Router			/competitions/{id}/teams/mine/leave [post]
func (h *CompetitionTeamSignupHandler) Leave(c fiber.Ctx) error {
	return h.onCompetition(c, fiber.StatusOK, func(p authz.Principal, id uuid.UUID) (any, error) {
		return h.svc.Leave(c.Context(), p, id)
	})
}

// Invite is POST /v1/competitions/{id}/teams/mine/invite.
//
//	@Summary		Takımıma davet kodu üret
//	@Description	Takımın yeni davet kodunu üretir; önceki kod o anda geçersiz olur. Kod rastgele 16 karakterdir, 7 gün geçerlidir ve yalnız bu yanıtta görünür: core yalnız özetini tutar. Takımdan biri ayrılınca ya da düzenleyici birini çıkarınca kod kendiliğinden geçersiz olur. Yalnız yarışmanın kaydı açıkken (open). Kişi başına dakikada 10 istek. Rota yalnız COMPETITION_TEAM_SIGNUP on iken var (off iken 404). Yetki: takımın kaptanı.
//	@ID				createCompetitionTeamInvite
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Yarışma"	format(uuid)
//	@Success		201	{object}	competition.TeamInvite
//	@Failure		400	{object}	openapi.Problem	"id geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kişi takımın kaptanı değil (not_team_captain) ya da servis hesabı (forbidden)"
//	@Failure		404	{object}	openapi.Problem	"Yarışma yok, taslak ya da arşivde, ya da çağıranın etkinlikte etkin bileti yok"
//	@Failure		409	{object}	openapi.Problem	"Kişi bir takımda değil (not_in_team), kayıt açık değil (competition_status), takım yarışmadan çıkmış (entrant_status)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"Dakikada 10 istek aşıldı (team_signup_rate_limited; retryAfterSeconds)"
//	@Router			/competitions/{id}/teams/mine/invite [post]
func (h *CompetitionTeamSignupHandler) Invite(c fiber.Ctx) error {
	return h.onCompetition(c, fiber.StatusCreated, func(p authz.Principal, id uuid.UUID) (any, error) {
		return h.svc.Invite(c.Context(), p, id)
	})
}

// DropInvite is DELETE /v1/competitions/{id}/teams/mine/invite.
//
//	@Summary		Takımımın davet kodunu geri al
//	@Description	Takımın davet kodunu geçersiz kılar; kod yoksa hiçbir şey değişmez. Yalnız yarışmanın kaydı açıkken (open). Kişi başına dakikada 10 istek. Rota yalnız COMPETITION_TEAM_SIGNUP on iken var (off iken 404). Yetki: takımın kaptanı.
//	@ID				revokeCompetitionTeamInvite
//	@Tags			Yarışmalar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path	string	true	"Yarışma"	format(uuid)
//	@Success		204
//	@Failure		400	{object}	openapi.Problem	"id geçersiz (invalid_id)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kişi takımın kaptanı değil (not_team_captain) ya da servis hesabı (forbidden)"
//	@Failure		404	{object}	openapi.Problem	"Yarışma yok, taslak ya da arşivde, ya da çağıranın etkinlikte etkin bileti yok"
//	@Failure		409	{object}	openapi.Problem	"Kişi bir takımda değil (not_in_team), kayıt açık değil (competition_status), takım yarışmadan çıkmış (entrant_status)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"Dakikada 10 istek aşıldı (team_signup_rate_limited; retryAfterSeconds)"
//	@Router			/competitions/{id}/teams/mine/invite [delete]
func (h *CompetitionTeamSignupHandler) DropInvite(c fiber.Ctx) error {
	return h.onCompetition(c, fiber.StatusNoContent, func(p authz.Principal, id uuid.UUID) (any, error) {
		return nil, h.svc.DropInvite(c.Context(), p, id)
	})
}
