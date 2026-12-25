package shell

import (
	"errors"
	"strings"
	"testing"
)

// The catalogue in the binary is the contract's: its five apps in order,
// with their addresses on each deployment; Hesap merkezi has none on the
// sandbox.
func TestCatalogueInTheBinaryIsTheContracts(t *testing.T) {
	t.Parallel()
	c, err := LoadCatalogue()
	if err != nil {
		t.Fatal(err)
	}
	want := map[Environment][]App{
		Production: {
			{ID: "admin", Name: "Yönetim", Description: "Kişiler ve etkinlikler", Icon: "shield-check", URL: "https://admin.yildizskylab.com"},
			{ID: "forms", Name: "Forms", Description: "Formlar ve başvurular", Icon: "clipboard-list", URL: "https://forms.yildizskylab.com/admin"},
			{ID: "notify", Name: "Notify", Description: "E-posta ve bildirim gönderimi", Icon: "send", URL: "https://notify.yildizskylab.com"},
			{ID: "mail", Name: "Mail", Description: "Kulüp e-postası", Icon: "mail", URL: "https://mail.yildizskylab.com"},
			{ID: "account", Name: "Hesap merkezi", Description: "Profil, giriş ve güvenlik", Icon: "circle-user", URL: "https://my.yildizskylab.com"},
		},
		Sandbox: {
			{ID: "admin", Name: "Yönetim", Description: "Kişiler ve etkinlikler", Icon: "shield-check", URL: "https://sandbox-admin.yildizskylab.com"},
			{ID: "forms", Name: "Forms", Description: "Formlar ve başvurular", Icon: "clipboard-list", URL: "https://sandbox-forms.yildizskylab.com/admin"},
			{ID: "notify", Name: "Notify", Description: "E-posta ve bildirim gönderimi", Icon: "send", URL: "https://sandbox-notify.yildizskylab.com"},
			{ID: "mail", Name: "Mail", Description: "Kulüp e-postası", Icon: "mail", URL: "https://sandbox-mail.yildizskylab.com"},
		},
	}
	for env, apps := range want {
		got := c.on(env)
		if len(got) != len(apps) {
			t.Fatalf("%s: %d apps, want %d", env, len(got), len(apps))
		}
		for i := range apps {
			if got[i].app != apps[i] {
				t.Errorf("%s app %d = %+v, want %+v", env, i, got[i].app, apps[i])
			}
		}
	}
	rules := map[string]Access{}
	for _, app := range c.Apps() {
		rules[app.ID] = app.Access
		// Notify alone has pages in the admin panel, under /notify.
		if app.ID == "notify" {
			if app.Module == nil || *app.Module != (ModuleSpec{Prefix: "/notify", Contract: 1}) {
				t.Errorf("notify's module %+v", app.Module)
			}
		} else if app.Module != nil {
			t.Errorf("%s has a module: %+v", app.ID, *app.Module)
		}
	}
	if !rules["admin"].Panel || !rules["account"].Everyone {
		t.Errorf("admin %+v, account %+v", rules["admin"], rules["account"])
	}
	if a := rules["forms"]; a.Client != "forms" || strings.Join(a.Roles, ",") != "skyforms:access" || a.ClubEmail {
		t.Errorf("forms %+v", a)
	}
	if a := rules["notify"]; a.Client != "skynotify" || strings.Join(a.Roles, ",") != "skynotify:access" || !a.Leaders || a.ClubEmail {
		t.Errorf("notify %+v", a)
	}
	if a := rules["mail"]; a.Client != "skymail" || strings.Join(a.Roles, ",") != "skymail:use,skymail:manage,skymail:read,skymail:addresses" || !a.ClubEmail || a.Leaders {
		t.Errorf("mail %+v", a)
	}
}

