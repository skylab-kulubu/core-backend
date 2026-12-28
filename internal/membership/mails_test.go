package membership

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skylab-kulubu/core-backend/internal/mail"
)

func TestAmountAndDay(t *testing.T) {
	t.Parallel()
	for kurus, want := range map[int]string{1: "0,01 TL", 2000: "20 TL", 2050: "20,50 TL", 99900: "999 TL", 125050: "1.250,50 TL", 100000000: "1.000.000 TL"} {
		if got := amount(kurus); got != want {
			t.Errorf("%d kuruş: %q, want %q", kurus, got, want)
		}
	}
	if got := shown("2027-08-31"); got != "31.08.2027" {
		t.Errorf("day %q", got)
	}
}

func TestMailsNeedTheirParts(t *testing.T) {
	t.Parallel()
	if _, err := NewMails(nil, &mail.SkyNotify{}, "https://my.example.test", nil); err == nil {
		t.Error("no database is taken")
	}
	if _, err := NewMails(&pgxpool.Pool{}, &mail.SkyNotify{}, "https://my.example.test", nil); err == nil {
		t.Error("no verified addresses are taken")
	}
	// Both kinds are named without them, so what waits can be settled.
	var none *Mails
	if got := none.Deliverers(); len(got) != 2 {
		t.Errorf("deliverers %v", got)
	}
}
