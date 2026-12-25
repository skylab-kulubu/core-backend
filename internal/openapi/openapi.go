// Package openapi is core's OpenAPI 3.1 document (ADR-0102): openapi.json,
// built by `make docs` from the swag annotations on the route handlers and
// served at GET /v1/openapi.json, where the API reference at the root of
// api.yildizskylab.com reads it. CI rebuilds it and fails on a difference
// (e-skylab's openapi-gate); internal/httpx's route coverage test keeps every
// route in it or hidden on purpose.
package openapi

// swag's general annotations (make docs names this file). Each block is its
// own comment group: swag reads a security definition up to the group's end.

//	@title			SKY LAB core
//	@version		1.0
//	@description	SKY LAB'ın üyelik, etkinlik, bilet, sertifika, içerik ve ekip API'si. Kişi uçları kişinin kendi token'ıyla (keycloak), servisler arası uçlar servis hesabının token'ıyla (keycloakApp, Uygulama izni; ADR-0101) çağrılır. Hatalar RFC 9457 problem+json gövdesiyle döner. Girişli her uç, hesap erişim kapısı ya da kişinin grupları (Group overage, ADR-0059) okunamazsa 503 dönebilir; bu, işlemlerde ayrıca yazılmaz. Yetki kararı kişinin kendi core client rolleri ve gruplarıyla verilir (ADR-0059); core, uygulama tercihleri dışında token'ın hangi istemciye kesildiğine bakmaz. Yönetim paneli aynı uçları kendi yönetici token'ıyla (ADR-0058) çağırır; belge sayfasından deneyen kişi yalnız kendi haklarıyla dener, sayfa yeni hak açmaz.

//	@securityDefinitions.oauth2.accessCode	keycloak
//	@authorizationUrl						https://e.yildizskylab.com/realms/e-skylab/protocol/openid-connect/auth
//	@tokenUrl								https://e.yildizskylab.com/realms/e-skylab/protocol/openid-connect/token
//	@in
//	@name
//	@description							Kişi girişi: Keycloak authorization code (PKCE). A route still checks the person's own core client roles and groups; the API reference's api-docs client adds no right.

//	@securityDefinitions.oauth2.application	keycloakApp
//	@tokenUrl								https://e.yildizskylab.com/realms/e-skylab/protocol/openid-connect/token
//	@in
//	@name
//	@scope.communication-preferences:read	Takip uygunluğu
//	@scope.audience:read					Seçilen alıcıların çözümü, kişinin ekipleri
//	@scope.members:read						Üye çözümü, YK listesi
//	@scope.users:read						Kişinin ekipleri (Forms)
//	@scope.consent:record					İletişim izni kaydı, geri çekme ve sorgu (ürünler)
//	@scope.consent:audience:read			İzinli alıcı listesi ve yenileme isteği (SkyNotify)
//	@scope.media:attach						Medyayı ürünün kaydına bağlama, adres sorgusu, okuma bağlantısı
//	@scope.ticket:forms						Forms yanıtı bildirimi (eski)
//	@description							Uygulama izni (yalnız servis hesabı): Keycloak client credentials. The scopes are core client roles (resource_access.core.roles), not OAuth scopes. Only a service account's token (client_id = azp) is accepted; a person's token is refused whatever roles it holds (ADR-0101).

//	@tag.name			Durum
//	@tag.description	Servisin canlılığı, hazırlığı ve bu belge; kimliksiz.

//	@tag.name			Mobil uygulama
//	@tag.description	SkyApp'in açılışta okuduğu yapılandırma: en düşük ve en yeni sürüm, mağaza adresleri, bayraklar; kimliksiz.

//	@tag.name			Üyeler
//	@tag.description	Kulüp üyeliği: üye arama, üye çözümü, YK listesi (servisler arası, Uygulama izni).

//	@tag.name			Hesabım
//	@tag.description	Girişli kişinin kendi kaydı ve profil fotoğrafı, panelde ne yapabileceği (yetenekler), yönettiği gruplar, kendi iletişim izinleri, duyuru tercihi ve uygulama tercihleri.

//	@tag.name			Kişiler
//	@tag.description	Kişilerin core kaydı ve Keycloak hesabı: liste, kişi kartı, hesap işlemleri, ek client rolleri (yönetim paneli).

//	@tag.name			İletişim izinleri
//	@tag.description	İletişim izinleri (açık rıza): e-postadaki onay ve geri çekme bağlantıları, ürünlerin servis hesabıyla kayıt ve sorgu, yenileme isteği.

//	@tag.name			Duyuru tercihleri
//	@tag.description	Her duyuru e-postasındaki abonelikten çıkış bağlantısı.

