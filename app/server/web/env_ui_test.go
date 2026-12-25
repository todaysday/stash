package web

import (
	"bytes"
	"context"
	"html/template"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/umputun/stash/app/envfile"
	"github.com/umputun/stash/app/server/internal/cookie"
	"github.com/umputun/stash/app/server/web/mocks"
)

func TestEnvPageUsesOneGlobalApplyAction(t *testing.T) {
	tmpl, err := template.ParseFiles("templates/env.html")
	require.NoError(t, err)

	page := envPage{
		BaseURL:       "/stash",
		Title:         "Stash",
		PendingGroups: []string{"Browser profiles", "Credentials"},
		Affected:      []string{"publisher"},
		Apply:         true,
		Rollback:      true,
	}
	var body bytes.Buffer
	require.NoError(t, tmpl.ExecuteTemplate(&body, "env.html", page))

	html := body.String()
	require.Equal(t, 1, strings.Count(html, `value="apply">Apply pending changes`))
	require.NotContains(t, html, "Save &amp; Apply")
	require.Contains(t, html, "Pending groups: Browser profiles")
	require.Contains(t, html, "Rollback restores retained .env settings only.")
	require.Contains(t, html, "current saved files")
}

func TestProfileKeyFilterDoesNotAffectOtherWorkspaces(t *testing.T) {
	for _, group := range []string{"text_generator", "pin_generator", "uniqualizer", "publisher", "warmer", "analytics", "telegram"} {
		require.True(t, visibleEnvKey(group, "LEGACY_PATH", false), group)
	}
	require.True(t, visibleEnvKey("telegram", "PINPROFIT_TELEGRAM_TOPICS", false))
	require.False(t, visibleEnvKey("text_generator", "TEXT_GEN_MODEL", true))
	require.False(t, visibleEnvKey("uniqualizer", "UNIQ_MODEL", true))
	require.True(t, visibleEnvKey("text_generator", "TEXT_GEN_MODEL", false))
	require.True(t, visibleEnvKey("uniqualizer", "UNIQ_MODEL", false))
	require.True(t, visibleEnvKey("other", "LEGACY_PATH", true))
}

func TestTelegramTimezoneDropdownAndValidation(t *testing.T) {
	group := envfile.Group{ID: "telegram", Label: "Telegram"}
	rows := makeEnvRows(group, nil, "", false)
	require.Len(t, rows, 1)
	row := rows[0]
	require.Equal(t, "PINPROFIT_TELEGRAM_TIMEZONE", row.Key)
	require.Equal(t, "GMT+8", row.Value)
	require.Equal(t, 27, len(row.Choices))
	require.Equal(t, "GMT-12", row.Choices[0])
	require.Equal(t, "GMT+0", row.Choices[12])
	require.Equal(t, "GMT+14", row.Choices[26])

	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	envPath := filepath.Join(dir, "telegram.env")
	contents := []byte("BOT_TOKEN=secret\n")
	require.NoError(t, os.WriteFile(envPath, contents, 0600))
	workspace, err := envfile.NewWorkspace(envfile.Manifest{ID: "demo", Lock: filepath.Join(state, "operations.lock"), Groups: []envfile.Group{{ID: "telegram", Label: "Telegram", File: envPath}}}, state)
	require.NoError(t, err)
	auth := &mocks.AuthProviderMock{GetSessionUserFunc: func(context.Context, string) (string, bool) { return "editor", true }, CheckUserPermissionFunc: func(string, string, bool) bool { return true }}
	h := &Handler{Deps: Deps{Env: workspace, Auth: auth}}
	h.envCSRF[0] = 1
	post := func(value string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/web/env/save", http.NoBody)
		req.AddCookie(&http.Cookie{Name: cookie.SessionCookieNames[0], Value: "editor-session"})
		form := url.Values{"group": {"telegram"}, "key": {"PINPROFIT_TELEGRAM_TIMEZONE"}, "value": {value}, "version": {envfile.Digest(contents)}, "action": {"save"}, "csrf": {h.envToken(req)}}
		req = httptest.NewRequest(http.MethodPost, "/web/env/save", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: cookie.SessionCookieNames[0], Value: "editor-session"})
		response := httptest.NewRecorder()
		h.envSave(response, req)
		return response
	}
	require.Equal(t, http.StatusBadRequest, post("GMT+15").Code)
	require.Equal(t, http.StatusSeeOther, post("GMT+0").Code)
	saved, err := os.ReadFile(envPath)
	require.NoError(t, err)
	parsed, err := envfile.Parse(saved)
	require.NoError(t, err)
	require.Equal(t, "GMT+0", parsed.Values["PINPROFIT_TELEGRAM_TIMEZONE"])
}

