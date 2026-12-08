package http

import (
	"context"
	"net/http"
	"strings"

	"github.com/mtiluk/potok/internal/server/store"
)

type contextKey int

const userContextKey contextKey = iota

func WithUser(ctx context.Context, u store.User) context.Context {
	return context.WithValue(ctx, userContextKey, u)
}

func UserFromContext(ctx context.Context) (store.User, bool) {
	u, ok := ctx.Value(userContextKey).(store.User)
	return u, ok
}

// requestIsFromAdmin reports whether the request carries an admin's API key.
// A missing or unknown key is simply not an admin.
func (h *Handler) requestIsFromAdmin(r *http.Request) (bool, error) {
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || key == "" {
		return false, nil
	}
	user, err := h.store.UserByAPIKey(r.Context(), key)
	if err == store.ErrUserNotFound {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return user.IsAdmin, nil
}

func (h *Handler) APIKeyAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || key == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		user, err := h.store.UserByAPIKey(r.Context(), key)
		if err != nil {
			if err == store.ErrUserNotFound {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}

			internalError(w, r, err)
			return
		}

		next.ServeHTTP(w, r.WithContext(WithUser(r.Context(), user)))
	})
}
