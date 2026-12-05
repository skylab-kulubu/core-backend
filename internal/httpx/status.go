package httpx

import (
	"github.com/gofiber/fiber/v3"
)

// serveHealth is liveness: 204 while the process answers; it asks nothing.
//
//	@Summary		Canlılık
//	@Description	Süreç cevap verdiği sürece 204. Hiçbir bağımlılığa sormaz; yayın denetimleri bunu okur.
//	@ID				getHealth
//	@Tags			Durum
//	@Security
//	@Success		204	"Süreç cevap veriyor"
//	@Router			/health [get]
func serveHealth(c fiber.Ctx) error {
	return c.SendStatus(fiber.StatusNoContent)
}

// serveReady is readiness: the database and shutdown check, then the account
// access gate's.
//
//	@Summary		Hazırlık
//	@Description	Görev kapanmıyorsa ve veritabanı cevap veriyorsa, sonra hesap erişim kapısı cevap veriyorsa 204. gate=skip (konteynerin sağlık denetimi) kapıyı atlar. 503'te Cache-Control no-store ve Retry-After 1.
//	@ID				getReadiness
//	@Tags			Durum
//	@Security
//	@Param			gate	query	string	false	"skip: hesap erişim kapısını atlar"	Enums(skip)
//	@Success		204		"Hazır"
//	@Failure		503		{object}	openapi.Problem	"Hazır değil"
//	@Router			/ready [get]
func serveReady(deps Deps) fiber.Handler {
	return func(c fiber.Ctx) error {
		if err := deps.Readiness.Check(c.Context()); err != nil {
			c.Set(fiber.HeaderCacheControl, "no-store")
			c.Set(fiber.HeaderRetryAfter, "1")
			return fiber.ErrServiceUnavailable
		}
		// The container's health check (core-backend healthcheck) asks
		// with gate=skip: Swarm has one check, which restarts a task that
		// fails it, and restarting core for a gate Redis that is down fixes
		// nothing (core cannot start without it) while it takes down the
		// routes that need no Redis. No route is added for it.
		if deps.AccountAccessGate != nil && c.Query("gate") != "skip" {
			if err := deps.AccountAccessGate.Ready(c.Context()); err != nil {
				deps.AccountAccessMetrics.RecordReadinessFailure()
				c.Set(fiber.HeaderCacheControl, "no-store")
				c.Set(fiber.HeaderRetryAfter, "1")
				return fiber.ErrServiceUnavailable
			}
		}
		return c.SendStatus(fiber.StatusNoContent)
	}
}

// serveOpenAPI serves core's OpenAPI document (internal/openapi, ADR-0102):
// public, no sign-in, revalidated on every read (no-cache with an ETag).
//
//	@Summary		OpenAPI belgesi
//	@Description	core'un bütün belgelenmiş uçlarını anlatan OpenAPI 3.1 belgesi; api.yildizskylab.com kökündeki API belge sayfası bunu okur. Kimliksiz. Cache-Control no-cache ve ETag: If-None-Match ile 304.
//	@ID				getOpenApiDocument
//	@Tags			Durum
//	@Security
//	@Produce		json
//	@Success		200	{object}	object	"OpenAPI 3.1 belgesi"
//	@Success		304	"Değişmedi"
//	@Failure		429	{object}	openapi.Problem	"İstemci adresi başına dakikada 120 istek aşıldı (rate_limited; retryAfterSeconds)"
//	@Router			/openapi.json [get]
func serveOpenAPI(document []byte) fiber.Handler {
	return func(c fiber.Ctx) error {
		c.Set(fiber.HeaderCacheControl, "no-cache")
		c.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSONCharsetUTF8)
		return c.Send(document)
	}
}
