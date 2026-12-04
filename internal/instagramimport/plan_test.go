package instagramimport

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

// The ids are the preparation script's (Python's uuid.uuid5): the same
// namespace and the same Event id for the same post key.
func TestEventIDIsThePreparationScripts(t *testing.T) {
	if got := Namespace.String(); got != "78092fd6-9da3-5200-934d-4b9a132434ae" {
		t.Fatalf("namespace %s", got)
	}
	key := "a3528992835c8d39896509a0c706eb22f9d45e3cb3e3ad592bf0a1b4864b67c2"
	if got := EventID(key).String(); got != "83a66987-121d-5b8a-9610-61a373ee9829" {
		t.Fatalf("event id %s", got)
	}
}

func testKey(n int) string {
	sum := sha256.Sum256([]byte{byte(n)})
	return hex.EncodeToString(sum[:])
}

// planJSON is a plan of the preparation script's shape with one Event per
// key; edit changes the decoded plan before it is written.
func planJSON(t *testing.T, edit func(p map[string]any)) []byte {
	t.Helper()
	img := func(file string) map[string]any {
		return map[string]any{"file": file, "sha256": strings.Repeat("a", 64), "bytes": 10, "contentType": "image/jpeg",
			"alt": "", "personFocus": false, "consentConfirmed": false}
	}
	key := testKey(1)
	p := map[string]any{
		"format": Format, "version": Version, "createdAt": "2026-12-03T20:00:00Z",
		"idNamespace": map[string]any{"url": NamespaceURL, "uuid": Namespace.String()},
		"events": []any{map[string]any{
			"id": EventID(key).String(), "key": key, "sourceKeys": []any{key}, "postedAt": "2025-03-01T10:00:00Z",
			"name": "Gizli Etkinlik Adı", "description": "Gizli açıklama @kisi", "startDate": "2025-03-12T16:00:00Z",
			"endDate": nil, "location": "Gizli Salon", "ownerTeam": "YK", "coOrganizerTeams": []any{"WEBLAB"},
			"cover": img("medya/" + key[:16] + "/01.jpg"), "gallery": []any{img("medya/" + key[:16] + "/02.jpg")},
		}},
		"news":    []any{map[string]any{"id": "x"}},
		"summary": map[string]any{},
	}
	if edit != nil {
		edit(p)
	}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func firstEvent(p map[string]any) map[string]any {
	return p["events"].([]any)[0].(map[string]any)
}

func TestReadPlanReadsTheScriptsPlan(t *testing.T) {
	data := planJSON(t, nil)
	plan, err := ReadPlan(data, now)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if plan.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("sha %s", plan.SHA256)
	}
	if len(plan.Events) != 1 || len(plan.News) != 1 || plan.Withheld != 0 {
		t.Fatalf("plan %+v", plan)
	}
	e := plan.Events[0]
	if e.ID != EventID(testKey(1)) || e.Name != "Gizli Etkinlik Adı" || e.End != nil || len(e.Teams) != 1 {
		t.Fatalf("event %+v", e)
	}
	if !e.Start.Equal(time.Date(2025, 3, 12, 16, 0, 0, 0, time.UTC)) {
		t.Fatalf("start %s", e.Start)
	}
	if e.Cover == nil || e.Cover.Name != "ig-"+testKey(1)[:16]+"-01.jpg" || len(e.Gallery) != 1 {
		t.Fatalf("images %+v %+v", e.Cover, e.Gallery)
	}
}