func TestGoogleCredentialEditorsAndPathFiltering(t *testing.T) {
	dir := t.TempDir()
	group := envfile.Group{ID: "google", Label: "Google", FileRoot: dir, FilePrefix: "/app/google"}
	values := map[string]string{
		"GOOGLE_SA_FILE":                    "/app/google/service_account.json",
		"GOOGLE_OAUTH_TOKEN_PATH":           "/app/google/token.json",
		"GOOGLE_SERVICE_ACCOUNT_PATH":       "/app/google/service_account.json",
		"PINPROFIT_CONTENT_ROOT_FOLDER_ID":  "folder-id",
		"GOOGLE_OAUTH_DISCOVERY_CACHE_PATH": "./cache.json",
	}
	rows := makeEnvRows(group, values, "", true)
	require.Len(t, rows, 5)
	byKey := make(map[string]envRow, len(rows))
	for _, row := range rows {
		byKey[row.Key] = row
	}
	require.NotContains(t, byKey, "GOOGLE_SERVICE_ACCOUNT_PATH")
	require.Equal(t, "Google Service Account", byKey["GOOGLE_SA_FILE"].Label)
	require.Equal(t, "Edit Google Service Account", byKey["GOOGLE_SA_FILE"].FileLabel)
	require.True(t, byKey["GOOGLE_SA_FILE"].File)
	require.True(t, byKey["GOOGLE_SA_FILE"].PathOnly)
	require.Equal(t, "Google OAuth Token", byKey["GOOGLE_OAUTH_TOKEN_PATH"].Label)
	require.True(t, byKey["GOOGLE_OAUTH_TOKEN_PATH"].PathOnly)
	require.False(t, byKey["PINPROFIT_CONTENT_ROOT_FOLDER_ID"].PathOnly)
	require.False(t, byKey["GOOGLE_OAUTH_DISCOVERY_CACHE_PATH"].PathOnly)
	require.Len(t, makeEnvRows(group, values, "", false), 5, "non-profile Google workspaces keep existing fields")

	tmpl, err := template.ParseFiles("templates/env.html")
	require.NoError(t, err)
	page := envPage{BaseURL: "/stash", Title: "Stash", Groups: []envGroup{{Group: group, Rows: rows, Write: true, NoAdd: true}}}
	var body bytes.Buffer
	require.NoError(t, tmpl.ExecuteTemplate(&body, "env.html", page))
	html := body.String()
	require.Contains(t, html, "Google Service Account")
	require.Contains(t, html, `<strong>Google Service Account</strong>`)
	require.Contains(t, html, "Edit Google Service Account")
	require.Contains(t, html, "Google OAuth Token")
	require.Contains(t, html, "PINPROFIT_CONTENT_ROOT_FOLDER_ID")
	require.Contains(t, html, `name="key" value="GOOGLE_SA_FILE"`)
	require.Contains(t, html, `name="key" value="GOOGLE_OAUTH_TOKEN_PATH"`)
	require.NotContains(t, html, "GOOGLE_SERVICE_ACCOUNT_PATH")
	require.Contains(t, html, "/app/google/service_account.json")
	require.Contains(t, html, "/app/google/token.json")
	require.NotContains(t, html, "Add variable")
}

func TestSecretSummaryReportsNonemptyValueWithoutDisclosure(t *testing.T) {
	tmpl, err := template.ParseFiles("templates/env.html")
	require.NoError(t, err)
	example := filepath.Join(t.TempDir(), "example.env")
	require.NoError(t, os.WriteFile(example, []byte("FOXPROFILE_SERVICE_TOKEN=\n"), 0600))
	for _, tc := range []struct {
		name, value, want string
		exists            bool
	}{
		{"populated", "synthetic-secret-value", "Set · Hidden", true},
		{"empty", "", "Unset", true},
		{"whitespace", "  \t ", "Unset", true},
		{"missing", "", "Unset", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := envfile.Group{ID: "foxprofile", Secrets: []string{"FOXPROFILE_SERVICE_TOKEN"}}
			values := map[string]string{}
			if tc.exists {
				values["FOXPROFILE_SERVICE_TOKEN"] = tc.value
			}
			group.Example = example
			rows := makeEnvRows(group, values, "", false)
			require.Len(t, rows, 1)
			require.Equal(t, tc.exists, rows[0].Exists)
			var body bytes.Buffer
			require.NoError(t, tmpl.ExecuteTemplate(&body, "env.html", envPage{Groups: []envGroup{{Group: group, Rows: rows, Write: true}}}))
			require.Contains(t, body.String(), tc.want)
			require.NotContains(t, body.String(), "synthetic-secret-value")
		})
	}
	rows := makeEnvRows(envfile.Group{ID: "pin_generator"}, map[string]string{"FAL_KEY": "fal-secret"}, "FAL_KEY", true)
	require.True(t, rows[0].SecretFilled)
	require.Empty(t, rows[0].Value)
}

