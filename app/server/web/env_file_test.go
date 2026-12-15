package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/umputun/stash/app/envfile"
	"github.com/umputun/stash/app/server/internal/cookie"
	"github.com/umputun/stash/app/server/web/mocks"
)

func TestManagedFileRequiresGroupWrite(t *testing.T) {
	handler := Handler{Deps: Deps{
		Env: &envfile.Workspace{Manifest: envfile.Manifest{
			ID:     "demo",
			Groups: []envfile.Group{{ID: "google"}},
		}},
		Auth: &mocks.AuthProviderMock{
			GetSessionUserFunc: func(context.Context, string) (string, bool) { return "viewer", true },
			CheckUserPermissionFunc: func(username, scope string, write bool) bool {
				return username == "viewer" && scope == "env/demo/google" && !write
			},
		},
	}}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			request := httptest.NewRequest(method, "/web/env/files/google/GOOGLE_OAUTH_TOKEN_PATH", nil)
			request.SetPathValue("group", "google")
			request.SetPathValue("key", "GOOGLE_OAUTH_TOKEN_PATH")
			request.AddCookie(&http.Cookie{Name: cookie.SessionCookieNames[0], Value: "viewer-session"})
			response := httptest.NewRecorder()
			if method == http.MethodGet {
				handler.envFileOpen(response, request)
			} else {
				handler.envFileSave(response, request)
			}
			if response.Code != http.StatusForbidden {
				t.Fatalf("read-only account received HTTP %d", response.Code)
			}
		})
	}
}
