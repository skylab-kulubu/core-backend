package handlers

import (
	"context"
	"errors"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/mapimage"
	"github.com/skylab-kulubu/core-backend/internal/mapregion"
)

// MapRegionHandler answers /v1/map-regions (docs/event-map.md, "Regions").
type MapRegionHandler struct {
	svc *mapregion.Service
}

func NewMapRegionHandler(svc *mapregion.Service) *MapRegionHandler {
	return &MapRegionHandler{svc: svc}
}

func mapRegionError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, fiber.ErrUnauthorized):
		return problem(c, fiber.StatusUnauthorized, "Unauthorized")
	case errors.Is(err, mapregion.ErrForbidden):
		return problem(c, fiber.StatusForbidden, "Forbidden")
	case errors.Is(err, mapregion.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, mapregion.ErrInvalid):
		return problemCode(c, fiber.StatusBadRequest, "Bad Request", "map_region_invalid")
	case errors.Is(err, mapregion.ErrExists):
		return problemCode(c, fiber.StatusConflict, "Conflict", "map_region_exists")
	case errors.Is(err, mapregion.ErrState):
		return problemCode(c, fiber.StatusConflict, "Conflict", "map_region_state")
	default:
		return err
	}
}

// List is GET /v1/map-regions.
//
//	@Summary		Harita bölgelerini listele
//	@Description	media:manage (ya da ADMIN, YK grubu) taşıyana bütün bölgeler durumlarıyla (requested, extracting, ready, failed, retired; sizeBytes, progressBytes, sourceBuild, errorCode); girişli başka herkese yalnız hazır olanlar (ad, bbox, maxZoom, url): panelin nokta seçicisinin ihtiyacı.
//	@ID				listMapRegions
//	@Tags			Harita bölgeleri
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}		mapregion.Region
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Router			/map-regions [get]
func (h *MapRegionHandler) List(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return mapRegionError(c, err)
	}
	regions, err := h.svc.List(c.Context(), p)
	if err != nil {
		return mapRegionError(c, err)
	}
	return c.JSON(regions)
}

// mapRegionBody is POST /v1/map-regions's body.
type mapRegionBody struct {
	Name    string     `json:"name"`
	BBox    *[]float64 `json:"bbox"`
	MaxZoom *int       `json:"maxZoom"`
} //	@name	MapRegionRequest

// Request is POST /v1/map-regions: 202 with the region, extracted in the
// background.
//
//	@Summary		Harita bölgesi iste
//	@Description	Protomaps temel haritasından bbox kutusunun (en küçük boylam, en küçük enlem, en büyük boylam, en büyük enlem) maxZoom'a (0–15, varsayılan 15) kadar çıkarılmasını ister; çıkarma arka planda yapılır, yanıt requested durumdaki bölgedir. Ad 1–80 karakter, kutu en çok Türkiye'ninkinin dört katı; değilse ya da bbox dört sayı değilse 400 map_region_invalid. Canlı bir bölgenin (requested, extracting, ready) kutusu 409 map_region_exists. Yetki: media:manage (ya da ADMIN, YK grubu); Privileged okuyucu (DK, global:read) değiştiremez, servis hesabı da.
//	@ID				requestMapRegion
//	@Tags			Harita bölgeleri
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		mapRegionBody	true	"Bölge"
//	@Success		202		{object}	mapregion.Region
//	@Failure		400		{object}	openapi.Problem	"Gövde, ad, kutu ya da maxZoom geçersiz (map_region_invalid)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"media:manage yok"
//	@Failure		409		{object}	openapi.Problem	"Canlı bir bölgenin kutusu (map_region_exists)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/map-regions [post]
func (h *MapRegionHandler) Request(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return mapRegionError(c, err)
	}
	var body mapRegionBody
	if err := c.Bind().Body(&body); err != nil || body.BBox == nil || len(*body.BBox) != 4 {
		return mapRegionError(c, mapregion.ErrInvalid)
	}
	box := *body.BBox
	maxZoom := mapregion.MaxZoom
	if body.MaxZoom != nil {
		maxZoom = *body.MaxZoom
	}
	region, err := h.svc.Request(c.Context(), p, body.Name, mapimage.BBox{MinLon: box[0], MinLat: box[1], MaxLon: box[2], MaxLat: box[3]}, maxZoom)
	if err != nil {
		return mapRegionError(c, err)
	}
	return c.Status(fiber.StatusAccepted).JSON(region)
}

// Retry is POST /v1/map-regions/{id}/retry; Retire POST …/retire.
//
//	@Summary		Başarısız harita bölgesini yeniden iste
//	@Description	failed durumdaki bölgeyi yeniden çıkarmaya alır (requested); başka durum 409 map_region_state, kutusu bu arada canlı bir bölgenin olduysa 409 map_region_exists. Kimlik UUID değilse de 404. Yetki: media:manage (ya da ADMIN, YK grubu); Privileged okuyucu (DK, global:read) değiştiremez, servis hesabı da.
//	@ID				retryMapRegion
//	@Tags			Harita bölgeleri
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Bölge kimliği"	format(uuid)
//	@Success		200	{object}	mapregion.Region
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"media:manage yok"
//	@Failure		404	{object}	openapi.Problem	"Bölge yok ya da kimlik geçersiz"
//	@Failure		409	{object}	openapi.Problem	"Durum izin vermiyor (map_region_state) ya da kutu canlı bir bölgenin (map_region_exists)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/map-regions/{id}/retry [post]
func (h *MapRegionHandler) Retry(c fiber.Ctx) error {
	return h.change(c, h.svc.Retry)
}

// Retire is POST /v1/map-regions/{id}/retire: the region is used no more.
//
//	@Summary		Harita bölgesini kullanımdan kaldır
//	@Description	requested, ready ya da failed durumdaki bölgeyi retired yapar; haritalar artık ondan çizilmez, nesnesi kovada kalır. Başka durum 409 map_region_state. Kimlik UUID değilse de 404. Yetki: media:manage (ya da ADMIN, YK grubu); Privileged okuyucu (DK, global:read) değiştiremez, servis hesabı da.
//	@ID				retireMapRegion
//	@Tags			Harita bölgeleri
//	@Security		keycloak
//	@Produce		json
//	@Param			id	path		string	true	"Bölge kimliği"	format(uuid)
//	@Success		200	{object}	mapregion.Region
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"media:manage yok"
//	@Failure		404	{object}	openapi.Problem	"Bölge yok ya da kimlik geçersiz"
//	@Failure		409	{object}	openapi.Problem	"Durum izin vermiyor (map_region_state)"
//	@Failure		413	{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/map-regions/{id}/retire [post]
func (h *MapRegionHandler) Retire(c fiber.Ctx) error {
	return h.change(c, h.svc.Retire)
}

func (h *MapRegionHandler) change(c fiber.Ctx, do func(ctx context.Context, p authz.Principal, id uuid.UUID) (mapregion.Region, error)) error {
	p, err := caller(c)
	if err != nil {
		return mapRegionError(c, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return mapRegionError(c, mapregion.ErrNotFound)
	}
	region, err := do(c.Context(), p, id)
	if err != nil {
		return mapRegionError(c, err)
	}
	return c.JSON(region)
}
