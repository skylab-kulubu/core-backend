package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/commpref"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
)

// CommunicationPreferenceHandler serves the Announcement preference
// (docs/communication-preferences.md): a person's own screen and changes, and the
// public unsubscribe page of every News mail.
type CommunicationPreferenceHandler struct {
	svc *commpref.Service
}

// NewCommunicationPreferenceHandler serves svc. A nil or disabled service answers
// every route 503.
func NewCommunicationPreferenceHandler(svc *commpref.Service) *CommunicationPreferenceHandler {
	return &CommunicationPreferenceHandler{svc: svc}
}

func communicationPreferenceError(c fiber.Ctx, err error) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	switch {
	case errors.Is(err, commpref.ErrDisabled):
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "communication_preferences_unavailable")
	case errors.Is(err, commpref.ErrTeamsUnavailable):
		obslog.Printf(c.Context(), log.Default(), "communication preferences: %v", err)
		c.Set(fiber.HeaderRetryAfter, "30")
		return problemCode(c, fiber.StatusServiceUnavailable, "Service Unavailable", "communication_preference_teams_unavailable")
	case errors.Is(err, commpref.ErrUnknownTeam):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "communication_preference_team_unknown")
	case errors.Is(err, commpref.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "communication_preference_invalid")
	case errors.Is(err, commpref.ErrFollowMembersOnly):
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "communication_preference_follow_members_only")
	case errors.Is(err, commpref.ErrSubjectInactive):
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "communication_preference_subject_inactive")
	}
	obslog.Printf(c.Context(), log.Default(), "communication preferences: %v", err)
	return problemCode(c, fiber.StatusInternalServerError, "Internal Server Error", "internal_error")
}

// communicationPreferencePerson is the signed-in person (never a service account).
func communicationPreferencePerson(c fiber.Ctx) (authn.Identity, error) {
	ident, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
	if !ok {
		return authn.Identity{}, refuse(problem(c, fiber.StatusUnauthorized, "Unauthorized"))
	}
	if ident.ServiceAccount {
		return authn.Identity{}, refuse(problemCode(c, fiber.StatusForbidden, "Forbidden", "communication_preference_person_only"))
	}
	return ident, nil
}

