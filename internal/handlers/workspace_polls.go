package handlers

import (
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/workspace"
)

// The polls of a Team's workspace (docs/team-workspace.md "Polls").

// workspaceVoteBody is PUT …/polls/{pollId}/vote's body
// (workspace.VoteInput), for the document: a null value takes the vote back.
type workspaceVoteBody struct {
	OptionID *uuid.UUID `json:"optionId"`
	Value    *int       `json:"value"`
}

// pollRoute is the caller and the route's poll id.
func pollRoute(c fiber.Ctx) (authz.Principal, uuid.UUID, error) {
	p, err := workspaceCaller(c)
	if err != nil {
		return p, uuid.Nil, err
	}
	id, err := uuid.Parse(c.Params("pollId"))
	if err != nil {
		return p, uuid.Nil, fiber.ErrNotFound
	}
	return p, id, nil
}

// pollOptionRoute is pollRoute with the route's option id.
func pollOptionRoute(c fiber.Ctx) (authz.Principal, uuid.UUID, uuid.UUID, error) {
	p, id, err := pollRoute(c)
	if err != nil {
		return p, id, uuid.Nil, err
	}
	option, err := uuid.Parse(c.Params("optionId"))
	if err != nil {
		return p, id, uuid.Nil, fiber.ErrNotFound
	}
	return p, id, option, nil
}

// ListPolls answers GET /v1/workspaces/{groupId}/polls.
//
//	@Summary		Oylamaları listele
//	@Description	Çağıranın okuduğu oylamalar, son kapanan önce, en çok 500; her biri seçenekleriyle (GET {pollId} gibi). status open ya da closed (yoksa ikisi), season dönem, scope bir grubun oylamaları (ekibin kendi kimliği: bütün ekibin olanlar), archived=true arşivlenenler de. Oylar gizlidir: hiçbir yanıt, yöneticiye de, kimin oy verdiğini ya da ne verdiğini söylemez; kişi yalnız kendi oyunu (options[].mine) görür. Yetki: çalışma alanını okuyan kişi; her oylama kendi kapsamını okuyana. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				listWorkspacePolls
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			status	query	string	false	"open ya da closed"	Enums(open, closed)
//	@Param			season	query	string	false	"Dönem kimliği"	format(uuid)
//	@Param			scope	query	string	false	"Kapsamdaki grup"	format(uuid)
//	@Param			archived	query	boolean	false	"Arşivlenenler de"
//	@Success		200	{array}	workspace.PollView
//	@Failure		400	{object}	openapi.Problem	"Sorgu değeri geçersiz (invalid_query, param)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/polls [get]
func (h *WorkspaceHandler) ListPolls(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	q := workspace.PollQuery{Status: workspace.PollStatus(strings.TrimSpace(c.Query("status"))), Archived: c.Query("archived") == "true"}
	if q.Status != "" && q.Status != workspace.PollOpen && q.Status != workspace.PollClosed {
		return badQuery(c, "status")
	}
	if raw := strings.TrimSpace(c.Query("season")); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return badQuery(c, "season")
		}
		q.SeasonID = &id
	}
	if raw := strings.TrimSpace(c.Query("scope")); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return badQuery(c, "scope")
		}
		q.Scope = id.String()
	}
	polls, err := h.svc.ListPolls(c.Context(), p, c.Params("groupId"), q)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, polls)
}

