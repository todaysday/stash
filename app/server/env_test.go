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
	require.NotContains(t, page.Body.String(), "Контентные профили")
	require.NotContains(t, page.Body.String(), "Управление контентными профилями")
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

func TestProfileSettingsPageAndSave(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "lock")
	require.NoError(t, os.WriteFile(lock, nil, 0600))
	groups := []envfile.Group{}
	contents := map[string]string{
		"text_generator": "TEXT_GEN_MODEL=old\nTEXT_GEN_SHEET_ID=legacy\n",
		"pin_generator":  "FAL_KEY=fal-secret\nPIN_IMAGE_SIZE=\nPIN_OPENAI_MODEL=legacy\nPIN_OPENAI_SIZE=legacy\nPIN_PROMPT_PATH=legacy\n",
		"ai":             "LLM_PROVIDER=openrouter\nPIN_FAL_MODEL=fal\nCONSULTANT_OPENROUTER_MODEL=free\nTEXT_OPENROUTER_MODEL=openrouter-text\nPIN_OPENAI_MODEL=openai\nCONSULTANT_OPENAI_MODEL=gpt-6.1-terra\nTEXT_OPENAI_MODEL=openai-text\n",
		"uniqualizer":    "UNIQ_MODEL=uniq\nUNIQ_MIN_SOURCE_ROW=3\nUNIQ_NICHE_PROFILE=legacy\n",
		"publisher":      "PUBLISHER_MAX_PARALLEL=1\nPUBLISHER_CONFIG_PATH=legacy\n",
		"warmer":         "WARMER_MAX_PARALLEL=1\nWARMER_CONFIG_PATH=legacy\n",
		"analytics":      "ANALYTICS_STATS_SHEET_ID=stats\nANALYTICS_TOKEN_PATH=legacy\n",
		"telegram":       "BOT_TOKEN=secret\nPINPROFIT_TELEGRAM_TOPICS=legacy\n",
		"other":          "OTHER_SETTING=present\n",
	}
	for _, id := range []string{"text_generator", "pin_generator", "ai", "uniqualizer", "publisher", "warmer", "analytics", "telegram", "other"} {
		file := filepath.Join(dir, id+".env")
		require.NoError(t, os.WriteFile(file, []byte(contents[id]), 0600))
		g := envfile.Group{ID: id, Label: id, File: file, Services: []string{id}}
		if id == "text_generator" {
			g.ProfileRoot = filepath.Join(dir, "profiles")
		}
		groups = append(groups, g)
	}
	editor, err := envfile.NewWorkspace(envfile.Manifest{ID: "demo", Lock: lock, Groups: groups}, filepath.Join(dir, "state"))
	require.NoError(t, err)
	require.NoError(t, editor.Init())
	pass, err := bcrypt.GenerateFromPassword([]byte("fixture-pass"), bcrypt.MinCost)
	require.NoError(t, err)
	authFile := filepath.Join(dir, "auth.yml")
	require.NoError(t, os.WriteFile(authFile, []byte("users:\n  - name: editor\n    password: '"+string(pass)+"'\n    permissions:\n      - prefix: 'env/demo/text_generator'\n        access: rw\n      - prefix: 'env/demo/pin_generator'\n        access: rw\n      - prefix: 'env/demo/ai'\n        access: rw\n      - prefix: 'env/demo/uniqualizer'\n        access: rw\n      - prefix: 'env/demo/publisher'\n        access: rw\n      - prefix: 'env/demo/warmer'\n        access: rw\n      - prefix: 'env/demo/analytics'\n        access: rw\n      - prefix: 'env/demo/telegram'\n        access: rw\n      - prefix: 'env/demo/other'\n        access: rw\n  - name: viewer\n    password: '"+string(pass)+"'\n    permissions:\n      - prefix: 'env/demo/text_generator'\n        access: r\n"), 0600))
	db, err := store.New(filepath.Join(dir, "sessions.sqlite3"))
	require.NoError(t, err)
	defer db.Close()
	accounts, err := auth.New(authFile, time.Hour, false, db, VerifyAuthConfig)
	require.NoError(t, err)
	require.NoError(t, accounts.Activate(t.Context()))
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
	login := request(http.MethodPost, "/login", url.Values{"username": {"editor"}, "password": {"fixture-pass"}}, nil)
	require.Equal(t, http.StatusSeeOther, login.Code)
	session := login.Result().Cookies()[0]
	page := request(http.MethodGet, "/", nil, session)
	require.Equal(t, http.StatusOK, page.Code)
	html := page.Body.String()
	require.NotContains(t, html, "fal-secret")
	require.Equal(t, 1, strings.Count(html, `name="key" value="FAL_KEY"`))
	fal := strings.Index(html, `name="key" value="FAL_KEY"`)
	model := strings.Index(html, `name="key" value="PIN_FAL_MODEL"`)
	require.Less(t, strings.Index(html, `<h2>ai</h2>`), fal)
	require.Less(t, fal, model)
	require.Contains(t, html[fal-300:fal], `name="group" value="pin_generator"`)
	require.Equal(t, 1, strings.Count(html, "Управление контентными профилями"))
	profilesSection := strings.Index(html, `<section id="content-profiles">`)
	firstGroup := strings.Index(html, `<h2>pin_generator</h2>`)
	require.NotEqual(t, -1, profilesSection)
	require.NotEqual(t, -1, firstGroup)
	require.Less(t, profilesSection, firstGroup)
	require.Contains(t, html, `href="/web/env/profiles/text_generator"`)
	require.Contains(t, html, "Лист таблицы: Лист1.")
	require.Contains(t, html, "Таблица статистики настраивается здесь")
	viewerLogin := request(http.MethodPost, "/login", url.Values{"username": {"viewer"}, "password": {"fixture-pass"}}, nil)
	require.Equal(t, http.StatusSeeOther, viewerLogin.Code)
	viewerPage := request(http.MethodGet, "/", nil, viewerLogin.Result().Cookies()[0]).Body.String()
	require.Equal(t, 1, strings.Count(viewerPage, `<section id="content-profiles">`))
	require.NotContains(t, viewerPage, "Управление контентными профилями")
	for _, want := range []string{"TEXT_OPENROUTER_MODEL", "TEXT_OPENAI_MODEL", "Shared text model for Text Generator and Uniqualizer", "UNIQ_MIN_SOURCE_ROW", "FAL_KEY", "PIN_IMAGE_SIZE", "PIN_FAL_MODEL", "PIN_OPENAI_MODEL", "CONSULTANT_OPENROUTER_MODEL", "CONSULTANT_OPENAI_MODEL", "OTHER_SETTING", "PUBLISHER_MAX_PARALLEL", "PUBLISHER_PINS_PER_ACCOUNT_PER_RUN", "AUDIENCE_TZ_OFFSET_HOURS", "WARMER_MAX_PARALLEL", "WARMER_SESSION_DURATION_MIN", "WARMER_SESSIONS_PER_DAY", "WARMER_WARMUP_DAYS", "WARMER_MAX_FOLLOWS_TOTAL", "ANALYTICS_STATS_SHEET_ID", "ANALYTICS_STATS_SHEET_NAME", "Управление контентными профилями", "/web/env/profiles/text_generator", "Лист1"} {
		require.Contains(t, html, want)
	}
	for _, hidden := range []string{"TEXT_GEN_MODEL", "TEXT_GEN_SHEET_ID", "UNIQ_MODEL", "PIN_OPENAI_SIZE", "PIN_PROMPT_PATH", "UNIQ_NICHE_PROFILE", "PINPROFIT_TELEGRAM_TOPICS", "PUBLISHER_CONFIG_PATH", "WARMER_CONFIG_PATH", "ANALYTICS_TOKEN_PATH"} {
		require.NotContains(t, html, hidden)
	}
	require.Equal(t, 2, strings.Count(html, "Add variable"))
	filtered := request(http.MethodGet, "/?q=UNIQ_NICHE_PROFILE", nil, session)
	require.NotContains(t, filtered.Body.String(), `name="key" value="UNIQ_NICHE_PROFILE"`)
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(html)
	require.Len(t, csrf, 2)
	form := url.Values{"csrf": {csrf[1]}, "group": {"text_generator"}, "version": {envfile.Digest([]byte(contents["text_generator"]))}, "key": {"TEXT_GEN_MODEL"}, "value": {"new"}, "action": {"save"}}
	form.Set("group", "ai")
	form.Set("key", "FAL_KEY")
	require.Equal(t, http.StatusBadRequest, request(http.MethodPost, "/web/env/save", form, session).Code)
	form.Set("group", "pin_generator")
	form.Set("version", envfile.Digest([]byte(contents["pin_generator"])))
	require.Equal(t, http.StatusSeeOther, request(http.MethodPost, "/web/env/save", form, session).Code)
	updatedPin, err := os.ReadFile(filepath.Join(dir, "pin_generator.env"))
	require.NoError(t, err)
	require.Contains(t, string(updatedPin), `FAL_KEY="new"`)
	form.Set("group", "text_generator")
	form.Set("key", "TEXT_GEN_MODEL")
	require.Equal(t, http.StatusBadRequest, request(http.MethodPost, "/web/env/save", form, session).Code)
	for _, key := range []string{"TEXT_GEN_MODEL", "UNIQ_MODEL"} {
		filtered := request(http.MethodGet, "/?q="+key, nil, session)
		require.NotContains(t, filtered.Body.String(), `name="key" value="`+key+`"`)
		group := "text_generator"
		if key == "UNIQ_MODEL" {
			group = "uniqualizer"
		}
		form.Set("group", group)
		form.Set("key", key)
		require.Equal(t, http.StatusBadRequest, request(http.MethodPost, "/web/env/save", form, session).Code)
	}
	for _, tc := range []struct{ group, key string }{
		{"text_generator", "TEXT_GEN_SHEET_ID"}, {"pin_generator", "PIN_OPENAI_SIZE"},
		{"pin_generator", "PIN_PROMPT_PATH"},
		{"uniqualizer", "UNIQ_NICHE_PROFILE"}, {"publisher", "PUBLISHER_CONFIG_PATH"},
		{"warmer", "WARMER_CONFIG_PATH"}, {"analytics", "ANALYTICS_TOKEN_PATH"},
		{"telegram", "PINPROFIT_TELEGRAM_TOPICS"},
	} {
		form.Set("group", tc.group)
		form.Set("key", tc.key)
		require.Equal(t, http.StatusBadRequest, request(http.MethodPost, "/web/env/save", form, session).Code)
		filtered := request(http.MethodGet, "/?q="+tc.key, nil, session)
		require.NotContains(t, filtered.Body.String(), `name="key" value="`+tc.key+`"`)
	}
	for _, tc := range []struct{ group, key string }{
		{"ai", "PIN_OPENAI_MODEL"}, {"ai", "TEXT_OPENROUTER_MODEL"}, {"ai", "TEXT_OPENAI_MODEL"}, {"pin_generator", "PIN_IMAGE_SIZE"}, {"uniqualizer", "UNIQ_MIN_SOURCE_ROW"},
		{"publisher", "PUBLISHER_MAX_PARALLEL"}, {"warmer", "WARMER_MAX_PARALLEL"},
		{"analytics", "ANALYTICS_STATS_SHEET_ID"},
	} {
		form.Set("group", tc.group)
		form.Set("key", tc.key)
		current, err := envfile.ReadFile(filepath.Join(dir, tc.group+".env"))
		require.NoError(t, err)
		form.Set("version", envfile.Digest(current.Data))
		require.Equal(t, http.StatusSeeOther, request(http.MethodPost, "/web/env/save", form, session).Code)
		filtered := request(http.MethodGet, "/?q="+tc.key, nil, session)
		require.Contains(t, filtered.Body.String(), `name="key" value="`+tc.key+`"`)
	}
}