// Mine is GET /v1/users/me/communication-preferences: the Account center's screen.
//
//	@Summary		Kendi duyuru tercihlerini getir
//	@Description	Hesap Merkezi'nin "İletişim tercihleri" ekranı: her kanalın ana anahtarı, kulüp geneli ve kişinin ekipleri (alt ekipler dahil) için duyuru ve haber anahtarları, takip ettiği öteki ekipler ve takip edilebilecek herkese açık ekipler. Bunların her anahtarı channels'taki kanallar için verilir (bugün yalnız email). events etkinlik bildirimlerinin anahtarlarıdır: updates (bilet, değişiklik, iptal, görev) ve reminders (hatırlatma, geri bildirim) yalnız push, messages (düzenleyicinin mesajı) email ve push; hepsi kişi kapatana kadar açık. Kişinin içinde olduğu üst ekiplerde kinds.calisma (yalnız email) ekibin çalışma alanının e-postalarının anahtarıdır (bugün görevler); o da kişi kapatana kadar açık, öteki satırlarda yoktur. Telefon tercihleri açık kurulumda account da gelir: membership (ekip, grup ve yönetim üyelikleri, uygulama rolleri) ve security (hesap güvenliği), ikisi de yalnız push; kinds.calisma da görevler için push alır. Kapalı kurulumda account ve bu push yoktur. master.push telefona giden bütün bildirimleri kapatır; master.email yalnız duyuru ve haberi kapatır, etkinlik ve ekip çalışması bildirimlerine dokunmaz. Ekip adları Keycloak'tan okunur; okunamazsa 503 (communication_preference_teams_unavailable, Retry-After). Servis hesabı 403 alır.
//	@ID				getOwnCommunicationPreferences
//	@Tags			Hesabım
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{object}	commpref.Screen
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Servis hesabının token'ı (communication_preference_person_only)"
//	@Failure		503	{object}	openapi.Problem	"Duyuru tercihleri kapalı (communication_preferences_unavailable) ya da ekipler okunamıyor (communication_preference_teams_unavailable)"
//	@Router			/users/me/communication-preferences [get]
func (h *CommunicationPreferenceHandler) Mine(c fiber.Ctx) error {
	if !h.svc.Enabled() {
		return communicationPreferenceError(c, commpref.ErrDisabled)
	}
	ident, err := communicationPreferencePerson(c)
	if err != nil {
		return answered(err)
	}
	screen, err := h.svc.Mine(c.Context(), ident.ID)
	if err != nil {
		return communicationPreferenceError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(screen)
}

type communicationPreferenceItem struct {
	Category string          `json:"category"`
	Channel  string          `json:"channel"`
	Enabled  json.RawMessage `json:"enabled"`
}

type communicationTrackingItem struct {
	Enabled json.RawMessage `json:"enabled"`
}

type communicationPreferenceBody struct {
	Items    []communicationPreferenceItem `json:"items"`
	Tracking *communicationTrackingItem    `json:"tracking"`
}

// communicationPreferenceChange is one item of PUT
// /v1/users/me/communication-preferences' body, for the document.
type communicationPreferenceChange struct {
	// Category is all (the master switch), club:<kind> or
	// team:<groupId>:<kind>, kind duyuru or haber; team:<groupId>:calisma,
	// one of the person's own top teams; event:updates, event:reminders or
	// event:messages; or, where the phone's switches are on,
	// account:membership or account:security.
	Category string `json:"category" example:"club:duyuru"`
	// Channel is email for all, club, team and event:messages; push for all,
	// the event categories and, where the phone's switches are on, the account
	// categories and team:<groupId>:calisma.
	Channel string `json:"channel" enums:"email,push"`
	// Enabled is true or false; null forgets the choice.
	Enabled *bool `json:"enabled"`
} //	@name	CommunicationPreferenceChange

// communicationTrackingChange is the old tracking switch of PUT
// /v1/users/me/communication-preferences' body, for the document.
type communicationTrackingChange struct {
	// Enabled is true or false: checked, then ignored.
	Enabled bool `json:"enabled"`
} //	@name	CommunicationTrackingChange

// communicationPreferenceUpdate is PUT
// /v1/users/me/communication-preferences' body, for the document.
type communicationPreferenceUpdate struct {
	Items    []communicationPreferenceChange `json:"items"`
	Tracking *communicationTrackingChange    `json:"tracking"`
} //	@name	CommunicationPreferenceUpdate

// Update is PUT /v1/users/me/communication-preferences: {"items":
// [{"category", "channel", "enabled": true|false|null}], "tracking":
// {"enabled": true|false}}, null forgetting the choice, either part
// optional but not both. "tracking" is the old open and click tracking
// switch: since B9 (every mail is tracked) it is still checked, true or
// false, and then ignored, for one release, so an older Account center gets
// 200. It answers the new screen.
//
//	@Summary		Kendi duyuru tercihlerini değiştir
//	@Description	Girişli kişinin anahtarlarını değiştirir ve yeni ekranı döner. items: kategori (all, club:<tür>, team:<grupId>:<tür>; tür duyuru ya da haber; team:<grupId>:calisma, yalnız kişinin içinde olduğu üst ekip; ya da event:updates, event:reminders, event:messages), kanal (all, club, team ve event:messages için email; all ve event kategorileri için push; telefon tercihleri açık kurulumda account:membership, account:security ve team:<grupId>:calisma için de push; başka birleşim 400) ve enabled true, false ya da null (seçimi unut: anahtar üstteki ekipten ya da varsayılandan alır). En çok 200 değişiklik. tracking eski açılma ve tıklama takibi anahtarı: true ya da false olmalı, sonra yok sayılır (eski Hesap Merkezi için). İkisinden biri olmalı; bilinmeyen alan 400. Yalnız etkinlik bildirimleri, account kategorileri ve push'un ana anahtarı değişiyorsa ekipler okunamasa da yazılır; yanıt o zaman partial: true ile gelir ve ekip ve duyuru anahtarları boştur. Bir ekibin anahtarı, push'taki team:<grupId>:calisma da, ekipleri ister; okunamazsa hiçbiri yazılmaz (503). Ekibi takip etmek (kişinin içinde olmadığı ekip) yalnız kayıtlı kişilere açık. Silinmekte ya da silinmiş hesap 403. Servis hesabı 403 alır.
//	@ID				updateOwnCommunicationPreferences
//	@Tags			Hesabım
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		communicationPreferenceUpdate	true	"Değişiklikler ve eski takip anahtarı"
//	@Success		200		{object}	commpref.Screen
//	@Failure		400		{object}	openapi.Problem	"Gövde, kategori, kanal ya da değer geçersiz (communication_preference_invalid), ekip bilinmiyor (communication_preference_team_unknown)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabının token'ı (communication_preference_person_only), ekip takibi yalnız kayıtlı kişilere (communication_preference_follow_members_only), hesap silinmekte ya da silinmiş (communication_preference_subject_inactive)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		503		{object}	openapi.Problem	"Duyuru tercihleri kapalı (communication_preferences_unavailable) ya da ekipler okunamıyor (communication_preference_teams_unavailable)"
//	@Router			/users/me/communication-preferences [put]
func (h *CommunicationPreferenceHandler) Update(c fiber.Ctx) error {
	if !h.svc.Enabled() {
		return communicationPreferenceError(c, commpref.ErrDisabled)
	}
	ident, err := communicationPreferencePerson(c)
	if err != nil {
		return answered(err)
	}
	var body communicationPreferenceBody
	decoder := json.NewDecoder(bytes.NewReader(c.Body()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || (len(body.Items) == 0 && body.Tracking == nil) || len(body.Items) > commpref.MaxChanges {
		return communicationPreferenceError(c, commpref.ErrInvalid)
	}
	changes := make([]commpref.Change, 0, len(body.Items)+1)
	if body.Tracking != nil {
		var on bool
		switch strings.TrimSpace(string(body.Tracking.Enabled)) {
		case "true":
			on = true
		case "false":
		default:
			// Absent, null or anything else: the switch has no "forget".
			return communicationPreferenceError(c, commpref.ErrInvalid)
		}
		changes = append(changes, commpref.Change{Channel: commpref.ChannelEmail, Category: commpref.Tracking(), Enabled: &on})
	}
	for _, item := range body.Items {
		category, channel, err := h.svc.ParseSwitch(item.Category, item.Channel)
		if err != nil {
			return communicationPreferenceError(c, err)
		}
		change := commpref.Change{Channel: channel, Category: category}
		switch strings.TrimSpace(string(item.Enabled)) {
		case "true":
			on := true
			change.Enabled = &on
		case "false":
			off := false
			change.Enabled = &off
		case "null":
		default:
			// Absent or anything else: the request must say what it wants.
			return communicationPreferenceError(c, commpref.ErrInvalid)
		}
		changes = append(changes, change)
	}
	screen, err := h.svc.Update(c.Context(), ident.ID, changes)
	if err != nil {
		return communicationPreferenceError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(screen)
}

// unsubscribeTokenFrom reads the link token: the query (an RFC 8058
// one-click POST goes to the List-Unsubscribe address as it is), else the
// page's form.
func unsubscribeTokenFrom(c fiber.Ctx) string {
	if token := strings.TrimSpace(c.Query("t")); token != "" {
		return token
	}
	return strings.TrimSpace(c.FormValue("t"))
}

// The reaches of the page's buttons.
const unsubscribeReachField = "kapsam"

// unsubscribeForm is POST /v1/communication-preferences/unsubscribe's form
// body, for the document.
type unsubscribeForm struct {
	// T is the link's token, when the address does not carry it (the
	// page's buttons).
	T string `json:"t"`
	// Kapsam is the page's button: categories (the link's categories,
	// also when empty), sources (every kind of the link's sources) or all
	// (the channel's master switch).
	Kapsam string `json:"kapsam" enums:"categories,sources,all"`
	// ListUnsubscribe is One-Click for a mail client's one-click
	// unsubscribe (RFC 8058): the link's categories.
	ListUnsubscribe string `json:"List-Unsubscribe" enums:"One-Click"`
} //	@name	UnsubscribeForm

// UnsubscribePage is GET /v1/communication-preferences/unsubscribe: it names the
// categories the link is for and asks before it acts, so a mail scanner
// that opens the link turns nothing off. No cookie, no redirect.
//
//	@Summary		Abonelikten çıkış sayfasını aç
//	@Description	Her duyuru ve haber e-postasındaki abonelikten çıkış bağlantısı: bağlantının hangi postalar için olduğunu söyler ve üç düğmeyle sorar (yalnız bunlar, bu kaynaktan her şey, tümü); açmak bir şey kapatmaz. Çerez ve yönlendirme yok. Giriş yok: bağlantıdaki imzalı token (t) izindir. İstemci adresi başına dakikada 120 istek.
//	@ID				showUnsubscribePage
//	@Tags			Duyuru tercihleri
//	@Security
//	@Produce		html,plain
//	@Param			t	query		string	true	"Bağlantının imzalı token'ı"
//	@Success		200	{string}	string	"HTML sayfa"
//	@Failure		400	{string}	string	"Bağlantı geçersiz (HTML sayfa)"
//	@Failure		429	{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Failure		503	{string}	string	"Duyuru tercihleri kapalı (HTML sayfa)"
//	@Router			/communication-preferences/unsubscribe [get]
func (h *CommunicationPreferenceHandler) UnsubscribePage(c fiber.Ctx) error {
	if !h.svc.Enabled() {
		return unsubscribeErrorPage(c, commpref.ErrDisabled)
	}
	token := strings.TrimSpace(c.Query("t"))
	link, err := h.svc.ReadLink(c.Context(), token)
	if err != nil {
		return unsubscribeErrorPage(c, err)
	}
	labels := make([]string, 0, len(link.Categories))
	sources := make([]string, 0, len(link.Categories))
	for _, category := range link.Categories {
		labels = append(labels, category.Label)
		if !containsString(sources, category.Source) {
			sources = append(sources, category.Source)
		}
	}
	return renderPage(c, fiber.StatusOK, page{
		Title: "Bu postaları almak istemiyor musun?",
		Lines: []string{
			"Bu bağlantı şu postalar için: " + strings.Join(labels, ", ") + ".",
			"Yalnız bunları kapatabilir, bu kaynaktan gelen her şeyi kapatabilir ya da SKY LAB'ın bütün duyuru ve haber postalarından çıkabilirsin. Giriş kodu, bilet ve sertifika gibi hesap postaların bundan etkilenmez.",
		},
		Links:      []pageLink{{Label: "Tercihlerini Hesap Merkezi'nde yönet", URL: accountCenterLink(h.svc, link)}},
		Action:     commpref.UnsubscribePath,
		Token:      token,
		TokenField: "t",
		Choices: []pageChoice{
			{Name: unsubscribeReachField, Value: string(commpref.ReachCategories), Label: "Yalnız bunları kapat"},
			{Name: unsubscribeReachField, Value: string(commpref.ReachSources), Label: "Bu kaynaktan her şeyi kapat (" + strings.Join(sources, ", ") + ")"},
			{Name: unsubscribeReachField, Value: string(commpref.ReachAll), Label: "Tümünden çık"},
		},
	})
}

// accountCenterLink is the Account center page of the link's first
// category, which the screen shows first (bilet 09).
func accountCenterLink(svc *commpref.Service, link commpref.Link) string {
	if len(link.Categories) == 0 {
		return svc.Config().AccountCenterURL
	}
	return svc.Config().AccountCenterLink(link.Channel, link.Categories[0].Category)
}

func containsString(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}

// Unsubscribe is POST /v1/communication-preferences/unsubscribe: a button of the
// page, or a mail client's one-click unsubscribe (RFC 8058: the body is
// List-Unsubscribe=One-Click, form-encoded or multipart, the token in the
// address), which turns off exactly the link's categories. It can be
// repeated: a second POST answers as the first.
//
//	@Summary		Bağlantıyla abonelikten çık
//	@Description	Abonelikten çıkış sayfasının bir düğmesi (kapsam: categories, sources ya da all) ya da e-posta istemcisinin tek tıkla çıkışı (RFC 8058: gövde List-Unsubscribe=One-Click, token adreste; yalnız bağlantının kategorileri kapanır). Yalnız kapatma seçimleri yazar; hesap postaları (giriş kodu, bilet, sertifika) etkilenmez. Tekrarlanabilir. Silinmekte ya da silinmiş hesabın bağlantısı da başarılı sayılır (ona zaten posta gitmez). Giriş yok: imzalı token (t) izindir; adreste ya da formda. Tek tık yanıtı düz metindir (ok, invalid link, unavailable), yönlendirme yok; düğmenin yanıtı HTML sayfa. İstemci adresi başına dakikada 600 istek.
//	@ID				unsubscribeByLink
//	@Tags			Duyuru tercihleri
//	@Security
//	@Accept			multipart/form-data
//	@Produce		html,plain
//	@Param			t		query		string			false	"Bağlantının imzalı token'ı (tek tıkta adreste)"
//	@Param			body	body		unsubscribeForm	false	"Sayfa düğmesi: t ve kapsam; tek tık: List-Unsubscribe=One-Click. application/x-www-form-urlencoded da okunur"
//	@Success		200		{string}	string			"HTML sayfa ya da tek tıkta ok"
//	@Failure		400		{string}	string			"Bağlantı ya da kapsam geçersiz (HTML sayfa ya da invalid link)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"İstemci adresi başına dakikada 600 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Failure		503		{string}	string			"Duyuru tercihleri kapalı (HTML sayfa ya da unavailable)"
//	@Router			/communication-preferences/unsubscribe [post]
func (h *CommunicationPreferenceHandler) Unsubscribe(c fiber.Ctx) error {
	oneClick := c.FormValue("List-Unsubscribe") == "One-Click"
	reach := commpref.ReachCategories
	if !oneClick {
		parsed, err := commpref.ParseReach(c.FormValue(unsubscribeReachField))
		if err != nil {
			return unsubscribeErrorPage(c, err)
		}
		reach = parsed
	}
	var done commpref.Link
	var err error
	if !h.svc.Enabled() {
		err = commpref.ErrDisabled
	} else {
		done, err = h.svc.Unsubscribe(c.Context(), unsubscribeTokenFrom(c), reach)
	}
	// A person being erased or erased gets no mail anyway: done.
	if errors.Is(err, commpref.ErrSubjectInactive) {
		err = nil
	}
	if oneClick {
		// RFC 8058 §3.2: no redirect, no page to act on.
		c.Set(fiber.HeaderCacheControl, "no-store")
		switch {
		case err == nil:
			return c.Status(fiber.StatusOK).SendString("ok")
		case errors.Is(err, commpref.ErrDisabled):
			return c.Status(fiber.StatusServiceUnavailable).SendString("unavailable")
		case errors.Is(err, commpref.ErrLink):
			return c.Status(fiber.StatusBadRequest).SendString("invalid link")
		}
		obslog.Printf(c.Context(), log.Default(), "communication preferences: one-click unsubscribe: %v", err)
		return c.Status(fiber.StatusInternalServerError).SendString("error")
	}
	if err != nil {
		return unsubscribeErrorPage(c, err)
	}
	lines := []string{"Bu postalar artık sana gönderilmeyecek."}
	switch reach {
	case commpref.ReachSources:
		lines = []string{"Bu kaynaklardan gelen duyuru ve haber postaları artık sana gönderilmeyecek."}
	case commpref.ReachAll:
		lines = []string{"SKY LAB'ın duyuru ve haber postaları artık sana gönderilmeyecek. Hesap postaların (giriş kodu, bilet, sertifika) gelmeye devam eder."}
	}
	lines = append(lines, "Fikrini değiştirirsen tercihlerini Hesap Merkezi'nde yeniden açabilirsin.")
	return renderPage(c, fiber.StatusOK, page{
		Title: "Tercihin kaydedildi",
		Lines: lines,
		Links: []pageLink{{Label: "Hesap Merkezi", URL: accountCenterLink(h.svc, done)}},
	})
}

func unsubscribeErrorPage(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, commpref.ErrDisabled):
		return renderPage(c, fiber.StatusServiceUnavailable, page{
			Title: "Şu an yapılamıyor", Lines: []string{"Bu işlem şu an kullanılamıyor. Lütfen daha sonra yeniden dene."},
		})
	case errors.Is(err, commpref.ErrLink), errors.Is(err, commpref.ErrInvalid):
		return renderPage(c, fiber.StatusBadRequest, page{
			Title: "Bağlantı geçersiz", Lines: []string{"Bu bağlantı geçersiz. E-postadaki bağlantıyı eksiksiz açtığından emin ol."},
		})
	}
	obslog.Printf(c.Context(), log.Default(), "communication preferences: unsubscribe: %v", err)
	return renderPage(c, fiber.StatusInternalServerError, page{
		Title: "Bir sorun oldu", Lines: []string{"İşlem tamamlanamadı. Lütfen biraz sonra yeniden dene."},
	})
}