func TestProfileAIProviderFieldsAndPinGeneratorScope(t *testing.T) {
	aiGroup := envfile.Group{ID: "ai", Label: "Shared AI", Choices: map[string][]string{"LLM_PROVIDER": {"openrouter", "openai"}}}
	aiValues := map[string]string{
		"LLM_PROVIDER": "openrouter", "OPENROUTER_API_KEY": "openrouter-secret", "PIN_FAL_MODEL": "fal-model",
		"CONSULTANT_OPENROUTER_MODEL": "consultant-fal", "OPENAI_API_KEY": "openai-secret",
		"PIN_OPENAI_MODEL": "openai-model", "CONSULTANT_OPENAI_MODEL": "consultant-openai",
		"TEXT_OPENROUTER_MODEL": "openrouter-text", "TEXT_OPENAI_MODEL": "openai-text",
	}
	aiRows := makeEnvRows(aiGroup, aiValues, "", true)
	require.Len(t, aiRows, 24)
	aiByKey := make(map[string]envRow, len(aiRows))
	for _, row := range aiRows {
		aiByKey[row.Key] = row
	}
	require.Equal(t, "Shared AI settings", aiByKey["LLM_PROVIDER"].Section)
	require.Equal(t, "Fal model for Pinterest pins", aiByKey["PIN_FAL_MODEL"].Label)
	require.Contains(t, aiByKey["PIN_FAL_MODEL"].Description, "Fal endpoint")
	sections := map[string]int{}
	for _, row := range aiRows {
		if row.Section != "" {
			sections[row.Section]++
		}
	}
	require.Equal(t, 1, sections["Shared AI settings"])
	require.Equal(t, 1, sections["OpenRouter (Fal)"])
	require.Equal(t, 1, sections["OpenRouter"])
	require.Equal(t, 1, sections["OpenAI"])
	require.Empty(t, aiByKey["OPENROUTER_API_KEY"].Value)
	require.Empty(t, aiByKey["OPENAI_API_KEY"].Value)
	require.Equal(t, "Shared text model for Text Generator and Uniqualizer", aiByKey["TEXT_OPENROUTER_MODEL"].Label)
	require.Equal(t, "OpenRouter", aiByKey["TEXT_OPENROUTER_MODEL"].Section)
	require.Equal(t, aiByKey["TEXT_OPENROUTER_MODEL"].Label, aiByKey["TEXT_OPENAI_MODEL"].Label)
	require.Contains(t, aiByKey["TEXT_OPENAI_MODEL"].Description, "Text Generator and Uniqualizer")
	defaults := makeEnvRows(aiGroup, nil, "", true)
	defaultsByKey := make(map[string]envRow, len(defaults))
	for _, row := range defaults {
		defaultsByKey[row.Key] = row
	}
	require.Equal(t, "openai/gpt-image-2.5/sunburst/edit", defaultsByKey["PIN_FAL_MODEL"].DefaultValue)
	require.Equal(t, "gpt-image-2.5-sunburst", defaultsByKey["PIN_OPENAI_MODEL"].DefaultValue)
	require.Equal(t, "openrouter/free", defaultsByKey["CONSULTANT_OPENROUTER_MODEL"].DefaultValue)
	require.Equal(t, "gpt-6.1-terra", defaultsByKey["CONSULTANT_OPENAI_MODEL"].DefaultValue)
	require.Equal(t, "openai/gpt-6-luna", defaultsByKey["TEXT_OPENROUTER_MODEL"].DefaultValue)
	require.Equal(t, "gpt-6-luna", defaultsByKey["TEXT_OPENAI_MODEL"].DefaultValue)
	require.Empty(t, makeEnvRows(envfile.Group{ID: "text_generator"}, map[string]string{"TEXT_GEN_MODEL": "legacy"}, "", true))
	uniqRows := makeEnvRows(envfile.Group{ID: "uniqualizer"}, map[string]string{"UNIQ_MODEL": "legacy", "UNIQ_MIN_SOURCE_ROW": "4"}, "", true)
	require.Len(t, uniqRows, 1)
	require.Equal(t, "UNIQ_MIN_SOURCE_ROW", uniqRows[0].Key)
	require.Contains(t, makeEnvRows(envfile.Group{ID: "text_generator"}, map[string]string{"TEXT_GEN_MODEL": "legacy"}, "", false), envRow{Key: "TEXT_GEN_MODEL", Label: "TEXT_GEN_MODEL", Value: "legacy", Exists: true})
	require.Contains(t, makeEnvRows(envfile.Group{ID: "uniqualizer"}, map[string]string{"UNIQ_MODEL": "legacy"}, "", false), envRow{Key: "UNIQ_MODEL", Label: "UNIQ_MODEL", Value: "legacy", Exists: true})
	for _, query := range []string{"Text Generator", "Uniqualizer"} {
		filteredRows := makeEnvRows(aiGroup, aiValues, query, true)
		require.Len(t, filteredRows, 2, query)
	}
	filtered := makeEnvRows(aiGroup, aiValues, "openai", true)
	for _, row := range filtered {
		require.Contains(t, strings.ToLower(row.Section+" "+row.Key+" "+row.Description), "openai")
	}
	require.NotContains(t, filtered, aiByKey["PIN_FAL_MODEL"])

	pinGroup := envfile.Group{ID: "pin_generator", Label: "Pin Generator"}
	pinValues := map[string]string{
		"FAL_KEY": "fal-secret", "PIN_FAL_MODEL": "stale-fal-model",
		"PIN_OPENAI_MODEL": "stale-openai-model", "PIN_OPENAI_SIZE": "stale-size",
	}
	pinRows := makeEnvRows(pinGroup, pinValues, "", true)
	require.Len(t, pinRows, 2)
	require.Equal(t, []string{"FAL_KEY", "PIN_IMAGE_SIZE"}, []string{pinRows[0].Key, pinRows[1].Key})
	require.True(t, pinRows[0].Secret)
	require.Empty(t, pinRows[0].Value)
	require.True(t, pinRows[1].EffectiveDefault)
	require.Equal(t, "1024x1824", pinRows[1].DefaultValue)
	require.False(t, pinRows[1].Exists)
	legacyValues := maps.Clone(pinValues)
	legacyValues["PIN_IMAGE_SIZE"] = "legacy-size"
	require.Len(t, makeEnvRows(pinGroup, legacyValues, "", false), 5, "non-profile workspaces retain existing settings")
}

