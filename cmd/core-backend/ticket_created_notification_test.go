package main

import "testing"

func TestTicketCreatedNotificationOn(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "off": false, " on ": true, "on": true} {
		got, err := ticketCreatedNotificationOn(func(string) string { return raw })
		if err != nil || got != want {
			t.Fatalf("%q: %v, %v; want %v", raw, got, err, want)
		}
	}
	if _, err := ticketCreatedNotificationOn(func(string) string { return "true" }); err == nil {
		t.Fatal("true must be refused: the value is on or off")
	}
}

func TestFeedbackNotificationOn(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "off": false, "on": true} {
		got, err := feedbackNotificationOn(func(name string) string {
			if name != "FEEDBACK_NOTIFICATION" {
				t.Fatalf("read %s", name)
			}
			return raw
		})
		if err != nil || got != want {
			t.Fatalf("%q: %v, %v; want %v", raw, got, err, want)
		}
	}
	if _, err := feedbackNotificationOn(func(string) string { return "yes" }); err == nil {
		t.Fatal("yes must be refused: the value is on or off")
	}
}

func TestEventUpdatedNotificationOn(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "off": false, " on ": true, "on": true} {
		got, err := eventUpdatedNotificationOn(func(name string) string {
			if name != "EVENT_UPDATED_NOTIFICATION" {
				t.Fatalf("read %s", name)
			}
			return raw
		})
		if err != nil || got != want {
			t.Fatalf("%q: %v, %v; want %v", raw, got, err, want)
		}
	}
	if _, err := eventUpdatedNotificationOn(func(string) string { return "true" }); err == nil {
		t.Fatal("true must be refused: the value is on or off")
	}
}

func TestTicketPDFAttachmentOn(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "off": false, " on ": true, "on": true} {
		got, err := ticketPDFAttachmentOn(func(name string) string {
			if name != "TICKET_PDF_ATTACHMENT" {
				t.Fatalf("read %s", name)
			}
			return raw
		})
		if err != nil || got != want {
			t.Fatalf("%q: %v, %v; want %v", raw, got, err, want)
		}
	}
	if _, err := ticketPDFAttachmentOn(func(string) string { return "true" }); err == nil {
		t.Fatal("true must be refused: the value is on or off")
	}
}

func TestCertificatePDFAttachmentOn(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "off": false, " on ": true, "on": true} {
		got, err := certificatePDFAttachmentOn(func(name string) string {
			if name != "CERTIFICATE_PDF_ATTACHMENT" {
				t.Fatalf("read %s", name)
			}
			return raw
		})
		if err != nil || got != want {
			t.Fatalf("%q: %v, %v; want %v", raw, got, err, want)
		}
	}
	if _, err := certificatePDFAttachmentOn(func(string) string { return "true" }); err == nil {
		t.Fatal("true must be refused: the value is on or off")
	}
}

func TestCertificateNotificationOn(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "off": false, " on ": true, "on": true} {
		got, err := certificateNotificationOn(func(name string) string {
			if name != "CERTIFICATE_NOTIFICATION" {
				t.Fatalf("read %s", name)
			}
			return raw
		})
		if err != nil || got != want {
			t.Fatalf("%q: %v, %v; want %v", raw, got, err, want)
		}
	}
	if _, err := certificateNotificationOn(func(string) string { return "true" }); err == nil {
		t.Fatal("true must be refused: the value is on or off")
	}
}

func TestAwardCertificateNotificationOn(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "off": false, "on": true} {
		got, err := awardCertificateNotificationOn(func(name string) string {
			if name != "AWARD_CERTIFICATE_NOTIFICATION" {
				t.Fatalf("read %s", name)
			}
			return raw
		})
		if err != nil || got != want {
			t.Fatalf("%q: %v, %v; want %v", raw, got, err, want)
		}
	}
	if _, err := awardCertificateNotificationOn(func(string) string { return "true" }); err == nil {
		t.Fatal("true must be refused: the value is on or off")
	}
}

func TestTicketStatusMailOn(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "off": false, " on ": true, "on": true} {
		got, err := ticketStatusMailOn(func(name string) string {
			if name != "TICKET_STATUS_MAIL" {
				t.Fatalf("read %s", name)
			}
			return raw
		})
		if err != nil || got != want {
			t.Fatalf("%q: %v, %v; want %v", raw, got, err, want)
		}
	}
	if _, err := ticketStatusMailOn(func(string) string { return "true" }); err == nil {
		t.Fatal("true must be refused: the value is on or off")
	}
}