//	@tag.name			Veri sahibi başvuruları
//	@tag.description	KVKK md. 11 veri sahibi başvurularının defteri.

//	@tag.name			Sorun bildirimleri
//	@tag.description	Kişinin uygulamadaki bir sorunu bildirmesi ve kendi bildirimlerini görmesi.

//	@tag.name			Hesap silme
//	@tag.description	Kişinin kendi hesabını silmesi ve silmenin durumu.

//	@tag.name			Uygulamalar
//	@tag.description	Uygulama atamaları: bir uygulamanın rolünü kişilere ya da ekiplere vermek, geri almak ve geçmişi.

//	@tag.name			Yönetim üyelikleri
//	@tag.description	Yönetim gruplarındaki üyeliklerin dönemleri: uzatma, devir, kaldırma.

//	@tag.name			Erişim gözden geçirme
//	@tag.description	Ekip üyeliklerinin ve kişiye verilen yetkilerin sezonluk gözden geçirilmesi: dönemler, kalemler, kararlar.

//	@tag.name			Genel bakış
//	@tag.description	Yönetim panelinin özet sayıları ve kulübün GitHub etkinliği.

//	@tag.name			SkyPass
//	@tag.description	Kişinin dijital üye kartı: QR, öğrenci kartı bağlama, Google Wallet ve kapının doğruladığı anahtarlar.

//	@tag.name			Oturumlar
//	@tag.description	Etkinlik günlerinin oturumları, oturumda yoklama ve kapı QR'ı.

//	@tag.name			Etkinlikler
//	@tag.description	Etkinlikler: oluşturma, yayın, iptal, kopya, görsel/dosya/video, düzenleyenler, sertifika kuralı, geri bildirim, bilet görseli, katılımcı dışa aktarımı, e-posta listesi ve herkese açık takvim.

//	@tag.name			Etkinlik günleri
//	@tag.description	Etkinliğin günleri ve günün oturum listesi.

//	@tag.name			Başvurular ve biletler
//	@tag.description	Etkinliğe başvuru (üye, başkası adına, misafir), biletler ve bilet işlemleri: iptal, geri alma, öne alma, yeniden gönderim, içe aktarma, oturum yoklaması.

//	@tag.name			Bilet sayfası
//	@tag.description	Biletin herkese açık sayfası; bağlantıdaki erişim anahtarı yetkidir: bilet, QR, PDF, yoklamalar, iptal.

//	@tag.name			Kapı
//	@tag.description	Kapı görevlisinin uçları: etkinlik girişi, tarama, katılımcı arama, yerinde kayıt, kapı istatistiği.

//	@tag.name			Dönemler
//	@tag.description	Dönemler ve etkinliklerin döneme bağlanması.

//	@tag.name			Kulüp üyeliği
//	@tag.description	Yıllık kulüp üyeliği: yılın ayarı, ödeme işleme, liste, iptal ve kişinin üyelikleri. CLUB_MEMBERSHIP kapalıyken 404.

//	@tag.name			Yarışmalar
//	@tag.description	Yarışma modülü (ADR-0068): yarışma, katılımcılar, puanlar, sıralama.

//	@tag.name			Yarışmacılar
//	@tag.description	Eski yarışmacı kayıtları ve ekip/dönem sıralamaları.

//	@tag.name			Çekilişler
//	@tag.description	Etkinlik çekilişleri ve doğrulaması.

//	@tag.name			Etkinlik formları
//	@tag.description	Etkinliğe bağlı Forms formu: soru listesi, alan eşleme, geri doldurma ve biletsiz yanıtlayanlara bilet.

//	@tag.name			Harita bölgeleri
//	@tag.description	Kulübün etkinlik haritasındaki bölgeler.

//	@tag.name			Haberler
//	@tag.description	Haber ve duyuruların yazımı, inceleme ve onay akışı, sürümleri, yayımı ve arşivi (ADR-0099).

//	@tag.name			Gruplar
//	@tag.description	Keycloak grupları ve ekipler: oluşturma, ayarlar, alt ekip, ekip kodu, liderler, üyeler, taşıma, client rolleri ve ekip denetim kaydı (yönetim paneli).

//	@tag.name			Ekipler
//	@tag.description	Ekiplerin herkese açık listesi, üyeleri ve liderleri.

//	@tag.name			Çalışma alanı
//	@tag.description	Ekip çalışma alanı: toplantı serileri, toplantılar, yoklama ve mazeret, görevler, teslim ve inceleme.

//	@tag.name			Medya
//	@tag.description	Medya yükleme ve kütüphane, büyük dosyalar için doğrudan (parçalı) yükleme, okuma bağlantısı; ürünlerin servis hesabıyla adres sorgusu ve ek.

