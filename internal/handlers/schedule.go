package handlers

import (
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/event"
	"github.com/skylab-kulubu/core-backend/internal/lifecycle"
	"github.com/skylab-kulubu/core-backend/internal/qr"
)

type ScheduleHandler struct {
	svc event.Service
}

func NewScheduleHandler(svc event.Service) *ScheduleHandler {
	return &ScheduleHandler{svc: svc}
}

type dayBody struct {
	EventID   uuid.UUID  `json:"eventId"`
	Name      string     `json:"name"`
	StartDate *time.Time `json:"startDate"`
	EndDate   *time.Time `json:"endDate"`
} //	@name	EventDayRequest

type sessionBody struct {
	EventDayID      uuid.UUID  `json:"eventDayId"`
	Title           string     `json:"title"`
	SpeakerName     string     `json:"speakerName"`
	SpeakerLinkedin string     `json:"speakerLinkedin"`
	Description     string     `json:"description"`
	StartTime       *time.Time `json:"startTime"`
	EndTime         *time.Time `json:"endTime"`
	OrderIndex      int        `json:"orderIndex"`
	SessionType     string     `json:"sessionType"`
	// Cancelled is a pointer so an update that leaves it out keeps the
	// stored value; an explicit false lifts a cancel.
	Cancelled *bool `json:"cancelled"`
	// The Session's feedback form (etkinlik geri bildirim formu, ticket
	// 03): an update that leaves it out (sky-app, the panel before it)
	// keeps it; feedbackAutoSend is true on create when left out.
	event.SessionFeedback
	// The Session's certificate marks (docs/certificate-rule.md): an update
	// that leaves one out keeps it; on create, counted unless the type is
	// NETWORKING, and not required.
	event.SessionCertificate
}

// SessionRequest is POST /v1/sessions's and PUT /v1/sessions/{id}'s body,
// for the document: sessionBody's fields as the client sends them.
type sessionRequest struct {
	// EventDayID is the day the Session is on; an update ignores it.
	EventDayID      uuid.UUID  `json:"eventDayId" example:"5f7c2a8e-0000-4000-8000-000000000001"`
	Title           string     `json:"title" example:"Açılış"`
	SpeakerName     string     `json:"speakerName" example:"Ayşe Yılmaz"`
	SpeakerLinkedin string     `json:"speakerLinkedin"`
	Description     string     `json:"description"`
	StartTime       *time.Time `json:"startTime"`
	EndTime         *time.Time `json:"endTime"`
	OrderIndex      int        `json:"orderIndex"`
	SessionType     string     `json:"sessionType" example:"PRESENTATION"`
	Cancelled       *bool      `json:"cancelled"`
	// The Session's own feedback form (per_session mode) and its short
	// link alias; feedbackAutoSend mails it when the Session ends.
	FeedbackFormURL   *string `json:"feedbackFormUrl"`
	FeedbackFormAlias *string `json:"feedbackFormAlias"`
	FeedbackAutoSend  *bool   `json:"feedbackAutoSend"`
	// The certificate rule's marks (docs/certificate-rule.md).
	CertificateCounted  *bool `json:"certificateCounted"`
	CertificateRequired *bool `json:"certificateRequired"`
} //	@name	SessionRequest

