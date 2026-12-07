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
//	@description	SKY LAB üyelik, etkinlik, bilet, sertifika, haber, ekip ve medya API'si.
//	@description
//	@description	Kişi uçları kişinin Keycloak erişim token'ıyla (keycloak) çağrılır. "Uygulama izni" işaretli uçlar yalnız servis hesabının token'ıyla (keycloakApp, client credentials) çalışır; kişinin token'ı rolü taşısa da 403 alır.
//	@description
//	@description	Yetki satırlarında roller core istemcisinin rolleridir (ör. ticket:manage). Gruplar Keycloak gruplarıdır: ADMIN, YK (Yönetim Kurulu) ve DK (Denetim Kurulu). DK grubu ve global:read rolü okur, değiştiremez. Lider, ekibin lideridir.
//	@description
//	@description	Hatalar RFC 9457 problem+json gövdesiyle döner; code alanı hatanın adıdır. Girişli her uç, kişinin hesap durumu ya da grupları okunamazsa 503 dönebilir; bu işlemlerde ayrıca yazılmaz.

//	@securityDefinitions.oauth2.accessCode	keycloak
//	@authorizationUrl						https://e.yildizskylab.com/realms/e-skylab/protocol/openid-connect/auth
//	@tokenUrl								https://e.yildizskylab.com/realms/e-skylab/protocol/openid-connect/token
//	@in
//	@name
//	@description							Kişi girişi: Keycloak authorization code + PKCE. Uç, kişinin kendi core rollerine ve gruplarına bakar; belge sayfasındaki giriş yeni yetki vermez.

//	@securityDefinitions.oauth2.application	keycloakApp
//	@tokenUrl								https://e.yildizskylab.com/realms/e-skylab/protocol/openid-connect/token
//	@in
//	@name
//	@scope.communication-preferences:read	Takip uygunluğu
//	@scope.audience:read					Seçilen alıcıların çözümü, kişinin ekipleri
//	@scope.members:read						Üye çözümü, YK listesi
//	@scope.users:read						Kişinin ekipleri
//	@scope.consent:record					İletişim izni kaydı, geri çekme ve sorgu
//	@scope.consent:audience:read			İzinli alıcı listesi ve yenileme isteği
//	@scope.media:attach						Medyayı ürünün kaydına bağlama, adres sorgusu, okuma bağlantısı
//	@scope.ticket:forms						Forms yanıtı bildirimi (kullanımdan kalktı)
//	@description							Uygulama izni (yalnız servis hesabı): Keycloak client credentials. Kapsam adları core istemcisinin rolleridir (resource_access.core.roles), OAuth kapsamı değildir. Yalnız servis hesabının token'ı kabul edilir; kişinin token'ı rolü taşısa da 403 alır.

//	@tag.name			Durum
//	@tag.description	Servisin canlılığı, hazırlığı ve bu belge. Kimlik gerekmez.

//	@tag.name			Üyeler
//	@tag.description	Üye arama, üye bilgisini çözme ve YK listesi. Uygulama izni gerekir.

//	@tag.name			Hesabım
//	@tag.description	Çağıran kişinin kendi kaydı, profil fotoğrafı, yapabileceği işlemler, yönettiği gruplar, iletişim izinleri, duyuru ve uygulama tercihleri.

//	@tag.name			Kişiler
//	@tag.description	Kişilerin core kaydı ve Keycloak hesabı: liste, kişi kartı, hesap işlemleri ve ek istemci rolleri.

//	@tag.name			İletişim izinleri
//	@tag.description	İletişim izinleri (açık rıza): e-postadaki onay ve geri çekme bağlantıları, servis hesabıyla kayıt ve sorgu, yenileme isteği.

//	@tag.name			Duyuru tercihleri
//	@tag.description	Her duyuru e-postasındaki abonelikten çıkış bağlantısı.

//	@tag.name			Veri sahibi başvuruları
//	@tag.description	KVKK md. 11 kapsamındaki veri sahibi başvurularının kaydı.

//	@tag.name			Hesap silme
//	@tag.description	Kişinin kendi hesabını silmesi ve silmenin durumu.

