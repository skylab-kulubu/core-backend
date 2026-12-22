package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
	"github.com/skylab-kulubu/core-backend/internal/shell"
	"github.com/skylab-kulubu/core-backend/internal/user"
	"github.com/skylab-kulubu/skykit-go/obs"
)

// ShellPath is the apps launcher and profile picture of every product's
// header (docs/shell.md).
const ShellPath = "/v1/users/me/shell"

// ShellAppsSource answers the apps a person may open and whether the answer
// was remembered (shell.Launcher). A non-nil error says some apps could not
// be read; the list is still the answer.
type ShellAppsSource interface {
	For(ctx context.Context, userID uuid.UUID) ([]shell.App, bool, error)
}

// ShellProfileSource reads a person's core record without writing it
// (user.PostgresStore.Get): the shell neither opens a record nor syncs one
// from the token. A person without one is user.ErrNotFound.
type ShellProfileSource interface {
	Get(ctx context.Context, id uuid.UUID) (user.User, error)
}

// ShellHandler answers GET /v1/users/me/shell.
type ShellHandler struct {
	apps      ShellAppsSource
	profiles  ShellProfileSource
	addresses func() media.Addresses
	logger    *log.Logger
}

// NewShellHandler answers the apps from apps and the profile picture from
// profiles, at the addresses addresses builds; a nil apps answers no app, a
// nil profiles no picture.
func NewShellHandler(apps ShellAppsSource, profiles ShellProfileSource, addresses func() media.Addresses) *ShellHandler {
	return &ShellHandler{apps: apps, profiles: profiles, addresses: addresses, logger: log.Default()}
}

// shellPicture is the person's profile picture.
type shellPicture struct {
	// URL is the picture's card size (400 px), or the picture itself when
	// core has no card size of it, on the public CDN.
	URL string `json:"url" example:"https://cdn.yildizskylab.com/profile-picture/0f3c/card.webp"`
} //	@name	ShellProfilePicture

// shellAnswer is the header every product shows.
type shellAnswer struct {
	// Apps are the apps of the catalogue (config/shell-apps.json) the
	// person may open on this deployment, in the catalogue's order. An app
	// whose rule cannot be read now is left out. Only a hint for the
	// launcher: each app decides every request itself.
	Apps []shell.App `json:"apps" validate:"required"`
	// Incomplete is true when the rule of one or more apps could not be read
	// now, and absent otherwise: an app missing from this answer may still
	// be the person's. Ask again after about ten seconds.
	Incomplete bool `json:"incomplete,omitempty"`
	// ProfilePicture is the person's picture in core, null when they have
	// none or have no core record (openapi.nullableProperties).
	ProfilePicture *shellPicture `json:"profilePicture" validate:"required"`
} //	@name	MyShell

// Get answers GET /v1/users/me/shell.
//
//	@Summary		Uygulama başlatıcımı ve fotoğrafımı getir
//	@Description	Her ürünün üst çubuğu için: kişinin açabildiği uygulamalar (katalog sırasıyla, bu ortamın adresleriyle) ve profil fotoğrafının adresi. Kurallar core'un servis hesabıyla Keycloak'tan okunur, token'ın içeriğinden değil; bu yüzden aud içinde core olan her ürünün kişi token'ı aynı yanıtı alır. Kuralı okunamayan uygulama yanıtta yer almaz; yanıt yine 200 olur, incomplete: true taşır ve önbelleklenmez: listede olmayan uygulama kişiye kapalı sayılmaz, yaklaşık on saniye sonra yeniden sorulur. Fotoğraf core'daki kayıttan gelir (kart boyutu, yoksa resmin kendisi); kayıt ya da fotoğraf yoksa null. Bu uç core kaydı açmaz, token'dan kayıt eşitlemez. Yalnız ipucudur: her uygulama kendi isteğine yeniden karar verir. Tam yanıt kişi başına bir dakika önbelleklenebilir.
//	@ID				getMyShell
//	@Tags			Hesabım
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{object}	shellAnswer
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz, ya da hesap kapalı (silinmekte; hesap erişim kapısı)"
//	@Failure		403	{object}	openapi.Problem	"Servis hesabı: yalnız kişi token'ı"
//	@Failure		503	{object}	openapi.Problem	"Hesap erişim kapısı şu an okunamadı; yeniden deneyin (Retry-After)"
//	@Router			/users/me/shell [get]
func (h *ShellHandler) Get(c fiber.Ctx) error {
	ident, ok := c.Locals(authn.LocalsIdentity).(authn.Identity)
	if !ok {
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	}
	if ident.ServiceAccount {
		return problem(c, fiber.StatusForbidden, "Forbidden")
	}
	apps, whole := h.appsOf(c, ident.ID)
	answer := shellAnswer{Apps: apps, Incomplete: !whole, ProfilePicture: h.pictureOf(c, ident.ID)}
	c.Set(fiber.HeaderCacheControl, "private, max-age=60")
	if !whole {
		c.Set(fiber.HeaderCacheControl, "private, no-store")
	}
	c.Set(fiber.HeaderVary, fiber.HeaderAuthorization)
	return c.JSON(answer)
}

// appsOf never fails the answer: apps that cannot be read are left out, the
// list is then not whole and the read is logged.
func (h *ShellHandler) appsOf(c fiber.Ctx, userID uuid.UUID) (apps []shell.App, whole bool) {
	if h.apps == nil {
		return []shell.App{}, true
	}
	apps, remembered, err := h.apps.For(c.Context(), userID)
	if apps == nil {
		apps = []shell.App{}
	}
	if !remembered {
		h.log(c, "shell_apps", len(apps), err)
	}
	return apps, err == nil
}

// pictureOf is the person's profile picture, nil without one. A record that
// cannot be read answers none and is logged.
func (h *ShellHandler) pictureOf(c fiber.Ctx, userID uuid.UUID) *shellPicture {
	if h.profiles == nil {
		return nil
	}
	u, err := h.profiles.Get(c.Context(), userID)
	if errors.Is(err, user.ErrNotFound) {
		return nil
	}
	if err != nil {
		// The store's error is left out: it is not checked to name nobody.
		h.log(c, "shell_profile_picture", 0, errors.New("the record could not be read"))
		return nil
	}
	if u.AccountState != user.AccountActive {
		return nil
	}
	addresses := media.Addresses{}
	if h.addresses != nil {
		addresses = h.addresses()
	}
	if card, ok := addresses.LinkedSizes(u.ProfilePicture)[media.SizeCard]; ok && card.URL != "" {
		return &shellPicture{URL: card.URL}
	}
	if u.ProfilePictureURL != "" {
		return &shellPicture{URL: addresses.Object(u.ProfilePictureURL)}
	}
	return nil
}

// log writes one JSON line per read: the event, the request's correlation
// id, the outcome and, for the apps, how many came back. The person never
// appears; err names nobody.
func (h *ShellHandler) log(c fiber.Ctx, eventName string, count int, err error) {
	if h.logger == nil {
		return
	}
	event := struct {
		Event         string `json:"event"`
		CorrelationID string `json:"correlation_id"`
		Outcome       string `json:"outcome"`
		Apps          *int   `json:"apps,omitempty"`
		Error         string `json:"error,omitempty"`
	}{Event: eventName, CorrelationID: obs.RequestID(c), Outcome: "fetched"}
	if eventName == "shell_apps" {
		event.Apps = &count
	}
	if err != nil {
		event.Outcome = "unavailable"
		event.Error = err.Error()
	}
	if payload, marshalErr := json.Marshal(event); marshalErr == nil {
		obslog.Print(c.Context(), h.logger, string(payload))
	}
}