func TestEnvironmentOfRealm(t *testing.T) {
	t.Parallel()
	for realm, want := range map[string]Environment{
		"e-skylab":         Production,
		"e-skylab-sandbox": Sandbox,
		"E-SKYLAB-SANDBOX": Sandbox,
		"":                 Production,
		"sandbox-e-skylab": Production,
	} {
		if got := EnvironmentOfRealm(realm); got != want {
			t.Errorf("%q = %s, want %s", realm, got, want)
		}
	}
}

// A catalogue core cannot read stops startup: each case names what is
// wrong.
func TestParseCatalogueRefuses(t *testing.T) {
	t.Parallel()
	app := func(fields string) string {
		return `{"apps":[{"id":"a","name":"A","description":"D","icon":"mail","urls":{"production":"https://a.example","sandbox":null},` + fields + `}]}`
	}
	for name, data := range map[string]string{
		"not JSON":           `{"apps":[`,
		"no apps":            `{"apps":[]}`,
		"unknown field":      app(`"access":{"everyone":true},"colour":"red"`),
		"after the document": app(`"access":{"everyone":true}`) + `{}`,
		"same id twice": `{"apps":[` +
			`{"id":"a","name":"A","description":"D","icon":"mail","urls":{"production":"https://a.example","sandbox":null},"access":{"everyone":true}},` +
			`{"id":"a","name":"B","description":"D","icon":"mail","urls":{"production":"https://b.example","sandbox":null},"access":{"everyone":true}}]}`,
		"bad id":        strings.Replace(app(`"access":{"everyone":true}`), `"id":"a"`, `"id":"A B"`, 1),
		"no name":       strings.Replace(app(`"access":{"everyone":true}`), `"name":"A"`, `"name":" "`, 1),
		"no icon":       strings.Replace(app(`"access":{"everyone":true}`), `"icon":"mail"`, `"icon":"Mail Icon"`, 1),
		"no address":    strings.Replace(app(`"access":{"everyone":true}`), `"production":"https://a.example"`, `"production":null`, 1),
		"ftp address":   strings.Replace(app(`"access":{"everyone":true}`), `https://a.example`, `ftp://a.example`, 1),
		"relative":      strings.Replace(app(`"access":{"everyone":true}`), `https://a.example`, `/admin`, 1),
		"query":         strings.Replace(app(`"access":{"everyone":true}`), `https://a.example`, `https://a.example/?x=1`, 1),
		"credentials":   strings.Replace(app(`"access":{"everyone":true}`), `https://a.example`, `https://u:p@a.example`, 1),
		"no rule":       app(`"access":{}`),
		"two rules":     app(`"access":{"everyone":true,"panel":true}`),
		"roles alone":   app(`"access":{"panel":true,"roles":["x"]}`),
		"club alone":    app(`"access":{"everyone":true,"clubEmail":true}`),
		"leaders alone": app(`"access":{"panel":true,"leaders":true}`),
		"bad client":    app(`"access":{"client":"a b"}`),
		"blank role":    app(`"access":{"client":"forms","roles":[" "]}`),
		"no access key": `{"apps":[{"id":"a","name":"A","description":"D","icon":"mail","urls":{"production":"https://a.example","sandbox":null}}]}`,
	} {
		if _, err := ParseCatalogue([]byte(data)); !errors.Is(err, ErrCatalogueInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// An address is kept without its trailing slash; the comment is allowed.
func TestParseCatalogueCleansAddresses(t *testing.T) {
	t.Parallel()
	c, err := ParseCatalogue([]byte(`{"_comment":"x","apps":[{"id":"a","name":" A ","description":"D","icon":"mail","urls":{"production":"https://a.example/admin/","sandbox":"http://localhost:3000/"},"access":{"client":"forms"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.on(Production)[0].app; got.URL != "https://a.example/admin" || got.Name != "A" {
		t.Errorf("production %+v", got)
	}
	if got := c.on(Sandbox)[0].app; got.URL != "http://localhost:3000" {
		t.Errorf("sandbox %+v", got)
	}
}
