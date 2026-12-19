package media_test

import (
	"errors"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/authz"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

func TestCatalogue_ProblemReportImageClosed(t *testing.T) {
	catalogue, err := media.LoadCatalogue()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := catalogue.Lookup("problem_report_image"); ok {
		t.Fatal("uploads opened before record linking and private reads")
	}
}

// Only this test catalogue contains a screenshot purpose.
func TestCatalogue_ProblemReportImageLimits(t *testing.T) {
	parse := func(change func(map[string]any)) (media.Catalogue, error) {
		data := reviewedCatalogueWith(t, func(purposes purposeEntries) {
			entry := map[string]any{
				"upload": "problem_reporter", "types": []string{"image/png", "image/jpeg"}, "max_mib": 10,
				"visibility": "private", "encrypted": true, "scan": true, "pending_ttl": "24h",
				"transport": "single_step", "attach": "core", "image": map[string]any{"reencode": true, "max_dimension": 2560},
			}
			if change != nil {
				change(entry)
			}
			purposes["problem_report_image"] = entry
		})
		return media.ParseCatalogue(data)
	}
	catalogue, err := parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := catalogue.Lookup(media.PurposeProblemReportImage)
	if !ok || p.Uploader != authz.MediaUploaderProblemReporter || p.MaxBytes != 10<<20 || p.PendingTTL != 24*time.Hour ||
		!p.Encrypted || !p.Scan || !p.Image.Reencode || p.Visibility != media.VisibilityPrivate ||
		p.Transport != media.TransportSingleStep || p.Attach != media.AttachCore {
		t.Fatalf("wrong private screenshot contract: %+v", p)
	}
	alias := reviewedCatalogueWith(t, func(purposes purposeEntries) {
		purposes["team_submission"]["upload"] = "problem_reporter"
	})
	if _, err := media.ParseCatalogue(alias); !errors.Is(err, media.ErrCeilingProblemReportImage) {
		t.Fatalf("reporter upload rule reused by another purpose: %v", err)
	}
	for name, change := range map[string]func(map[string]any){
		"wrapped byte limit":  func(e map[string]any) { e["max_mib"] = int64(1<<44) + 10 },
		"wrong uploader":      func(e map[string]any) { e["upload"] = "authenticated" },
		"other type":          func(e map[string]any) { e["types"] = []string{"image/jpeg", "image/webp"} },
		"over 10 MiB":         func(e map[string]any) { e["max_mib"] = 11 },
		"public":              func(e map[string]any) { e["visibility"] = "public"; e["encrypted"] = false },
		"unencrypted":         func(e map[string]any) { e["encrypted"] = false },
		"without scan":        func(e map[string]any) { e["scan"] = false },
		"without re-encoding": func(e map[string]any) { delete(e, "image") },
		"public sizes": func(e map[string]any) {
			e["image"] = map[string]any{"reencode": true, "sizes": map[string]int{"card": 400}}
		},
		"longer retention": func(e map[string]any) { e["pending_ttl"] = "48h" },
		"direct upload":    func(e map[string]any) { e["transport"] = "direct" },
		"external owner":   func(e map[string]any) { e["attach"] = "service"; e["service"] = "forms" },
	} {
		if _, err := parse(change); !errors.Is(err, media.ErrCeilingProblemReportImage) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