func TestMoveFalKeyKeepsSourcePermissionsAndSearch(t *testing.T) {
	for _, query := range []string{"", "FAL_KEY"} {
		ai := envGroup{Group: envfile.Group{ID: "ai"}, Rows: makeEnvRows(envfile.Group{ID: "ai"}, nil, query, true), Write: true}
		pin := envGroup{Group: envfile.Group{ID: "pin_generator"}, Rows: makeEnvRows(envfile.Group{ID: "pin_generator"}, map[string]string{"FAL_KEY": "never-show"}, query, true), Version: "pin-version"}
		groups := []envGroup{ai, pin}
		moveFalKey(groups)
		idx := slices.IndexFunc(groups[0].Rows, func(row envRow) bool { return row.Key == "FAL_KEY" })
		require.NotEqual(t, -1, idx)
		row := groups[0].Rows[idx]
		require.Equal(t, "pin_generator", row.SourceGroup)
		require.Equal(t, "pin-version", row.SourceVersion)
		require.False(t, row.SourceWrite)
		require.True(t, row.Secret)
		require.Empty(t, row.Value)
		require.NotContains(t, groups[1].Rows, row)
		if query == "" {
			require.Equal(t, "PIN_FAL_MODEL", groups[0].Rows[idx+1].Key)
		}
	}
	pin := envGroup{Group: envfile.Group{ID: "pin_generator"}, Rows: makeEnvRows(envfile.Group{ID: "pin_generator"}, nil, "FAL_KEY", true)}
	groups := []envGroup{{Group: envfile.Group{ID: "ai"}, Error: "unavailable"}, pin}
	moveFalKey(groups)
	require.Len(t, groups[1].Rows, 1)
}

func TestProfileSettingsTemplateShowsEffectiveSizeAndSharedProviderGroups(t *testing.T) {
	tmpl, err := template.ParseFiles("templates/env.html")
	require.NoError(t, err)
	aiRows := makeEnvRows(envfile.Group{ID: "ai", Label: "Shared AI"}, map[string]string{}, "", true)
	pinRows := makeEnvRows(envfile.Group{ID: "pin_generator", Label: "Pin Generator"}, map[string]string{}, "", true)
	page := envPage{BaseURL: "/stash", Title: "Stash", Groups: []envGroup{
		{Group: envfile.Group{ID: "ai", Label: "Shared AI"}, Rows: aiRows, Write: true},
		{Group: envfile.Group{ID: "pin_generator", Label: "Pin Generator"}, Rows: pinRows, Write: true, ProfileSettings: true},
	}}
	var body bytes.Buffer
	require.NoError(t, tmpl.ExecuteTemplate(&body, "env.html", page))
	html := body.String()
	require.Contains(t, html, "OpenRouter (Fal)")
	require.Contains(t, html, "PIN_OPENAI_MODEL")
	require.Contains(t, html, "TEXT_OPENROUTER_MODEL")
	require.Contains(t, html, "TEXT_OPENAI_MODEL")
	require.Contains(t, html, "Shared text model for Text Generator and Uniqualizer")
	require.Equal(t, 1, strings.Count(html, "<h3>OpenRouter (Fal)</h3>"))
	require.Equal(t, 1, strings.Count(html, "<h3>OpenRouter</h3>"))
	require.Equal(t, 1, strings.Count(html, "<h3>OpenAI</h3>"))
	require.Contains(t, html, "Effective default (not saved): <code>1024x1824</code>")
	require.Contains(t, html, "При выборе OpenRouter пины генерирует Fal")
	require.NotContains(t, html, "settings generation are taken from the selected profile")
	page.Groups = append(page.Groups, envGroup{Group: envfile.Group{ID: "text_generator", Label: "Text Generator", Services: []string{"text"}}, ProfileSettings: true})
	body.Reset()
	require.NoError(t, tmpl.ExecuteTemplate(&body, "env.html", page))
	require.NotContains(t, body.String(), "<h2>Text Generator</h2>")
	page.Groups[len(page.Groups)-1].Pending = true
	body.Reset()
	require.NoError(t, tmpl.ExecuteTemplate(&body, "env.html", page))
	require.Contains(t, body.String(), "<h2>Text Generator</h2>")
	page.Groups[len(page.Groups)-1].Pending = false
	page.Groups[len(page.Groups)-1].Error = "unavailable"
	body.Reset()
	require.NoError(t, tmpl.ExecuteTemplate(&body, "env.html", page))
	require.Contains(t, body.String(), "<h2>Text Generator</h2>")
	require.Contains(t, body.String(), "unavailable")
	page.Groups = append(page.Groups, envGroup{Group: envfile.Group{ID: "empty", Label: "Empty"}, Write: true})
	body.Reset()
	require.NoError(t, tmpl.ExecuteTemplate(&body, "env.html", page))
	require.Contains(t, body.String(), "<h2>Empty</h2>")
	require.Contains(t, body.String(), "Add variable")
}

