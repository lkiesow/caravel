package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"caravel/internal/db"
)

type contextKey int

const (
	userContextKey contextKey = iota
	// lookupFailedContextKey marks a request whose session could not be
	// checked, as opposed to one that has no valid session.
	lookupFailedContextKey
)

// Middleware loads the user for the session cookie (if any) into the
// request context. It never rejects a request by itself — pair it with
// RequireAuth on routes that need a logged-in user.
//
// A failed lookup is not the same as an invalid session: the database being
// unavailable says nothing about whether the user is logged in. It is recorded
// for RequireAuth rather than answered here, because this also runs in front of
// routes that need no login.
func (s *Service) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(SessionCookieName)
		if err != nil || cookie.Value == "" {
			next.ServeHTTP(w, r)
			return
		}

		user, err := s.ValidateSession(r.Context(), cookie.Value)
		if errors.Is(err, ErrInvalidCredentials) || errors.Is(err, db.ErrNotFound) {
			next.ServeHTTP(w, r)
			return
		}
		if err != nil {
			// A client that hung up is not worth a log line.
			if r.Context().Err() == nil {
				slog.Error("could not check session", "err", err)
			}
			ctx := context.WithValue(r.Context(), lookupFailedContextKey, true)
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}

		ctx := context.WithValue(r.Context(), userContextKey, user)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequireAuth 401s any request that Middleware didn't attach a user to, or 503s
// it if Middleware could not find out. The client takes a 401 to mean the user
// has to log in again, so it must not be sent for a server fault.
func RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := UserFromContext(r.Context()); !ok {
			if failed, _ := r.Context().Value(lookupFailedContextKey).(bool); failed {
				http.Error(w, `{"error":"service unavailable"}`, http.StatusServiceUnavailable)
				return
			}
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func UserFromContext(ctx context.Context) (db.User, bool) {
	u, ok := ctx.Value(userContextKey).(db.User)
	return u, ok
}
