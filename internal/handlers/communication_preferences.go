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
		log.Printf("communication preferences: %v", err)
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
	log.Printf("communication preferences: %v", err)
	return problem(c, fiber.StatusInternalServerError, "Internal Server Error")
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
//	@Description	Çağıran kişinin duyuru tercihlerini döner: her kanalın ana anahtarı, kulüp geneli ve kişinin ekipleri (alt ekipler dahil) için duyuru ve haber anahtarları, takip ettiği öteki ekipler ve takip edilebilecek herkese açık ekipler. Her anahtar kanal başına verilir; şu an tek kanal email.
//	@Description
//	@Description	Yetki: kişi token'ı; ek rol gerekmez, yalnız kendi tercihleri için. Servis hesabı 403 alır.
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
	// all (the channel's master switch), club:<kind> or
	// team:<groupId>:<kind>; kind is duyuru or haber.
	Category string `json:"category" example:"club:duyuru"`
	Channel  string `json:"channel" enums:"email"`
	// true or false; null removes the choice.
	Enabled *bool `json:"enabled"`
} //	@name	CommunicationPreferenceChange

// communicationTrackingChange is the old tracking switch of PUT
// /v1/users/me/communication-preferences' body, for the document.
type communicationTrackingChange struct {
	// Deprecated: must be true or false and is then ignored.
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
//	@Description	Çağıran kişinin anahtarlarını değiştirir ve güncel tercihleri döner. items'taki her değişiklik kategori (all, club:<tür> ya da team:<grupId>:<tür>; tür duyuru ya da haber), kanal (email) ve enabled taşır: true, false ya da null; null seçimi siler ve anahtar değerini üst ekipten ya da varsayılandan alır. En çok 200 değişiklik gönderilir, bilinmeyen alan reddedilir; items ya da tracking'den en az biri gerekir. tracking kullanımdan kalktı: true ya da false olmalıdır ve yok sayılır. Kişinin içinde olmadığı bir ekibi takip etmek yalnız üyelere açıktır.
//	@Description
//	@Description	Yetki: kişi token'ı; ek rol gerekmez, yalnız kendi tercihleri için. Servis hesabı ve silinmekte olan ya da silinmiş hesap 403 alır.
//	@ID				updateOwnCommunicationPreferences
//	@Tags			Hesabım
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		communicationPreferenceUpdate	true	"Değişiklikler (items) ve kullanımdan kalkmış takip anahtarı (tracking)"
//	@Success		200		{object}	commpref.Screen
//	@Failure		400		{object}	openapi.Problem	"Gövde, kategori, kanal ya da değer geçersiz (communication_preference_invalid), ekip bilinmiyor (communication_preference_team_unknown)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Servis hesabının token'ı (communication_preference_person_only), ekip takibi yalnız üyelere açık (communication_preference_follow_members_only), hesap silinmekte ya da silinmiş (communication_preference_subject_inactive)"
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
		category, err := commpref.ParseCategory(item.Category)
		if err != nil {
			return communicationPreferenceError(c, err)
		}
		channel, err := commpref.ParseChannel(item.Channel)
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
	// The link's token, when the address does not carry it (the page's
	// buttons).
	T string `json:"t"`
	// The page's button: categories (the link's categories), sources
	// (every kind of the link's sources) or all (the channel's master
	// switch).
	Kapsam string `json:"kapsam" enums:"categories,sources,all"`
	// One-Click for an e-mail client's one-click unsubscribe (RFC 8058):
	// turns off the link's categories.
	ListUnsubscribe string `json:"List-Unsubscribe" enums:"One-Click"`
} //	@name	UnsubscribeForm

// UnsubscribePage is GET /v1/communication-preferences/unsubscribe: it names the
// categories the link is for and asks before it acts, so a mail scanner
// that opens the link turns nothing off. No cookie, no redirect.
//
//	@Summary		Abonelikten çıkış sayfasını aç
//	@Description	Her duyuru ve haber e-postasındaki abonelikten çıkış bağlantısının açtığı HTML sayfa: bağlantının hangi e-postalar için olduğunu gösterir ve üç seçenek sunar: yalnız bunlar, bu kaynaktan her şey ya da tümü. Sayfayı açmak bir şey kapatmaz; çerez ve yönlendirme yoktur. İstemci adresi başına dakikada 120 istek yapılabilir.
//	@Description
//	@Description	Yetki: gerekmez; bağlantıdaki imzalı token (t) yetkidir.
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
//	@Description	Abonelikten çıkış sayfasının bir düğmesi (kapsam: categories, sources ya da all) ya da e-posta istemcisinin tek tıkla çıkışı (RFC 8058: gövde List-Unsubscribe=One-Click, token adreste; yalnız bağlantının kategorileri kapanır). Yalnız kapatma seçimi yazar; giriş kodu, bilet ve sertifika gibi hesap e-postaları etkilenmez. İstek tekrarlanabilir; silinmekte olan ya da silinmiş hesabın bağlantısı da başarılı sayılır. Tek tık yanıtı düz metindir (ok, invalid link ya da unavailable) ve yönlendirme yapılmaz; düğmeye HTML sayfa döner. İstemci adresi başına dakikada 600 istek yapılabilir.
//	@Description
//	@Description	Yetki: gerekmez; bağlantının imzalı token'ı (t) adreste ya da formda gönderilir.
//	@ID				unsubscribeByLink
//	@Tags			Duyuru tercihleri
//	@Security
//	@Accept			multipart/form-data
//	@Produce		html,plain
//	@Param			t		query		string			false	"Bağlantının imzalı token'ı (tek tıkta adreste)"
//	@Param			body	body		unsubscribeForm	false	"Sayfa düğmesi: t ve kapsam; tek tık: List-Unsubscribe=One-Click. application/x-www-form-urlencoded da okunur"
//	@Success		200		{string}	string			"HTML sayfa ya da tek tıkta ok"
//	@Failure		400		{string}	string			"Bağlantı ya da kapsam geçersiz (HTML sayfa ya da invalid link)"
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
		log.Printf("communication preferences: one-click unsubscribe: %v", err)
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
	log.Printf("communication preferences: unsubscribe: %v", err)
	return renderPage(c, fiber.StatusInternalServerError, page{
		Title: "Bir sorun oldu", Lines: []string{"İşlem tamamlanamadı. Lütfen biraz sonra yeniden dene."},
	})
}
