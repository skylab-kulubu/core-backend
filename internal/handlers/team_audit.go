package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/identity"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
)

// teamAuditRecordsPage is GET /v1/team-audit-records's answer, for the
// document: a page of rows and the next page's token, null on the last.
type teamAuditRecordsPage struct {
	Items []identity.AuditEntry `json:"items"`
	Next  *string               `json:"next"`
} //	@name	TeamAuditRecordPage

// TeamAuditRecords answers GET /v1/team-audit-records (docs/team-audit.md,
// ekip-yetki-devri ticket 10): a page of the Team audit record for the
// audit:read role, newest first, and the next page's token ("next", null on
// the last). Every read, a refused one too, is one log line: who and which
// kinds of filter, never their values.
//
//	@Summary		Ekip denetim kaydını oku
//	@Description	Ekip denetim kaydının bir sayfası, en yeni önce (occurredAt, sonra id); next bir sonraki sayfanın imi, son sayfada null. Süzgeçler isteğe bağlı ve birleşir. subtree=true groupId ile: grup ve şimdi altındaki gruplar, o anki yolu grubun yolu ya da altı olan satırlar (silinmiş alt ekip ekibinin geçmişinde kalır). Her satırda actor (basis: privileged, leader, none, system, event_editor, door_staff; client token'ın azp'si), target ve successor (kimlik ve görünen ad), group (o anki yol ve şimdiki yol; grup silindiyse currentPath null), before, after, outcome, errorCode ve via. Silinmiş, engellenmiş ya da silinmekte olan kişi Silinmiş kullanıcı adıyla görünür; adres, numara, kullanıcı adı yoktur. Okunamayan süzgeç 400, ama yalnız okuyabilene (başkası önce 403). Her okuma, reddedilen de, süzgeç türleriyle (değerleri değil) bir günlük satırı yazar. Yanıt önbelleğe alınmaz. Yetki: yalnız audit:read rolü (Keycloak'ta ADMIN, YK ve DK'ya eşli); Privileged grup ya da global:read yetmez, Lider 403. Yalnız kişiler çağırır; servis hesabı 403.
//	@ID				listTeamAuditRecords
//	@Tags			Gruplar
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	query	string	false	"Satırın grubu (Keycloak kimliği)"	format(uuid)
//	@Param			subtree	query	bool	false	"groupId ile: altındaki gruplar da"	default(false)
//	@Param			actorId	query	string	false	"Değişikliği yapan (özne)"	format(uuid)
//	@Param			userId	query	string	false	"Satırın konusu olan kişi"	format(uuid)
//	@Param			action	query	string	false	"Bir ya da birkaç eylem: tekrarlanır ya da virgülle ayrılır (member.add, member.remove, …)"
//	@Param			outcome	query	string	false	"Sonuç"	Enums(pending,ok,failed,denied)
//	@Param			from	query	string	false	"Başlangıç, dahil (RFC 3339)"	format(date-time)
//	@Param			to		query	string	false	"Bitiş, hariç (RFC 3339); from'dan sonra olmalı"	format(date-time)
//	@Param			limit	query	int		false	"Sayfa boyu"	minimum(1)	maximum(100)	default(100)
//	@Param			cursor	query	string	false	"Önceki sayfanın next değeri"
//	@Success		200	{object}	teamAuditRecordsPage
//	@Failure		400	{object}	openapi.Problem	"Süzgeç okunamadı: groupId, actorId, userId kimlik değil, subtree groupId'siz ya da true/false değil, bilinmeyen action ya da outcome, from/to RFC 3339 değil ya da sırasız, limit 1–100 dışında, cursor geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"audit:read yok ya da servis hesabı"
//	@Router			/team-audit-records [get]
func (h *IdentityHandler) TeamAuditRecords(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	q, kinds := auditQueryFrom(c), auditFilterKinds(c)
	page, err := h.svc.TeamAuditRecords(c.Context(), p, q)
	if err != nil {
		outcome := "error"
		switch {
		case errors.Is(err, identity.ErrForbidden):
			outcome = "forbidden"
		case errors.Is(err, identity.ErrInvalid):
			outcome = "invalid"
		}
		logAuditRead(c.Context(), p.ID, p.Client, kinds, outcome, 0)
		return identityError(c, err)
	}
	logAuditRead(c.Context(), p.ID, p.Client, kinds, "ok", len(page.Items))
	answer := fiber.Map{"items": page.Items, "next": nil}
	if page.Next != "" {
		answer["next"] = page.Next
	}
	return c.JSON(answer)
}

// auditQueryFrom reads the route's query string. action may repeat and may
// hold several actions separated by commas; from and to are RFC 3339. A
// value it cannot read marks the query Malformed: the service answers 400
// after it has decided the caller may read at all.
func auditQueryFrom(c fiber.Ctx) identity.AuditQuery {
	q := identity.AuditQuery{GroupID: c.Query("groupId"), Outcome: c.Query("outcome"), Cursor: c.Query("cursor")}
	// The first parameter that could not be read.
	unread := func(key string) {
		if q.Malformed == "" {
			q.Malformed = key
		}
	}
	switch c.Query("subtree") {
	case "", "false":
	case "true":
		q.Subtree = true
	default:
		unread("subtree")
	}
	person := func(key string) uuid.UUID {
		raw := c.Query(key)
		if raw == "" {
			return uuid.Nil
		}
		id, err := uuid.Parse(raw)
		if err != nil || id == uuid.Nil {
			unread(key)
		}
		return id
	}
	q.ActorID, q.UserID = person("actorId"), person("userId")
	for _, raw := range c.Request().URI().QueryArgs().PeekMulti("action") {
		for _, a := range strings.Split(string(raw), ",") {
			if a = strings.TrimSpace(a); a != "" {
				q.Actions = append(q.Actions, a)
			}
		}
	}
	at := func(key string) time.Time {
		raw := c.Query(key)
		if raw == "" {
			return time.Time{}
		}
		t, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			unread(key)
		}
		return t
	}
	q.From, q.To = at("from"), at("to")
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			unread("limit")
		}
		q.Limit = n
	}
	return q
}

// auditFilters are the route's filters, in the order the log names them.
var auditFilters = []string{"groupId", "subtree", "actorId", "userId", "action", "outcome", "from", "to", "cursor", "limit"}

// auditFilterKinds are the filters the query string carries, read or not:
// their names only.
func auditFilterKinds(c fiber.Ctx) []string {
	out := []string{}
	args := c.Request().URI().QueryArgs()
	for _, name := range auditFilters {
		if args.Has(name) {
			out = append(out, name)
		}
	}
	return out
}

// logAuditRead writes the access log line of one read of the record: who,
// the kinds of filter (never their values) and how it ended.
func logAuditRead(ctx context.Context, actor, client string, filters []string, outcome string, rows int) {
	line, err := json.Marshal(struct {
		Event   string   `json:"event"`
		Actor   string   `json:"actor"`
		Client  string   `json:"client"`
		Filters []string `json:"filters"`
		Outcome string   `json:"outcome"`
		Rows    int      `json:"rows"`
	}{"team_audit_read", actor, client, filters, outcome, rows})
	if err != nil {
		return
	}
	obslog.Print(ctx, log.Default(), string(line))
}
