package handlers

import (
	"errors"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/authn"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/middlewares"
	"github.com/skylab-kulubu/core-backend/internal/user"
)

type MeHandler struct {
	users user.Service
	media media.Service
}

func NewMeHandler(users user.Service, media media.Service) *MeHandler {
	return &MeHandler{users: users, media: media}
}

type meBody struct {
	FirstName  string `json:"firstName" example:"Ayşe"`
	LastName   string `json:"lastName" example:"Işık"`
	Linkedin   string `json:"linkedin"`
	University string `json:"university"`
	Faculty    string `json:"faculty"`
	Department string `json:"department"`
} //	@name	MyProfileReplace

type mePatchBody struct {
	FirstName  *string `json:"firstName"`
	LastName   *string `json:"lastName"`
	Linkedin   *string `json:"linkedin"`
	University *string `json:"university"`
	Faculty    *string `json:"faculty"`
	Department *string `json:"department"`
} //	@name	MyProfilePatch

// meProfilePictureForm is POST /v1/users/me/profile-picture's form, for the
// document: the picture in image, or in file.
type meProfilePictureForm struct {
	Image []byte `json:"image" swaggertype:"string" format:"binary"`
	File  []byte `json:"file" swaggertype:"string" format:"binary"`
} //	@name	ProfilePictureUpload

