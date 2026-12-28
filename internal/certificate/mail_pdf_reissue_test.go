package certificate_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/skylab-kulubu/core-backend/internal/certificate"
	"github.com/skylab-kulubu/core-backend/internal/mail"
	"github.com/skylab-kulubu/core-backend/internal/media"
)

// Revoked, then "Yeniden ver": the new certificate's mail carries the new
// PDF under the new serial, as the first issue's did, a 1 MB one with a
// background image too (SkyNotify's bound is 2 MB); a new PDF over the bound
// goes without it (too_large), as on the first issue.
func TestReissueMailCarriesTheNewPDF(t *testing.T) {
	t.Parallel()
	big := append([]byte("%PDF-1.4 "), bytes.Repeat([]byte("x"), mail.MaxAttachmentBytes)...)
	cases := []struct {
		name     string
		reissued []byte
		attached bool
	}{
		{name: "fits", reissued: []byte("%PDF-1.4 artlab yeni"), attached: true},
		// A background image's PDF over the former 512 KB goes along now.
		{name: "a background over 512 KB", reissued: append([]byte("%PDF-1.4 "), bytes.Repeat([]byte("x"), 1<<20)...), attached: true},
		{name: "over the bound", reissued: big, attached: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			mailer := &fileMailer{}
			render := &recRender{}
			f := mailSetupWith(t, mailer, render, certificate.Options{MailPDF: true, Artifacts: media.NewMemoryBlob()})
			if n := f.process(t); n != 2 {
				t.Fatalf("claimed %d", n)
			}
			old := f.certs[0]
			if err := f.svc.Revoke(ctx, f.leader, old.Serial); err != nil {
				t.Fatal(err)
			}
			render.pdf = tc.reissued
			if _, err := f.svc.Reissue(ctx, f.leader, old.Serial, certificate.ReissueInput{}); err != nil {
				t.Fatal(err)
			}
			if n, err := f.svc.ProcessNext(ctx, 10); err != nil || n != 1 {
				t.Fatalf("reissued %d %v", n, err)
			}
			certs, err := f.svc.ListByEvent(ctx, f.leader, f.event.ID)
			if err != nil {
				t.Fatal(err)
			}
			var fresh certificate.Certificate
			for _, c := range certs {
				if c.TicketID == old.TicketID && c.RevokedAt == nil {
					fresh = c
				}
			}
			if fresh.Serial == "" || fresh.Serial == old.Serial {
				t.Fatalf("no new certificate: %+v", fresh)
			}
			if n := f.process(t); n != 1 {
				t.Fatalf("claimed %d", n)
			}
			files, _ := mailer.sends()
			if len(files) != 3 {
				t.Fatalf("sends %d", len(files))
			}
			if !tc.attached {
				if files[2] != nil {
					t.Fatalf("over the bound went with %d files", len(files[2]))
				}
				if m := metricsOf(t, f.svc); !strings.Contains(m, `core_certificate_mail_pdf_skipped_total{reason="too_large"} 1`) {
					t.Fatalf("metrics\n%s", m)
				}
				return
			}
			wantPDF(t, files[2], map[string]bool{fresh.Serial: true}, tc.reissued)
			if m := metricsOf(t, f.svc); !strings.Contains(m, "core_certificate_mail_pdf_attached_total 3\n") {
				t.Fatalf("metrics\n%s", m)
			}
		})
	}
}
