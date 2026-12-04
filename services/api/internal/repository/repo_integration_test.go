package repository

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/muriloscolari/attendancemanager/api/internal/database"
	"github.com/muriloscolari/attendancemanager/api/internal/models"
)

// testRepo connects to TEST_DATABASE_URL, resets the schema and applies the
// migrations. Tests are skipped when the variable is not set so the default
// `go test ./...` stays hermetic.
func testRepo(t *testing.T) *Repo {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping PostgreSQL integration test")
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)

	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	if err := database.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return New(pool)
}

func TestMigrationsAreIdempotent(t *testing.T) {
	repo := testRepo(t)
	if err := database.Migrate(context.Background(), repo.pool); err != nil {
		t.Fatalf("second migration run failed: %v", err)
	}
}

func TestUserAndPartyLifecycle(t *testing.T) {
	repo := testRepo(t)
	ctx := context.Background()

	owner, err := repo.CreateUser(ctx, "owner", "owner@example.com", "hash")
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	other, err := repo.CreateUser(ctx, "other", "other@example.com", "hash")
	if err != nil {
		t.Fatalf("create other: %v", err)
	}

	if _, err := repo.GetUserByEmail(ctx, "OWNER@example.com"); err == nil {
		t.Fatal("email lookup must be exact; uppercase should not match")
	}
	if _, err := repo.GetUserByEmail(ctx, "owner@example.com"); err != nil {
		t.Fatalf("get by email: %v", err)
	}

	party, err := repo.CreateParty(ctx, "Festa", owner.ID)
	if err != nil {
		t.Fatalf("create party: %v", err)
	}
	if party.PartyCode == "" || party.ShareableLinkID == "" {
		t.Fatal("party codes must be generated")
	}

	access, err := repo.HasPartyAccess(ctx, party, owner.ID)
	if err != nil || !access {
		t.Fatalf("owner should have access (err=%v)", err)
	}
	access, err = repo.HasPartyAccess(ctx, party, other.ID)
	if err != nil {
		t.Fatalf("access check: %v", err)
	}
	if access {
		t.Fatal("stranger must not have access")
	}

	added, err := repo.AddCollaborator(ctx, party.ID, other.ID)
	if err != nil || !added {
		t.Fatalf("add collaborator (added=%v err=%v)", added, err)
	}
	access, _ = repo.HasPartyAccess(ctx, party, other.ID)
	if !access {
		t.Fatal("collaborator should have access after being added")
	}

	desc := "desc"
	loc := "Rua A"
	eventDate := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	eventTime := "20:00"
	if err := repo.UpdatePartyDetails(ctx, party.ID, "Festa Nova", &desc, &loc, 1234, true, &eventDate, &eventTime); err != nil {
		t.Fatalf("update details: %v", err)
	}
	updated, err := repo.GetPartyByID(ctx, party.ID)
	if err != nil {
		t.Fatalf("get party: %v", err)
	}
	if updated.Name != "Festa Nova" || updated.TicketPriceCents != 1234 {
		t.Fatalf("party not updated: %+v", updated)
	}
}

func TestAtomicCheckInPreventsDoubleEntry(t *testing.T) {
	repo := testRepo(t)
	ctx := context.Background()

	owner, err := repo.CreateUser(ctx, "owner2", "owner2@example.com", "hash")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	party, err := repo.CreateParty(ctx, "Festa", owner.ID)
	if err != nil {
		t.Fatalf("create party: %v", err)
	}
	guest, err := repo.CreateFreeGuest(ctx, party.ID, owner.ID, "Convidado", nil, "not_applicable", 0)
	if err != nil {
		t.Fatalf("create guest: %v", err)
	}

	const workers = 8
	var wg sync.WaitGroup
	results := make(chan bool, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			outcome, err := repo.AtomicCheckIn(ctx, party.ID, guest.QRHash, 0)
			if err != nil {
				t.Errorf("check-in: %v", err)
				results <- false
				return
			}
			results <- outcome.IsNewEntry
		}()
	}
	wg.Wait()
	close(results)

	entered := 0
	for ok := range results {
		if ok {
			entered++
		}
	}
	if entered != 1 {
		t.Fatalf("expected exactly one successful check-in, got %d", entered)
	}
}

func TestRefreshSessionRotation(t *testing.T) {
	repo := testRepo(t)
	ctx := context.Background()

	user, err := repo.CreateUser(ctx, "rotuser", "rot@example.com", "hash")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := repo.CreateRefreshSession(ctx, user.ID, "jti-1", time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("create session: %v", err)
	}

	ok, err := repo.ConsumeRefreshSession(ctx, user.ID, "jti-1")
	if err != nil || !ok {
		t.Fatalf("first consume should succeed (ok=%v err=%v)", ok, err)
	}
	ok, err = repo.ConsumeRefreshSession(ctx, user.ID, "jti-1")
	if err != nil {
		t.Fatalf("second consume: %v", err)
	}
	if ok {
		t.Fatal("a rotated token must not be consumable twice")
	}

	if err := repo.CreateRefreshSession(ctx, user.ID, "jti-2", time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("create session 2: %v", err)
	}
	if err := repo.RevokeAllUserSessions(ctx, user.ID); err != nil {
		t.Fatalf("revoke all: %v", err)
	}
	ok, _ = repo.ConsumeRefreshSession(ctx, user.ID, "jti-2")
	if ok {
		t.Fatal("revoked sessions must not be consumable")
	}
}

