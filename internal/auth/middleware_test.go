package auth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"caravel/internal/auth"
	"caravel/internal/db"
)

// brokenStore fails the chosen session queries, the way an unavailable or
// locked database would.
type brokenStore struct {
	db.Store
	getErr, touchErr, userErr error
}

func (s brokenStore) GetSessionByID(ctx context.Context, id string) (db.Session, error) {
	if s.getErr != nil {
		return db.Session{}, s.getErr
	}
	return s.Store.GetSessionByID(ctx, id)
}

func (s brokenStore) TouchSession(ctx context.Context, id string, lastSeenAt, expiresAt time.Time) error {
	if s.touchErr != nil {
		return s.touchErr
	}
	return s.Store.TouchSession(ctx, id, lastSeenAt, expiresAt)
}

func (s brokenStore) GetUserByID(ctx context.Context, id string) (db.User, error) {
	if s.userErr != nil {
		return db.User{}, s.userErr
	}
	return s.Store.GetUserByID(ctx, id)
}

// The client shows the login page on a 401 and an error with a retry on
// anything else, so a database fault must not be reported as a 401.
func TestRequireAuthTellsAFaultFromNoSession(t *testing.T) {
	svc, store := newService(t)
	ctx := context.Background()

	user, err := svc.Register(ctx, "demo", "first-password", "Demo")
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	valid, _, err := svc.StartSession(ctx, user.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatalf("start session: %v", err)
	}
	expired, session, err := svc.StartSession(ctx, user.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatalf("start session: %v", err)
	}
	past := time.Now().UTC().Add(-time.Hour)
	if err := store.TouchSession(ctx, session.ID, past, past); err != nil {
		t.Fatalf("expire session: %v", err)
	}

	fault := errors.New("database is locked")
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

	for _, tc := range []struct {
		name  string
		store db.Store
		token string
		want  int
	}{
		{"valid session", store, valid, http.StatusOK},
		{"no cookie", store, "", http.StatusUnauthorized},
		{"unknown session", store, "nonsense", http.StatusUnauthorized},
		{"session lookup fails", brokenStore{Store: store, getErr: fault}, valid, http.StatusServiceUnavailable},
		{"session touch fails", brokenStore{Store: store, touchErr: fault}, valid, http.StatusServiceUnavailable},
		{"user lookup fails", brokenStore{Store: store, userErr: fault}, valid, http.StatusServiceUnavailable},
		{"user is gone", brokenStore{Store: store, userErr: db.ErrNotFound}, valid, http.StatusUnauthorized},
		{"expired session", store, expired, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mw := auth.NewService(tc.store).Middleware
			for _, route := range []struct {
				name    string
				handler http.Handler
				want    int
			}{
				{"protected", mw(auth.RequireAuth(ok)), tc.want},
				// Never rejected, whatever became of the session.
				{"public", mw(ok), http.StatusOK},
			} {
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				if tc.token != "" {
					r.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tc.token})
				}
				w := httptest.NewRecorder()
				route.handler.ServeHTTP(w, r)
				if w.Code != route.want {
					t.Errorf("%s route: got %d, want %d", route.name, w.Code, route.want)
				}
			}
		})
	}
}