func TestGoogleCredentialPathMutationBlockedAndOtherSettingsSave(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	googleEnv := filepath.Join(dir, "google.env")
	textEnv := filepath.Join(dir, "text.env")
	googleContents := []byte("GOOGLE_SA_FILE=/app/google/service_account.json\nGOOGLE_OAUTH_TOKEN_PATH=/app/google/token.json\n" +
		"GOOGLE_SERVICE_ACCOUNT_PATH=/app/google/service_account.json\nPINPROFIT_CONTENT_ROOT_FOLDER_ID=old-folder\nGOOGLE_OAUTH_DISCOVERY_CACHE_PATH=./cache.json\n")
	require.NoError(t, os.WriteFile(googleEnv, googleContents, 0600))
	require.NoError(t, os.WriteFile(textEnv, []byte("TEXT_GEN_MODEL=old\n"), 0600))
	workspace, err := envfile.NewWorkspace(envfile.Manifest{ID: "demo", Lock: filepath.Join(state, "operations.lock"), Groups: []envfile.Group{
		{ID: "google", Label: "Google", File: googleEnv, Services: []string{"collector"}, FileRoot: filepath.Join(dir, "assets"), FilePrefix: "/app/google"},
		{ID: "text_generator", Label: "Text Generator", File: textEnv, Services: []string{"text"}, ProfileRoot: filepath.Join(dir, "profiles")},
	}}, state)
	require.NoError(t, err)
	auth := &mocks.AuthProviderMock{
		GetSessionUserFunc:      func(context.Context, string) (string, bool) { return "editor", true },
		CheckUserPermissionFunc: func(string, string, bool) bool { return true },
	}
	h := &Handler{Deps: Deps{Env: workspace, Auth: auth}}
	h.envCSRF[0] = 1

	post := func(key, value, version string) *httptest.ResponseRecorder {
		t.Helper()
		form := url.Values{"group": {"google"}, "key": {key}, "value": {value}, "version": {version}, "action": {"save"}}
		req := httptest.NewRequest(http.MethodPost, "/web/env/save", strings.NewReader(""))
		req.AddCookie(&http.Cookie{Name: cookie.SessionCookieNames[0], Value: "editor-session"})
		form.Set("csrf", h.envToken(req))
		req = httptest.NewRequest(http.MethodPost, "/web/env/save", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: cookie.SessionCookieNames[0], Value: "editor-session"})
		rec := httptest.NewRecorder()
		h.envSave(rec, req)
		return rec
	}

	for _, key := range []string{"GOOGLE_SA_FILE", "GOOGLE_OAUTH_TOKEN_PATH"} {
		require.Equal(t, http.StatusBadRequest, post(key, "../escape.json", envfile.Digest(googleContents)).Code)
		require.Equal(t, http.StatusBadRequest, post(key, "", envfile.Digest(googleContents)).Code)
	}
	require.Equal(t, http.StatusBadRequest, post("GOOGLE_SA_FILE", "/app/google/token.json", envfile.Digest(googleContents)).Code)
	require.Equal(t, http.StatusBadRequest, post("GOOGLE_SERVICE_ACCOUNT_PATH", "/app/google/changed.json", envfile.Digest(googleContents)).Code)
	require.Equal(t, http.StatusSeeOther, post("GOOGLE_SA_FILE", "/app/google/changed.json", envfile.Digest(googleContents)).Code)
	googleContents, err = os.ReadFile(googleEnv)
	require.NoError(t, err)
	googleSaved, err := envfile.Parse(googleContents)
	require.NoError(t, err)
	require.Equal(t, "/app/google/changed.json", googleSaved.Values["GOOGLE_SA_FILE"])
	require.Equal(t, http.StatusSeeOther, post("PINPROFIT_CONTENT_ROOT_FOLDER_ID", "new-folder", envfile.Digest(googleContents)).Code)
	after, err := os.ReadFile(googleEnv)
	require.NoError(t, err)
	saved, err := envfile.Parse(after)
	require.NoError(t, err)
	require.Equal(t, "new-folder", saved.Values["PINPROFIT_CONTENT_ROOT_FOLDER_ID"])

	version := envfile.Digest(after)
	require.Equal(t, http.StatusSeeOther, post("GOOGLE_OAUTH_DISCOVERY_CACHE_PATH", "./next-cache.json", version).Code)
	updated, err := os.ReadFile(googleEnv)
	require.NoError(t, err)
	saved, err = envfile.Parse(updated)
	require.NoError(t, err)
	require.Equal(t, "./next-cache.json", saved.Values["GOOGLE_OAUTH_DISCOVERY_CACHE_PATH"])
}

