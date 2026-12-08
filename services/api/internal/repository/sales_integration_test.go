package repository

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/muriloscolari/attendancemanager/api/internal/models"
)

func TestTicketTiersAutoRolloverAndConcurrency(t *testing.T) {
	repo := testRepo(t)
	ctx := context.Background()

	owner, err := repo.CreateUser(ctx, "Ana", "Org", "ana@example.com", "hash")
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	party, err := repo.CreateParty(ctx, "Festival", owner.ID)
	if err != nil {
		t.Fatalf("create party: %v", err)
	}

	qty2 := 2
	lot1, err := repo.CreateTicketTier(ctx, models.TicketTier{
		PartyID:     party.ID,
		Name:        "Pista 1º Lote",
		PriceCents:  5000,
		MaxQuantity: &qty2,
		SortOrder:   1,
		IsActive:    true,
	})
	if err != nil {
		t.Fatalf("create lot1: %v", err)
	}

	lot2, err := repo.CreateTicketTier(ctx, models.TicketTier{
		PartyID:              party.ID,
		Name:                 "Pista 2º Lote",
		PriceCents:           8000,
		ActivatesAfterTierID: &lot1.ID,
		SortOrder:            2,
		IsActive:             true,
	})
	if err != nil {
		t.Fatalf("create lot2: %v", err)
	}

	// Cycle check must reject linking lot1 after lot2.
	lot1.ActivatesAfterTierID = &lot2.ID
	if _, err := repo.UpdateTicketTier(ctx, *lot1); !errors.Is(err, ErrTierCycle) {
		t.Fatalf("expected ErrTierCycle, got %v", err)
	}

	// Initially lot1 is open and lot2 is waiting_previous.
	statuses, err := repo.ListTicketTiersWithStatus(ctx, party.ID, time.Now().UTC())
	if err != nil || len(statuses) != 2 {
		t.Fatalf("list statuses: %v len=%d", err, len(statuses))
	}
	if statuses[0].AvailabilityState != models.TierStateOpen || statuses[1].AvailabilityState != models.TierStateWaitingPrevious {
		t.Fatalf("unexpected initial states: lot1=%s lot2=%s", statuses[0].AvailabilityState, statuses[1].AvailabilityState)
	}

	// Buying with TierID=nil (legacy fallback) when party has configured tiers must fail.
	if _, err := repo.CreateCartTicketOrder(ctx, CartOrderParams{
		PartyID:       party.ID,
		AddedByUserID: owner.ID,
		BuyerName:     "Visitante",
		BuyerEmail:    "bypass@example.com",
		Provider:      "mercadopago",
		Items:         []CartItemInput{{TierID: nil, Names: []string{"FreeBypass"}}},
	}); !errors.Is(err, ErrTierUnavailable) {
		t.Fatalf("expected ErrTierUnavailable for TierID=nil when tiers exist, got %v", err)
	}

	// Buying lot2 while lot1 is still open must fail.
	if _, err := repo.CreateCartTicketOrder(ctx, CartOrderParams{
		PartyID:       party.ID,
		AddedByUserID: owner.ID,
		BuyerName:     "Visitante",
		BuyerEmail:    "v1@example.com",
		Provider:      "mercadopago",
		Items:         []CartItemInput{{TierID: &lot2.ID, Names: []string{"João"}}},
	}); !errors.Is(err, ErrTierUnavailable) {
		t.Fatalf("expected ErrTierUnavailable for lot2, got %v", err)
	}

	// Race 4 concurrent buyers for the 2 remaining spots in lot1.
	var wg sync.WaitGroup
	var mu sync.Mutex
	var succeeded, failed int
	for i := range 4 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, err := repo.CreateCartTicketOrder(ctx, CartOrderParams{
				PartyID:       party.ID,
				AddedByUserID: owner.ID,
				BuyerName:     "Buyer",
				BuyerEmail:    fmt.Sprintf("race%d@example.com", idx),
				Provider:      "mercadopago",
				Items:         []CartItemInput{{TierID: &lot1.ID, Names: []string{"Guest"}}},
			})
			mu.Lock()
			if err == nil {
				succeeded++
			} else {
				failed++
			}
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	if succeeded != 2 || failed != 2 {
		t.Fatalf("expected 2 succeeded and 2 failed, got %d/%d", succeeded, failed)
	}

	// Now lot1 is sold_out and lot2 automatically becomes open.
	statuses, err = repo.ListTicketTiersWithStatus(ctx, party.ID, time.Now().UTC())
	if err != nil {
		t.Fatalf("list statuses after sellout: %v", err)
	}
	if statuses[0].AvailabilityState != models.TierStateSoldOut || statuses[1].AvailabilityState != models.TierStateOpen {
		t.Fatalf("expected lot1=sold_out lot2=open, got %s/%s", statuses[0].AvailabilityState, statuses[1].AvailabilityState)
	}

	// Buying lot2 now succeeds.
	order, err := repo.CreateCartTicketOrder(ctx, CartOrderParams{
		PartyID:       party.ID,
		AddedByUserID: owner.ID,
		BuyerName:     "Maria",
		BuyerEmail:    "maria@example.com",
		Provider:      "mercadopago",
		Items:         []CartItemInput{{TierID: &lot2.ID, Names: []string{"Maria"}}},
	})
	if err != nil {
		t.Fatalf("buy lot2 after rollover: %v", err)
	}
	if order.TotalPriceCents != 8000 {
		t.Fatalf("expected 8000 cents, got %d", order.TotalPriceCents)
	}
}