// CreatePoll answers POST /v1/workspaces/{groupId}/polls.
//
//	@Summary		Oylama aç
//	@Description	Oylamayı hemen açar; kind (ideas: her fikre Destek, Nötr ya da Karşı; single, multi: tek ya da çoklu seçim), title ve closesAt zorunlu. Alanlar: title 1–120, description Markdown (en çok 10 000), closesAt RFC 3339 (ileride, en çok 366 gün), membersMayAdd (kapsamın üyeleri seçenek ekleyebilir mi), resultVisibility live (sayılar hemen) ya da after_close (kapanışa dek yalnız voters), weights support, neutral, against (−100–100; yalnız ideas; gönderilmeyen varsayılanını alır), scope (ekibin alt ekipleri, en çok 20; boş bütün ekip; geçersiz 400 scope_invalid), options (title 1–120, description en çok 2000, link http(s); en çok 100). Varsayılanlar: weights 10, 2, −5; resultVisibility live; membersMayAdd ideas'ta true, seçimde false. Üyelerin ekleyemediği seçimde en az iki seçenek gerekir (400 too_few_options). Yetki: verilen kapsamı yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage). groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				createWorkspacePoll
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			body	body	workspace.PollInput	true	"Oylama"
//	@Success		201	{object}	workspace.PollView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı (invalid_body), alan eksik (field_required), geçersiz (field_invalid) ya da uzun (field_too_long, max), seçenek az ya da fazla (too_few_options, too_many_options), kapsam geçersiz (scope_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Kapsamı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Grup üst ekip değil ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/polls [post]
func (h *WorkspaceHandler) CreatePoll(c fiber.Ctx) error {
	p, err := workspaceCaller(c)
	if err != nil {
		return err
	}
	var in workspace.PollInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	v, err := h.svc.CreatePoll(c.Context(), p, c.Params("groupId"), in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, v)
}