func TestPinterestUILanguageHiddenAndRejectedInProfileWorkspace(t *testing.T) {
	require.False(t, visibleEnvKey("publisher", "PINTEREST_UI_LANG", true))
	require.True(t, visibleEnvKey("publisher", "PINTEREST_UI_LANG", false), "non-profile workspaces retain existing fields")
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	profileRoot := filepath.Join(dir, "profiles")
	profileEnv := filepath.Join(dir, "text.env")
	groupEnv := filepath.Join(dir, "publisher.env")
	example := filepath.Join(dir, "publisher.example.env")
	contents := []byte("PINTEREST_UI_LANG=es\nAUDIENCE_TZ_OFFSET_HOURS=8\n")
	require.NoError(t, os.WriteFile(profileEnv, []byte("TEXT_GEN_MODEL=legacy\n"), 0600))
	require.NoError(t, os.WriteFile(groupEnv, contents, 0600))
	require.NoError(t, os.WriteFile(example, []byte("PINTEREST_UI_LANG=\nAUDIENCE_TZ_OFFSET_HOURS=\n"), 0600))
	workspace, err := envfile.NewWorkspace(envfile.Manifest{ID: "demo", Lock: filepath.Join(state, "operations.lock"), Groups: []envfile.Group{
		{ID: "text_generator", Label: "Text Generator", File: profileEnv, ProfileRoot: profileRoot},
		{ID: "publisher", Label: "Publisher", File: groupEnv, Example: example},
	}}, state)
	require.NoError(t, err)
	auth := &mocks.AuthProviderMock{
		GetSessionUserFunc:      func(context.Context, string) (string, bool) { return "editor", true },
		CheckUserPermissionFunc: func(string, string, bool) bool { return true },
	}
	h := &Handler{Deps: Deps{Env: workspace, Auth: auth}}
	h.envCSRF[0] = 1
	h.tmpl, err = parseTemplates()
	require.NoError(t, err)
	require.NoError(t, h.initEnvTemplate())

	for _, query := range []string{"", "?q=PINTEREST_UI_LANG"} {
		req := httptest.NewRequest(http.MethodGet, "/"+query, http.NoBody)
		req.AddCookie(&http.Cookie{Name: cookie.SessionCookieNames[0], Value: "editor-session"})
		response := httptest.NewRecorder()
		h.envIndex(response, req)
		require.Equal(t, http.StatusOK, response.Code)
		require.NotContains(t, response.Body.String(), `name="key" value="PINTEREST_UI_LANG"`, query)
		require.NotContains(t, response.Body.String(), `<code>PINTEREST_UI_LANG</code>`, query)
	}

	post := func(key, value string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/web/env/save", http.NoBody)
		req.AddCookie(&http.Cookie{Name: cookie.SessionCookieNames[0], Value: "editor-session"})
		form := url.Values{"group": {"publisher"}, "key": {key}, "value": {value}, "version": {envfile.Digest(contents)}, "action": {"save"}, "csrf": {h.envToken(req)}}
		req = httptest.NewRequest(http.MethodPost, "/web/env/save", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: cookie.SessionCookieNames[0], Value: "editor-session"})
		response := httptest.NewRecorder()
		h.envSave(response, req)
		return response
	}
	require.Equal(t, http.StatusBadRequest, post("PINTEREST_UI_LANG", "fr").Code)
	require.Equal(t, http.StatusSeeOther, post("AUDIENCE_TZ_OFFSET_HOURS", "9").Code)
	after, err := os.ReadFile(groupEnv)
	require.NoError(t, err)
	saved, err := envfile.Parse(after)
	require.NoError(t, err)
	require.Equal(t, "es", saved.Values["PINTEREST_UI_LANG"])
	require.Equal(t, "9", saved.Values["AUDIENCE_TZ_OFFSET_HOURS"])
}

func TestGoogleCredentialFileEditorsKeepGroupWriteAccess(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, "google.env")
	fileRoot := filepath.Join(dir, "google")
	require.NoError(t, os.Mkdir(fileRoot, 0700))
	require.NoError(t, os.WriteFile(envPath, []byte("GOOGLE_SA_FILE=/app/google/service_account.json\nGOOGLE_OAUTH_TOKEN_PATH=/app/google/token.json\n"+
		"GOOGLE_SERVICE_ACCOUNT_PATH=/app/google/service_account.json\nGOOGLE_OAUTH_DISCOVERY_CACHE_PATH=./cache.json\n"), 0600))
	textEnv := filepath.Join(dir, "text.env")
	require.NoError(t, os.WriteFile(textEnv, []byte("TEXT_GEN_MODEL=default\n"), 0600))
	state := filepath.Join(dir, "state")
	workspace, err := envfile.NewWorkspace(envfile.Manifest{ID: "demo", Lock: filepath.Join(state, "operations.lock"), Groups: []envfile.Group{
		{ID: "google", File: envPath, Services: []string{"collector"}, FileRoot: fileRoot, FilePrefix: "/app/google"},
		{ID: "text_generator", File: textEnv, Services: []string{"text"}, ProfileRoot: filepath.Join(dir, "profiles")},
	}}, state)
	require.NoError(t, err)
	h := &Handler{Deps: Deps{Env: workspace, Auth: &mocks.AuthProviderMock{
		GetSessionUserFunc:      func(context.Context, string) (string, bool) { return "editor", true },
		CheckUserPermissionFunc: func(string, string, bool) bool { return true },
	}}}
	for _, item := range []struct{ key, file string }{{"GOOGLE_SA_FILE", "service_account.json"}, {"GOOGLE_OAUTH_TOKEN_PATH", "token.json"}, {"GOOGLE_OAUTH_DISCOVERY_CACHE_PATH", "cache.json"}} {
		req := httptest.NewRequest(http.MethodGet, "/web/env/files/google/"+item.key, http.NoBody)
		req.SetPathValue("group", "google")
		req.SetPathValue("key", item.key)
		asset, ok := h.editableFile(httptest.NewRecorder(), req)
		require.True(t, ok, item.key)
		require.Equal(t, filepath.Join(fileRoot, item.file), asset.Path)
	}
	req := httptest.NewRequest(http.MethodGet, "/web/env/files/google/GOOGLE_SERVICE_ACCOUNT_PATH", http.NoBody)
	req.SetPathValue("group", "google")
	req.SetPathValue("key", "GOOGLE_SERVICE_ACCOUNT_PATH")
	_, ok := h.editableFile(httptest.NewRecorder(), req)
	require.False(t, ok, "redundant Google credential alias is inaccessible")
}

