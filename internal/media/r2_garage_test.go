package media_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/skylab-kulubu/core-backend/internal/media"
	"github.com/skylab-kulubu/core-backend/internal/media/s3test"
)

// The R2 adapter against a real S3 server: what an upgrade of the AWS SDK
// may change (how a request is signed and written, how an answer is read)
// shows here, not on the fake, which checks no signature.
func TestR2_MultipartOnARealS3Server(t *testing.T) {
	t.Parallel()
	garage := s3test.StartGarage(t)
	r2 := media.NewR2(media.R2Config{Endpoint: garage.Endpoint, AccessKey: garage.AccessKey, SecretKey: garage.SecretKey, Bucket: garage.Bucket})
	ctx := context.Background()
	// The parts core hands out are 16 MiB.
	const partSize = 16 << 20
	file := make([]byte, 2*partSize+12345)
	_, _ = rand.NewChaCha8([32]byte{1}).Read(file)
	same := func(t *testing.T, key string, want []byte) {
		t.Helper()
		size, err := r2.Size(ctx, key)
		if err != nil || size != int64(len(want)) {
			t.Fatalf("%s: %d bytes, err %v, want %d", key, size, err, len(want))
		}
		body, err := r2.Open(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		defer body.Close()
		sum := sha256.New()
		if _, err := io.Copy(sum, body); err != nil {
			t.Fatal(err)
		}
		if w := sha256.Sum256(want); !bytes.Equal(sum.Sum(nil), w[:]) {
			t.Fatalf("%s: other bytes than were sent", key)
		}
	}

	// A Direct upload: the browser PUTs each part to its presigned address.
	t.Run("presigned parts", func(t *testing.T) {
		const key = "pending/direct"
		id, err := r2.CreateMultipart(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		var sent []media.UploadedPart
		for chunk := range slices.Chunk(file, partSize) {
			number, size := int32(len(sent)+1), int64(len(chunk))
			address, err := r2.PresignPart(ctx, key, id, number, size, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			sent = append(sent, media.UploadedPart{Number: number, ETag: putPart(t, address, chunk), Size: size})
		}
		// Completion compares these two.
		held, err := r2.ListParts(ctx, key, id)
		if err != nil || !slices.Equal(held, sent) {
			t.Fatalf("storage holds %+v, err %v, sent %+v", held, err, sent)
		}
		if err := r2.CompleteMultipart(ctx, key, id, sent); err != nil {
			t.Fatal(err)
		}
		same(t, key, file)
		across, err := r2.OpenRange(ctx, key, partSize-10, 20)
		if err != nil {
			t.Fatal(err)
		}
		defer across.Close()
		if got, err := io.ReadAll(across); err != nil || !bytes.Equal(got, file[partSize-10:partSize+10]) {
			t.Fatalf("the bytes around a part's end: %d, err %v", len(got), err)
		}

		const final = "files/direct"
		if err := r2.Copy(ctx, key, final, media.BlobMetadata{ContentType: "application/pdf", ContentDisposition: "attachment; filename=a.pdf"}); err != nil {
			t.Fatal(err)
		}
		same(t, final, file)
		address, err := r2.PresignGet(ctx, final, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.Get(address)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/pdf" || resp.Header.Get("Content-Disposition") != "attachment; filename=a.pdf" {
			t.Fatalf("presigned GET: %d %q %q", resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Content-Disposition"))
		}
		if err := r2.Delete(ctx, key); err != nil {
			t.Fatal(err)
		}
		if _, err := r2.Size(ctx, key); !errors.Is(err, media.ErrNotFound) {
			t.Fatalf("after its delete: %v", err)
		}
	})

	// A video's faststart copy: a part from core, the rest from storage's own
	// object.
	t.Run("parts from core and copied ranges", func(t *testing.T) {
		if err := r2.Put(ctx, "videos/a.mp4", file, media.BlobMetadata{ContentType: "video/mp4"}); err != nil {
			t.Fatal(err)
		}
		same(t, "videos/a.mp4", file)
		const key = "videos/a.fs.5e9d.mp4"
		id, err := r2.CreateMultipartWith(ctx, key, media.BlobMetadata{ContentType: "video/mp4"})
		if err != nil {
			t.Fatal(err)
		}
		head := bytes.Repeat([]byte("h"), partSize)
		first, err := r2.UploadPart(ctx, key, id, 1, head)
		if err != nil {
			t.Fatal(err)
		}
		second, err := r2.UploadPartCopy(ctx, key, id, 2, "videos/a.mp4", 100, partSize)
		if err != nil {
			t.Fatal(err)
		}
		if err := r2.CompleteMultipart(ctx, key, id, []media.UploadedPart{{Number: 1, ETag: first}, {Number: 2, ETag: second}}); err != nil {
			t.Fatal(err)
		}
		same(t, key, append(head, file[100:100+partSize]...))
	})

	// Deleting the key of an upload cut short aborts it.
	t.Run("cut short", func(t *testing.T) {
		const key = "pending/cut-short"
		id, err := r2.CreateMultipart(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r2.UploadPart(ctx, key, id, 1, file[:partSize]); err != nil {
			t.Fatal(err)
		}
		if err := r2.CompleteMultipart(ctx, key, id, []media.UploadedPart{{Number: 1, ETag: `"not-its-etag"`}}); !errors.Is(err, media.ErrMultipartPartsMismatch) {
			t.Fatalf("a part it does not hold: %v", err)
		}
		if open := garage.OpenUploads(t); !slices.Equal(open, []string{key}) {
			t.Fatalf("open before the delete: %v", open)
		}
		if err := r2.Delete(ctx, key); err != nil {
			t.Fatal(err)
		}
		if open := garage.OpenUploads(t); len(open) != 0 {
			t.Fatalf("left open: %v", open)
		}
		if _, err := r2.ListParts(ctx, key, id); !errors.Is(err, media.ErrMultipartGone) {
			t.Fatalf("its parts: %v", err)
		}
		if _, err := r2.Size(ctx, key); !errors.Is(err, media.ErrNotFound) {
			t.Fatalf("its object: %v", err)
		}
	})
}
