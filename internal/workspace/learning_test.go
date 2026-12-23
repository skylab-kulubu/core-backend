package workspace

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// A module's fields as they are written over the stored ones: what is left
// out stays, null clears the day, and each refusal names its field.
func TestModuleInputApply(t *testing.T) {
	t.Parallel()
	text := func(s string) *string { return &s }
	day := "2026-10-05"
	base := Module{Title: "CNN", Summary: "eski", StartsOn: &day, Completion: CompletionManual, Position: 2}
	got, err := ModuleInput{Title: text(" Evrişim "), StartsOn: Nullable[string]{Set: true}}.applyTo(base)
	if err != nil || got.Title != "Evrişim" || got.Summary != "eski" || got.StartsOn != nil || got.Completion != CompletionManual || got.Position != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err = (ModuleInput{}).applyTo(base); err != nil || got.StartsOn == nil || *got.StartsOn != day {
		t.Fatalf("nothing sent: %+v %v", got, err)
	}
	other, zero, first := ModuleCompletion("import"), 0, 1
	for name, c := range map[string]struct {
		in          ModuleInput
		field, code string
	}{
		"title":      {ModuleInput{Title: text(" ")}, "title", CodeFieldRequired},
		"summary":    {ModuleInput{Summary: text(strings.Repeat("ş", MaxSummary+1))}, "summary", CodeFieldTooLong},
		"day":        {ModuleInput{StartsOn: Nullable[string]{Set: true, Value: text("2026-02-30")}}, "startsOn", CodeFieldInvalid},
		"completion": {ModuleInput{Completion: &other}, "completion", CodeFieldInvalid},
		"position":   {ModuleInput{Position: &zero}, "position", CodeFieldInvalid},
	} {
		_, err := c.in.applyTo(base)
		var refused *ProblemError
		if !errors.As(err, &refused) || refused.Code != c.code || refused.Fields["field"] != c.field {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got, err = (ModuleInput{Position: &first}).applyTo(base); err != nil || got.Position != 1 {
		t.Fatalf("moved: %+v %v", got, err)
	}
}

func TestModuleStarted(t *testing.T) {
	t.Parallel()
	day := "2026-12-01"
	for at, want := range map[string]bool{"2026-11-30T20:59:59Z": false, "2026-11-30T21:00:00Z": true, "2026-12-05T00:00:00Z": true} {
		now, err := time.Parse(time.RFC3339, at)
		if err != nil {
			t.Fatal(err)
		}
		if got := (Module{StartsOn: &day}).started(now); got != want {
			t.Errorf("at %s started %v, want %v", at, got, want)
		}
	}
	if !(Module{}).started(time.Time{}) {
		t.Error("a module without a day has not started")
	}
}

func TestCleanTags(t *testing.T) {
	t.Parallel()
	got, err := cleanTags([]string{" #CNN ", "cnn", "Görüntü  İşleme", "nlp"})
	if err != nil || strings.Join(got, "|") != "CNN|Görüntü  İşleme|nlp" {
		t.Fatalf("%q %v", got, err)
	}
	for _, in := range [][]string{{""}, {"#"}, {strings.Repeat("ş", MaxResourceTag+1)}, strings.Split("abcdefghijk", "")} {
		if _, err := cleanTags(in); err == nil {
			t.Errorf("%q passed", in)
		}
	}
}