func TestManagedFileStatusAndSummary(t *testing.T) {
	cases := []struct {
		name   string
		result envfile.ApplyResult
		upload bool
		want   string
	}{
		{"missing", envfile.ApplyResult{OK: true, Asset: &envfile.AssetSnapshot{}}, false, "Unset"},
		{"empty", envfile.ApplyResult{OK: true, Asset: &envfile.AssetSnapshot{Exists: true}}, false, "Unset"},
		{"whitespace", envfile.ApplyResult{OK: true, Asset: &envfile.AssetSnapshot{Exists: true, Text: " \n\t", Size: 3}}, false, "Unset"},
		{"populated", envfile.ApplyResult{OK: true, Asset: &envfile.AssetSnapshot{Exists: true, Text: "synthetic-secret"}}, false, "Set"},
		{"binary", envfile.ApplyResult{OK: true, Asset: &envfile.AssetSnapshot{Exists: true, Size: 5}}, true, "Set"},
		{"failure", envfile.ApplyResult{Message: "synthetic-secret"}, false, "Unavailable"},
	}
	tmpl, err := template.ParseFiles("templates/env.html")
	require.NoError(t, err)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status := managedFileStatus(tc.result, tc.upload)
			require.Equal(t, tc.want, status)
			row := envRow{Key: "SECRET_FILE", Label: "SECRET_FILE", Value: "/app/secret.json", Secret: true, File: true, FileStatus: status}
			for _, write := range []bool{true, false} {
				var body bytes.Buffer
				page := envPage{Groups: []envGroup{{Group: envfile.Group{ID: "test"}, Rows: []envRow{row}, Write: write}}}
				require.NoError(t, tmpl.ExecuteTemplate(&body, "env.html", page))
				require.NotContains(t, body.String(), "synthetic-secret")
				if write {
					require.Contains(t, body.String(), " · "+tc.want)
					require.Contains(t, body.String(), `value="/app/secret.json"`)
					if tc.want == "Set" {
						require.Contains(t, body.String(), "Set · Hidden")
					}
				} else {
					require.NotContains(t, body.String(), " · "+tc.want)
					require.NotContains(t, body.String(), "/app/secret.json")
				}
			}
		})
	}
}

func TestSecretThatLooksLikeFileStaysMasked(t *testing.T) {
	group := envfile.Group{ID: "test", FileRoot: t.TempDir(), Secrets: []string{"API_KEY"}}
	rows := makeEnvRows(group, map[string]string{"API_KEY": "synthetic-secret.json"}, "", false)
	require.Len(t, rows, 1)
	require.False(t, rows[0].File)
	require.Empty(t, rows[0].Value)
	require.True(t, rows[0].SecretFilled)
}

