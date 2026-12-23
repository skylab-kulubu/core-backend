package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/apppref"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// AppPreferencePath is the routes' root (docs/app-preferences.md).
const AppPreferencePath = "/v1/users/me/app-preferences"

// AppPreferenceHandler serves App preferences (docs/app-preferences.md, ADR
// 0081): an app's own namespace for the signed-in person, and Account
// center's summary and reset.
type AppPreferenceHandler struct {
	svc *apppref.Service
}

func NewAppPreferenceHandler(svc *apppref.Service) *AppPreferenceHandler {
	return &AppPreferenceHandler{svc: svc}
}

type appPreferenceItem struct {
	Value         json.RawMessage `json:"value"`
	SchemaVersion int             `json:"schemaVersion"`
	Version       int64           `json:"version"`
	UpdatedAt     time.Time       `json:"updatedAt"`
}

type appPreferenceSummary struct {
	App       string    `json:"app"`
	Keys      int       `json:"keys"`
	UpdatedAt time.Time `json:"updatedAt"`
} //	@name	AppPreferenceSummary

type appPreferenceBody struct {
	Value         json.RawMessage `json:"value"`
	SchemaVersion *int            `json:"schemaVersion"`
}

// appPreferenceWrite is PUT /v1/users/me/app-preferences/:app/:key's body,
// for the document.
type appPreferenceWrite struct {
	// Value is any JSON but null, at most 4096 bytes compact.
	Value any `json:"value"`
	// SchemaVersion is the app's own version of the value's shape, 1–1000;
	// left out it is 1.
	SchemaVersion int `json:"schemaVersion" minimum:"1" maximum:"1000" default:"1"`
} //	@name	AppPreferenceWrite

// appPreferenceEntry is appPreferenceItem for the document: its value is
// any JSON.
type appPreferenceEntry struct {
	Value         any       `json:"value"`
	SchemaVersion int       `json:"schemaVersion" example:"1"`
	Version       int64     `json:"version" example:"3"`
	UpdatedAt     time.Time `json:"updatedAt"`
} //	@name	AppPreferenceItem

// appPreferenceList is GET /v1/users/me/app-preferences/:app's answer, for
// the document.
type appPreferenceList struct {
	App string `json:"app" example:"forms"`
	// Items are the person's keys in the app; none is {}.
	Items map[string]appPreferenceEntry `json:"items"`
} //	@name	AppPreferenceList

// appPreferenceStored is PUT /v1/users/me/app-preferences/:app/:key's
// answer, for the document.
type appPreferenceStored struct {
	App           string    `json:"app" example:"forms"`
	Key           string    `json:"key" example:"formlarim.details"`
	Value         any       `json:"value"`
	SchemaVersion int       `json:"schemaVersion" example:"1"`
	Version       int64     `json:"version" example:"3"`
	UpdatedAt     time.Time `json:"updatedAt"`
} //	@name	AppPreferenceStored

// appPreferenceSummaries is GET /v1/users/me/app-preferences' answer, for
// the document.
type appPreferenceSummaries struct {
	Items []appPreferenceSummary `json:"items"`
} //	@name	AppPreferenceSummaries

func appPreferenceCaller(c fiber.Ctx) (apppref.Caller, bool) {
	ident, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
	if !ok {
		return apppref.Caller{}, false
	}
	return apppref.Caller{Person: ident.ID, Client: ident.Client, ServiceAccount: ident.ServiceAccount}, true
}

