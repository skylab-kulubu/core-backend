package media

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"testing"
)

// The import's dry run asks what an upload would answer: a decodable image
// passes, a file that only starts like one or a type the purpose refuses
// does not, and an unknown purpose is refused.
func TestCheckForPurpose(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(1, 1, color.RGBA{R: 200, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := CheckForPurpose(PurposeEventGallery, buf.Bytes()); err != nil {
		t.Fatalf("a PNG: %v", err)
	}
	if err := CheckForPurpose(PurposeEventCover, []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 1, 2}); err == nil {
		t.Fatal("a broken JPEG passed")
	}
	if err := CheckForPurpose(PurposeEventCover, []byte("%PDF-1.7 not an image")); !errors.Is(err, ErrTypeNotAllowed) {
		t.Fatalf("a PDF: %v", err)
	}
	var refusal *PurposeRefusal
	if err := CheckForPurpose("no_such_purpose", buf.Bytes()); !errors.As(err, &refusal) || !errors.Is(err, ErrPurposeUnknown) {
		t.Fatalf("an unknown purpose: %v", err)
	}
	if err := CheckForPurpose(PurposeLegacy, buf.Bytes()); !errors.Is(err, ErrPurposeUnknown) {
		t.Fatalf("legacy: %v", err)
	}
}
