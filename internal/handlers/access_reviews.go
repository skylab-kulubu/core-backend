package handlers

import (
	"context"
	"errors"
	"strconv"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/skylab-kulubu/core-backend/internal/accessreview"
	"github.com/skylab-kulubu/core-backend/internal/authz"
)

// AccessReviews are the access reviews' routes (docs/access-reviews.md).
type AccessReviews interface {
	List(ctx context.Context, p authz.Principal) ([]accessreview.ReviewView, error)
	Items(ctx context.Context, p authz.Principal, id uuid.UUID, f accessreview.ItemFilter) (accessreview.ItemPage, error)
	Decide(ctx context.Context, p authz.Principal, id uuid.UUID, answers []accessreview.Answer) (accessreview.Receipt, error)
	Start(ctx context.Context, p authz.Principal, in accessreview.StartInput) (accessreview.ReviewView, error)
	Close(ctx context.Context, p authz.Principal, id uuid.UUID) (accessreview.ReviewView, error)
	Apply(ctx context.Context, p authz.Principal, id uuid.UUID) (accessreview.ApplyReceipt, error)
}

// AccessReviewsHandler serves the review routes.
type AccessReviewsHandler struct {
	svc AccessReviews
}

func NewAccessReviewsHandler(svc AccessReviews) *AccessReviewsHandler {
	return &AccessReviewsHandler{svc: svc}
}