// ListDays is GET /v1/events/{eventId}/days: the Event's days, or their
// archive with ?lifecycle=.
//
//	@Summary		Etkinliğin günlerini listele
//	@Description	Etkinliğin arşivde olmayan günleri, başlangıç tarihine göre (tarihsizler sonda). Token göndermeden de çağrılabilir; taslak etkinliğinkiler yalnız taslağı görebilene (düzenleyebilenler, Privileged okuyucu) döner, başkasına 404. Arşivdeki etkinlik 404. lifecycle=inactive (yalnız arşivdekiler) ya da all (hepsi) girişli ve silme yetkisi ister: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri ya da Ortak düzenleyici kişi; arşivdeki etkinliğinki de okunur.
//	@ID				listEventDays
//	@Tags			Etkinlik günleri
//	@Security		keycloak
//	@Security
//	@Produce		json
//	@Param			eventId		path		string	true	"Etkinlik kimliği"	format(uuid)
//	@Param			lifecycle	query		string	false	"current: arşivde olmayanlar, inactive: arşivdekiler, all: hepsi"	Enums(current,inactive,all)	default(current)
//	@Success		200			{array}		event.Day
//	@Failure		400			{object}	openapi.Problem	"Kimlik ya da lifecycle geçersiz"
//	@Failure		401			{object}	openapi.Problem	"Gönderilen token geçersiz ya da arşiv token'sız istendi"
//	@Failure		403			{object}	openapi.Problem	"Arşivi görme yetkisi yok"
//	@Failure		404			{object}	openapi.Problem	"Etkinlik yok, arşivde ya da görülemeyen taslak"
//	@Router			/events/{eventId}/days [get]
func (h *ScheduleHandler) ListDays(c fiber.Ctx) error {
	eventID, err := uuid.Parse(c.Params("eventId"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	visibility, err := lifecycleVisibility(c)
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	var days []event.Day
	if visibility == lifecycle.CurrentOnly {
		days, err = h.svc.ListDays(c.Context(), callerOrNil(c), eventID)
	} else {
		p, callerErr := caller(c)
		if callerErr != nil {
			return eventError(c, callerErr)
		}
		days, err = h.svc.ListDaysLifecycle(c.Context(), p, eventID, visibility)
	}
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(days)
}

// RestoreDay is POST /v1/event-days/{id}/restore: it brings back an archived
// day.
//
//	@Summary		Günü arşivden geri al
//	@Description	Arşivlenmiş günü geri alır; arşivde değilse olduğu gibi döner. Etkinlik arşivdeyse 409. Günün geri bildirim formlu oturumlarından birinin formu gün arşivlendikten sonra başka bir yere bağlandıysa 409 form_in_use (formId, görebilene etkinliği). Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri ya da Ortak düzenleyici kişi; ekip üyeleri silemez. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				restoreEventDay
//	@Tags			Etkinlik günleri
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Gün kimliği"	format(uuid)
//	@Success		200	{object}	event.Day
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Günü geri alma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Gün ya da etkinliği yok; kişinin göremediği taslak etkinlik de 404"
//	@Failure		409	{object}	openapi.Problem	"Etkinlik arşivde ya da bir oturumun formu başka yerde (form_in_use)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/event-days/{id}/restore [post]
func (h *ScheduleHandler) RestoreDay(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	restored, err := h.svc.RestoreDay(c.Context(), p, id)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(restored)
}

// GetDay is GET /v1/event-days/{id}.
//
//	@Summary		Günü getir
//	@Description	Arşivde olmayan günü döner. Token göndermeden de çağrılabilir; taslak etkinliğin günü yalnız taslağı görebilene (düzenleyebilenler, Privileged okuyucu) döner, başkasına 404. Panel günleri etkinliğin gün listesinden (GET /events/{id}/days) okur; bu tekli okumayı bugün çağıran istemci yok, API kullanıcıları için açık.
//	@ID				getEventDay
//	@Tags			Etkinlik günleri
//	@Security		keycloak
//	@Security
//	@Produce		json
//	@Param			id	path		string	true	"Gün kimliği"	format(uuid)
//	@Success		200	{object}	event.Day
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Gönderilen token geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Gün yok ya da görülemeyen taslağın"
//	@Router			/event-days/{id} [get]
func (h *ScheduleHandler) GetDay(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	day, err := h.svc.GetDay(c.Context(), callerOrNil(c), id)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(day)
}

// CreateDay is POST /v1/event-days.
//
//	@Summary		Etkinlik günü oluştur
//	@Description	Etkinliğe gün ekler; eventId zorunlu, etkinlik arşivde olmamalı. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				createEventDay
//	@Tags			Etkinlik günleri
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		dayBody	true	"Gün"
//	@Success		201		{object}	event.Day
//	@Failure		400		{object}	openapi.Problem	"Gövde okunamadı ya da eventId yok"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliğe gün ekleme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Etkinlik yok ya da arşivde; kişinin göremediği taslak etkinlik de 404"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/event-days [post]
func (h *ScheduleHandler) CreateDay(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	var body dayBody
	if err := c.Bind().Body(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	created, err := h.svc.CreateDay(c.Context(), p, event.Day{
		EventID: body.EventID, Name: body.Name, StartDate: body.StartDate, EndDate: body.EndDate,
	})
	if err != nil {
		return eventError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// UpdateDay is PUT /v1/event-days/{id}.
//
//	@Summary		Günü güncelle
//	@Description	Günün adını ve tarihlerini gövdedekilerle değiştirir; gönderilmeyen alan boşalır. eventId yok sayılır, gün etkinliğinde kalır. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				updateEventDay
//	@Tags			Etkinlik günleri
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string	true	"Gün kimliği"	format(uuid)
//	@Param			body	body		dayBody	true	"Gün"
//	@Success		200		{object}	event.Day
//	@Failure		400		{object}	openapi.Problem	"Kimlik ya da gövde geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Günü düzenleme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Gün ya da etkinliği yok ya da arşivde; kişinin göremediği taslak etkinlik de 404"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/event-days/{id} [put]
func (h *ScheduleHandler) UpdateDay(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	var body dayBody
	if err := c.Bind().Body(&body); err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	updated, err := h.svc.UpdateDay(c.Context(), p, id, event.Day{
		Name: body.Name, StartDate: body.StartDate, EndDate: body.EndDate,
	})
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(updated)
}

// DeleteDay is DELETE /v1/event-days/{id}: it archives the day.
//
//	@Summary		Günü arşivle
//	@Description	Günü arşivler (geri alınabilir: POST /event-days/{id}/restore); arşivdeyse bir şey değişmez. Oturumlarının geri bildirim formlarının kısa bağlantıları serbest kalır. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri ya da Ortak düzenleyici kişi; ekip üyeleri silemez. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				deleteEventDay
//	@Tags			Etkinlik günleri
//	@Security		keycloak
//	@Param			id	path	string	true	"Gün kimliği"	format(uuid)
//	@Success		204	"Arşivlendi"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Günü silme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Gün ya da etkinliği yok; kişinin göremediği taslak etkinlik de 404"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/event-days/{id} [delete]
func (h *ScheduleHandler) DeleteDay(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	if err := h.svc.DeleteDay(c.Context(), p, id); err != nil {
		return eventError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// ListSessions is GET /v1/event-days/{id}/sessions: the day's Sessions, or
// their archive with ?lifecycle=.
//
//	@Summary		Günün oturumlarını listele
//	@Description	Günün arşivde olmayan oturumları. Token göndermeden de çağrılabilir; taslak etkinliğinkiler yalnız taslağı görebilene (düzenleyebilenler, Privileged okuyucu) döner, başkasına 404. Arşivdeki gün 404. lifecycle=inactive (yalnız arşivdekiler) ya da all (hepsi) girişli ve silme yetkisi ister: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri ya da Ortak düzenleyici kişi; arşivdeki etkinliğinki de okunur.
//	@ID				listEventDaySessions
//	@Tags			Etkinlik günleri
//	@Security		keycloak
//	@Security
//	@Produce		json
//	@Param			id			path		string	true	"Gün kimliği"	format(uuid)
//	@Param			lifecycle	query		string	false	"current: arşivde olmayanlar, inactive: arşivdekiler, all: hepsi"	Enums(current,inactive,all)	default(current)
//	@Success		200			{array}		event.Session
//	@Failure		400			{object}	openapi.Problem	"Kimlik ya da lifecycle geçersiz"
//	@Failure		401			{object}	openapi.Problem	"Gönderilen token geçersiz ya da arşiv token'sız istendi"
//	@Failure		403			{object}	openapi.Problem	"Arşivi görme yetkisi yok"
//	@Failure		404			{object}	openapi.Problem	"Gün yok ya da görülemeyen taslağın"
//	@Router			/event-days/{id}/sessions [get]
func (h *ScheduleHandler) ListSessions(c fiber.Ctx) error {
	dayID, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	visibility, err := lifecycleVisibility(c)
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	var sessions []event.Session
	if visibility == lifecycle.CurrentOnly {
		sessions, err = h.svc.ListSessions(c.Context(), callerOrNil(c), dayID)
	} else {
		p, callerErr := caller(c)
		if callerErr != nil {
			return eventError(c, callerErr)
		}
		sessions, err = h.svc.ListSessionsLifecycle(c.Context(), p, dayID, visibility)
	}
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(sessions)
}

// RestoreSession is POST /v1/sessions/{id}/restore: it brings back an
// archived Session.
//
//	@Summary		Oturumu arşivden geri al
//	@Description	Arşivlenmiş oturumu geri alır; arşivde değilse olduğu gibi döner. Etkinliği ya da günü arşivdeyse, saatleri bugünkü kurallara uymuyorsa ya da geri bildirim formu arşivlendikten sonra başka bir yere bağlandıysa 409. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri ya da Ortak düzenleyici kişi; ekip üyeleri silemez. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				restoreSession
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Oturum kimliği"	format(uuid)
//	@Success		200	{object}	event.Session
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Oturumu geri alma yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Oturum, günü ya da etkinliği yok; kişinin göremediği taslak etkinlik de 404"
//	@Failure		409	{object}	openapi.Problem	"Etkinlik ya da gün arşivde, saatler geçersiz ya da form başka yerde (form_in_use)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/sessions/{id}/restore [post]
func (h *ScheduleHandler) RestoreSession(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	restored, err := h.svc.RestoreSession(c.Context(), p, id)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(restored)
}

// CurrentSession is GET /v1/event-days/{id}/current-session: the day's
// Session at a time.
//
//	@Summary		Günün şu anki oturumunu bul
//	@Description	at anında (verilmezse şimdi) süren oturum. Tek oturum sürüyorsa session o, candidates yalnız o ve clockMatch true. Hiçbiri sürmüyorsa session yok, candidates günün bütün oturumları (saatsizler dahil), clockMatch false; birden çoğu sürüyorsa session yok, candidates sürenler, clockMatch false. Arşivdeki oturumlar sayılmaz. Token göndermeden de çağrılabilir; taslak etkinliğin günü yalnız taslağı görebilene döner, başkasına 404.
//	@ID				getCurrentSession
//	@Tags			Etkinlik günleri
//	@Security		keycloak
//	@Security
//	@Produce		json
//	@Param			id	path		string	true	"Gün kimliği"	format(uuid)
//	@Param			at	query		string	false	"RFC 3339 zaman; verilmezse şimdi"	format(date-time)
//	@Success		200	{object}	event.Current
//	@Failure		400	{object}	openapi.Problem	"Kimlik ya da at geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Gönderilen token geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Gün yok ya da görülemeyen taslağın"
//	@Router			/event-days/{id}/current-session [get]
func (h *ScheduleHandler) CurrentSession(c fiber.Ctx) error {
	dayID, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	at := time.Now().UTC()
	if raw := c.Query("at"); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return problem(c, fiber.StatusBadRequest, "Bad Request")
		}
		at = parsed
	}
	cur, err := h.svc.CurrentSession(c.Context(), callerOrNil(c), dayID, at)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(cur)
}

// GetSession is GET /v1/sessions/{id}.
//
//	@Summary		Oturumu getir
//	@Description	Arşivde olmayan oturumu döner. Token göndermeden de çağrılabilir; taslak etkinliğin oturumu yalnız taslağı görebilene (düzenleyebilenler, Privileged okuyucu) döner, başkasına 404.
//	@ID				getSession
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Security
//	@Produce		json
//	@Param			id	path		string	true	"Oturum kimliği"	format(uuid)
//	@Success		200	{object}	event.Session
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Gönderilen token geçersiz"
//	@Failure		404	{object}	openapi.Problem	"Oturum yok ya da görülemeyen taslağın"
//	@Router			/sessions/{id} [get]
func (h *ScheduleHandler) GetSession(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	sess, err := h.svc.GetSession(c.Context(), callerOrNil(c), id)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(sess)
}

// SessionQR is GET /v1/sessions/{id}/qr: the Session QR as a PNG.
//
//	@Summary		Oturum QR'ını PNG olarak al
//	@Description	Oturumun adresini (PUBLIC_API_ORIGIN/v1/sessions/{id}) taşıyan QR görseli. Oturumu görebilen herkes alabilir; token göndermeden de çağrılabilir (taslak etkinliğinki yalnız taslağı görebilene).
//	@ID				getSessionQR
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Security
//	@Produce		image/png
//	@Param			id		path		string	true	"Oturum kimliği"	format(uuid)
//	@Param			size	query		int		false	"Kenar uzunluğu, piksel; 64–1024 dışı değer 256 sayılır"	default(256)
//	@Param			logo	query		string	false	"1, true ya da yes: ortasında kulüp logosu"
//	@Success		200		{file}		binary	"PNG görsel"
//	@Failure		400		{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401		{object}	openapi.Problem	"Gönderilen token geçersiz"
//	@Failure		404		{object}	openapi.Problem	"Oturum yok ya da görülemeyen taslağın"
//	@Router			/sessions/{id}/qr [get]
func (h *ScheduleHandler) SessionQR(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	if _, err := h.svc.GetSession(c.Context(), callerOrNil(c), id); err != nil {
		return eventError(c, err)
	}
	size := qr.SizeFromQuery(c.Query("size"))
	content := qr.SessionURL(id.String())
	var png []byte
	if qr.LogoFromQuery(c.Query("logo")) {
		png, err = qr.PNGWithLogo(content, size)
	} else {
		png, err = qr.PNG(content, size)
	}
	if err != nil {
		return err
	}
	c.Set(fiber.HeaderContentType, "image/png")
	return c.Send(png)
}

// CreateSession is POST /v1/sessions.
//
//	@Summary		Oturum oluştur
//	@Description	Etkinlik gününe oturum ekler. eventDayId, title, speakerName ve sessionType zorunlu; endTime startTime'dan sonra olmalı. Gönderilmezse feedbackAutoSend true, certificateCounted sessionType NETWORKING değilse true, certificateRequired false; bu alanlara null 400. Geri bildirim formu başka bir etkinlikte ya da oturumda kullanılıyorsa 409 form_in_use (formId, görebilene etkinliği). Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				createSession
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		SessionRequest	true	"Oturum"
//	@Success		201		{object}	event.Session
//	@Failure		400		{object}	openapi.Problem	"Gövde okunamadı (invalid_body); alan eksik ya da geçersiz; feedbackAutoSend null (field_not_nullable; field); sertifika işaretleri geçersiz (certificate_flags_invalid; reason)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Etkinliğe oturum ekleme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Gün ya da etkinliği yok; kişinin göremediği taslak etkinlik de 404"
//	@Failure		409		{object}	openapi.Problem	"Geri bildirim formu başka yerde kullanılıyor (form_in_use)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 1 MiB'den büyük (body_too_large, max)"
//	@Router			/sessions [post]
func (h *ScheduleHandler) CreateSession(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	var body sessionBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	sess, err := event.Session{
		EventDayID: body.EventDayID, Title: body.Title, SpeakerName: body.SpeakerName,
		SpeakerLinkedin: body.SpeakerLinkedin, Description: body.Description,
		StartTime: body.StartTime, EndTime: body.EndTime, OrderIndex: body.OrderIndex, SessionType: body.SessionType,
		Cancelled:        body.Cancelled != nil && *body.Cancelled,
		FeedbackAutoSend: true,
	}.WithFeedback(body.SessionFeedback)
	if err != nil {
		return eventError(c, err)
	}
	created, err := h.svc.CreateSession(c.Context(), p, sess.WithCertificate(body.SessionCertificate))
	if err != nil {
		return eventError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(created)
}

// UpdateSession is PUT /v1/sessions/{id}.
//
//	@Summary		Oturumu güncelle
//	@Description	Oturumun alanlarını gövdedekilerle değiştirir (eventDayId yok sayılır; oturum gününde kalır). Gönderilmeyen cancelled, feedbackFormUrl, feedbackFormAlias, feedbackAutoSend, certificateCounted ve certificateRequired saklı değerini korur; title, speakerName, sessionType ve saatler her istekte yazılır. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri, Etkinlik izin tablosu üyelere açık ekipte (GECEKODU) ya da yönetimi üyelere açık Ortak düzenleyici ekipte üye, ya da Ortak düzenleyici kişi. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				updateSession
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string			true	"Oturum kimliği"	format(uuid)
//	@Param			body	body		SessionRequest	true	"Oturum"
//	@Success		200		{object}	event.Session
//	@Failure		400		{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz; alan eksik; feedbackAutoSend null (field_not_nullable; field); sertifika işaretleri geçersiz (certificate_flags_invalid; reason)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Oturumu düzenleme yetkisi yok"
//	@Failure		404		{object}	openapi.Problem	"Oturum, günü ya da etkinliği yok; kişinin göremediği taslak etkinlik de 404"
//	@Failure		409		{object}	openapi.Problem	"Geri bildirim formu başka yerde kullanılıyor (form_in_use)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 1 MiB'den büyük (body_too_large, max)"
//	@Router			/sessions/{id} [put]
func (h *ScheduleHandler) UpdateSession(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return badID(c, "id")
	}
	var body sessionBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	updated, err := h.svc.UpdateSession(c.Context(), p, id, event.Session{
		Title: body.Title, SpeakerName: body.SpeakerName, SpeakerLinkedin: body.SpeakerLinkedin,
		Description: body.Description, StartTime: body.StartTime, EndTime: body.EndTime,
		OrderIndex: body.OrderIndex, SessionType: body.SessionType,
	}.WithCertificate(body.SessionCertificate), body.Cancelled, body.SessionFeedback)
	if err != nil {
		return eventError(c, err)
	}
	return c.JSON(updated)
}

// DeleteSession is DELETE /v1/sessions/{id}: it archives the Session.
//
//	@Summary		Oturumu arşivle
//	@Description	Oturumu arşivler (geri alınabilir: POST /sessions/{id}/restore); geri bildirim formunun kısa bağlantısı serbest kalır. Yetki: event:manage (ya da ADMIN, YK grubu), etkinliğin düzenleyici ekiplerinden birinin Lideri ya da Ortak düzenleyici kişi; ekip üyeleri silemez. Privileged okuyucu (DK, global:read) yazamaz.
//	@ID				deleteSession
//	@Tags			Oturumlar
//	@Security		keycloak
//	@Param			id	path	string	true	"Oturum kimliği"	format(uuid)
//	@Success		204	"Arşivlendi"
//	@Failure		400	{object}	openapi.Problem	"Kimlik geçersiz"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Oturumu silme yetkisi yok"
//	@Failure		404	{object}	openapi.Problem	"Oturum, günü ya da etkinliği yok; kişinin göremediği taslak etkinlik de 404"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/sessions/{id} [delete]
func (h *ScheduleHandler) DeleteSession(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return eventError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return problem(c, fiber.StatusBadRequest, "Bad Request")
	}
	if err := h.svc.DeleteSession(c.Context(), p, id); err != nil {
		return eventError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}
