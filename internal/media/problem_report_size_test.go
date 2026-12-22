package media

import (
	"encoding/base64"
	"errors"
	"testing"
)

func TestProblemReportReencodedSize(t *testing.T) {
	catalogue, err := LoadCatalogue()
	if err != nil {
		t.Fatal(err)
	}
	p, _ := catalogue.Lookup(PurposeProblemReportImage)

	// Keep the test small. The upload fits exactly, but the ordinary PNG
	// encoder produces more bytes than a highly compressed source.
	// This one-pixel, grayscale PNG expands to an RGB image.
	input, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := purposeFile(p, input)
	if err != nil || len(stored.body) <= len(input) {
		t.Fatalf("need a growing PNG: %d -> %d, %v", len(input), len(stored.body), err)
	}
	p.MaxBytes = int64(len(stored.body))
	if _, err := purposeFile(p, input); err != nil {
		t.Fatalf("at limit: %v", err)
	}
	p.MaxBytes = int64(len(input))
	var refusal *PurposeRefusal
	if _, err := purposeFile(p, input); !errors.Is(err, ErrTooLarge) || !errors.As(err, &refusal) || refusal.MaxBytes != p.MaxBytes {
		t.Fatalf("over limit after re-encoding: %v", err)
	}
}