// Every problem is named by the Event's place and id, never its text.
func TestReadPlanRefuses(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(p map[string]any)
		want string
	}{
		{"another format", func(p map[string]any) { p["format"] = "x" }, "format"},
		{"a later version", func(p map[string]any) { p["version"] = 2 }, "version"},
		{"another namespace", func(p map[string]any) { p["idNamespace"] = map[string]any{"uuid": "x"} }, "idNamespace"},
		{"an id of another key", func(p map[string]any) { firstEvent(p)["id"] = EventID(testKey(2)).String() }, "uuid5"},
		{"no name", func(p map[string]any) { firstEvent(p)["name"] = "  " }, "name is empty"},
		{"a long name", func(p map[string]any) { firstEvent(p)["name"] = strings.Repeat("ş", 121) }, "longer than 120"},
		{"no place", func(p map[string]any) { firstEvent(p)["location"] = "" }, "location is empty"},
		{"another owner", func(p map[string]any) { firstEvent(p)["ownerTeam"] = "WEBLAB" }, "ownerTeam"},
		{"a future start", func(p map[string]any) { firstEvent(p)["startDate"] = "2027-01-01T10:00:00Z" }, "not in the past"},
		{"a local start", func(p map[string]any) { firstEvent(p)["startDate"] = "2025-03-12T19:00:00+03:00" }, "UTC"},
		{"an end before the start", func(p map[string]any) { firstEvent(p)["endDate"] = "2025-03-11T10:00:00Z" }, "before startDate"},
		{"a Privileged co-organizer", func(p map[string]any) { firstEvent(p)["coOrganizerTeams"] = []any{"DK"} }, "Privileged"},
		{"a repeated team", func(p map[string]any) { firstEvent(p)["coOrganizerTeams"] = []any{"WEBLAB", "WEBLAB"} }, "repeated"},
		{"a path out of the package", func(p map[string]any) {
			firstEvent(p)["cover"].(map[string]any)["file"] = "medya/../../etc/passwd"
		}, "not a path under medya/"},
		{"a video", func(p map[string]any) {
			firstEvent(p)["cover"].(map[string]any)["contentType"] = "video/mp4"
		}, "contentType"},
		{"an image over 10 MiB", func(p map[string]any) {
			firstEvent(p)["cover"].(map[string]any)["bytes"] = MaxImageBytes + 1
		}, "10 MiB"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := ReadPlan(planJSON(t, c.edit), now)
			if !errors.Is(err, ErrPlan) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
			for _, text := range []string{"Gizli", "@kisi"} {
				if strings.Contains(err.Error(), text) {
					t.Fatalf("the error shows the plan's text %q: %v", text, err)
				}
			}
		})
	}
}

// A merged post's images sit in their own post's folder and may have the
// cover's file name: their Media names still differ.
func TestReadPlanNamesMergedImagesApart(t *testing.T) {
	plan, err := ReadPlan(planJSON(t, func(p map[string]any) {
		g := firstEvent(p)["gallery"].([]any)[0].(map[string]any)
		g["file"] = "medya/" + testKey(2)[:16] + "/01.jpg"
	}), now)
	if err != nil {
		t.Fatal(err)
	}
	e := plan.Events[0]
	if e.Cover.Name == e.Gallery[0].Name || e.Gallery[0].Name != "ig-"+testKey(2)[:16]+"-01.jpg" {
		t.Fatalf("names %q %q", e.Cover.Name, e.Gallery[0].Name)
	}
}

// A person in focus without consent is left out and counted (the preparation
// script's warning says the importer skips it).
func TestReadPlanWithholdsAPersonWithoutConsent(t *testing.T) {
	plan, err := ReadPlan(planJSON(t, func(p map[string]any) {
		firstEvent(p)["cover"].(map[string]any)["personFocus"] = true
		g := firstEvent(p)["gallery"].([]any)[0].(map[string]any)
		g["personFocus"], g["consentConfirmed"] = true, true
	}), now)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Withheld != 1 || plan.Events[0].Cover != nil || len(plan.Events[0].Gallery) != 1 {
		t.Fatalf("withheld %d cover %v gallery %d", plan.Withheld, plan.Events[0].Cover, len(plan.Events[0].Gallery))
	}
}

func TestPackageReadChecksTheFileAgainstThePlan(t *testing.T) {
	dir := t.TempDir()
	jpeg := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, []byte("jpeg body")...)
	png := []byte("\x89PNG\r\n\x1a\nbody")
	if err := os.MkdirAll(filepath.Join(dir, "medya", "k"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"01.jpg": jpeg, "02.png": png} {
		if err := os.WriteFile(filepath.Join(dir, "medya", "k", name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "outside.jpg")
	if err := os.WriteFile(outside, jpeg, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "medya", "k", "03.jpg")); err != nil {
		t.Fatal(err)
	}
	digest := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	pkg, err := OpenPackage(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer pkg.Close()
	good := Image{File: "medya/k/01.jpg", SHA256: digest(jpeg), Bytes: int64(len(jpeg)), ContentType: "image/jpeg"}
	if data, err := pkg.Read(good); err != nil || string(data) != string(jpeg) {
		t.Fatalf("read %q %v", data, err)
	}
	for name, img := range map[string]Image{
		"another digest": {File: good.File, SHA256: digest(png), Bytes: good.Bytes, ContentType: "image/jpeg"},
		"another size":   {File: good.File, SHA256: good.SHA256, Bytes: good.Bytes + 1, ContentType: "image/jpeg"},
		"another type":   {File: "medya/k/02.png", SHA256: digest(png), Bytes: int64(len(png)), ContentType: "image/jpeg"},
		"a missing file": {File: "medya/k/09.jpg", SHA256: good.SHA256, Bytes: good.Bytes, ContentType: "image/jpeg"},
		"a link out":     {File: "medya/k/03.jpg", SHA256: good.SHA256, Bytes: good.Bytes, ContentType: "image/jpeg"},
	} {
		if _, err := pkg.Read(img); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}
