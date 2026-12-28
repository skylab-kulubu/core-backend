package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/skylab-kulubu/core-backend/internal/clientip"
	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/obslog"
)

// contentStreamTimeout bounds how long one open of a read link may stream.
const contentStreamTimeout = 10 * time.Minute

// mediaScanningRetrySeconds is the Retry-After of media_scanning: a scan
// takes seconds while clamd is up.
const mediaScanningRetrySeconds = 30

// TrustProxies names the peers whose forwarded-for header may be read when
// an open of a read link is logged with the opener's address.
func (h *MediaHandler) TrustProxies(ranges clientip.Ranges) *MediaHandler {
	h.trustedProxies = ranges
	return h
}

// readLinkBody is POST /v1/media/{id}/links's body, for the document
// (readLinkRequest reads it).
type readLinkBody struct {
	// OnBehalfOf is the person the link is for: a product names them, an
	// admin sends no body or no key.
	OnBehalfOf string `json:"onBehalfOf" format:"uuid" example:"5f7c2a8e-0000-4000-8000-000000000001"`
} //	@name	MediaReadLinkRequest

// readLinkRequest reads the body of POST /v1/media/{id}/links. Nothing is
// refused here, so the service authorizes the caller before a malformed
// body counts: a body that is not a JSON object, or an onBehalfOf that is
// not a string, is marked malformed; a present onBehalfOf, even null or "",
// is kept as present. No body, or no key, names no one.
func readLinkRequest(raw []byte) media.ReadLinkRequest {
	if len(bytes.TrimSpace(raw)) == 0 {
		return media.ReadLinkRequest{}
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil || body == nil {
		return media.ReadLinkRequest{Malformed: true}
	}
	value, present := body["onBehalfOf"]
	if !present {
		return media.ReadLinkRequest{}
	}
	var onBehalfOf string
	if bytes.Equal(bytes.TrimSpace(value), []byte("null")) || json.Unmarshal(value, &onBehalfOf) != nil {
		return media.ReadLinkRequest{Malformed: true}
	}
	return media.ReadLinkRequest{OnBehalfOf: &onBehalfOf}
}

// IssueReadLink gives the owning product a five-minute read link to one of
// its private Media, for the person it acts for: 201 {url, expiresAt}.
//
//	@Summary		Özel Medyaya okuma bağlantısı al
//	@Description	Özel Medyanın içeriğini beş dakika açan bağlantı (url, GET /media/{id}/content?token=…) ve bitiş anı. Yetki: amacın sahibi ürünün media:attach taşıyan servis hesabı, kendi özel amacındaki Medya için, bağlantıyı açacak kişinin adına (onBehalfOf zorunlu; core'da kaydı olmayan kişi Keycloak'tan alınır, etkin olmayan hesap 422); ya da media:private:read (ya da ADMIN, YK grubu) ya da Privileged okuyucu (DK, global:read) olan kişi, core'un özel Medyası (sertifika dosyaları) için kendi adına (onBehalfOf gönderilmez, "" ya da null da gönderilmez). Taranan amaçta Medya ancak temiz bulununca açılır. Her bağlantı verilmeden önce erişim kaydına yazılır. Gövde yalnız yetki denetiminden sonra okunur; özel Medya kapalıysa her çağrıya 422 private_media_disabled.
//	@ID				createMediaReadLink
//	@Tags			Medya
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string			true	"Medya kimliği"	format(uuid)
//	@Param			body	body		readLinkBody	false	"Kimin adına (yalnız servis hesabı)"
//	@Success		201		{object}	media.ReadLink
//	@Failure		400		{object}	openapi.Problem	"Kimlik ya da gövde geçersiz, onBehalfOf eksik ya da (yönetici için) fazla"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Ürünün media:attach taşıyan servis hesabı ya da özel Medya okuma yetkisi olan kişi değil (media_link_forbidden)"
//	@Failure		404		{object}	openapi.Problem	"Medya yok, özel değil ya da çağıranın amacından değil"
//	@Failure		409		{object}	openapi.Problem	"Virüs taraması sürüyor; bekleyip yeniden deneyin (media_scanning, retryAfterSeconds)"
//	@Failure		410		{object}	openapi.Problem	"Tarama dosyayı reddetti, dosya silindi (media_rejected, scanResult)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		422		{object}	openapi.Problem	"Özel Medya kapalı (private_media_disabled) ya da onBehalfOf etkin bir hesap değil (media_link_subject_inactive)"
//	@Failure		503		{object}	openapi.Problem	"onBehalfOf'un hesabı şu an kurulamıyor, sonra yeniden deneyin (media_link_subject_unavailable)"
//	@Router			/media/{id}/links [post]
func (h *MediaHandler) IssueReadLink(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return mediaError(c, err)
	}
	link, err := h.svc.IssueReadLink(c.Context(), p, parsedID(c.Params("id")), readLinkRequest(c.Body()))
	if err != nil {
		return h.error(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.Status(fiber.StatusCreated).JSON(link)
}

// Content opens a read link: GET /v1/media/{id}/content?token=…. It needs no
// sign-in; the token is the permission. The file is decrypted as it streams
// and always downloads, never renders.
//
//	@Summary		Okuma bağlantısıyla özel Medyayı indir
//	@Description	POST /media/{id}/links'in verdiği bağlantıyı açar: giriş gerekmez, token yetkinin kendisidir ve beş dakika geçerlidir. Dosya çözülerek akıtılır ve her zaman indirilir (Content-Disposition attachment, Content-Type Medyanın türü); her açılış istemci adresiyle erişim kaydına yazılır. İstemci adresi başına dakikada 120 istek.
//	@ID				downloadMediaContent
//	@Tags			Medya
//	@Security
//	@Produce		application/pdf,image/jpeg,image/png,application/vnd.openxmlformats-officedocument.wordprocessingml.document,application/vnd.openxmlformats-officedocument.presentationml.presentation,application/zip,font/ttf,font/otf,font/woff2,application/octet-stream
//	@Param			id		path		string	true	"Medya kimliği"	format(uuid)
//	@Param			token	query		string	true	"Okuma bağlantısının token'ı"
//	@Success		200		{file}		binary	"Dosya"
//	@Header			200		{string}	Content-Disposition	"attachment; filename*=UTF-8''…"
//	@Failure		403		{object}	openapi.Problem	"Token bu Medya için geçerli değil (media_link_invalid) ya da süresi geçti (media_link_expired)"
//	@Failure		404		{object}	openapi.Problem	"Medya yok ya da arşivde"
//	@Failure		409		{object}	openapi.Problem	"Virüs taraması sürüyor (media_scanning, retryAfterSeconds)"
//	@Failure		410		{object}	openapi.Problem	"Tarama dosyayı reddetti, dosya silindi (media_rejected, scanResult)"
//	@Failure		422		{object}	openapi.Problem	"Özel Medya kapalı (private_media_disabled)"
//	@Failure		429	{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Failure		503		{object}	openapi.Problem	"Özel Medya deposuna ulaşılamıyor, sonra yeniden deneyin (private_media_unavailable)"
//	@Router			/media/{id}/content [get]
func (h *MediaHandler) Content(c fiber.Ctx) error {
	token := c.Query("token")
	// A problem names the request it answers; it must not repeat the token.
	c.Request().URI().SetQueryString("")
	c.Set(fiber.HeaderCacheControl, "no-store")
	c.Set(fiber.HeaderReferrerPolicy, "no-referrer")
	id := parsedID(c.Params("id"))
	ctx, cancel := context.WithTimeout(c.Context(), contentStreamTimeout)
	content, err := h.svc.OpenContent(ctx, id, token, clientip.FromCtx(c, h.trustedProxies))
	if err != nil {
		cancel()
		return h.error(c, err)
	}
	contentType := content.Type
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	c.Set(fiber.HeaderContentType, contentType)
	c.Set(fiber.HeaderContentDisposition, attachmentDisposition(content.Name))
	c.Set(fiber.HeaderXContentTypeOptions, "nosniff")
	c.Set(fiber.HeaderCacheControl, "private, no-store")
	c.Set(fiber.HeaderContentSecurityPolicy, "default-src 'none'; sandbox")
	// The stream is read after the handler returns: the request's context,
	// for the log line's ids, is taken now.
	logf := privateLogf(c.Context(), h.logf)
	return c.SendStream(&streamBody{body: content.Body, close: func() error {
		cancel()
		return content.Body.Close()
	}, failed: func(err error) {
		// The status is sent: the client only sees the download end short.
		logf("private media: GET /v1/media/%s/content: the stream ended early: %v", id, err)
	}}, int(content.Size))
}

// error answers an error of the private Media routes, logging what an
// operator must see.
func (h *MediaHandler) error(c fiber.Ctx, err error) error {
	if handled, problemErr := privateProblem(c, err, h.logf); handled {
		return problemErr
	}
	return mediaError(c, err)
}

// streamBody is the decrypting stream of a response. A read that fails is
// reported once; Close ends the stream's context once the response is sent.
type streamBody struct {
	body     io.Reader
	close    func() error
	failed   func(error)
	reported bool
}

func (b *streamBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && !b.reported {
		b.reported = true
		b.failed(err)
	}
	return n, err
}

func (b *streamBody) Close() error { return b.close() }

// attachmentDisposition is a download under the name, as the RFC 8187
// filename* parameter in UTF-8: every byte outside attr-char is percent
// encoded, so a name can neither break the header nor add to it.
func attachmentDisposition(name string) string {
	if name == "" {
		return "attachment"
	}
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.WriteString("attachment; filename*=UTF-8''")
	for i := 0; i < len(name); i++ {
		ch := name[i]
		if ('a' <= ch && ch <= 'z') || ('A' <= ch && ch <= 'Z') || ('0' <= ch && ch <= '9') || strings.IndexByte("!#$&+-.^_`|~", ch) >= 0 {
			b.WriteByte(ch)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[ch>>4])
		b.WriteByte(hex[ch&0x0f])
	}
	return b.String()
}

// privateLogf is logf, or without one (production) the default logger with
// ctx's request and trace ids (obslog).
func privateLogf(ctx context.Context, logf func(string, ...any)) func(string, ...any) {
	if logf != nil {
		return logf
	}
	return func(format string, args ...any) { obslog.Printf(ctx, log.Default(), format, args...) }
}

// privateProblem answers the errors of private Media and read links. Nil
// logf is the default logger with the request's ids (privateLogf).
// handled is false for any other error.
func privateProblem(c fiber.Ctx, err error, logf func(string, ...any)) (handled bool, _ error) {
	logf = privateLogf(c.Context(), logf)
	switch {
	case errors.Is(err, media.ErrPrivateUnavailable):
		// The error names OpenBao's answer (the mount and key when they are
		// missing), never a token or a secret.
		logf("private media: %s %s: %v", c.Method(), c.Path(), err)
		c.Set(fiber.HeaderRetryAfter, "30")
		c.Set(fiber.HeaderCacheControl, "no-store")
		return true, problemDetailCode(c, fiber.StatusServiceUnavailable, "Service Unavailable",
			"Private Media storage cannot be reached right now. Public Media are not affected; retry later.", "private_media_unavailable")
	case errors.Is(err, media.ErrPrivateIntegrity):
		logf("private media: %s %s: %v", c.Method(), c.Path(), err)
		return true, problemDetailCode(c, fiber.StatusInternalServerError, "Internal Server Error",
			"The private Media failed its integrity check and is not served.", "private_media_integrity")
	case errors.Is(err, media.ErrPrivateMediaDisabled):
		return true, problemDetailCode(c, fiber.StatusUnprocessableEntity, "Unprocessable Content",
			"Private Media is not enabled.", "private_media_disabled")
	case errors.Is(err, media.ErrLinkForbidden):
		return true, problemDetailCode(c, fiber.StatusForbidden, "Forbidden",
			"Read links are for the owning product's service account with the media:attach role on the core client, and for privileged admins (core's own Media).", "media_link_forbidden")
	case errors.Is(err, media.ErrLinkSubjectInactive):
		return true, problemDetailCode(c, fiber.StatusUnprocessableEntity, "Unprocessable Content",
			"A read link is only issued for an active account: onBehalfOf is erased or being erased, or has no core row and is unknown to or disabled in Keycloak.", "media_link_subject_inactive")
	case errors.Is(err, media.ErrLinkSubjectUnavailable):
		// The error names Keycloak's status, never the person.
		logf("private media: %s %s: %v", c.Method(), c.Path(), err)
		c.Set(fiber.HeaderRetryAfter, "30")
		c.Set(fiber.HeaderCacheControl, "no-store")
		return true, problemDetailCode(c, fiber.StatusServiceUnavailable, "Service Unavailable",
			"Core cannot set up the account of onBehalfOf, whom it does not know yet, right now; retry later.", "media_link_subject_unavailable")
	case errors.Is(err, media.ErrLinkSubjectLookupFailed):
		logf("private media: %s %s: %v", c.Method(), c.Path(), err)
		return true, problemDetailCode(c, fiber.StatusInternalServerError, "Internal Server Error",
			"Keycloak refused core's lookup of onBehalfOf, whom core does not know yet; this needs an operator, not a retry.", "media_link_subject_lookup_failed")
	case errors.Is(err, media.ErrLinkExpired):
		return true, problemDetailCode(c, fiber.StatusForbidden, "Forbidden",
			"The read link has expired; ask the product for a new one.", "media_link_expired")
	case errors.Is(err, media.ErrLinkInvalid):
		return true, problemDetailCode(c, fiber.StatusForbidden, "Forbidden",
			"The read link is not valid for this Media.", "media_link_invalid")
	case errors.Is(err, media.ErrMediaScanning):
		c.Set(fiber.HeaderRetryAfter, strconv.Itoa(mediaScanningRetrySeconds))
		c.Set(fiber.HeaderCacheControl, "no-store")
		return true, problemWithFields(c, fiber.StatusConflict, "Conflict",
			"The file is waiting for its malware scan; it opens once the scan finds it clean. Show it as pending and retry later.",
			"media_scanning", fiber.Map{"retryAfterSeconds": mediaScanningRetrySeconds})
	case errors.Is(err, media.ErrMediaRejected):
		var refusal *media.ScanRefusal
		errors.As(err, &refusal)
		fields := fiber.Map{}
		if refusal != nil && refusal.Result != "" {
			fields["scanResult"] = refusal.Result
		}
		return true, problemWithFields(c, fiber.StatusGone, "Gone",
			"The malware scan rejected the file (scanResult says why) and it was deleted. The uploader must upload a clean copy.",
			"media_rejected", fields)
	default:
		return false, nil
	}
}