func meError(c fiber.Ctx, err error) error {
	if handled, problemErr := purposeProblem(c, err); handled {
		return problemErr
	}
	var invalid *user.InvalidError
	switch {
	case errors.Is(err, fiber.ErrUnauthorized):
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	case errors.Is(err, user.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.As(err, &invalid):
		return problemWithFields(c, fiber.StatusBadRequest, "Bad Request", "Bad Request", "profile_invalid", fiber.Map{"field": invalid.Field})
	case errors.Is(err, user.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "profile_invalid")
	case errors.Is(err, media.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "media_invalid")
	case errors.Is(err, user.ErrYTUManaged):
		return problemCode(c, fiber.StatusConflict, "Conflict", ytuManagedCode)
	case errors.Is(err, media.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, user.ErrAccountBlocked):
		// /me is the caller's own account: a blocked subject is refused the
		// same way the JIT guard and short-link attribution refuse its token.
		c.Set(fiber.HeaderCacheControl, "no-store")
		c.Set(fiber.HeaderWWWAuthenticate, `Bearer error="invalid_token"`)
		return problemCode(c, fiber.StatusUnauthorized, "Unauthorized", middlewares.CodeAccountBlocked)
	default:
		return err
	}
}

// meUser is the caller's own view of their User shadow. It is the only
// payload that carries phone (read-only in Account center until phone
// verification exists); the domain struct keeps `json:"-"` so admin cards,
// rosters, search results, SkyPass and ticket payloads never pick it up.
//
// ytuLinked tells the caller that university, faculty and department follow
// the YTÜ Microsoft login and are read-only (an edit that changes them is
// refused with 409 `ytu_managed_field`). It is always present so a client
// never mistakes an older core for a non-YTÜ person.
type meUser struct {
	user.User
	Phone     string `json:"phone,omitempty"`
	YTULinked bool   `json:"ytuLinked"`
	// ProfilePictureSizes are the picture's card and page addresses, built
	// like the Media JSON's sizes.
	ProfilePictureSizes map[string]media.ImageAddress `json:"profilePictureSizes,omitempty"`
} //	@name	MyProfile

// ytuManagedCode is the problem code for an edit that would change a
// university, faculty or department that follows the YTÜ login.
const ytuManagedCode = "ytu_managed_field"

// GetMe answers GET /v1/users/me: the caller's own User shadow.
//
//	@Summary		Kendi kaydımı getir
//	@Description	Girişli kişinin core kaydı. Telefon (salt okunur) yalnız bu yanıtta döner. ytuLinked true ise üniversite, fakülte ve bölüm YTÜ girişinden gelir ve burada değiştirilemez. Profil fotoğrafının adresi ve kart, sayfa boyutları.
//	@ID				getMe
//	@Tags			Hesabım
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{object}	meUser
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Router			/users/me [get]
func (h *MeHandler) GetMe(c fiber.Ctx) error {
	u, ok := c.Locals(authn.LocalsUser).(user.User)
	if !ok {
		return fiber.ErrUnauthorized
	}
	return c.JSON(h.view(u))
}

func (h *MeHandler) identityID(c fiber.Ctx) (user.User, error) {
	u, ok := c.Locals(authn.LocalsUser).(user.User)
	if !ok {
		return user.User{}, fiber.ErrUnauthorized
	}
	return u, nil
}

// PutMe answers PUT /v1/users/me: every profile field, as given.
//
//	@Summary		Kendi profilimi yaz
//	@Description	Profil alanlarının hepsini yazar: verilmeyen alan boşalır. ytuLinked kişide üniversite, fakülte ya da bölümü değiştiren yazım 409 ytu_managed_field. E-posta, kullanıcı adı ve telefon burada değişmez. Ad ve soyadın sahibi Keycloak'tır: yalnız burada yazılan ad birkaç dakika içinde Keycloak'takine döner, ad Hesap Merkezi'nden değişir. Yanıt GET /users/me ile aynı.
//	@ID				replaceMe
//	@Tags			Hesabım
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body	meBody	true	"Profilin tamamı"
//	@Success		200	{object}	meUser
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı ya da bir alan geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz, ya da hesap silinmekte"
//	@Failure		404	{object}	openapi.Problem	"core kaydı yok"
//	@Failure		409	{object}	openapi.Problem	"YTÜ girişinden gelen alan değişiyor (ytu_managed_field)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/users/me [put]
func (h *MeHandler) PutMe(c fiber.Ctx) error {
	u, err := h.identityID(c)
	if err != nil {
		return meError(c, err)
	}
	var body meBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	updated, err := h.users.Replace(c.Context(), u.ID, user.ProfileUpdate{
		FirstName:  body.FirstName,
		LastName:   body.LastName,
		Linkedin:   body.Linkedin,
		University: body.University,
		Faculty:    body.Faculty,
		Department: body.Department,
	})
	if err != nil {
		return meError(c, err)
	}
	return c.JSON(h.view(updated))
}

// PatchMe answers PATCH /v1/users/me: the profile fields given.
//
//	@Summary		Kendi profilimi güncelle
//	@Description	Yalnız verilen alanları yazar; verilmeyen alan kalır. ytuLinked kişide üniversite, fakülte ya da bölümü değiştiren yazım 409 ytu_managed_field. Ad ve soyadın sahibi Keycloak'tır: yalnız burada yazılan ad birkaç dakika içinde Keycloak'takine döner, ad Hesap Merkezi'nden değişir. Yanıt GET /users/me ile aynı.
//	@ID				updateMe
//	@Tags			Hesabım
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body	mePatchBody	true	"Değişecek alanlar"
//	@Success		200	{object}	meUser
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı ya da bir alan geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz, ya da hesap silinmekte"
//	@Failure		404	{object}	openapi.Problem	"core kaydı yok"
//	@Failure		409	{object}	openapi.Problem	"YTÜ girişinden gelen alan değişiyor (ytu_managed_field)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/users/me [patch]
func (h *MeHandler) PatchMe(c fiber.Ctx) error {
	u, err := h.identityID(c)
	if err != nil {
		return meError(c, err)
	}
	var body mePatchBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	updated, err := h.users.Patch(c.Context(), u.ID, user.ProfilePatch{
		FirstName:  body.FirstName,
		LastName:   body.LastName,
		Linkedin:   body.Linkedin,
		University: body.University,
		Faculty:    body.Faculty,
		Department: body.Department,
	})
	if err != nil {
		return meError(c, err)
	}
	return c.JSON(h.view(updated))
}

// ProfilePicture answers POST /v1/users/me/profile-picture: the caller's
// new profile picture.
//
//	@Summary		Profil fotoğrafımı yükle
//	@Description	image (yoksa file) alanındaki resmi kişinin profil fotoğrafı yapar: JPEG, PNG, WebP ya da GIF, en çok 5 MiB; yeniden kodlanır (en çok 2560 piksel), kart (400) ve sayfa (1200) boyutları üretilir. Kişi başına yükleme bütçesi (yükleme sayısı ve günlük bayt) aşılınca 429 media_rate_limited (Retry-After). Yanıt GET /users/me ile aynı.
//	@ID				uploadMyProfilePicture
//	@Tags			Hesabım
//	@Security		keycloak
//	@Accept			multipart/form-data
//	@Produce		json
//	@Param			body	body	meProfilePictureForm	true	"Resim, image ya da file alanında"
//	@Success		200	{object}	meUser
//	@Failure		400	{object}	openapi.Problem	"Dosya yok, resim okunamadı ya da dosya adı geçersiz (media_name_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz, ya da hesap silinmekte"
//	@Failure		413	{object}	openapi.Problem	"Dosya 5 MiB'tan ya da resim piksel sınırından büyük (media_too_large, media_image_too_large)"
//	@Failure		415	{object}	openapi.Problem	"Dosyanın türü kabul edilmiyor (media_type_not_allowed)"
//	@Failure		429	{object}	openapi.Problem	"Kişinin yükleme bütçesi aşıldı (media_rate_limited)"
//	@Failure		503	{object}	openapi.Problem	"core başka resimleri çözüyor; yeniden deneyin (media_busy)"
//	@Router			/users/me/profile-picture [post]
func (h *MeHandler) ProfilePicture(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return meError(c, err)
	}
	u, err := h.identityID(c)
	if err != nil {
		return meError(c, err)
	}
	header, err := c.FormFile("image")
	if err != nil || header == nil {
		header, err = c.FormFile("file")
	}
	if err != nil || header == nil {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "file_required")
	}
	f, err := header.Open()
	if err != nil {
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "file_unreadable")
	}
	defer f.Close()
	data, err := readUploadedFile(f, header.Size)
	if err != nil {
		return err
	}
	uploaded, err := h.media.UploadForPurpose(c.Context(), p, media.PurposeProfilePicture, media.UploadedFile{
		Name: header.Filename, ContentType: header.Header.Get("Content-Type"), Data: data,
	})
	if err != nil {
		return meError(c, err)
	}
	// The profile keeps the Media's key; its address is built when the
	// profile is read (view), from the configured base.
	updated, err := h.users.SetProfilePicture(c.Context(), u.ID, uploaded.ID, uploaded.Key)
	if err != nil {
		return meError(c, err)
	}
	return c.JSON(h.view(updated))
}

