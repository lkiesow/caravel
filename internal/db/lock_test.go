package db_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"caravel/internal/db"
)

// A file added while its trip, or the account owning the trip, is being deleted
// must not slip in between listing the storage paths and the delete: the cascade
// would remove its row and nobody would know about the stored file. It has to
// wait, and then fail because the trip is gone.
func TestUploadWaitsForALockedTrip(t *testing.T) {
	for _, tc := range []struct {
		name         string
		lock, delete func(tx db.Store) error
	}{
		{"deleting the trip",
			func(tx db.Store) error { return tx.LockTrip(context.Background(), "trip") },
			func(tx db.Store) error {
				_, err := tx.DeleteTrip(context.Background(), "trip", "owner")
				return err
			}},
		{"deleting its owner",
			func(tx db.Store) error { return tx.LockAllTrips(context.Background()) },
			func(tx db.Store) error {
				_, err := tx.DeleteUser(context.Background(), "owner")
				return err
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := openStore(t)
			ctx := context.Background()
			now := time.Now().UTC()
			seedTrip(t, store)

			member := "member"
			upload := make(chan error, 1)
			err := store.WithTx(ctx, func(tx db.Store) error {
				if err := tc.lock(tx); err != nil {
					return err
				}
				go func() {
					_, err := store.CreateFile(ctx, db.CreateFileParams{
						ID: "file", TripID: "trip", Filename: "f", StoragePath: "trip/f",
						UploadedAt: now, Visibility: db.FileVisibilityTrip, OwnerUserID: &member,
					})
					upload <- err
				}()
				select {
				case err := <-upload:
					t.Errorf("the upload did not wait for the lock (err %v)", err)
					upload <- err
				case <-time.After(300 * time.Millisecond):
				}
				return tc.delete(tx)
			})
			if err != nil {
				t.Fatalf("delete: %v", err)
			}
			if err := <-upload; err == nil {
				t.Error("the upload succeeded on a trip that was being deleted")
			}
		})
	}
}

// seedTrip creates two users, "owner" and "member", and a trip of the owner.
func seedTrip(t *testing.T, store db.Store) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	for _, id := range []string{"owner", "member"} {
		if _, err := store.CreateUser(ctx, db.CreateUserParams{
			ID: id, Username: id, DisplayName: id, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("create user: %v", err)
		}
	}
	if err := createTrip(store, "trip", "owner"); err != nil {
		t.Fatalf("create trip: %v", err)
	}
}

func createTrip(store db.Store, id, ownerID string) error {
	now := time.Now().UTC()
	_, err := store.CreateTrip(context.Background(), db.CreateTripParams{
		ID: id, OwnerID: ownerID, Title: id, Currency: db.DefaultCurrency, CreatedAt: now, UpdatedAt: now,
	})
	return err
}

// Deleting a user changes rows on other people's trips, in a different order
// than deleting one of their locations does. Without a common lock, each could
// end up waiting for the other.
func TestDeletingUserAndLocationDoNotDeadlock(t *testing.T) {
	store := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	seedTrip(t, store)
	if _, err := store.CreateLocation(ctx, db.CreateLocationParams{
		ID: "location", TripID: "trip", Category: "site", Title: "Hut", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("create location: %v", err)
	}
	location, member := "location", "member"
	// The shared file first, so that the location's cascade reaches it first.
	for _, v := range []db.FileVisibility{db.FileVisibilityTrip, "personal"} {
		if _, err := store.CreateFile(ctx, db.CreateFileParams{
			ID: string(v), TripID: "trip", LocationID: &location, Filename: "f", StoragePath: string(v),
			UploadedAt: now, Visibility: v, OwnerUserID: &member,
		}); err != nil {
			t.Fatalf("create file: %v", err)
		}
	}

	locationDelete := make(chan error, 1)
	err := store.WithTx(ctx, func(tx db.Store) error {
		if err := tx.LockAllTrips(ctx); err != nil {
			return err
		}
		if _, err := tx.DeletePersonalFilesByUser(ctx, member); err != nil {
			return err
		}
		go func() {
			locationDelete <- store.WithTx(ctx, func(tx db.Store) error {
				if err := tx.LockTrip(ctx, "trip"); err != nil {
					return err
				}
				_, err := tx.DeleteLocation(ctx, location, "trip")
				return err
			})
		}()
		time.Sleep(300 * time.Millisecond)
		_, err := tx.DeleteUser(ctx, member)
		return err
	})
	if err != nil {
		t.Errorf("delete user: %v", err)
	}
	if err := <-locationDelete; err != nil {
		t.Errorf("delete location: %v", err)
	}
}

// A trip whose creation commits while its owner is being deleted goes with the
// owner, so nothing may be added to it unnoticed either.
func TestLockAllTripsCoversATripCreatedMeanwhile(t *testing.T) {
	store := openStore(t)
	ctx := context.Background()
	seedTrip(t, store)

	created, create := make(chan struct{}), make(chan error, 1)
	go func() {
		create <- store.WithTx(ctx, func(tx db.Store) error {
			err := createTrip(tx, "new", "owner")
			close(created)
			time.Sleep(200 * time.Millisecond)
			return err
		})
	}()
	<-created

	upload := make(chan error, 1)
	err := store.WithTx(ctx, func(tx db.Store) error {
		if err := tx.LockAllTrips(ctx); err != nil {
			return err
		}
		if _, err := tx.GetTripByID(ctx, "new"); err != nil {
			t.Errorf("the new trip is not visible under the lock: %v", err)
		}
		go func() {
			key := "new/images/x"
			_, err := store.CreateMediaAsset(ctx, db.CreateMediaAssetParams{
				ID: "image", TripID: "new", Kind: "upload", StoragePath: &key, CreatedAt: time.Now().UTC(),
			})
			upload <- err
		}()
		select {
		case err := <-upload:
			t.Errorf("the image upload did not wait for the lock (err %v)", err)
			upload <- err
		case <-time.After(300 * time.Millisecond):
		}
		_, err := tx.DeleteUser(ctx, "owner")
		return err
	})
	if err != nil {
		t.Fatalf("delete user: %v", err)
	}
	if err := <-create; err != nil {
		t.Errorf("create trip: %v", err)
	}
	if err := <-upload; err == nil {
		t.Error("the image upload succeeded on a trip that was being deleted")
	}
}

// Callers decide by this whether something may have been written.
func TestWithTxMarksCommitErrors(t *testing.T) {
	store := openStore(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := store.WithTx(ctx, func(db.Store) error {
		cancel()
		return nil
	})
	if !errors.Is(err, db.ErrCommit) || !errors.Is(err, context.Canceled) {
		t.Errorf("failed commit: got %v, want ErrCommit wrapping context.Canceled", err)
	}

	boom := errors.New("boom")
	err = store.WithTx(context.Background(), func(db.Store) error { return boom })
	if !errors.Is(err, boom) || errors.Is(err, db.ErrCommit) {
		t.Errorf("failed transaction body: got %v, want only boom", err)
	}
}