// appPreferenceError answers err. A refusal of the client and an unexpected
// error are logged with the request id and the app only: never the person
// or a value.
func appPreferenceError(c fiber.Ctx, app string, err error) error {
	switch {
	case errors.Is(err, apppref.ErrOff):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, apppref.ErrUnknownApp):
		return problemCode(c, fiber.StatusNotFound, "Not Found", "app_preference_unknown_app")
	case errors.Is(err, apppref.ErrPersonOnly):
		logAppPreference(c, app, "app_preference_person_only")
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "app_preference_person_only")
	case errors.Is(err, apppref.ErrWrongClient):
		logAppPreference(c, app, "app_preference_wrong_client")
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "app_preference_wrong_client")
	case errors.Is(err, apppref.ErrInvalidKey):
		return problemCode(c, fiber.StatusUnprocessableEntity, "Unprocessable Entity", "app_preference_invalid_key")
	case errors.Is(err, apppref.ErrInvalidValue):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "app_preference_invalid")
	case errors.Is(err, apppref.ErrValueTooLarge):
		return problemCode(c, fiber.StatusUnprocessableEntity, "Unprocessable Entity", "app_preference_value_too_large")
	case errors.Is(err, apppref.ErrQuota):
		return problemCode(c, fiber.StatusUnprocessableEntity, "Unprocessable Entity", "app_preference_quota_exceeded")
	case errors.Is(err, apppref.ErrConflict):
		return problemCode(c, fiber.StatusPreconditionFailed, "Precondition Failed", "app_preference_conflict")
	case errors.Is(err, apppref.ErrSubjectInactive):
		return problemCode(c, fiber.StatusForbidden, "Forbidden", "app_preference_subject_inactive")
	}
	var limited apppref.RateLimitedError
	if errors.As(err, &limited) {
		seconds := int(math.Ceil(limited.RetryAfter.Seconds()))
		if seconds < 1 {
			seconds = 1
		}
		c.Set(fiber.HeaderRetryAfter, strconv.Itoa(seconds))
		return problemWithFields(c, fiber.StatusTooManyRequests, "Too Many Requests",
			"Too many requests; retry after the given seconds.", "app_preference_rate_limited", fiber.Map{"retryAfterSeconds": seconds})
	}
	obslog.Printf(c.Context(), log.Default(), `{"event":"app_preference_error","correlation_id":%q,"app":%q,"error":%q}`, obs.RequestID(c), app, err.Error())
	return problemCode(c, fiber.StatusInternalServerError, "Internal Server Error", "internal_error")
}

func logAppPreference(c fiber.Ctx, app, code string) {
	obslog.Printf(c.Context(), log.Default(), `{"event":"app_preference_refused","correlation_id":%q,"app":%q,"code":%q}`, obs.RequestID(c), app, code)
}

// begin sets the answer's cache header and reads the caller: no store
// anywhere between the app and core, the app keeps its own cache.
func (h *AppPreferenceHandler) begin(c fiber.Ctx) (apppref.Caller, bool) {
	c.Set(fiber.HeaderCacheControl, "private, no-store")
	return appPreferenceCaller(c)
}

// Get is GET /v1/users/me/app-preferences/:app: every key the person has in
// the app, {"app", "items": {key: {value, schemaVersion, version,
// updatedAt}}}. None is "items": {}, not 404.
//
//	@Summary		Uygulamadaki tercihlerini getir
//	@Description	Girişli kişinin uygulamadaki bütün anahtarları; hiç yoksa items boş nesne (404 değil). Ad alanını token'ın azp'si (kesildiği istemci) seçer: azp, APP_PREFERENCE_CLIENTS'ta bu app'e eşli olmalı, değilse 403 (app_preference_wrong_client). Belge sayfasından denenince token api-docs istemcisinindir; api-docs APP_PREFERENCE_CLIENTS'ta bir uygulamaya eşlenmedikçe bilinen her app 403 alır. Servis hesabı 403 alır. Yanıt saklanmaz (private, no-store).
//	@ID				getAppPreferences
//	@Tags			Hesabım
//	@Security		keycloak
//	@Produce		json
//	@Param			app	path		string	true	"Uygulama adı (APP_PREFERENCE_CLIENTS'taki), ör. forms"
//	@Success		200	{object}	appPreferenceList
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Servis hesabının token'ı (app_preference_person_only) ya da token'ın istemcisi bu app'in değil (app_preference_wrong_client)"
//	@Failure		404	{object}	openapi.Problem	"App APP_PREFERENCE_CLIENTS'ta yok (app_preference_unknown_app)"
//	@Router			/users/me/app-preferences/{app} [get]
func (h *AppPreferenceHandler) Get(c fiber.Ctx) error {
	caller, ok := h.begin(c)
	if !ok {
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	}
	app := c.Params("app")
	items, err := h.svc.Get(c.Context(), caller, app)
	if err != nil {
		return appPreferenceError(c, app, err)
	}
	out := make(map[string]appPreferenceItem, len(items))
	for _, item := range items {
		out[item.Key] = appPreferenceItem{Value: item.Value, SchemaVersion: item.SchemaVersion, Version: item.Version, UpdatedAt: item.UpdatedAt}
	}
	return c.JSON(fiber.Map{"app": app, "items": out})
}