//	@tag.name			Sertifikalar
//	@tag.description	Etkinlik sertifikaları: uygunluk, düzenleme, yeniden düzenleme, iptal, e-posta; kişinin kendi sertifikaları ve herkese açık doğrulama.

//	@tag.name			Sertifika şablonları
//	@tag.description	Sertifika şablonları, bağlamaları, yazı tipleri, görsel varlıkları ve düzenleme partileri.

//	@tag.name			Kısa bağlantılar
//	@tag.description	Kısa bağlantılar (skyl.app): oluşturma, form bağlantıları, istatistik, yönlendirme ve QR.

//	@tag.name			Duyuru alıcıları
//	@tag.description	SkyNotify'ın duyuru alıcılarını çözdüğü servisler arası uçlar (Uygulama izni).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	_ "embed"
)

// AnnotatedRealm is the realm the annotations name in the OAuth addresses;
// Document puts this deployment's issuer in its place.
const AnnotatedRealm = "https://e.yildizskylab.com/realms/e-skylab"

// Server is where core's routes are, relative to the host the document was
// read from: production and sandbox serve the same document.
const Server = "/v1"

//go:embed openapi.json
var document []byte

// Document is the served document with this deployment's issuer (the
// KEYCLOAK_URL realm core verifies tokens against) in the OAuth addresses.
// An empty issuer leaves the built one.
func Document(issuer string) []byte {
	issuer = strings.TrimRight(issuer, "/")
	if issuer == "" || issuer == AnnotatedRealm {
		return bytes.Clone(document)
	}
	return bytes.ReplaceAll(document, []byte(`"`+AnnotatedRealm+`/`), []byte(`"`+issuer+`/`))
}

// Problem is the error body of every route (RFC 9457; internal/handlers
// problem.go). Extension members such as code tell the caller how to fix
// the request; Build lets the document's Problem take any other one.
type Problem struct {
	Type     string `json:"type" example:"about:blank"`
	Title    string `json:"title" example:"Not Found"`
	Status   int    `json:"status" example:"404"`
	Detail   string `json:"detail" example:"Not Found"`
	Instance string `json:"instance" example:"/v1/events/0b6f…"`
	Code     string `json:"code,omitempty" example:"event_not_published"`
	// The request's X-Request-Id, on a 5xx only.
	CorrelationID string `json:"correlationId,omitempty" example:"5f7c2a8e-0000-4000-8000-000000000001"`
} //	@name	Problem

var methods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// nullableProperties are the schema properties an answer always carries
// that may be null, and a body's that null clears, by schema name. swag drops x-nullable beside a $ref, so
// Build writes them the way OpenAPI 3.1 does: anyOf the schema and null.
var nullableProperties = map[string][]string{
	// GET /v1/users/me/shell: no picture is null (docs/shell.md).
	"MyShell": {"profilePicture"},
	// GET /v1/client-config: a store the app is not in (docs/client-config.md).
	"ClientStoreURLs": {"ios", "android"},
	// A new report has no answer yet.
	"ProblemReportReceipt":     {"answer"},
	"problemreport.TeamDetail": {"answer"},
	"problemreport.Report":     {"answer"},
	// A public Series none of whose periods has begun, a table of all its
	// results, and an Event without a date (docs/public-competitions.md
	// "Series").
	"competition.PublicSeries":             {"currentPeriod"},
	"competition.PublicSeriesLeaderboard":  {"period", "seasonId"},
	"competition.PublicSeriesCompetitions": {"period"},
	"competition.PublicSeriesEvent":        {"startsAt"},
	// An erased Event message author has no subject id.
	"eventmessage.Creator": {"id"},
	// null clears a field of a Team's profile (docs/team-delegation.md).
	"TeamProfileChange": {"displayNameTr", "displayNameEn", "descriptionTr", "descriptionEn", "logoMediaId"},
	// A Series without best_n, a table of all its rounds, an Event without a
	// date or Season, and a Competition taken out of its Series
	// (docs/competitions.md "Series").
	"competition.Series": {"bestN"},
	// Why the public pages do not show it, null when they do.
	"competition.SeriesPage": {"reason"},
	// A Competition without a limit on its teams (docs/competitions.md
	// "Teams").
	"Competition":                   {"teamMin", "teamMax"},
	"competition.SeriesLeaderboard": {"period", "seasonId"},
	"competition.Round":             {"startsAt", "seasonId"},
	"CompetitionSeriesRequest":      {"seriesId"},
	// A manual Award has no places.
	"competition.Award": {"rankFrom", "rankTo"},
	// No membership year today, or none to set (docs/dashboard-summary.md).
	"dashboard.Members":        {"yearMembers"},
	"dashboard.YearMembers":    {"teamNotMembers"},
	"dashboard.Todo":           {"membershipYear"},
	"dashboard.MembershipYear": {"endsOn"},
	// A Stage's date is taken off with null.
	"CompetitionStageRequest": {"startsAt", "endsAt"},
	// No membership year whose members the caller may e-mail
	// (docs/news-workflow.md "E-mail").
	"news.MailCapabilities": {"yearMembers"},
	// Not known, not given or not read yet (docs/news-workflow.md "Measures").
	"news.Measures":        {"email", "links", "views", "conversion"},
	"news.EmailMeasure":    {"undelivered", "tracked", "openers", "clickers"},
	"news.ListedMeasures":  {"email", "links", "views", "conversion"},
	"news.LinkMeasure":     {"scans", "daily", "sources"},
	"news.MeasuresSummary": {"season", "previous"},
	"news.MeasureRow":      {"sent", "tracked", "clickers", "views", "applications"},
	"news.TeamMeasures":    {"ownerTeamId", "ownerTeam", "sent", "tracked", "clickers", "views", "applications"},
	"news.MonthMeasures":   {"sent", "tracked", "clickers", "views", "applications"},
	"news.TopNews":         {"ownerTeamId", "ownerTeam", "sent", "tracked", "clickers"},
	"news.LinkTotals":      {"scans"},
	"news.DayClicks":       {"count"},
}