//	@tag.name			Uygulamalar
//	@tag.description	Uygulama atamaları: bir uygulamanın rolünü kişiye ya da ekibe verme, geri alma ve geçmiş. Özellik bu ortamda kapalıysa bu uçlar 404 döner.

//	@tag.name			Yönetim üyelikleri
//	@tag.description	Yönetim gruplarındaki üyeliklerin dönemleri: uzatma, devir, kaldırma.

//	@tag.name			Genel bakış
//	@tag.description	Yönetim özet sayıları ve kulübün GitHub etkinliği.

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

//	@tag.name			Yarışmalar
//	@tag.description	Yarışmalar, katılımcılar, puanlar ve sıralama.

//	@tag.name			Yarışmacılar
//	@tag.description	Etkinliğe bağlı yarışmacı kayıtları ve ekip/dönem sıralamaları.

//	@tag.name			Çekilişler
//	@tag.description	Etkinlik çekilişleri ve doğrulaması.

//	@tag.name			Etkinlik formları
//	@tag.description	Etkinliğe bağlı Forms formu: soru listesi, alan eşleme, geri doldurma ve biletsiz yanıtlayanlara bilet. Özellik bu ortamda kapalıysa bu uçlar 404 döner.

//	@tag.name			Harita bölgeleri
//	@tag.description	Kulübün etkinlik haritasındaki bölgeler.

//	@tag.name			Haberler
//	@tag.description	Haber ve duyuruların yazımı, inceleme ve onayı, sürümleri, yayımı ve arşivi. Özellik bu ortamda kapalıysa bu uçlar 404 döner.

//	@tag.name			Gruplar
//	@tag.description	Keycloak grupları ve ekipler: oluşturma, ayarlar, alt ekip, ekip kodu, liderler, üyeler, taşıma, istemci rolleri ve ekip denetim kaydı.

//	@tag.name			Ekipler
//	@tag.description	Ekiplerin herkese açık listesi, üyeleri ve liderleri.

//	@tag.name			Çalışma alanı
//	@tag.description	Ekip çalışma alanı: toplantı serileri, toplantılar, yoklama ve mazeret, görevler, teslim ve inceleme. Özellik bu ortamda ya da ekipte kapalıysa bu uçlar 404 döner.

//	@tag.name			Medya
//	@tag.description	Medya yükleme ve kütüphane, büyük dosyalar için parçalı yükleme, okuma bağlantısı; servis hesabıyla adres sorgusu ve kayda bağlama.

//	@tag.name			Sertifikalar
//	@tag.description	Etkinlik sertifikaları: uygunluk, düzenleme, yeniden düzenleme, iptal, e-posta; kişinin kendi sertifikaları ve herkese açık doğrulama.

//	@tag.name			Sertifika şablonları
//	@tag.description	Sertifika şablonları, bağlamaları, yazı tipleri, görsel varlıkları ve düzenleme partileri.

//	@tag.name			Kısa bağlantılar
//	@tag.description	Kısa bağlantılar (skyl.app): oluşturma, form bağlantıları, istatistik, yönlendirme ve QR.

//	@tag.name			Duyuru alıcıları
//	@tag.description	Duyuru alıcılarını çözen uçlar. Uygulama izni gerekir.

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

// Problem is the error body of every route (RFC 9457). Extension members
// such as code name the error; a route may add others.
type Problem struct {
	Type     string `json:"type" example:"about:blank"`
	Title    string `json:"title" example:"Not Found"`
	Status   int    `json:"status" example:"404"`
	Detail   string `json:"detail" example:"Not Found"`
	Instance string `json:"instance" example:"/v1/events/0b6f…"`
	Code     string `json:"code,omitempty" example:"event_not_published"`
} //	@name	Problem

var methods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// nullableProperties are the schema properties an answer always carries
// that may be null, by schema name. swag drops x-nullable beside a $ref, so
// Build writes them the way OpenAPI 3.1 does: anyOf the schema and null.
var nullableProperties = map[string][]string{
	// GET /v1/users/me/shell: no picture is null (docs/shell.md).
	"MyShell": {"profilePicture"},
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