// parseIfMatch reads If-Match: absent is nil, "*" any stored version, a
// quoted version that one. Anything else matches nothing.
func parseIfMatch(header string) *apppref.Match {
	header = strings.TrimSpace(header)
	switch {
	case header == "":
		return nil
	case header == "*":
		return &apppref.Match{Any: true}
	}
	version, err := strconv.ParseInt(strings.Trim(header, `"`), 10, 64)
	if err != nil || version < 1 {
		return &apppref.Match{Version: -1}
	}
	return &apppref.Match{Version: version}
}

// Put is PUT /v1/users/me/app-preferences/:app/:key: {"value": <JSON>,
// "schemaVersion": 1} makes or replaces the key. It answers the stored item
// with its key and an ETag of its version; an If-Match that does not hold
// the stored version is 412.
//
//	@Summary		Uygulama tercihini yaz
//	@Description	Anahtarı yazar ya da değiştirir; saklanan değeri anahtarıyla ve sürümünü ETag'de döner. If-Match verilirse saklı sürüm tutmalı ("*" anahtar var olmalı), tutmazsa 412. Sınırlar: gövde 8 KiB, değer 4096 bayt, uygulamada kişi başına 32 anahtar ve 32 KiB; kişi başına dakikada 60 yazma (yazma, silme ve sıfırlama birlikte), aşılınca 429 (Retry-After, retryAfterSeconds). Ad alanını token'ın azp'si seçer: azp, APP_PREFERENCE_CLIENTS'ta bu app'e eşli olmalı. Belge sayfasının api-docs istemcisi bir uygulamaya eşlenmedikçe 403 alır. Silinmekte ya da silinmiş hesap 403. Servis hesabı 403 alır.
//	@ID				putAppPreference
//	@Tags			Hesabım
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			app			path		string				true	"Uygulama adı (APP_PREFERENCE_CLIENTS'taki), ör. forms"
//	@Param			key			path		string				true	"Anahtar: küçük harf, rakam, nokta, alt çizgi, tire; en çok 64 karakter"
//	@Param			If-Match	header		string				false	"Beklenen sürüm (tırnaklı ya da tırnaksız) ya da *"
//	@Param			body		body		appPreferenceWrite	true	"Değer ve şema sürümü"
//	@Success		200			{object}	appPreferenceStored
//	@Header			200			{string}	ETag	"Saklanan sürüm, tırnaklı"
//	@Failure		400			{object}	openapi.Problem	"Gövde okunamadı, bilinmeyen alan, değer null ya da şema sürümü 1–1000 dışında (app_preference_invalid)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Servis hesabının token'ı (app_preference_person_only), token'ın istemcisi bu app'in değil (app_preference_wrong_client), hesap silinmekte ya da silinmiş (app_preference_subject_inactive)"
//	@Failure		404			{object}	openapi.Problem	"App APP_PREFERENCE_CLIENTS'ta yok (app_preference_unknown_app)"
//	@Failure		412			{object}	openapi.Problem	"If-Match saklı sürümü tutmuyor (app_preference_conflict)"
//	@Failure		413			{object}	openapi.Problem	"Gövde 8 KiB'tan büyük (app_preference_body_too_large); gövde 16 KiB'den büyükse body_too_large (max)"
//	@Failure		422			{object}	openapi.Problem	"Anahtar geçersiz (app_preference_invalid_key), değer 4096 bayttan büyük (app_preference_value_too_large), uygulama kotası aşıldı (app_preference_quota_exceeded)"
//	@Failure		429			{object}	openapi.Problem	"Kişi başına dakikada 60 yazma aşıldı (app_preference_rate_limited)"
//	@Router			/users/me/app-preferences/{app}/{key} [put]
func (h *AppPreferenceHandler) Put(c fiber.Ctx) error {
	caller, ok := h.begin(c)
	if !ok {
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	}
	app, key := c.Params("app"), c.Params("key")
	if bodyLen(c) > apppref.MaxBodyBytes {
		h.svc.Metrics().Record(app, apppref.OpPut, "too_large")
		return problemCode(c, fiber.StatusRequestEntityTooLarge, "Payload Too Large", "app_preference_body_too_large")
	}
	var body appPreferenceBody
	decoder := json.NewDecoder(bytes.NewReader(c.Body()))
	decoder.DisallowUnknownFields()
	schemaVersion := 0
	if err := decoder.Decode(&body); err != nil || decoder.More() {
		body = appPreferenceBody{}
	} else if body.SchemaVersion != nil {
		schemaVersion = *body.SchemaVersion
		if schemaVersion == 0 {
			// An explicit 0 is out of range, not the default.
			schemaVersion = -1
		}
	}
	item, err := h.svc.Put(c.Context(), caller, app, key, body.Value, schemaVersion, parseIfMatch(c.Get(fiber.HeaderIfMatch)))
	if err != nil {
		return appPreferenceError(c, app, err)
	}
	c.Set(fiber.HeaderETag, `"`+strconv.FormatInt(item.Version, 10)+`"`)
	return c.JSON(fiber.Map{
		"app": app, "key": item.Key, "value": item.Value, "schemaVersion": item.SchemaVersion,
		"version": item.Version, "updatedAt": item.UpdatedAt,
	})
}