// nullable writes each of nullableProperties as anyOf its schema and null,
// keeping its description beside.
func nullable(schemas map[string]any) {
	for name, properties := range nullableProperties {
		schema, _ := schemas[name].(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		for _, property := range properties {
			p, ok := props[property].(map[string]any)
			if !ok {
				continue
			}
			inner := map[string]any{}
			out := map[string]any{}
			for key, value := range p {
				if key == "description" {
					out[key] = value
					continue
				}
				inner[key] = value
			}
			out["anyOf"] = []any{inner, map[string]any{"type": "null"}}
			props[property] = out
		}
	}
}

// Build turns swag's OpenAPI 3.1 output into the served document: relative
// servers; x- extensions on the operation (swag v2 rc5 writes them under
// responses); `security: []` for a public route (an empty @Security, which
// swag writes as a nameless scheme); a Problem body as application/problem+json,
// as handlers.ErrorHandler sends it; an operation's @x-servers as its
// path's servers (a route outside /v1, such as /c/{serial}); request bodies and file bodies the way
// OpenAPI 3.1 writes them (requestBody, binaryBody); a scopes map on every
// OAuth flow (required; swag leaves it out when empty) and scope
// descriptions without swag fmt's alignment. The output is indented JSON
// with sorted keys. A form parameter (@Param … formData) is refused: swag
// rc5 writes it as no valid schema, so a form body is a struct.
func Build(swag []byte) ([]byte, error) {
	var doc map[string]any
	if err := json.Unmarshal(swag, &doc); err != nil {
		return nil, fmt.Errorf("swag document: %w", err)
	}
	doc["servers"] = []any{map[string]any{"url": Server}}
	paths, _ := doc["paths"].(map[string]any)
	for path, item := range paths {
		m, _ := item.(map[string]any)
		for _, method := range methods {
			op, ok := m[method].(map[string]any)
			if !ok {
				continue
			}
			responses, _ := op["responses"].(map[string]any)
			for key, value := range responses {
				if strings.HasPrefix(key, "x-") {
					op[key] = value
					delete(responses, key)
					continue
				}
				problemContent(value)
				binaryBody(value)
			}
			if err := requestBody(op); err != nil {
				return nil, fmt.Errorf("%s %s: %w", strings.ToUpper(method), path, err)
			}
			publicSecurity(op)
			if servers, ok := op["x-servers"]; ok {
				// A route outside /v1 (@x-servers [{"url":"/"}]): the
				// path's own servers replace the document's.
				m["servers"] = servers
				delete(op, "x-servers")
			}
		}
	}
	components, _ := doc["components"].(map[string]any)
	// RFC 9457 §3.2: a problem may carry extension members beside code
	// (param, reason, limits…); the schema names the common ones and
	// takes the rest.
	if schemas, ok := components["schemas"].(map[string]any); ok {
		if problem, ok := schemas["Problem"].(map[string]any); ok {
			problem["additionalProperties"] = true
		}
		// Beyond the required updatedAt, at least one known change
		// (answer or status) must be present.
		if patch, ok := schemas["ProblemReportPatch"].(map[string]any); ok {
			patch["minProperties"] = 2
			patch["additionalProperties"] = false
		}
		// Points are thousandths in Go and a number in JSON; a field of its
		// own says so with swaggertype, a list of them cannot.
		if _, ok := schemas["scoring.Points"]; ok {
			schemas["scoring.Points"] = map[string]any{"type": "number", "description": "At most three decimals.", "example": 50.5}
		}
		nullable(schemas)
	}
	schemes, _ := components["securitySchemes"].(map[string]any)
	for _, scheme := range schemes {
		flows, _ := scheme.(map[string]any)["flows"].(map[string]any)
		for _, flow := range flows {
			f, ok := flow.(map[string]any)
			if !ok {
				continue
			}
			scopes, ok := f["scopes"].(map[string]any)
			if !ok {
				scopes = map[string]any{}
				f["scopes"] = scopes
			}
			for name, description := range scopes {
				if s, ok := description.(string); ok {
					scopes[name] = strings.TrimSpace(s)
				}
			}
		}
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "    ")
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// publicSecurity writes an empty @Security (swag: [{"": []}]) as
// `security: []`, a route that takes no sign-in. Beside a named scheme
// (@Security keycloak, then an empty @Security) it is `{}`: a route that
// answers without a token too, and reads one when it is sent (Bearer lets
// a request without Authorization through; the handler decides).
func publicSecurity(op map[string]any) {
	requirements, ok := op["security"].([]any)
	if !ok {
		return
	}
	named := false
	for _, r := range requirements {
		m, _ := r.(map[string]any)
		if _, nameless := m[""]; !nameless || len(m) != 1 {
			named = true
		}
	}
	if !named {
		op["security"] = []any{}
		return
	}
	for i, r := range requirements {
		m, _ := r.(map[string]any)
		if _, nameless := m[""]; nameless && len(m) == 1 {
			requirements[i] = map[string]any{}
		}
	}
}

// problemContent moves a response whose body is the Problem schema to
// application/problem+json, whatever the operation's @Produce named:
// handlers.ErrorHandler and problem() always send that type.
func problemContent(response any) {
	content, _ := response.(map[string]any)["content"].(map[string]any)
	if len(content) == 0 {
		return
	}
	var media any
	for _, m := range content {
		schema, _ := m.(map[string]any)["schema"].(map[string]any)
		if schema["$ref"] != "#/components/schemas/Problem" {
			return
		}
		media = m
	}
	for name := range content {
		delete(content, name)
	}
	content["application/problem+json"] = media
}

// requestBody writes a @Param … body the way OpenAPI 3.1 does. swag rc5
// writes a struct body as oneOf a bare object and the struct (with a
// "summary" no schema has); the bare object goes. With @Accept
// multipart/form-data it leaves the multipart body a bare object and puts
// the struct under application/json; the struct moves to the multipart body.
func requestBody(op map[string]any) error {
	body, ok := op["requestBody"].(map[string]any)
	if !ok {
		return nil
	}
	content, _ := body["content"].(map[string]any)
	if _, ok := content["application/x-www-form-urlencoded"]; ok {
		return fmt.Errorf("a formData parameter: write the form as a struct (@Param body body T) with @Accept multipart/form-data")
	}
	for _, m := range content {
		media, _ := m.(map[string]any)
		schema, _ := media["schema"].(map[string]any)
		if alternatives, ok := schema["oneOf"].([]any); ok {
			var kept []any
			for _, a := range alternatives {
				if bareObject(a) {
					continue
				}
				kept = append(kept, a)
			}
			if len(kept) == 1 {
				schema = kept[0].(map[string]any)
			} else {
				schema["oneOf"] = kept
			}
		}
		delete(schema, "summary")
		media["schema"] = schema
	}
	multipart, _ := content["multipart/form-data"].(map[string]any)
	if multipart != nil && bareObject(multipart["schema"]) {
		if json, ok := content["application/json"].(map[string]any); ok {
			multipart["schema"] = json["schema"]
			delete(content, "application/json")
		}
	}
	return nil
}

func bareObject(schema any) bool {
	m, _ := schema.(map[string]any)
	return len(m) == 1 && m["type"] == "object"
}

// binaryBody writes swag's {file} (type "file", which OpenAPI 3.1 has no
// longer) as a binary string.
func binaryBody(response any) {
	content, _ := response.(map[string]any)["content"].(map[string]any)
	for _, m := range content {
		media, _ := m.(map[string]any)
		schema, _ := media["schema"].(map[string]any)
		if schema["type"] == "file" {
			media["schema"] = map[string]any{"type": "string", "format": "binary"}
		}
	}
}