// DeleteProfilePicture removes the caller's own profile picture. It is an
// idempotent lifecycle transition, not a physical delete: the person's upload
// is archived and the shadow drops the link, so a repeated call is still 204.
//
// The archive happens first so a partial failure converges on retry: an
// archived-but-still-linked picture is cleared by the next call, whereas an
// unlinked-but-never-archived upload would be invisible to it.
//
//	@Summary		Profil fotoğrafımı kaldır
//	@Description	Profilin fotoğraf bağını kaldırır; fotoğraf kişinin kendi yüklemesiyse arşivlenir. Fotoğraf yoksa ya da tekrar çağrılırsa yine 204.
//	@ID				deleteMyProfilePicture
//	@Tags			Hesabım
//	@Security		keycloak
//	@Produce		json
//	@Success		204	"Fotoğraf kaldırıldı"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz, ya da hesap silinmekte"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/users/me/profile-picture [delete]
func (h *MeHandler) DeleteProfilePicture(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return meError(c, err)
	}
	u, err := h.identityID(c)
	if err != nil {
		return meError(c, err)
	}
	// The archive is the first side effect and the media store does not know
	// the account state, so refuse a blocked account before touching it; the
	// user store repeats the rule on the unlink like every other self-write.
	if u.AccountState != user.AccountActive {
		return meError(c, user.ErrAccountBlocked)
	}
	if u.ProfilePictureID != nil {
		// Only the person's own upload is archived. A picture that is not
		// theirs, or is already gone, stays with its uploader; the profile no
		// longer links it either way.
		archiveErr := h.media.ArchiveOwn(c.Context(), p, *u.ProfilePictureID)
		if archiveErr != nil && !errors.Is(archiveErr, media.ErrNotFound) && !errors.Is(archiveErr, media.ErrForbidden) {
			return meError(c, archiveErr)
		}
	}
	if _, err := h.users.ClearProfilePicture(c.Context(), u.ID); err != nil {
		return meError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// view is the caller's profile as the API answers it: the profile picture
// at its address and sizes under the configured base.
func (h *MeHandler) view(u user.User) meUser {
	addresses := media.Addresses{}
	if h.media != nil {
		addresses = h.media.Addresses()
	}
	u.ProfilePictureURL = addresses.Object(u.ProfilePictureURL)
	u.StudentCardLinked = u.StudentCardUID != ""
	return meUser{User: u, Phone: u.Phone, YTULinked: u.YTULinked, ProfilePictureSizes: addresses.LinkedSizes(u.ProfilePicture)}
}
