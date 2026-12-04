package models

import (
	"testing"
	"time"
)

func TestPartyFormatting(t *testing.T) {
	date := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	timeStr := "20:00:00"
	party := Party{EventDate: &date, EventTime: &timeStr, TicketPriceCents: 1234}

	if got := party.FormattedDate(); got != "20/12/2026" {
		t.Fatalf("FormattedDate = %q", got)
	}
	if got := party.EventDateISO(); got != "2026-12-20" {
		t.Fatalf("EventDateISO = %q", got)
	}
	if got := party.FormattedTime(); got != "20:00" {
		t.Fatalf("FormattedTime = %q", got)
	}
	if got := party.TicketPriceFloat(); got != 12.34 {
		t.Fatalf("TicketPriceFloat = %v", got)
	}

	empty := Party{}
	if empty.FormattedDate() != "" || empty.EventDateISO() != "" || empty.FormattedTime() != "" {
		t.Fatal("empty party should format to empty strings")
	}
}

func TestGuestFormatting(t *testing.T) {
	loc, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	ts := time.Date(2026, 1, 2, 23, 4, 5, 0, time.UTC)
	cents := int64(500)
	guest := Guest{CheckInTime: &ts, PurchasePriceCents: &cents}

	if got := guest.CheckInTimeStr(loc); got != "02/01/2026 20:04:05" {
		t.Fatalf("CheckInTimeStr = %q", got)
	}
	if price := guest.PurchasePriceFloat(); price == nil || *price != 5.00 {
		t.Fatalf("PurchasePriceFloat = %v", price)
	}

	if got := (Guest{}).CheckInTimeStr(loc); got != "N/A" {
		t.Fatalf("nil CheckInTimeStr = %q", got)
	}
	if (Guest{}).PurchasePriceFloat() != nil {
		t.Fatal("nil PurchasePriceFloat should be nil")
	}
}

func TestMercadoPagoAccountLabel(t *testing.T) {
	email := "owner@example.com"
	nick := "nick"
	cases := []struct {
		account MercadoPagoAccount
		want    string
	}{
		{MercadoPagoAccount{MPEmail: &email, MPNickname: &nick, MPUserID: "1"}, email},
		{MercadoPagoAccount{MPNickname: &nick, MPUserID: "1"}, nick},
		{MercadoPagoAccount{MPUserID: "42"}, "ID 42"},
	}
	for _, tc := range cases {
		if got := tc.account.Label(); got != tc.want {
			t.Fatalf("Label = %q, want %q", got, tc.want)
		}
	}
}