func TestGuestListingStatsAndPayments(t *testing.T) {
	repo := testRepo(t)
	ctx := context.Background()

	owner, err := repo.CreateUser(ctx, "statsowner", "stats@example.com", "hash")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	party, err := repo.CreateParty(ctx, "Festa Stats", owner.ID)
	if err != nil {
		t.Fatalf("create party: %v", err)
	}

	paid, err := repo.CreateFreeGuest(ctx, party.ID, owner.ID, "Pago", nil, "paid", 5000)
	if err != nil {
		t.Fatalf("create paid guest: %v", err)
	}
	free, err := repo.CreateFreeGuest(ctx, party.ID, owner.ID, "Gratis", nil, "not_applicable", 0)
	if err != nil {
		t.Fatalf("create free guest: %v", err)
	}
	if _, err := repo.AtomicCheckIn(ctx, party.ID, free.QRHash, 0); err != nil {
		t.Fatalf("check-in: %v", err)
	}

	stats, err := repo.GetPartyStats(ctx, party.ID)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.TotalInvited != 2 || stats.EnteredCount != 1 || stats.NotEnteredCount != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if stats.TotalRevenue != 50 {
		t.Fatalf("unexpected revenue: %v", stats.TotalRevenue)
	}

	page, err := repo.ListGuestsPaginated(ctx, party.ID, 1, 1, "Pago", "name", "asc")
	if err != nil {
		t.Fatalf("list guests: %v", err)
	}
	if page.TotalItems != 1 || page.Guests[0].Name != "Pago" {
		t.Fatalf("unexpected page: %+v", page)
	}

	timestamps, err := repo.ListCheckInTimestamps(ctx, party.ID)
	if err != nil || len(timestamps) != 1 {
		t.Fatalf("timestamps: %v len=%d", err, len(timestamps))
	}

	pending, err := repo.CreatePendingOwnerInviteGuest(ctx, party.ID, owner.ID, "Pendente", "mercadopago", "token-1", 2500)
	if err != nil {
		t.Fatalf("create pending: %v", err)
	}
	paidNow, err := repo.MarkGuestPaid(ctx, pending.ID, 2500)
	if err != nil || !paidNow {
		t.Fatalf("mark paid (ok=%v err=%v)", paidNow, err)
	}
	paidNow, _ = repo.MarkGuestPaid(ctx, pending.ID, 2500)
	if paidNow {
		t.Fatal("mark paid should be idempotent and return false the second time")
	}
	if err := repo.MarkGuestRefunded(ctx, pending.ID); err != nil {
		t.Fatalf("refund: %v", err)
	}

	refunded, err := repo.GetGuestByID(ctx, pending.ID)
	if err != nil {
		t.Fatalf("get pending: %v", err)
	}
	if refunded.PaymentStatus != "refunded" {
		t.Fatalf("expected refunded, got %s", refunded.PaymentStatus)
	}
	if paid.ID == 0 {
		t.Fatal("paid guest should have an id")
	}
}

func TestMercadoPagoAccountUpsert(t *testing.T) {
	repo := testRepo(t)
	ctx := context.Background()

	user, err := repo.CreateUser(ctx, "mpowner", "mp@example.com", "hash")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	expires := time.Now().Add(time.Hour)
	acc, err := repo.UpsertMercadoPagoAccount(ctx, models.MercadoPagoAccount{
		UserID:                user.ID,
		MPUserID:              "mp-123",
		AccessTokenEncrypted:  "enc-access",
		RefreshTokenEncrypted: "enc-refresh",
		TokenExpiresAt:        expires,
		LiveMode:              true,
		IsActive:              true,
	})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if acc.UserID != user.ID || acc.MPUserID != "mp-123" {
		t.Fatalf("unexpected account: %+v", acc)
	}

	fetched, err := repo.GetMercadoPagoAccountByUserID(ctx, user.ID)
	if err != nil || fetched.MPUserID != "mp-123" {
		t.Fatalf("get account: %v %+v", err, fetched)
	}
	if ok, err := repo.DeleteMercadoPagoAccountByUserID(ctx, user.ID); err != nil || !ok {
		t.Fatalf("delete account: ok=%v err=%v", ok, err)
	}
}

func TestCreatePaymentGuestKeepsProvidedQRHash(t *testing.T) {
	repo := testRepo(t)
	ctx := context.Background()

	owner, err := repo.CreateUser(ctx, "payowner", "payowner@example.com", "hash")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	party, err := repo.CreateParty(ctx, "Festa Pix", owner.ID)
	if err != nil {
		t.Fatalf("create party: %v", err)
	}

	qrHash, err := repo.GenerateGuestQRHash(ctx)
	if err != nil {
		t.Fatalf("generate qr: %v", err)
	}
	guest, err := repo.CreatePaymentGuest(ctx, party.ID, owner.ID, "Comprador", qrHash, "pending", PaymentChargeParams{
		Provider:     "mercadopago",
		ChargeID:     "charge-123",
		PaymentToken: "pay-token-123",
		PriceCents:   100,
	}, &owner.ID, false)
	if err != nil {
		t.Fatalf("create payment guest: %v", err)
	}
	if guest.QRHash != qrHash {
		t.Fatalf("qr hash changed: got %q want %q", guest.QRHash, qrHash)
	}
	found, err := repo.GetGuestByChargeIDAndProvider(ctx, "charge-123", "mercadopago")
	if err != nil || found.ID != guest.ID {
		t.Fatalf("charge lookup failed: %v %+v", err, found)
	}
}