func TestOpenAISettingsDefaultsChoicesAndSaveValidation(t *testing.T) {
	dir := t.TempDir()
	state, path := filepath.Join(dir, "state"), filepath.Join(dir, "ai.env")
	initial := []byte("OPENAI_API_KEY=existing-secret\nTEXT_OPENAI_MODEL=custom-model\n")
	require.NoError(t, os.WriteFile(path, initial, 0600))
	group := envfile.Group{ID: "ai", File: path, Secrets: []string{"OPENAI_API_KEY"}}
	workspace, err := envfile.NewWorkspace(envfile.Manifest{ID: "test", Lock: filepath.Join(state, "operations.lock"), Groups: []envfile.Group{group}}, state)
	require.NoError(t, err)
	rows := makeEnvRows(group, map[string]string{"OPENAI_API_KEY": "existing-secret", "TEXT_OPENAI_MODEL": "custom-model"}, "", true)
	byKey := map[string]envRow{}
	for _, row := range rows {
		byKey[row.Key] = row
	}
	defaults := map[string]string{"TEXT_OPENROUTER_MODEL": "openai/gpt-6-luna", "TEXT_OPENROUTER_MODE": "standard", "PIN_OPENROUTER_MODEL": "openai/gpt-image-2.5-sunburst", "PIN_OPENROUTER_MODE": "fal", "TEXT_OPENAI_MODEL": "gpt-6-luna", "TEXT_OPENAI_MODE": "standard", "TEXT_OPENAI_BATCH_MAX_SIZE": "50", "PIN_OPENAI_MODEL": "gpt-image-2.5-sunburst", "PIN_OPENAI_MODE": "standard", "PIN_OPENAI_QUALITY": "low", "PIN_OPENAI_COMPLEXITY": "high", "PIN_OPENAI_BATCH_MAX_SIZE": "20", "OPENAI_BATCH_MAX_RETRIES": "2", "OPENAI_BATCH_RETRY_DELAY": "60", "OPENAI_BATCH_POLL_INTERVAL": "30", "OPENAI_BATCH_STALL_ALERT_MIN": "60"}
	clean := map[string]envRow{}
	for _, row := range makeEnvRows(group, nil, "", true) {
		clean[row.Key] = row
	}
	for key, want := range defaults {
		require.Equal(t, want, clean[key].DefaultValue, key)
	}
	require.Equal(t, "custom-model", byKey["TEXT_OPENAI_MODEL"].Value)
	require.Empty(t, byKey["OPENAI_API_KEY"].Value)
	require.Equal(t, []string{"standard", "batch"}, byKey["TEXT_OPENROUTER_MODE"].Choices)
	require.Equal(t, []string{"fal", "standard"}, byKey["PIN_OPENROUTER_MODE"].Choices)
	require.Contains(t, byKey["PIN_OPENAI_QUALITY"].Choices, "api_default")
	require.Contains(t, byKey["PIN_OPENAI_COMPLEXITY"].Choices, "api_default")
	invalid := map[string][]string{"TEXT_OPENROUTER_MODEL": {" "}, "PIN_OPENROUTER_MODEL": {""}, "TEXT_OPENROUTER_MODE": {"flex"}, "PIN_OPENROUTER_MODE": {"bad"}, "TEXT_OPENAI_MODEL": {" "}, "PIN_OPENAI_MODEL": {""}, "TEXT_OPENAI_MODE": {"bad"}, "PIN_OPENAI_MODE": {"flex"}, "PIN_OPENAI_QUALITY": {"auto"}, "PIN_OPENAI_COMPLEXITY": {"max"}, "TEXT_OPENAI_BATCH_MAX_SIZE": {"0", "50001", "1.5"}, "PIN_OPENAI_BATCH_MAX_SIZE": {"0", "50001"}, "OPENAI_BATCH_MAX_RETRIES": {"-1", "999999999999999999999999999"}, "OPENAI_BATCH_RETRY_DELAY": {"0"}, "OPENAI_BATCH_POLL_INTERVAL": {"0"}, "OPENAI_BATCH_STALL_ALERT_MIN": {"0"}}
	for key, values := range invalid {
		for _, value := range values {
			require.ErrorContains(t, workspace.Save("ai", envfile.Digest(initial), key, value, false), key)
		}
	}
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, initial, after)
	require.NoError(t, workspace.Save("ai", envfile.Digest(initial), "OPENAI_API_KEY", "", false))
	for _, pair := range [][2]string{{"TEXT_OPENROUTER_MODE", "batch"}, {"PIN_OPENROUTER_MODE", "standard"}, {"PIN_OPENROUTER_MODEL", "vendor/custom-image"}, {"PIN_FAL_MODEL", "vendor/custom/edit"}, {"PIN_OPENAI_QUALITY", "api_default"}, {"PIN_OPENAI_COMPLEXITY", "api_default"}, {"OPENAI_BATCH_MAX_RETRIES", "0"}, {"TEXT_OPENAI_BATCH_MAX_SIZE", "50000"}} {
		current, err := os.ReadFile(path)
		require.NoError(t, err)
		require.NoError(t, workspace.Save("ai", envfile.Digest(current), pair[0], pair[1], false))
	}
	saved, err := os.ReadFile(path)
	require.NoError(t, err)
	parsed, err := envfile.Parse(saved)
	require.NoError(t, err)
	require.Equal(t, "existing-secret", parsed.Values["OPENAI_API_KEY"])
	require.Equal(t, "api_default", parsed.Values["PIN_OPENAI_QUALITY"])
	require.Equal(t, "api_default", parsed.Values["PIN_OPENAI_COMPLEXITY"])
	tmpl, err := template.ParseFiles("templates/env.html")
	require.NoError(t, err)
	var body bytes.Buffer
	require.NoError(t, tmpl.ExecuteTemplate(&body, "env.html", envPage{Groups: []envGroup{{Group: group, Rows: makeEnvRows(group, parsed.Values, "", true), Write: true}}}))
	require.Contains(t, body.String(), `value="fal">Fal</option>`)
	require.Contains(t, body.String(), `value="standard" selected>GPT Image через OpenRouter — Standard</option>`)
	require.NotContains(t, body.String(), "OpenRouter — Batch")
	for key, model := range map[string]string{"PIN_OPENROUTER_MODEL": "vendor/custom-image", "PIN_FAL_MODEL": "vendor/custom/edit"} {
		require.Empty(t, clean[key].Choices)
		require.Equal(t, model, parsed.Values[key])
		require.Contains(t, body.String(), `<textarea name="value" rows="2">`+model+`</textarea>`)
	}
	for _, key := range []string{"PIN_OPENROUTER_QUALITY", "PIN_FAL_QUALITY"} {
		require.Equal(t, "low", clean[key].DefaultValue)
		require.Equal(t, []string{"low", "medium", "high", "xhigh", "max", "auto"}, clean[key].Choices)
	}
	require.Equal(t, 2, strings.Count(body.String(), `value="api_default" selected>По умолчанию API`))
	require.NotContains(t, body.String(), "existing-secret")
}