// List answers GET /v1/access-reviews.
//
//	@Summary		Erişim gözden geçirmelerini listele
//	@Description	Bütün gözden geçirmeler, en yenisi önce. Grupları okuyabilen (groups:read, groups:manage ya da ADMIN, YK, DK grubu, global:read) bütün hedeflerin sayılarını görür; ekip Lideri yalnız üyeliğini değiştirebildiği ekiplerinkini. pending, çağıranın karar verebileceği yanıtsız kalemlerdir. status: opening listesi henüz yazılmadı (ilk gün gelmedi ya da Keycloak tam okunamadı), open karar alıyor, closing artık karar almıyor, closed bitti. dryRun olan gözden geçirme denemedir, kararları kimseyi çıkarmaz. missingApps, Keycloak'ta istemcisi olmadığı için dışarıda kalan uygulamalardır. Kapandıktan 30 gün sonra kalemler silinir: targets boş kalır, kişisiz summary gelir (o zamana kadar null). Kişinin kendi kalemi, yanıtlanmış olsa da ona yanıtsız sayılır. Kapanınca remove kararları uygulanır; removed, skipped ve failed sayıları sonucu söyler. Rotalar yalnız ACCESS_REVIEWS_MODE=dry-run ya da apply iken vardır.
//	@ID				listAccessReviews
//	@Tags			Erişim gözden geçirme
//	@Security		keycloak
//	@Produce		json
//	@Success		200	{array}		accessreview.ReviewView
//	@Failure		401	{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403	{object}	openapi.Problem	"Grupları okuyamıyor ve yönettiği ekip yok, ya da servis hesabı"
//	@Failure		404	{object}	openapi.Problem	"Gözden geçirme sunulmuyor"
//	@Failure		503	{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/access-reviews [get]
func (h *AccessReviewsHandler) List(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	reviews, err := h.svc.List(c.Context(), p)
	if err != nil {
		return accessReviewError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(reviews)
}

// Items answers GET /v1/access-reviews/{reviewId}/items.
//
//	@Summary		Gözden geçirmenin kalemlerini listele
//	@Description	Kapsam, sonra grup yolu ya da uygulama sırasıyla kalemler: bir kişinin bir gruptaki doğrudan üyeliği ya da kendisine verilmiş bir uygulama rolü. Grupları okuyabilen hepsini, ekip Lideri yalnız üyeliğini değiştirebildiği ekiplerin kalemlerini görür. Açık gözden geçirmede sayfadaki üyelikler Keycloak'tan yeniden okunur; bu arada bitmiş olan gone olur ve öyle kalır. outcome, remove kararının sonucudur; karar uygulanmadıysa ve kişinin kendi kaleminde null. since, core'un kaydındaki son eklemedir; bilinmiyorsa null. E-posta maskelidir. Hesabı kapatılmakta olan kişinin adı ve e-postası boş gelir.
//	@ID				listAccessReviewItems
//	@Tags			Erişim gözden geçirme
//	@Security		keycloak
//	@Produce		json
//	@Param			reviewId	path		string	true	"Gözden geçirme kimliği"	format(uuid)
//	@Param			scope		query		string	false	"Kapsam: ekip üyeliği, yetki paketi üyeliği, kişiye verilmiş uygulama rolü, ADMIN üyeliği"	Enums(team_member,role_group,app_assignment,admin)
//	@Param			groupId		query		string	false	"Yalnız bu grubun kalemleri"	format(uuid)
//	@Param			state		query		string	false	"Yanıtsız, yanıtlanmış ya da artık olmayan kalemler"	Enums(undecided,decided,gone)
//	@Param			cursor		query		string	false	"Önceki sayfanın nextCursor'ı"
//	@Param			limit		query		int		false	"Sayfa boyu; verilmezse 100"	minimum(1)	maximum(200)
//	@Success		200			{object}	accessreview.ItemPage
//	@Failure		400			{object}	openapi.Problem	"Kimlik (invalid_id) ya da süzgeç (invalid_query) geçersiz; param hangisi olduğunu söyler"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Grupları okuyamıyor ve yönettiği ekip yok, ya da servis hesabı"
//	@Failure		404			{object}	openapi.Problem	"Gözden geçirme yok ya da sunulmuyor"
//	@Failure		503			{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable)"
//	@Router			/access-reviews/{reviewId}/items [get]
func (h *AccessReviewsHandler) Items(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	id, err := uuid.Parse(c.Params("reviewId"))
	if err != nil {
		return badID(c, "reviewId")
	}
	f := accessreview.ItemFilter{Scope: accessreview.Scope(c.Query("scope")), State: accessreview.State(c.Query("state")), Cursor: c.Query("cursor")}
	if f.Scope != "" && !f.Scope.Valid() {
		return badQuery(c, "scope")
	}
	if f.State != "" && !f.State.Valid() {
		return badQuery(c, "state")
	}
	if raw := c.Query("groupId"); raw != "" {
		group, err := uuid.Parse(raw)
		if err != nil {
			return badQuery(c, "groupId")
		}
		f.GroupID = &group
	}
	if raw := c.Query("limit"); raw != "" {
		if f.Limit, err = strconv.Atoi(raw); err != nil || f.Limit < 1 || f.Limit > accessreview.MaxPage {
			return badQuery(c, "limit")
		}
	}
	page, err := h.svc.Items(c.Context(), p, id, f)
	if errors.Is(err, accessreview.ErrInvalid) {
		return badQuery(c, "cursor")
	}
	if err != nil {
		return accessReviewError(c, err)
	}
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.JSON(page)
}

type accessReviewDecisionsBody struct {
	Decisions []accessreview.Answer `json:"decisions" validate:"required" minItems:"1" maxItems:"200"`
} //	@name	AccessReviewDecisionsRequest

// Decide answers PUT /v1/access-reviews/{reviewId}/decisions.
//
//	@Summary		Kalemlere karar ver
//	@Description	1–200 kaleme keep (kalsın) ya da remove (çıksın) yazar; her kalem istekte bir kez geçer. Gözden geçirme kapanana kadar karar değiştirilebilir, son yazan geçerlidir. Hepsi tek işlemde yazılır: çağıranın karar veremeyeceği tek bir kalem (kendi kalemi self_review, yetkisi olmayan forbidden) bütün isteği 403 ile geri çevirir, items hangileri olduğunu söyler ve hiçbir şey yazılmaz. Üyeliği bu arada bitmiş ya da artık listede olmayan kalem isteği geri çevirmez: gone'da döner. Ekip kalemine o ekibin üyeliğini değiştirebilen; yetki paketi ve uygulama rolü kalemine groups:manage (ya da ADMIN, YK grubu); ADMIN kalemine ADMIN'in öbür üyeleri, ADMIN'de başka kimse yoksa öteki yazabilen Privileged karar verir. Privileged okuyucu (DK, global:read) karar veremez.
//	@ID				decideAccessReviewItems
//	@Tags			Erişim gözden geçirme
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			reviewId	path		string							true	"Gözden geçirme kimliği"	format(uuid)
//	@Param			body		body		accessReviewDecisionsBody	true	"Kararlar"
//	@Success		200			{object}	accessreview.Receipt
//	@Failure		400			{object}	openapi.Problem	"Kimlik (invalid_id) ya da gövde (invalid_body) geçersiz: 1–200 dışında, aynı kalem iki kez ya da bilinmeyen karar"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Kalemlerden birine karar veremez (self_review, forbidden; items)"
//	@Failure		404			{object}	openapi.Problem	"Gözden geçirme yok ya da sunulmuyor"
//	@Failure		409			{object}	openapi.Problem	"Gözden geçirme kapandı (review_closed) ya da listesi henüz yazılmadı (review_not_open)"
//	@Failure		413			{object}	openapi.Problem	"Gövde 256 KiB'den büyük (body_too_large, max)"
//	@Failure		503			{object}	openapi.Problem	"Keycloak okunamadı (directory_unavailable) ya da grup koruması doğrulanamadı (protection_unverified)"
//	@Router			/access-reviews/{reviewId}/decisions [put]
func (h *AccessReviewsHandler) Decide(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	id, err := uuid.Parse(c.Params("reviewId"))
	if err != nil {
		return badID(c, "reviewId")
	}
	var body accessReviewDecisionsBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	receipt, err := h.svc.Decide(c.Context(), p, id, body.Decisions)
	if errors.Is(err, accessreview.ErrInvalid) {
		return badBody(c)
	}
	if err != nil {
		return accessReviewError(c, err)
	}
	return c.JSON(receipt)
}

type accessReviewStartBody struct {
	// Days, "2027-02-01": from the first one's start to the last one's end
	// in Istanbul.
	OpensAt  string               `json:"opensAt" example:"2027-02-01" validate:"required"`
	ClosesAt string               `json:"closesAt" example:"2027-02-14" validate:"required"`
	Scopes   []accessreview.Scope `json:"scopes" enums:"team_member,role_group,app_assignment,admin" validate:"required" minItems:"1"`
} //	@name	AccessReviewStartRequest

// Start answers POST /v1/access-reviews.
//
//	@Summary		Elle gözden geçirme başlat
//	@Description	opensAt gününün başından closesAt gününün sonuna (İstanbul), iki gün de sayılarak 3–60 gün sürer ve en çok 30 gün sonra başlar. opensAt bugün ise Keycloak okunur okunmaz açılır; o ana dek status opening'dir. Aynı anda tek gözden geçirme olur. Sezonun yıllık gözden geçirmesini core kendisi başlatır; elle başlatılan bitmeden yıllık olan başlamaz. ACCESS_REVIEWS_MODE=dry-run iken başlatılan denemedir ve öyle kalır. Yetki: groups:manage ya da ADMIN, YK grubu.
//	@ID				startAccessReview
//	@Tags			Erişim gözden geçirme
//	@Security		keycloak
//	@Accept			json
//	@Produce		json
//	@Param			body	body		accessReviewStartBody	true	"Günler ve kapsam"
//	@Success		201		{object}	accessreview.ReviewView
//	@Failure		400		{object}	openapi.Problem	"Gövde geçersiz (invalid_body), ya da opensAt geçmişte veya 30 günden ileride, süre 3–60 gün dışında (review_period)"
//	@Failure		401		{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403		{object}	openapi.Problem	"Yetki yok"
//	@Failure		404		{object}	openapi.Problem	"Gözden geçirme sunulmuyor"
//	@Failure		409		{object}	openapi.Problem	"Kapanmamış bir gözden geçirme var (review_running)"
//	@Failure		413		{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/access-reviews [post]
func (h *AccessReviewsHandler) Start(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	var body accessReviewStartBody
	if err := c.Bind().Body(&body); err != nil {
		return badBody(c)
	}
	opens, err := accessreview.ParseDay(body.OpensAt)
	if err != nil {
		return badBody(c)
	}
	closes, err := accessreview.ParseDay(body.ClosesAt)
	if err != nil {
		return badBody(c)
	}
	review, err := h.svc.Start(c.Context(), p, accessreview.StartInput{Opens: opens, Closes: closes, Scopes: body.Scopes})
	if errors.Is(err, accessreview.ErrInvalid) {
		return badBody(c)
	}
	if err != nil {
		return accessReviewError(c, err)
	}
	return c.Status(fiber.StatusCreated).JSON(review)
}

// Close answers POST /v1/access-reviews/{reviewId}/close.
//
//	@Summary		Gözden geçirmeyi erken kapat
//	@Description	Açık gözden geçirme closing olur: artık karar almaz, gerisini core'un işi yapar. Listesi henüz yazılmamış olan (opening) doğrudan closed olur; o yıllık gözden geçirmeyse sezonunki sayılmaz ve en geç bir saat içinde yenisi başlar. Yıllık olanın hiç başlamaması için ACCESS_REVIEWS_MODE=off gerekir. Kapanan geri açılamaz. Yetki: groups:manage ya da ADMIN, YK grubu.
//	@ID				closeAccessReview
//	@Tags			Erişim gözden geçirme
//	@Security		keycloak
//	@Produce		json
//	@Param			reviewId	path		string	true	"Gözden geçirme kimliği"	format(uuid)
//	@Success		200			{object}	accessreview.ReviewView
//	@Failure		400			{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Yetki yok"
//	@Failure		404			{object}	openapi.Problem	"Gözden geçirme yok ya da sunulmuyor"
//	@Failure		409			{object}	openapi.Problem	"Zaten kapandı ya da kapanıyor (review_closed)"
//	@Failure		413			{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/access-reviews/{reviewId}/close [post]
func (h *AccessReviewsHandler) Close(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	id, err := uuid.Parse(c.Params("reviewId"))
	if err != nil {
		return badID(c, "reviewId")
	}
	review, err := h.svc.Close(c.Context(), p, id)
	if err != nil {
		return accessReviewError(c, err)
	}
	return c.JSON(review)
}

// Apply answers POST /v1/access-reviews/{reviewId}/apply.
//
//	@Summary		Kendi çıkarma kararlarını şimdi uygula
//	@Description	Çağıranın bu gözden geçirmede verdiği "çıkar" (remove) kararlarını dönem kapanmadan, tek tek ve onun şimdiki yetkisiyle uygular; başkasının son sözünü söylediği kaleme dokunmaz. Uygulanmayanlar notApplied listesinde nedeniyle durur ve kapanışta yeniden denenir. Bir istek en çok 50 kalem işler ve hiç denenmemişlerden başlar. remaining, sırası gelmemiş kalemlerin sayısıdır: sıfırdan büyükse istek yinelenir, bu istek kimseyi çıkarmamış olsa da. remaining bir öncekinden küçük değilse ilerleme yoktur, istemci yinelemeyi bırakır. Hepsi denendiyse istek, uygulanamamış olanları en eskisinden başlayarak yeniden dener. Deneme (dryRun) olan gözden geçirmede kullanılamaz. Yetki: kalemin kararını verebilmek.
//	@ID				applyAccessReview
//	@Tags			Erişim gözden geçirme
//	@Security		keycloak
//	@Produce		json
//	@Param			reviewId	path		string	true	"Gözden geçirme kimliği"	format(uuid)
//	@Success		200			{object}	accessreview.ApplyReceipt
//	@Failure		400			{object}	openapi.Problem	"Kimlik geçersiz (invalid_id)"
//	@Failure		401			{object}	openapi.Problem	"Token yok ya da geçersiz"
//	@Failure		403			{object}	openapi.Problem	"Servis hesabı"
//	@Failure		404			{object}	openapi.Problem	"Gözden geçirme yok ya da sunulmuyor"
//	@Failure		409			{object}	openapi.Problem	"Henüz açılmadı (review_not_open), kapandı (review_closed), deneme (review_trial) ya da core'un işi sürüyor, az sonra yeniden denenir (review_busy)"
//	@Failure		413			{object}	openapi.Problem	"Gövde 16 KiB'den büyük (body_too_large, max)"
//	@Router			/access-reviews/{reviewId}/apply [post]
func (h *AccessReviewsHandler) Apply(c fiber.Ctx) error {
	p, err := caller(c)
	if err != nil {
		return identityError(c, err)
	}
	id, err := uuid.Parse(c.Params("reviewId"))
	if err != nil {
		return badID(c, "reviewId")
	}
	receipt, err := h.svc.Apply(auditContext(c, p), p, id)
	if err != nil {
		return accessReviewError(c, err)
	}
	return c.JSON(receipt)
}

func accessReviewError(c fiber.Ctx, err error) error {
	var refused *accessreview.RefusalError
	switch {
	case errors.As(err, &refused):
		title, ok := delegationTitles[refused.Status]
		if !ok {
			title = "Bad Request"
		}
		var fields fiber.Map
		if len(refused.Items) > 0 {
			fields = fiber.Map{"items": refused.Items}
		}
		return problemWithFields(c, refused.Status, title, title, refused.Code, fields)
	case errors.Is(err, accessreview.ErrNotFound):
		return problem(c, fiber.StatusNotFound, "Not Found")
	case errors.Is(err, accessreview.ErrDirectory):
		return directoryUnavailable(c)
	}
	return identityError(c, err)
}
