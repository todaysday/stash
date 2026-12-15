//go:build unix

package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/umputun/stash/app/envfile"
	"github.com/umputun/stash/app/server/auth"
	"github.com/umputun/stash/app/store"
)

func TestEnvEditorAccessAndSave(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "lock")
	aiEnv := filepath.Join(dir, "ai.env")
	otherEnv := filepath.Join(dir, "other.env")
	original := []byte("OPENAI_API_KEY='synthetic-secret-before'\nLLM_PROVIDER=openai\n")
	require.NoError(t, os.WriteFile(lock, nil, 0600))
	require.NoError(t, os.WriteFile(aiEnv, original, 0600))
	require.NoError(t, os.WriteFile(otherEnv, []byte("MODEL=private-other-setting\n"), 0600))
	editor, err := envfile.NewWorkspace(envfile.Manifest{ID: "demo", Lock: lock, Groups: []envfile.Group{
		{ID: "ai", Label: "Shared AI", File: aiEnv, Services: []string{"text"}},
		{ID: "other", Label: "Other", File: otherEnv, Services: []string{"publisher"}},
	}}, filepath.Join(dir, "state"))
	require.NoError(t, err)
	require.NoError(t, editor.Init())

	pass, err := bcrypt.GenerateFromPassword([]byte("fixture-pass"), bcrypt.MinCost)
	require.NoError(t, err)
	authFile := filepath.Join(dir, "auth.yml")
	require.NoError(t, os.WriteFile(authFile, []byte("users:\n  - name: editor\n    password: '"+string(pass)+
		"'\n    permissions:\n      - prefix: 'env/demo/ai'\n        access: rw\n"), 0600))
	db, err := store.New(filepath.Join(dir, "sessions.sqlite3"))
	require.NoError(t, err)
	defer db.Close()
	accounts, err := auth.New(authFile, time.Hour, false, db, VerifyAuthConfig)
	require.NoError(t, err)
	require.NoError(t, accounts.Activate(t.Context()))
	_, err = New(Deps{Env: editor}, Config{})
	require.Error(t, err)
	srv, err := New(Deps{Env: editor, Auth: accounts}, Config{})
	require.NoError(t, err)
	handler := srv.routes()

	request := func(method, path string, form url.Values, session *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if session != nil {
			req.AddCookie(session)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	anonymous := request(http.MethodGet, "/", nil, nil)
	require.Contains(t, anonymous.Header().Get("Location"), "/login")
	login := request(http.MethodPost, "/login", url.Values{"username": {"editor"}, "password": {"fixture-pass"}}, nil)
	require.Equal(t, http.StatusSeeOther, login.Code)
	require.NotEmpty(t, login.Result().Cookies())
	session := login.Result().Cookies()[0]

	page := request(http.MethodGet, "/", nil, session)
	require.Equal(t, http.StatusOK, page.Code)
	require.Contains(t, page.Body.String(), "OPENAI_API_KEY")
	require.NotContains(t, page.Body.String(), "synthetic-secret-before")
	require.NotContains(t, page.Body.String(), "private-other-setting")
	require.Equal(t, "no-store", page.Header().Get("Cache-Control"))
	require.Equal(t, http.StatusNotFound, request(http.MethodGet, "/kv/OPENAI_API_KEY", nil, session).Code)
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(page.Body.String())
	require.Len(t, csrf, 2)

	form := url.Values{"group": {"ai"}, "version": {envfile.Digest(original)}, "key": {"OPENAI_API_KEY"},
		"value": {"synthetic-secret-after"}, "action": {"save"}}
	require.Equal(t, http.StatusForbidden, request(http.MethodPost, "/web/env/save", form, session).Code)
	require.Equal(t, http.StatusForbidden, request(http.MethodPost, "/web/env/apply", nil, session).Code)
	form.Set("csrf", csrf[1])
	form.Set("group", "other")
	require.Equal(t, http.StatusForbidden, request(http.MethodPost, "/web/env/save", form, session).Code)
	form.Set("group", "ai")
	require.Equal(t, http.StatusSeeOther, request(http.MethodPost, "/web/env/save", form, session).Code)
	require.Equal(t, http.StatusConflict, request(http.MethodPost, "/web/env/save", form, session).Code)
	page = request(http.MethodGet, "/", nil, session)
	require.Contains(t, page.Body.String(), "Services to recreate: text")
	require.NotContains(t, page.Body.String(), "synthetic-secret-after")
}
