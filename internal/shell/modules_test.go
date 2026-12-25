package shell

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// goodIntegrity is a sha384 value; its characters + and / are base64's own.
const goodIntegrity = "sha384-oqVuAfXRKap7fdgcCY5uykM6+R9GqQ8K/uxy9rx7HNQlGYl1kPzQho1wx4JwY8wC"

// modulesCatalogue has a module on an app behind a client's role (notify),
// on one everyone opens (guide) and on one the sandbox does not have
// (ledger); mail has none.
func modulesCatalogue(t *testing.T) Catalogue {
	t.Helper()
	c, err := ParseCatalogue([]byte(`{"apps":[
		{"id":"notify","name":"Notify","description":"D","icon":"send","urls":{"production":"https://notify.example","sandbox":"https://sandbox-notify.example"},"access":{"client":"skynotify","roles":["skynotify:access"]},"module":{"prefix":"/notify","contract":1}},
		{"id":"ledger","name":"Ledger","description":"D","icon":"book","urls":{"production":"https://ledger.example","sandbox":null},"access":{"client":"ledger"},"module":{"prefix":"/defter","contract":2}},
		{"id":"mail","name":"Mail","description":"D","icon":"mail","urls":{"production":"https://mail.example","sandbox":"https://sandbox-mail.example"},"access":{"client":"skymail"}},
		{"id":"guide","name":"Guide","description":"D","icon":"map","urls":{"production":"https://guide.example","sandbox":"https://sandbox-guide.example"},"access":{"everyone":true},"module":{"prefix":"/rehber","contract":1}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// newModulePins has read the file once; its answers wait for a due read as
// long as it takes, so that a busy machine changes nothing.
func newModulePins(path string, catalogue Catalogue, env Environment, logger *log.Logger, now func() time.Time) *ModulePins {
	p := modulePins(path, catalogue, env, logger, now)
	p.wait = time.Minute
	p.current(context.Background())
	return p
}

func pinRow(id, version string) string {
	return `{"id":"` + id + `","version":"` + version + `","entry":"/_mf/` + id + `/` + version + `/remoteEntry.js","integrity":"` + goodIntegrity + `"}`
}

func pinFile(rows ...string) string { return `{"modules":[` + strings.Join(rows, ",") + `]}` }

// replaceFile puts content at path as a deploy step should: written beside
// it and renamed over it.
func replaceFile(t *testing.T, path, content string) {
	t.Helper()
	next := path + ".next"
	if err := os.WriteFile(next, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock() *testClock {
	return &testClock{now: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)}
}
func (c *testClock) Now() time.Time          { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *testClock) advance(d time.Duration) { c.mu.Lock(); c.now = c.now.Add(d); c.mu.Unlock() }

// moduleOf is the module of the answer's app id, nil without either.
func moduleOf(apps []App, id string) *Module {
	for _, a := range apps {
		if a.ID == id {
			return a.Module
		}
	}
	return nil
}

// The module is answered only to a person who may open the app, and only
// where its version is pinned.
func TestModuleNeedsTheRuleAndAPin(t *testing.T) {
	t.Parallel()
	kc := newFakeKeycloak()
	notifier := kc.person(map[string][]string{"skynotify": {"skynotify:access"}, "skymail": {"skymail:use"}})
	other := kc.person(map[string][]string{"skynotify": {"skynotify:templates:read"}})
	catalogue := modulesCatalogue(t)
	want := Module{Prefix: "/notify", Contract: 1, Version: "sha-1b2c3d4", Entry: "/_mf/notify/sha-1b2c3d4/remoteEntry.js", Integrity: goodIntegrity}
	for name, tc := range map[string]struct {
		person uuid.UUID
		file   string
		apps   string
		module *Module
	}{
		"rule, pinned":        {notifier, pinFile(pinRow("notify", "sha-1b2c3d4")), "notify,mail,guide", &want},
		"rule, not pinned":    {notifier, pinFile(), "notify,mail,guide", nil},
		"rule, broken file":   {notifier, `{"modules":[`, "notify,mail,guide", nil},
		"rule, pinned twice":  {notifier, pinFile(pinRow("notify", "sha-1b2c3d4"), pinRow("notify", "sha-2c3d4e5")), "notify,mail,guide", nil},
		"no rule, pinned":     {other, pinFile(pinRow("notify", "sha-1b2c3d4")), "guide", nil},
		"no rule, not pinned": {other, pinFile(), "guide", nil},
		"unknown person":      {uuid.New(), pinFile(pinRow("notify", "sha-1b2c3d4")), "guide", nil},
	} {
		path := filepath.Join(t.TempDir(), "modules.json")
		replaceFile(t, path, tc.file)
		var logs bytes.Buffer
		pins := newModulePins(path, catalogue, Production, log.New(&logs, "", 0), time.Now)
		l := New(catalogue, Production, kc, nil, Options{Modules: pins})
		// Read now, then remembered: the same answer.
		for _, remembered := range []bool{false, true} {
			got, was, err := l.For(context.Background(), tc.person)
			if err != nil || was != remembered || ids(got) != tc.apps {
				t.Fatalf("%s: %s, remembered %v, err %v", name, ids(got), was, err)
			}
			m := moduleOf(got, "notify")
			if (m == nil) != (tc.module == nil) || m != nil && *m != *tc.module {
				t.Errorf("%s: module %+v, want %+v", name, m, tc.module)
			}
			raw, _ := json.Marshal(got)
			if tc.module == nil && (strings.Contains(string(raw), "module") || strings.Contains(string(raw), "_mf") || strings.Contains(string(raw), "sha-1b2c3d4")) {
				t.Errorf("%s: the answer tells of the module: %s", name, raw)
			}
		}
	}
}

// An app whose rule cannot be read is left out, with its module; an app
// everyone opens carries its module even when the reads are late.
func TestModuleWhenTheRuleCannotBeRead(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "modules.json")
	replaceFile(t, path, pinFile(pinRow("notify", "sha-1b2c3d4"), pinRow("guide", "sha-9f8e7d6")))
	catalogue := modulesCatalogue(t)
	pins := newModulePins(path, catalogue, Production, log.New(&bytes.Buffer{}, "", 0), time.Now)
	kc := newFakeKeycloak()
	id := kc.person(map[string][]string{"skynotify": {"skynotify:access"}})
	kc.down["skynotify"] = true
	got, _, err := New(catalogue, Production, kc, nil, Options{Modules: pins}).For(context.Background(), id)
	if err == nil || ids(got) != "guide" || moduleOf(got, "guide") == nil {
		t.Errorf("down: %+v %v", got, err)
	}
	late := newFakeKeycloak()
	late.delay = time.Second
	got, _, err = New(catalogue, Production, late, nil, Options{Modules: pins, Timeout: 50 * time.Millisecond}).For(context.Background(), id)
	if err == nil || ids(got) != "guide" || moduleOf(got, "guide") == nil || moduleOf(got, "guide").Version != "sha-9f8e7d6" {
		t.Errorf("late: %+v %v", got, err)
	}
}

// Without pins the answer is what it is for a catalogue without modules,
// byte for byte: no variable, no file, a broken one.
func TestAnswerWithoutPinsIsUnchanged(t *testing.T) {
	t.Parallel()
	kc := newFakeKeycloak()
	id := kc.person(map[string][]string{"skynotify": {"skynotify:access"}, "skymail": {"skymail:use"}})
	const want = `[{"id":"notify","name":"Notify","description":"D","icon":"send","url":"https://notify.example"},` +
		`{"id":"mail","name":"Mail","description":"D","icon":"mail","url":"https://mail.example"},` +
		`{"id":"guide","name":"Guide","description":"D","icon":"map","url":"https://guide.example"}]`
	catalogue := modulesCatalogue(t)
	if NewModulePins(" ", catalogue, Production) != nil {
		t.Error("an empty MODULES_FILE is not no pins")
	}
	dir := t.TempDir()
	broken := filepath.Join(dir, "broken.json")
	replaceFile(t, broken, "not JSON")
	for name, pins := range map[string]*ModulePins{
		"no variable": NewModulePins("", catalogue, Production),
		"no file":     newModulePins(filepath.Join(dir, "none.json"), catalogue, Production, log.New(&bytes.Buffer{}, "", 0), time.Now),
		"a directory": newModulePins(dir, catalogue, Production, log.New(&bytes.Buffer{}, "", 0), time.Now),
		"broken file": newModulePins(broken, catalogue, Production, log.New(&bytes.Buffer{}, "", 0), time.Now),
	} {
		got, _, err := New(catalogue, Production, kc, nil, Options{Modules: pins}).For(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if raw, _ := json.Marshal(got); string(raw) != want {
			t.Errorf("%s: %s", name, raw)
		}
	}
}

// Notify's module in the catalogue core ships: whoever sees Notify gets it
// once it is pinned, with skynotify:access or as a Team's Leader, and nobody
// else. Until then the answer is what it was before the module, byte for
// byte; with it the app keeps its own address.
func TestNotifysModuleInTheBinary(t *testing.T) {
	t.Parallel()
	kc := newFakeKeycloak()
	withRole := kc.person(map[string][]string{"skynotify": {"skynotify:access"}})
	leader := kc.person(nil, "/UYELER/ARGE/EKIPLER/AIRLAB/LIDERLER")
	otherRole := kc.person(map[string][]string{"skynotify": {"skynotify:templates:read"}})
	const admin = `{"id":"admin","name":"Yönetim","description":"Kişiler ve etkinlikler","icon":"shield-check","url":"https://admin.yildizskylab.com"},`
	const notify = `{"id":"notify","name":"Notify","description":"E-posta ve bildirim gönderimi","icon":"send","url":"https://notify.yildizskylab.com"`
	const module = `,"module":{"prefix":"/notify","contract":1,"version":"sha-1b2c3d4","entry":"/_mf/notify/sha-1b2c3d4/remoteEntry.js","integrity":"` + goodIntegrity + `"}`
	const account = `{"id":"account","name":"Hesap merkezi","description":"Profil, giriş ve güvenlik","icon":"circle-user","url":"https://my.yildizskylab.com"}]`
	catalogue, err := LoadCatalogue()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pins := func(name, content string) *ModulePins {
		path := filepath.Join(dir, name+".json")
		if content != "" {
			replaceFile(t, path, content)
		}
		return newModulePins(path, catalogue, Production, log.New(&bytes.Buffer{}, "", 0), time.Now)
	}
	for _, tc := range []struct {
		name   string
		pins   *ModulePins
		module string
	}{
		{"no variable", NewModulePins("", catalogue, Production), ""},
		{"no file", pins("none", ""), ""},
		{"empty file", pins("empty", pinFile()), ""},
		{"pinned", pins("pinned", pinFile(pinRow("notify", "sha-1b2c3d4"))), module},
	} {
		l := launcher(t, Production, kc, Options{Modules: tc.pins})
		for who, want := range map[uuid.UUID]string{
			withRole:  "[" + notify + tc.module + "}," + account,
			leader:    "[" + admin + notify + tc.module + "}," + account,
			otherRole: "[" + account,
		} {
			got, _, err := l.For(context.Background(), who)
			if err != nil {
				t.Fatal(err)
			}
			if raw, _ := json.Marshal(got); string(raw) != want {
				t.Errorf("%s:\n%s\nwant\n%s", tc.name, raw, want)
			}
		}
	}
}

// A row that is wrong is left out alone, a file that is wrong pins nothing;
// the problem is named without what the file holds.
func TestParseModulePinsRefuses(t *testing.T) {
	t.Parallel()
	specs := map[string]ModuleSpec{"notify": {Prefix: "/notify", Contract: 1}, "guide": {Prefix: "/rehber", Contract: 1}}
	good := pinRow("notify", "sha-1b2c3d4")
	guide := pinRow("guide", "sha-9f8e7d6")
	entry := `"/_mf/notify/sha-1b2c3d4/remoteEntry.js"`
	withEntry := func(e string) string { return strings.Replace(good, entry, `"`+e+`"`, 1) }
	withIntegrity := func(i string) string { return strings.Replace(good, goodIntegrity, i, 1) }
	for name, tc := range map[string]struct{ row, problem string }{
		"scheme and host":     {withEntry("https://evil.example/_mf/notify/sha-1b2c3d4/remoteEntry.js"), "entry"},
		"host alone":          {withEntry("//evil.example/_mf/notify/sha-1b2c3d4/remoteEntry.js"), "entry"},
		"backslash host":      {withEntry(`/\\evil.example/_mf/notify/sha-1b2c3d4/remoteEntry.js`), "entry"},
		"dot segments":        {withEntry("/_mf/notify/sha-1b2c3d4/../../../remoteEntry.js"), "entry"},
		"escaped dots":        {withEntry("/_mf/notify/sha-1b2c3d4/%2e%2e/remoteEntry.js"), "entry"},
		"escaped slash":       {withEntry("/_mf/notify%2fsha-1b2c3d4/remoteEntry.js"), "entry"},
		"twice escaped":       {withEntry("/_mf/notify/sha-1b2c3d4/%252e%252e/remoteEntry.js"), "entry"},
		"line break":          {withEntry(`/_mf/notify/sha-1b2c3d4/remoteEntry.js\n`), "entry"},
		"leading space":       {withEntry(" /_mf/notify/sha-1b2c3d4/remoteEntry.js"), "entry"},
		"no leading slash":    {withEntry("_mf/notify/sha-1b2c3d4/remoteEntry.js"), "entry"},
		"double slash":        {withEntry("/_mf//notify/sha-1b2c3d4/remoteEntry.js"), "entry"},
		"query":               {withEntry("/_mf/notify/sha-1b2c3d4/remoteEntry.js?x=1"), "entry"},
		"fragment":            {withEntry("/_mf/notify/sha-1b2c3d4/remoteEntry.js#x"), "entry"},
		"other file":          {withEntry("/_mf/notify/sha-1b2c3d4/other.js"), "entry"},
		"other version":       {withEntry("/_mf/notify/sha-0a1b2c3/remoteEntry.js"), "entry"},
		"other module":        {withEntry("/_mf/guide/sha-1b2c3d4/remoteEntry.js"), "entry"},
		"no entry":            {`{"id":"notify","version":"sha-1b2c3d4","integrity":"` + goodIntegrity + `"}`, "entry"},
		"version is dots":     {pinRow("notify", ".."), "version"},
		"version has a path":  {pinRow("notify", "sha-1b2c3d4/../sha-0a1b2c3"), "version"},
		"version is a tag":    {pinRow("notify", "1.4.0"), "version"},
		"version has a v":     {pinRow("notify", "v1.4.0"), "version"},
		"version is latest":   {pinRow("notify", "latest"), "version"},
		"version, no sha-":    {pinRow("notify", "1b2c3d4"), "version"},
		"version, upper case": {pinRow("notify", "sha-1B2C3D4"), "version"},
		"version, not hex":    {pinRow("notify", "sha-1b2c3dg"), "version"},
		"version, 6 digits":   {pinRow("notify", "sha-1b2c3d"), "version"},
		"version, 8 digits":   {pinRow("notify", "sha-1b2c3d4e"), "version"},
		"version, whole sha":  {pinRow("notify", "sha-"+strings.Repeat("1b2c3d4e", 5)), "version"},
		"version breaks line": {pinRow("notify", `sha-1b2c3d4\n`), "version"},
		"no version":          {`{"id":"notify","entry":"/_mf/notify//remoteEntry.js","integrity":"` + goodIntegrity + `"}`, "version"},
		"sha256":              {withIntegrity("sha256-47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU="), "integrity"},
		"sha384 of 32 bytes":  {withIntegrity("sha384-47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU="), "integrity"},
		"sha384 too short":    {withIntegrity(goodIntegrity[:len(goodIntegrity)-4]), "integrity"},
		"sha384 too long":     {withIntegrity(goodIntegrity + "AAAA"), "integrity"},
		"sha384 padded":       {withIntegrity(goodIntegrity[:len(goodIntegrity)-1] + "="), "integrity"},
		"sha384 line break":   {withIntegrity(goodIntegrity[:len(goodIntegrity)-1] + `\n`), "integrity"},
		"sha384 base64url":    {withIntegrity(strings.NewReplacer("+", "-", "/", "_").Replace(goodIntegrity)), "integrity"},
		"two values":          {withIntegrity(goodIntegrity + " " + goodIntegrity), "integrity"},
		"upper case name":     {withIntegrity(strings.Replace(goodIntegrity, "sha384", "SHA384", 1)), "integrity"},
		"no integrity":        {`{"id":"notify","version":"sha-1b2c3d4","entry":` + entry + `}`, "integrity"},
		"empty integrity":     {withIntegrity(""), "integrity"},
		"app without module":  {pinRow("mail", "sha-1b2c3d4"), "id"},
		"unknown member":      {strings.Replace(good, `{`, `{"prefix":"/x",`, 1), "not an id"},
		"not an object":       {`"notify"`, "not an id"},
		"null":                {`null`, "id"},
		"wrong type":          {`{"id":1}`, "not an id"},
	} {
		modules, problems := parseModulePins([]byte(pinFile(tc.row, guide)), specs)
		if len(modules) != 1 || modules["guide"].Version != "sha-9f8e7d6" {
			t.Errorf("%s: %+v, want the other module alone", name, modules)
		}
		if len(problems) != 1 || !strings.HasPrefix(problems[0], "module 1: "+tc.problem) {
			t.Errorf("%s: problems %q, want one on %s", name, problems, tc.problem)
		}
	}
	many := make([]string, maxApps+1)
	for i := range many {
		many[i] = good
	}
	for name, file := range map[string]string{
		"empty":              "",
		"not JSON":           "<html>",
		"cut short":          pinFile(good)[:40],
		"a list":             "[" + good + "]",
		"no list":            `{}`,
		"null list":          `{"modules":null}`,
		"unknown member":     `{"modules":[` + good + `],"more":1}`,
		"after the document": pinFile(good) + `{}`,
		"too many":           pinFile(many...),
	} {
		if modules, problems := parseModulePins([]byte(file), specs); len(modules) != 0 || len(problems) != 1 {
			t.Errorf("%s: %+v %q", name, modules, problems)
		}
	}
	// An id pinned twice pins neither, whichever row is good.
	for _, second := range []string{good, pinRow("notify", "sha-2c3d4e5"), withIntegrity("x"), `{"id":"notify","version":1}`, strings.Replace(good, `{`, `{"prefix":"/x",`, 1)} {
		modules, problems := parseModulePins([]byte(pinFile(good, guide, second)), specs)
		if len(modules) != 1 || modules["guide"].Version == "" || len(problems) != 2 {
			t.Errorf("twice: %+v %q", modules, problems)
		}
	}
	if modules, problems := parseModulePins([]byte(`{"_comment":"x","modules":[`+good+`]}`), specs); len(problems) != 0 || modules["notify"].Version != "sha-1b2c3d4" {
		t.Errorf("with a comment: %+v %q", modules, problems)
	}
}

// A pin of an app that has no address on the deployment is left out.
func TestModuleIsTheDeployments(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "modules.json")
	replaceFile(t, path, pinFile(pinRow("ledger", "sha-9f8e7d6"), pinRow("notify", "sha-1b2c3d4")))
	for env, want := range map[Environment]int{Production: 2, Sandbox: 1} {
		pins := newModulePins(path, modulesCatalogue(t), env, log.New(&bytes.Buffer{}, "", 0), time.Now)
		if got := pins.current(context.Background()); len(got) != want || got["notify"].Version == "" {
			t.Errorf("%s: %+v", env, got)
		}
	}
}

// The file is opened again by its path ten seconds after the last read, so a
// renamed-over, rewritten, removed or restored file is followed without a
// restart, for a remembered answer too; each content is logged once and
// never quoted.
func TestModulesFollowTheFile(t *testing.T) {
	t.Parallel()
	kc := newFakeKeycloak()
	id := kc.person(map[string][]string{"skynotify": {"skynotify:access"}})
	catalogue := modulesCatalogue(t)
	clock := newTestClock()
	path := filepath.Join(t.TempDir(), "modules.json")
	replaceFile(t, path, pinFile(pinRow("notify", "sha-1b2c3d4")))
	var logs bytes.Buffer
	pins := newModulePins(path, catalogue, Production, log.New(&logs, "", 0), clock.Now)
	// The person's answer is kept throughout: only the pins change.
	l := New(catalogue, Production, kc, nil, Options{Modules: pins, Now: clock.Now, TTL: time.Hour})
	version := func() string {
		t.Helper()
		got, _, err := l.For(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if m := moduleOf(got, "notify"); m != nil {
			return m.Version
		}
		return ""
	}
	expect := func(step, want string, lines int) {
		t.Helper()
		if got := version(); got != want {
			t.Errorf("%s: version %q, want %q", step, got, want)
		}
		if n := strings.Count(logs.String(), "\n"); n != lines {
			t.Errorf("%s: %d log lines, want %d: %s", step, n, lines, logs.String())
		}
	}
	expect("start", "sha-1b2c3d4", 1)
	replaceFile(t, path, pinFile(pinRow("notify", "sha-2c3d4e5")))
	clock.advance(ModulesRereadAfter - time.Second)
	expect("within ten seconds", "sha-1b2c3d4", 1)
	clock.advance(time.Second)
	expect("renamed over", "sha-2c3d4e5", 2)
	clock.advance(ModulesRereadAfter)
	expect("unchanged", "sha-2c3d4e5", 2)
	if err := os.WriteFile(path, []byte(pinFile(pinRow("notify", "sha-3d4e5f6"))), 0o600); err != nil {
		t.Fatal(err)
	}
	clock.advance(ModulesRereadAfter)
	expect("rewritten in place", "sha-3d4e5f6", 3)
	replaceFile(t, path, strings.Replace(pinFile(pinRow("notify", "sha-4e5f607")), "sha384-", "sha384-SECRET", 1))
	for range 3 {
		clock.advance(ModulesRereadAfter)
		expect("broken", "", 4)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		clock.advance(ModulesRereadAfter)
		expect("removed", "", 5)
	}
	replaceFile(t, path, pinFile(pinRow("notify", "sha-3d4e5f6")))
	clock.advance(ModulesRereadAfter)
	expect("restored", "sha-3d4e5f6", 6)
	if n := strings.Count(logs.String(), "WARN: panel modules: 0 pinned"); n != 2 {
		t.Errorf("%d warnings, want 2: %s", n, logs.String())
	}
	for _, held := range []string{"SECRET", "sha-4e5f607", "_mf/notify", "sha384-"} {
		if strings.Contains(logs.String(), held) {
			t.Errorf("the log quotes the file (%s): %s", held, logs.String())
		}
	}
	if n := kc.called("skynotify"); n != 1 {
		t.Errorf("Keycloak read %d times, want 1", n)
	}
}

// A read that hangs holds no answer: answers go on with the pins read last,
// only the first one waits, no second read starts, and what the read brings
// is taken over when it ends.
func TestModulesSurviveAHangingDisk(t *testing.T) {
	t.Parallel()
	catalogue := modulesCatalogue(t)
	clock := newTestClock()
	var logs bytes.Buffer
	p := modulePins("modules.json", catalogue, Production, log.New(&logs, "", 0), clock.Now)
	p.wait = time.Minute
	p.read = func(string) (string, string) { return pinFile(pinRow("guide", "sha-1b2c3d4")), "" }
	l := New(catalogue, Production, nil, nil, Options{Modules: p})
	version := func(ctx context.Context) string {
		t.Helper()
		got, _, err := l.For(ctx, uuid.New())
		m := moduleOf(got, "guide")
		if err != nil || m == nil {
			t.Fatalf("%+v %v", got, err)
		}
		return m.Version
	}
	if v := version(context.Background()); v != "sha-1b2c3d4" {
		t.Fatalf("before: %s", v)
	}
	release := make(chan struct{})
	reads := 0
	p.read = func(string) (string, string) {
		reads++
		<-release
		return pinFile(pinRow("guide", "sha-2c3d4e5")), ""
	}
	p.wait = 10 * time.Millisecond
	clock.advance(ModulesRereadAfter)
	if v := version(context.Background()); v != "sha-1b2c3d4" {
		t.Errorf("hanging, first: %s", v)
	}
	// Were the others to wait as well, this would not end in the test's time.
	p.wait = time.Hour
	for range 3 {
		clock.advance(ModulesRereadAfter)
		if v := version(context.Background()); v != "sha-1b2c3d4" {
			t.Errorf("hanging: %s", v)
		}
	}
	p.mu.Lock()
	reading, warnings := p.reading, strings.Count(logs.String(), "slow to read")
	p.mu.Unlock()
	if warnings != 1 {
		t.Errorf("%d warnings, want 1", warnings)
	}
	close(release)
	<-reading
	// The read that hung is over; what it brought counts, and the next one
	// is due again.
	p.mu.Lock()
	modules := p.modules
	p.mu.Unlock()
	if modules["guide"].Version != "sha-2c3d4e5" || reads != 1 {
		t.Errorf("after: %+v, %d reads", modules, reads)
	}
}

// Pins are not used for ever while a read hangs: after ModulesDropAfter the
// answers carry no module, said once, and they come back when the read ends,
// also when the file has not changed.
func TestModulesAreDroppedWhenAReadHangsLong(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	var logs bytes.Buffer
	p := modulePins("modules.json", modulesCatalogue(t), Production, log.New(&logs, "", 0), clock.Now)
	p.wait = time.Minute
	file := pinFile(pinRow("notify", "sha-1b2c3d4"))
	p.read = func(string) (string, string) { return file, "" }
	if got := p.current(context.Background()); len(got) != 1 {
		t.Fatalf("before: %+v", got)
	}
	release := make(chan struct{})
	p.read = func(string) (string, string) { <-release; return file, "" }
	p.wait = 10 * time.Millisecond
	clock.advance(ModulesRereadAfter)
	for _, step := range []struct {
		after time.Duration
		want  int
	}{{0, 1}, {ModulesDropAfter - time.Second, 1}, {time.Second, 0}, {time.Hour, 0}} {
		clock.advance(step.after)
		if got := p.current(context.Background()); len(got) != step.want {
			t.Errorf("%s on: %+v, want %d", step.after, got, step.want)
		}
	}
	p.mu.Lock()
	reading, warnings := p.reading, strings.Count(logs.String(), "left out until")
	p.mu.Unlock()
	if warnings != 1 {
		t.Errorf("%d warnings, want 1", warnings)
	}
	close(release)
	<-reading
	p.wait = time.Minute
	if got := p.current(context.Background()); got["notify"].Version != "sha-1b2c3d4" {
		t.Errorf("after: %+v", got)
	}
}

// A request that is given up does not wait for the file.
func TestModulesFollowTheRequestsDeadline(t *testing.T) {
	t.Parallel()
	p := modulePins("modules.json", modulesCatalogue(t), Production, log.New(&bytes.Buffer{}, "", 0), time.Now)
	p.wait = time.Hour
	release := make(chan struct{})
	defer close(release)
	p.read = func(string) (string, string) { <-release; return "", "the file cannot be read" }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := p.current(ctx); len(got) != 0 {
		t.Errorf("%+v", got)
	}
}

// Requests that arrive together read the pins without a race.
func TestModulesAreSafeTogether(t *testing.T) {
	t.Parallel()
	catalogue := modulesCatalogue(t)
	clock := newTestClock()
	path := filepath.Join(t.TempDir(), "modules.json")
	replaceFile(t, path, pinFile(pinRow("guide", "sha-9f8e7d6")))
	l := New(catalogue, Production, nil, nil, Options{Modules: newModulePins(path, catalogue, Production, log.New(&bytes.Buffer{}, "", 0), clock.Now)})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				clock.advance(ModulesRereadAfter)
				got, _, _ := l.For(context.Background(), uuid.New())
				if m := moduleOf(got, "guide"); m == nil || m.Version != "sha-9f8e7d6" {
					t.Errorf("%+v", got)
				}
			}
		}()
	}
	wg.Wait()
}

// The catalogue's half of a module is checked with the catalogue: a prefix
// of one segment, the module's own and not the panel's, and a contract.
func TestParseCatalogueRefusesAModule(t *testing.T) {
	t.Parallel()
	app := func(id, module string) string {
		return `{"id":"` + id + `","name":"A","description":"D","icon":"mail","urls":{"production":"https://a.example","sandbox":null},"access":{"everyone":true},"module":` + module + `}`
	}
	for name, module := range map[string]string{
		"empty":           `{}`,
		"no contract":     `{"prefix":"/a"}`,
		"contract zero":   `{"prefix":"/a","contract":0}`,
		"contract minus":  `{"prefix":"/a","contract":-1}`,
		"contract text":   `{"prefix":"/a","contract":"1"}`,
		"contract huge":   `{"prefix":"/a","contract":1000}`,
		"no slash":        `{"prefix":"a","contract":1}`,
		"root":            `{"prefix":"/","contract":1}`,
		"two segments":    `{"prefix":"/a/b","contract":1}`,
		"trailing slash":  `{"prefix":"/a/","contract":1}`,
		"upper case":      `{"prefix":"/A","contract":1}`,
		"starts with a _": `{"prefix":"/_mf","contract":1}`,
		"escape":          `{"prefix":"/%61","contract":1}`,
		"line break":      `{"prefix":"/a\n","contract":1}`,
		"the panel's":     `{"prefix":"/events","contract":1}`,
		"its reports":     `{"prefix":"/problem-reports","contract":1}`,
		"the API's":       `{"prefix":"/api","contract":1}`,
		"a version":       `{"prefix":"/a","contract":1,"version":"1.0.0"}`,
	} {
		if _, err := ParseCatalogue([]byte(`{"apps":[` + app("a", module) + `]}`)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	one, two := `{"prefix":"/a","contract":1}`, `{"prefix":"/b","contract":1}`
	if _, err := ParseCatalogue([]byte(`{"apps":[` + app("a", one) + `,` + app("b", one) + `]}`)); err == nil {
		t.Error("one prefix twice: accepted")
	}
	if _, err := ParseCatalogue([]byte(`{"apps":[` + app("a", one) + `,` + app("b", two) + `,` + app("c", `null`) + `]}`)); err != nil {
		t.Errorf("two prefixes: %v", err)
	}
	for _, prefix := range reservedPrefixes {
		if !modulePrefixPattern.MatchString("/" + prefix) {
			t.Errorf("reserved %q could never be a prefix", prefix)
		}
	}
}