// GetPoll answers GET …/polls/{pollId}.
//
//	@Summary		Oylamayı getir
//	@Description	Metinlerdeki HTML ayıklanmaz, istemci onları düz metin olarak gösterir. voters oy veren kişi sayısı, options puanla sıralı (eşitlikte destek sayısı, sonra eklenme sırası); her birinde result (support, neutral, against ve weights ile hesaplanan score; seçimde yalnız support sayılır ve puan odur), proposedBy (öneren) ve mine (çağıranın kendi oyu: 1, 0, −1 ya da null). resultVisibility after_close iken kapanışa dek resultsVisible false ve result null, yöneticiye de. can: manage, vote, addOption. Kapanıştan 30 gün sonra kişi başına oylar silinir; sayılar kalır, mine null olur. options[].taskId (seçenekten açılan görev; arşivlenince null, seçenek yeniden göreve çevrilebilir) yalnız yöneticiye ve Privileged okuyucuya. Oylar gizlidir: hiçbir yanıt, yöneticiye de, kimin oy verdiğini ya da ne verdiğini söylemez; kişi yalnız kendi oyunu (options[].mine) görür. Yetki: oylamanın kapsamını okuyan kişi; okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				getWorkspacePoll
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			pollId	path	string	true	"Oylama kimliği"	format(uuid)
//	@Success		200	{object}	workspace.PollView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Oylama yok, kimlik geçersiz ya da kişi oylamayı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/polls/{pollId} [get]
func (h *WorkspaceHandler) GetPoll(c fiber.Ctx) error {
	p, id, err := pollRoute(c)
	if err != nil {
		return err
	}
	v, err := h.svc.GetPoll(c.Context(), p, c.Params("groupId"), id)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// UpdatePoll answers PATCH …/polls/{pollId}.
//
//	@Summary		Oylamayı değiştir
//	@Description	Açık oylamada gönderilen ayarları yazar, gönderilmeyen kalır: title 1–120, description Markdown (en çok 10 000), closesAt RFC 3339 (ileride, en çok 366 gün), membersMayAdd (kapsamın üyeleri seçenek ekleyebilir mi), resultVisibility live (sayılar hemen) ya da after_close (kapanışa dek yalnız voters), weights support, neutral, against (−100–100; yalnız ideas; gönderilmeyen ağırlık kalır). resultVisibility ilk oydan sonra değişmez (409 poll_has_votes); kind, scope ve options burada değişmez (400 field_invalid). Kapanmış oylamada yalnız outcome (karar metni, en çok 5000) yazılır, tek başına gönderilir (açıkken 409 poll_not_closed; öteki alanlar 409 poll_closed). Yetki: oylamanın kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); oylamayı okuyamayana 404, okuyup yönetemeyene (Privileged okuyucu DK dahil) 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				updateWorkspacePoll
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			pollId	path	string	true	"Oylama kimliği"	format(uuid)
//	@Param			body	body	workspace.PollInput	true	"Değişecek alanlar"
//	@Success		200	{object}	workspace.PollView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı (invalid_body), alan eksik (field_required), geçersiz (field_invalid) ya da uzun (field_too_long, max)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Oylamayı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Oylama yok, kimlik geçersiz ya da kişi oylamayı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Oylama kapalı (poll_closed), açık (poll_not_closed), oy verilmiş (poll_has_votes) ya da arşivde (poll_archived)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/polls/{pollId} [patch]
func (h *WorkspaceHandler) UpdatePoll(c fiber.Ctx) error {
	p, id, err := pollRoute(c)
	if err != nil {
		return err
	}
	var in workspace.PollInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	v, err := h.svc.UpdatePoll(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// Vote answers PUT …/polls/{pollId}/vote.
//
//	@Summary		Oy ver
//	@Description	Çağıranın kendi oyunu yazar: optionId ve value. ideas'ta 1 Destek, 0 Nötr, −1 Karşı; single ve multi'de 1 (seçildi). null oyu geri alır. Oylama açıkken yeniden gönderilen oy eskisinin yerini alır; single'da yeni seçim öncekini kaldırır. Seçenek adreste değil gövdede gider: adresler istek günlüklerine yazılır. Yetki: yalnız oylamanın kapsamındaki kişi, yalnız kendisi için; kapsam dışındaki yönetici ve Privileged 403 not_in_scope, okuyamayana 404. Oylar gizlidir: hiçbir yanıt, yöneticiye de, kimin oy verdiğini ya da ne verdiğini söylemez; kişi yalnız kendi oyunu (options[].mine) görür. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				voteInWorkspacePoll
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			pollId	path	string	true	"Oylama kimliği"	format(uuid)
//	@Param			body	body	workspaceVoteBody	true	"Oy"
//	@Success		200	{object}	workspace.PollView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı (invalid_body), alan eksik (field_required) ya da değer geçersiz (field_invalid)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Oylamanın kapsamında değil (not_in_scope), çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Seçenek yok (option_unknown); oylama yok, kimlik geçersiz ya da kişi okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Oylama kapalı (poll_closed) ya da arşivde (poll_archived)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/polls/{pollId}/vote [put]
func (h *WorkspaceHandler) Vote(c fiber.Ctx) error {
	p, id, err := pollRoute(c)
	if err != nil {
		return err
	}
	var in workspace.VoteInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	v, err := h.svc.Vote(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// ClosePoll answers POST …/polls/{pollId}/close.
//
//	@Summary		Oylamayı kapat
//	@Description	Açık oylamayı tarihinden önce kapatır: sayılar yazılır, oy alınmaz, sonuçlar görünür. outcome karar metnidir (Markdown, en çok 5000; boş olabilir, sonra PATCH ile yazılır). Yeniden açılmaz. Tarihi gelen oylama kendiliğinden kapanır (409 poll_closed). Yetki: oylamanın kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); oylamayı okuyamayana 404, okuyup yönetemeyene (Privileged okuyucu DK dahil) 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				closeWorkspacePoll
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			pollId	path	string	true	"Oylama kimliği"	format(uuid)
//	@Param			body	body	workspace.CloseInput	true	"Karar"
//	@Success		200	{object}	workspace.PollView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı (invalid_body) ya da karar uzun (field_too_long, max)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Oylamayı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Oylama yok, kimlik geçersiz ya da kişi oylamayı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Oylama kapalı (poll_closed) ya da arşivde (poll_archived)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/polls/{pollId}/close [post]
func (h *WorkspaceHandler) ClosePoll(c fiber.Ctx) error {
	p, id, err := pollRoute(c)
	if err != nil {
		return err
	}
	var in workspace.CloseInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	v, err := h.svc.ClosePoll(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// ArchivePoll answers POST …/polls/{pollId}/archive.
//
//	@Summary		Oylamayı arşivle
//	@Description	Oylamayı listeden ve İşlerim'den kaldırır; arşivdeki oylama oy, seçenek ve değişiklik almaz (409 poll_archived). Yetki: oylamanın kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); oylamayı okuyamayana 404, okuyup yönetemeyene (Privileged okuyucu DK dahil) 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				archiveWorkspacePoll
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			pollId	path	string	true	"Oylama kimliği"	format(uuid)
//	@Success		200	{object}	workspace.PollView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Oylamayı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Oylama yok, kimlik geçersiz ya da kişi oylamayı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Oylama arşivde (poll_archived)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/polls/{pollId}/archive [post]
func (h *WorkspaceHandler) ArchivePoll(c fiber.Ctx) error {
	p, id, err := pollRoute(c)
	if err != nil {
		return err
	}
	v, err := h.svc.ArchivePoll(c.Context(), p, c.Params("groupId"), id, true)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// RestorePoll answers POST …/polls/{pollId}/restore.
//
//	@Summary		Oylamayı arşivden çıkar
//	@Description	Arşivlenmiş oylamayı geri getirir; bu arada tarihi geçtiyse kapalıdır. Yetki: oylamanın kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); oylamayı okuyamayana 404, okuyup yönetemeyene (Privileged okuyucu DK dahil) 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				restoreWorkspacePoll
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			pollId	path	string	true	"Oylama kimliği"	format(uuid)
//	@Success		200	{object}	workspace.PollView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Oylamayı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Oylama yok, kimlik geçersiz ya da kişi oylamayı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Oylama arşivde değil (poll_not_archived)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/polls/{pollId}/restore [post]
func (h *WorkspaceHandler) RestorePoll(c fiber.Ctx) error {
	p, id, err := pollRoute(c)
	if err != nil {
		return err
	}
	v, err := h.svc.ArchivePoll(c.Context(), p, c.Params("groupId"), id, false)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusOK, v)
}

// AddPollOption answers POST …/polls/{pollId}/options.
//
//	@Summary		Oylamaya seçenek ekle
//	@Description	Açık oylamaya fikir ya da seçenek ekler: title 1–120, description Markdown (en çok 2000), link http(s) adresi (en çok 500). Öneren görünür. En çok 100 seçenek (409 too_many_options); üye kendi başına en çok 10 (409 too_many_own_options), yönetenler sınırsız. Yetki: oylamayı yöneten; membersMayAdd iken kapsamdaki kişi de (değilse 403 options_closed). Okuyamayana 404. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				addWorkspacePollOption
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			pollId	path	string	true	"Oylama kimliği"	format(uuid)
//	@Param			body	body	workspace.PollOptionInput	true	"Seçenek"
//	@Success		201	{object}	workspace.PollView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı (invalid_body), alan eksik (field_required), geçersiz (field_invalid) ya da uzun (field_too_long, max)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Oylama üyelerden seçenek almıyor (options_closed), kişi kapsamda değil, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Oylama yok, kimlik geçersiz ya da kişi oylamayı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Oylama kapalı (poll_closed), arşivde (poll_archived) dolu (too_many_options) ya da kişi 10 seçenek eklemiş (too_many_own_options, max)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/polls/{pollId}/options [post]
func (h *WorkspaceHandler) AddPollOption(c fiber.Ctx) error {
	p, id, err := pollRoute(c)
	if err != nil {
		return err
	}
	var in workspace.PollOptionInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	v, err := h.svc.AddOption(c.Context(), p, c.Params("groupId"), id, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, v)
}

// RemovePollOption answers DELETE …/polls/{pollId}/options/{optionId}.
//
//	@Summary		Seçeneği kaldır
//	@Description	Açık oylamadan seçeneği kaldırır; ona verilen oylar silinir ve sayılmaz. Geri getirilmez. Yetki: oylamanın kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); oylamayı okuyamayana 404, okuyup yönetemeyene (Privileged okuyucu DK dahil) 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				removeWorkspacePollOption
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			pollId	path	string	true	"Oylama kimliği"	format(uuid)
//	@Param			optionId	path	string	true	"Seçenek kimliği"	format(uuid)
//	@Success		204
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Oylamayı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Seçenek yok; oylama yok, kimlik geçersiz ya da kişi oylamayı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Oylama kapalı (poll_closed) ya da arşivde (poll_archived)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/polls/{pollId}/options/{optionId} [delete]
func (h *WorkspaceHandler) RemovePollOption(c fiber.Ctx) error {
	p, id, option, err := pollOptionRoute(c)
	if err != nil {
		return err
	}
	if err := h.svc.RemoveOption(c.Context(), p, c.Params("groupId"), id, option); err != nil {
		return workspaceError(c, err)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

// PollOptionToTask answers POST …/polls/{pollId}/options/{optionId}/to-task.
//
//	@Summary		Seçeneği göreve çevir
//	@Description	Kapanmış oylamanın bir seçeneğinden taslak görev açar (kapanmadan 409 poll_not_closed): başlık ve açıklama seçeneğin (bağlantısı açıklamanın altında), kapsam oylamanın, teslim türü none (Tamamladım), son tarih dueAt (ileride; geçmişse 409 task_due_passed). Kimin yapacağı ve yayımlama görev uçlarıyla. Seçeneğin arşivlenmemiş görevi varsa ikincisi açılmaz (409 option_has_task, taskId). Yetki: oylamanın kapsamını yöneten Lider ya da Privileged (ADMIN, YK: workspace:manage); oylamayı okuyamayana 404, okuyup yönetemeyene (Privileged okuyucu DK dahil) 403. groupId üst ekibin (/UYELER/<alan>/<ekip>) Keycloak grup kimliğidir, kodu değil; alt ekip ya da çalışma alanı açık olmayan ekip 404. Rota yalnız TEAM_WORKSPACE pilot ya da on iken var (off iken 404); pilotta yalnız TEAM_WORKSPACE_PILOT_TEAMS'te adı geçen ekiplerin çalışma alanı açık. Keycloak okunamazsa 503 directory_unavailable (Retry-After: 30). Yanıt önbelleğe alınmaz.
//	@ID				createWorkspaceTaskFromPollOption
//	@Tags			Çalışma alanı
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			groupId	path	string	true	"Üst ekibin Keycloak grup kimliği"
//	@Param			pollId	path	string	true	"Oylama kimliği"	format(uuid)
//	@Param			optionId	path	string	true	"Seçenek kimliği"	format(uuid)
//	@Param			body	body	workspace.OptionTaskInput	true	"Son tarih"
//	@Success		201	{object}	workspace.TaskView
//	@Failure		400	{object}	openapi.Problem	"Gövde okunamadı (invalid_body) ya da alan eksik (field_required)"
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Oylamayı yönetmiyor, çalışma alanını okuyamıyor ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Seçenek yok (option_unknown); oylama yok, kimlik geçersiz ya da kişi oylamayı okuyamıyor ya da çalışma alanı yok, açık değil (TEAM_WORKSPACE, pilot)"
//	@Failure		409	{object}	openapi.Problem	"Oylama açık (poll_not_closed), arşivde (poll_archived), seçeneğin görevi var (option_has_task, taskId) ya da son tarih geçmiş (task_due_passed)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/workspaces/{groupId}/polls/{pollId}/options/{optionId}/to-task [post]
func (h *WorkspaceHandler) PollOptionToTask(c fiber.Ctx) error {
	p, id, option, err := pollOptionRoute(c)
	if err != nil {
		return err
	}
	var in workspace.OptionTaskInput
	if err := decodeStrict(c.Body(), &in); err != nil {
		return badBody(c)
	}
	v, err := h.svc.OptionToTask(c.Context(), p, c.Params("groupId"), id, option, in)
	if err != nil {
		return workspaceError(c, err)
	}
	return workspaceAnswer(c, fiber.StatusCreated, v)
}