func TestMixedCartCouponsProratingAndGuestClaim(t *testing.T) {
	repo := testRepo(t)
	ctx := context.Background()

	owner, _ := repo.CreateUser(ctx, "Ana", "Org", "ana@example.com", "hash")
	party, _ := repo.CreateParty(ctx, "Festa Mix", owner.ID)

	pista, _ := repo.CreateTicketTier(ctx, models.TicketTier{
		PartyID: party.ID, Name: "Pista", PriceCents: 3000, SortOrder: 1, IsActive: true,
	})
	vip, _ := repo.CreateTicketTier(ctx, models.TicketTier{
		PartyID: party.ID, Name: "VIP", PriceCents: 7000, SortOrder: 2, IsActive: true,
	})

	// Coupon restricted to VIP only, 50% off, max 1 use.
	max1 := 1
	promoter := "Carlos Promoter"
	coupon, err := repo.CreatePromoCoupon(ctx, models.PromoCoupon{
		PartyID:      party.ID,
		Code:         " vip50 ",
		PromoterName: &promoter,
		DiscountType: models.DiscountPercent,
		DiscountVal:  50,
		MaxUses:      &max1,
		IsActive:     true,
		TierIDs:      []int64{vip.ID},
	})
	if err != nil {
		t.Fatalf("create coupon: %v", err)
	}
	if coupon.Code != "VIP50" {
		t.Fatalf("expected normalized code VIP50, got %q", coupon.Code)
	}

	// Mixed cart: 2x Pista (6000) + 1x VIP (7000) = 13000 subtotal.
	// VIP50 applies 50% only to VIP -> 3500 discount -> 9500 total.
	order, err := repo.CreateCartTicketOrder(ctx, CartOrderParams{
		PartyID:       party.ID,
		AddedByUserID: owner.ID,
		BuyerName:     "Lucas Visitante",
		BuyerEmail:    "lucas@example.com",
		Provider:      "mercadopago",
		CouponCode:    "vip50",
		Items: []CartItemInput{
			{TierID: &pista.ID, Names: []string{"Lucas", "Bia"}},
			{TierID: &vip.ID, Names: []string{"Leo"}},
		},
	})
	if err != nil {
		t.Fatalf("create mixed cart order: %v", err)
	}
	if order.SubtotalCents != 13000 || order.DiscountCents != 3500 || order.TotalPriceCents != 9500 {
		t.Fatalf("unexpected totals: sub=%d disc=%d total=%d", order.SubtotalCents, order.DiscountCents, order.TotalPriceCents)
	}
	if order.BuyerUserID != nil {
		t.Fatalf("expected guest checkout BuyerUserID=nil")
	}

	guests, err := repo.ListGuestsByOrderID(ctx, order.ID)
	if err != nil || len(guests) != 3 {
		t.Fatalf("list guests: %v len=%d", err, len(guests))
	}
	var sumGuestCents int64
	for _, g := range guests {
		if g.PurchasePriceCents != nil {
			sumGuestCents += *g.PurchasePriceCents
		}
	}
	if sumGuestCents != order.TotalPriceCents {
		t.Fatalf("sum of guest prices %d != order total %d", sumGuestCents, order.TotalPriceCents)
	}

	// Second use of VIP50 must fail with ErrCouponUsageExceeded.
	if _, err := repo.CreateCartTicketOrder(ctx, CartOrderParams{
		PartyID:       party.ID,
		AddedByUserID: owner.ID,
		BuyerName:     "Outro",
		BuyerEmail:    "outro@example.com",
		Provider:      "mercadopago",
		CouponCode:    "VIP50",
		Items:         []CartItemInput{{TierID: &vip.ID, Names: []string{"Outro"}}},
	}); !errors.Is(err, ErrCouponUsageExceeded) {
		t.Fatalf("expected ErrCouponUsageExceeded, got %v", err)
	}

	// Mark paid and check coupon stats + email claim idempotency + Google OAuth claim.
	changed, err := repo.MarkTicketOrderPaid(ctx, order.ID)
	if err != nil || !changed {
		t.Fatalf("mark paid: changed=%v err=%v", changed, err)
	}
	// Verify prorated prices were preserved after MarkTicketOrderPaid.
	guestsAfterPaid, _ := repo.ListGuestsByOrderID(ctx, order.ID)
	var paidSum int64
	for _, g := range guestsAfterPaid {
		if g.PurchasePriceCents != nil {
			paidSum += *g.PurchasePriceCents
		}
	}
	if paidSum != 9500 {
		t.Fatalf("expected preserved prorated sum 9500, got %d", paidSum)
	}

	stats, err := repo.ListCouponStatsByParty(ctx, party.ID)
	if err != nil || len(stats) != 1 || stats[0].TicketsSold != 3 || stats[0].RevenueCents != 9500 {
		t.Fatalf("unexpected coupon stats: %+v err=%v", stats, err)
	}

	// Email claim idempotency.
	ok1, err := repo.ClaimOrderEmailSend(ctx, order.ID)
	ok2, _ := repo.ClaimOrderEmailSend(ctx, order.ID)
	if err != nil || !ok1 || ok2 {
		t.Fatalf("expected first claim true, second false; got %v/%v err=%v", ok1, ok2, err)
	}

	// Google user signs in with lucas@example.com and claims guest order.
	googleUser, err := repo.CreateGoogleUser(ctx, "Lucas", "V", "lucas@example.com", "sub-123")
	if err != nil {
		t.Fatalf("create google user: %v", err)
	}
	claimed, err := repo.ClaimGuestOrdersForUser(ctx, googleUser.ID, "LUCAS@example.com")
	if err != nil || claimed != 1 {
		t.Fatalf("expected 1 claimed order, got %d err=%v", claimed, err)
	}
	tickets, err := repo.ListUserPurchasedTickets(ctx, googleUser.ID)
	if err != nil || len(tickets) != 3 {
		t.Fatalf("expected 3 tickets in My Invitations, got %d err=%v", len(tickets), err)
	}
}
