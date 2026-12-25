package news

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The clicks as they are given: the automated ones apart, and nothing that
// tells fewer than ten of them.
func TestLinkMeasure(t *testing.T) {
	t.Parallel()
	today := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	row := func(ago int, source string, clicks, scans, automated int64) clickDay {
		return clickDay{Day: today.AddDate(0, 0, -ago), Source: source, Clicks: clicks, Scans: scans, Automated: automated}
	}
	for name, c := range map[string]struct {
		rows []clickDay
		want string
	}{
		"nobody clicked": {[]clickDay{row(0, "", 0, 0, 0)},
			`{"total":0,"scans":0,"automated":0,"smallGroup":false,"daily":[],"sources":[]}`},
		"previews alone": {[]clickDay{row(2, "whatsapp", 0, 0, 14)},
			`{"total":0,"scans":0,"automated":14,"smallGroup":false,"daily":[],"sources":[]}`},
		"every day from the first click": {[]clickDay{row(5, "whatsapp", 0, 0, 3), row(3, "instagram", 190, 0, 0), row(3, "x", 4, 0, 0),
			row(2, "whatsapp", 120, 0, 58), row(0, "", 15, 0, 0), row(0, "qr", 11, 11, 0)},
			`{"total":340,"scans":11,"automated":61,"smallGroup":false,"daily":[{"day":"2026-12-20","count":194},{"day":"2026-12-21","count":120},` +
				`{"day":"2026-12-22","count":0},{"day":"2026-12-23","count":26}],"sources":[{"source":"instagram","count":190},` +
				`{"source":"whatsapp","count":120},{"source":"","count":15},{"source":"other","count":15}]}`},
		"small days": {[]clickDay{row(2, "instagram", 41, 0, 0), row(1, "instagram", 9, 9, 0), row(0, "instagram", 9, 0, 0)},
			`{"total":59,"scans":null,"automated":0,"smallGroup":true,"daily":[{"day":"2026-12-21","count":41},{"day":"2026-12-22","count":null},` +
				`{"day":"2026-12-23","count":null}],"sources":[{"source":"instagram","count":59}]}`},
		"nine clicks": {[]clickDay{row(1, "", 9, 0, 0)},
			`{"total":9,"scans":0,"automated":0,"smallGroup":true,"daily":null,"sources":null}`},
		"all but a few by one channel": {[]clickDay{row(0, "whatsapp", 40, 0, 0), row(0, "x", 3, 0, 0)},
			`{"total":43,"scans":0,"automated":0,"smallGroup":true,"daily":[{"day":"2026-12-23","count":43}],"sources":null}`},
	} {
		got, err := json.Marshal(linkMeasure(c.rows, today))
		if err != nil || string(got) != c.want {
			t.Errorf("%s: %s %v\nwant %s", name, got, err, c.want)
		}
	}

	// The first 90 days; the few clicks after them cannot be worked out.
	for _, c := range []struct {
		later int64
		given bool
	}{{0, true}, {9, false}, {10, true}} {
		m := linkMeasure([]clickDay{row(100, "", 30, 0, 0), row(99, "", 50, 0, 0), row(10, "", c.later, 0, 0)}, today)
		if m.Total != 80+c.later || len(m.Daily) != 90 || m.Daily[0].Day != "2026-09-14" || m.Daily[89].Day != "2026-12-12" ||
			(m.Daily[0].Count != nil) != c.given || m.Daily[1].Count == nil || m.SmallGroup == c.given {
			t.Errorf("%d clicks after 90 days: %d of %d days, %+v", c.later, len(m.Daily), measureDays, m.Daily[:2])
		}
	}
	if day := clubDay(time.Date(2026, 12, 22, 21, 0, 0, 0, time.UTC)); !day.Equal(today) {
		t.Errorf("midnight in Istanbul is %s", day)
	}
}

// Which addresses are a News page's.
func TestPageAt(t *testing.T) {
	t.Parallel()
	surfaces, err := LoadSurfaces()
	if err != nil {
		t.Fatal(err)
	}
	for address, want := range map[string]string{
		"https://yildizskylab.com/haberler/senlik":                                                 "haber senlik",
		"https://yildizskylab.com/duyurular/senlik/":                                               "duyuru senlik",
		"http://www.YildizSkyLab.com/haberler/senlik?utm_source=instagram&utm_campaign=senlik#ust": "haber senlik",
		"https://yildizskylab.com/haberler/":                                                       "",
		"https://yildizskylab.com/haberler/senlik/galeri":                                          "",
		"https://yildizskylab.com/etkinlikler/senlik":                                              "",
		"https://example.test/haberler/senlik":                                                     "",
		"https://yildizskylab.com.example.test/haberler/senlik":                                    "",
		"/haberler/senlik": "",
		"https://%zz":      "",
	} {
		kind, slug, ok := surfaces.pageAt(address)
		if got := strings.TrimSpace(kind + " " + slug); got != want || ok != (want != "") {
			t.Errorf("%s: %q %t, want %q", address, got, ok, want)
		}
	}
	moved, err := surfaces.WithRoots("ana-site=https://sandbox.example.test/site")
	if err != nil {
		t.Fatal(err)
	}
	if _, slug, _ := moved.pageAt("https://sandbox.example.test/site/haberler/senlik"); slug != "senlik" {
		t.Errorf("a site under a path: %q", slug)
	}
	if got := aliasOfSlug(strings.Repeat("a", 63) + "-bir"); got != strings.Repeat("a", 63) {
		t.Errorf("a long slug: %q", got)
	}
}