// DeleteKey is DELETE /v1/users/me/app-preferences/:app/:key: the app's
// default is back. A missing key is 204 too.
//
//	@Summary		Uygulama tercihini sil
//	@Description	Anahtarı siler: uygulamanın varsayılanı geri gelir. Olmayan anahtar da 204. Kişi başına dakikada 60 yazmadan sayılır, aşılınca 429 (Retry-After, retryAfterSeconds). Ad alanını token'ın azp'si seçer: azp, APP_PREFERENCE_CLIENTS'ta bu app'e eşli olmalı. Belge sayfasının api-docs istemcisi bir uygulamaya eşlenmedikçe 403 alır. Servis hesabı 403 alır.
//	@ID				deleteAppPreference
//	@Tags			Hesabım
//	@Security		keycloak
//	@Produce		json
//	@Param			app	path	string	true	"Uygulama adı (APP_PREFERENCE_CLIENTS'taki), ör. forms"
//	@Param			key	path	string	true	"Anahtar"
//	@Success		204	"Silindi ya da yoktu"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Servis hesabının token'ı (app_preference_person_only) ya da token'ın istemcisi bu app'in değil (app_preference_wrong_client)"
//	@Failure		404	{object}	openapi.Problem	"App APP_PREFERENCE_CLIENTS'ta yok (app_preference_unknown_app)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422	{object}	openapi.Problem	"Anahtar geçersiz (app_preference_invalid_key)"
//	@Failure		429	{object}	openapi.Problem	"Kişi başına dakikada 60 yazma aşıldı (app_preference_rate_limited)"
//	@Router			/users/me/app-preferences/{app}/{key} [delete]
func (h *AppPreferenceHandler) DeleteKey(c fiber.Ctx) error {
	caller, ok := h.begin(c)
	if !ok {
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	}
	app := c.Params("app")
	if err := h.svc.DeleteKey(c.Context(), caller, app, c.Params("key")); err != nil {
		return appPreferenceError(c, app, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// Reset is DELETE /v1/users/me/app-preferences/:app: every key of the app
// goes. The app's own client and Account center may.
//
//	@Summary		Uygulamadaki tercihlerini sıfırla
//	@Description	Kişinin uygulamadaki bütün anahtarlarını siler. Token'ın azp'si ya bu app'e ya da Hesap Merkezi'nin ad alanına (account) eşli olmalı (APP_PREFERENCE_CLIENTS); Hesap Merkezi her uygulamayı sıfırlayabilir. Belge sayfasının api-docs istemcisi bir uygulamaya eşlenmedikçe 403 alır. Kişi başına dakikada 60 yazmadan sayılır, aşılınca 429 (Retry-After, retryAfterSeconds). Servis hesabı 403 alır.
//	@ID				resetAppPreferences
//	@Tags			Hesabım
//	@Security		keycloak
//	@Produce		json
//	@Param			app	path	string	true	"Uygulama adı (APP_PREFERENCE_CLIENTS'taki), ör. forms"
//	@Success		204	"Sıfırlandı"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Servis hesabının token'ı (app_preference_person_only) ya da token'ın istemcisi ne bu app'in ne Hesap Merkezi'nin (app_preference_wrong_client)"
//	@Failure		404	{object}	openapi.Problem	"App APP_PREFERENCE_CLIENTS'ta yok (app_preference_unknown_app)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		429	{object}	openapi.Problem	"Kişi başına dakikada 60 yazma aşıldı (app_preference_rate_limited)"
//	@Router			/users/me/app-preferences/{app} [delete]
func (h *AppPreferenceHandler) Reset(c fiber.Ctx) error {
	caller, ok := h.begin(c)
	if !ok {
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	}
	app := c.Params("app")
	if err := h.svc.Reset(c.Context(), caller, app); err != nil {
		return appPreferenceError(c, app, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// Summary is GET /v1/users/me/app-preferences, Account center's only:
// {"items": [{"app", "keys", "updatedAt"}]} for each app that holds a
// preference. No value.
//
//	@Summary		Uygulama tercihlerinin özetini getir
//	@Description	Hesap Merkezi'nin ekranı: kişinin tercih tuttuğu her uygulama için anahtar sayısı ve son değişiklik; değer yok. Yalnız token'ı Hesap Merkezi'nin ad alanına (account) eşli bir istemciye kesilmiş kişi okur (APP_PREFERENCE_CLIENTS); başka her istemci, belge sayfasının api-docs istemcisi dahil, 403 alır. Servis hesabı 403 alır.
//	@ID				listAppPreferenceSummaries
//	@Tags			Hesabım
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{object}	appPreferenceSummaries
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Servis hesabının token'ı (app_preference_person_only) ya da token'ın istemcisi Hesap Merkezi'nin değil (app_preference_wrong_client)"
//	@Router			/users/me/app-preferences [get]
func (h *AppPreferenceHandler) Summary(c fiber.Ctx) error {
	caller, ok := h.begin(c)
	if !ok {
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	}
	summaries, err := h.svc.Summaries(c.Context(), caller)
	if err != nil {
		return appPreferenceError(c, "", err)
	}
	out := make([]appPreferenceSummary, 0, len(summaries))
	for _, sum := range summaries {
		out = append(out, appPreferenceSummary{App: sum.App, Keys: sum.Keys, UpdatedAt: sum.UpdatedAt})
	}
	return c.JSON(fiber.Map{"items": out})
}
