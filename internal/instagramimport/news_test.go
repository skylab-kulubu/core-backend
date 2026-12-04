package instagramimport

import (
	"errors"
	"strings"
	"testing"
)

// The News id is the preparation script's: uuid5(namespace, "news:" + key).
func TestNewsIDIsThePreparationScripts(t *testing.T) {
	key := "255864040bc8026c21c8b830fd8f2f397d3e5ef2e9b93de52e0ca63da14fc584"
	if got := NewsID(key).String(); got != "d14518fd-9ca9-554f-9e50-3ef2094f90b2" {
		t.Fatalf("news id %s", got)
	}
}

// newsRow is a News row of the script's shape for key n.
func newsRow(n int, kind, publish string, expires any) map[string]any {
	key := testKey(n)
	img := func(file string, extra map[string]any) map[string]any {
		out := map[string]any{"file": file, "sha256": strings.Repeat("b", 64), "bytes": 10, "contentType": "image/webp",
			"alt": "", "personFocus": false, "consentConfirmed": false}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	return map[string]any{
		"id": NewsID(key).String(), "key": key, "sourceKeys": []any{key}, "postedAt": publish, "kind": kind,
		"ownerTeam": "", "publishAt": publish, "expiresAt": expires, "title": "Gizli başlık", "summary": "Gizli özet",
		"body": "<p>Gizli gövde</p>", "tags": []any{"skydays"}, "relatedTeams": []any{"SKYDAYS"}, "partners": []any{"MATE"},
		"surfaces": []any{"ana-site", "uygulama"},
		"cover":    img("medya/"+key[:16]+"/01.webp", map[string]any{"alt": "Sahnede konuşan bir kişi"}),
		"gallery":  []any{img("medya/"+key[:16]+"/02.webp", map[string]any{"alt": "  Kürsüdeki   üç takım "})},
	}
}

func readNews(t *testing.T, rows ...map[string]any) (NewsPlan, error) {
	t.Helper()
	data := planJSON(t, func(p map[string]any) {
		list := []any{}
		for _, r := range rows {
			list = append(list, r)
		}
		p["news"] = list
	})
	plan, err := ReadPlan(data, now)
	if err != nil {
		t.Fatal(err)
	}
	return ReadNews(plan, now)
}

// The rows come out the oldest first, a duyuru with or without its end, a
// haber without one; a person in focus without consent is withheld and a
// cover without its own alternative text leaves the row out, reported.
func TestReadNews(t *testing.T) {
	late := newsRow(1, "duyuru", "2026-03-20T18:19:46Z", nil)
	early := newsRow(2, "duyuru", "2025-12-22T15:29:15Z", "2025-12-29T20:59:00Z")
	haber := newsRow(3, "haber", "2026-06-03T15:00:40Z", nil)
	haber["gallery"].([]any)[0].(map[string]any)["personFocus"] = true
	noAlt := newsRow(4, "haber", "2026-07-03T11:50:14Z", nil)
	noAlt["cover"].(map[string]any)["alt"] = ""
	titled := newsRow(5, "haber", "2026-07-04T11:50:14Z", nil)
	titled["cover"].(map[string]any)["alt"] = "Gizli Başlık"
	plan, err := readNews(t, late, early, haber, noAlt, titled)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Rows) != 3 || plan.Withheld != 1 || len(plan.Skipped) != 2 {
		t.Fatalf("rows %d withheld %d skipped %v", len(plan.Rows), plan.Withheld, plan.Skipped)
	}
	if plan.Rows[0].Key != testKey(2) || plan.Rows[1].Key != testKey(1) || plan.Rows[2].Key != testKey(3) {
		t.Fatal("not the oldest first")
	}
	if plan.Rows[0].ExpiresAt == nil || plan.Rows[1].ExpiresAt != nil || plan.Rows[2].ExpiresAt != nil {
		t.Fatal("ends")
	}
	if plan.Rows[0].Cover == nil || plan.Rows[0].CoverAlt != "Sahnede konuşan bir kişi" || len(plan.Rows[0].Gallery) != 1 {
		t.Fatalf("images %+v", plan.Rows[0])
	}
	if len(plan.Rows[0].GalleryAlts) != 1 || plan.Rows[0].GalleryAlts[0] != "Kürsüdeki üç takım" {
		t.Fatalf("gallery alts %q", plan.Rows[0].GalleryAlts)
	}
	if len(plan.Rows[2].Gallery) != 0 {
		t.Fatal("the withheld image was kept")
	}
	if !strings.Contains(plan.Skipped[0], "no alternative text") || !strings.Contains(plan.Skipped[1], "the title or the file's name") {
		t.Fatalf("skipped %v", plan.Skipped)
	}
	for _, s := range plan.Skipped {
		if strings.Contains(s, "Gizli") {
			t.Fatalf("a skipped row's text was printed: %s", s)
		}
	}
}

// A row core could not take refuses the plan, each problem by its id.
func TestReadNewsRefuses(t *testing.T) {
	for name, edit := range map[string]func(r map[string]any){
		"wrong id":          func(r map[string]any) { r["id"] = EventID(r["key"].(string)).String() },
		"kind":              func(r map[string]any) { r["kind"] = "etkinlik" },
		"owner":             func(r map[string]any) { r["ownerTeam"] = "WEBLAB" },
		"haber ends":        func(r map[string]any) { r["kind"], r["expiresAt"] = "haber", "2026-01-01T00:00:00Z" },
		"end before":        func(r map[string]any) { r["expiresAt"] = "2025-01-01T00:00:00Z" },
		"future":            func(r map[string]any) { r["publishAt"] = "2027-01-01T00:00:00Z" },
		"local time":        func(r map[string]any) { r["publishAt"] = "2025-12-22T18:29:15+03:00" },
		"empty summary":     func(r map[string]any) { r["summary"] = " " },
		"no surface":        func(r map[string]any) { r["surfaces"] = []any{} },
		"privileged team":   func(r map[string]any) { r["relatedTeams"] = []any{"YK"} },
		"path out of medya": func(r map[string]any) { r["cover"].(map[string]any)["file"] = "../plan.json" },
	} {
		row := newsRow(1, "duyuru", "2025-12-22T15:29:15Z", "2025-12-29T20:59:00Z")
		edit(row)
		if _, err := readNews(t, row); !errors.Is(err, ErrPlan) || !strings.Contains(err.Error(), "news 1 (") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
