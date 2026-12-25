package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/go-pkgz/routegroup"

	"github.com/umputun/stash/app/envfile"
	"github.com/umputun/stash/app/server/internal/cookie"
)

func (h *Handler) initEnvTemplate() error {
	if _, err := rand.Read(h.envCSRF[:]); err != nil {
		return err
	}
	content, err := templatesFS.ReadFile("templates/env.html")
	if err != nil {
		return err
	}
	if _, err = h.tmpl.Parse(string(content)); err != nil {
		return err
	}
	content, err = templatesFS.ReadFile("templates/env_profiles.html")
	if err != nil {
		return err
	}
	if _, err = h.tmpl.Parse(string(content)); err != nil {
		return err
	}
	content, err = templatesFS.ReadFile("templates/env_file.html")
	if err != nil {
		return err
	}
	_, err = h.tmpl.Parse(string(content))
	return err
}

func (h *Handler) RegisterEnv(r *routegroup.Bundle) {
	r.HandleFunc("GET /{$}", h.envIndex)
	r.HandleFunc("POST /web/env/save", h.envSave)
	r.HandleFunc("POST /web/env/apply", h.envApply)
	r.HandleFunc("GET /web/env/profiles/{group}", h.profilesList)
	r.HandleFunc("POST /web/env/profiles/{group}", h.profilesCreate)
	r.HandleFunc("GET /web/env/profiles/{group}/{id}/{field}", h.profileOpen)
	r.HandleFunc("POST /web/env/profiles/{group}/{id}/{field}", h.profileSave)
	r.HandleFunc("GET /web/env/files/{group}/{key}", h.envFileOpen)
	r.HandleFunc("POST /web/env/files/{group}/{key}", h.envFileSave)
}

func (h *Handler) envScope(group string) string {
	return "env/" + h.Env.ID + "/" + group
}

func (h *Handler) profileSettingsEnabled() bool {
	group, ok := h.Env.Group("text_generator")
	return ok && group.ProfileRoot != ""
}

func (h *Handler) envToken(r *http.Request) string {
	for _, name := range cookie.SessionCookieNames {
		if session, err := r.Cookie(name); err == nil {
			if _, valid := h.Auth.GetSessionUser(r.Context(), session.Value); !valid {
				continue
			}
			mac := hmac.New(sha256.New, h.envCSRF[:])
			_, _ = mac.Write([]byte(session.Value))
			return hex.EncodeToString(mac.Sum(nil))
		}
	}
	return ""
}

func (h *Handler) envAuthorizedPost(w http.ResponseWriter, r *http.Request) bool {
	if err := r.ParseForm(); err == nil {
		expected := h.envToken(r)
		if expected != "" && hmac.Equal([]byte(expected), []byte(r.PostForm.Get("csrf"))) {
			return true
		}
	}
	http.Error(w, "Invalid form or expired session. Reload the editor.", http.StatusForbidden)
	return false
}

type envRow struct {
	Key, Label, Value, DefaultValue, Description, FileLabel, Section string
	SourceGroup, SourceVersion, FileStatus                           string
	Exists, Secret, SecretFilled, File, PathOnly, EffectiveDefault   bool
	SourceWrite, FileUpload                                          bool
	Choices                                                          []string
}

type envGroup struct {
	envfile.Group
	Rows            []envRow
	Version         string
	Error           string
	Write           bool
	Pending         bool
	ProfileSettings bool
	NoAdd           bool
}

type envPage struct {
	BaseURL, Title, User, CSRF, Query, Versions, Error   string
	History                                              []envfile.Status
	Groups                                               []envGroup
	PendingGroups                                        []string
	Affected                                             []string
	Apply, Rollback, ProfileSettingsSection, ProfileLink bool
}

func (h *Handler) envIndex(w http.ResponseWriter, r *http.Request) {
	h.renderEnv(w, r, http.StatusOK, "")
}

func (h *Handler) renderEnv(w http.ResponseWriter, r *http.Request, code int, message string) {
	user := h.getCurrentUser(r)
	page := envPage{BaseURL: h.BaseURL, Title: h.Env.Label, User: user, CSRF: h.envToken(r),
		Query: r.URL.Query().Get("q"), Error: message}
	pending, err := h.Env.Pending()
	if err != nil && page.Error == "" {
		page.Error = err.Error()
	}
	versions, _ := json.Marshal(pending)
	page.Versions = string(versions)
	apply := err == nil && len(pending) > 0
	rollback := err == nil && (len(pending) > 0 || h.Env.HasRollback())
	profileSettings := h.profileSettingsEnabled()
	profileLink := profileSettings && h.Auth.CheckUserPermission(user, h.envScope("text_generator"), true)
	profileSection := profileLink
	for _, g := range h.Env.Groups {
		scope := h.envScope(g.ID)
		write := h.Auth.CheckUserPermission(user, scope, true)
		_, dirty := pending[g.ID]
		if dirty && !write {
			apply, rollback = false, false
		}
		if len(pending) == 0 && !write {
			rollback = false
		}
		if !h.Auth.CheckUserPermission(user, scope, false) {
			continue
		}
		if profileSettings && isProfileSettingsGroup(g.ID) {
			profileSection = true
		}
		display := envGroup{Group: g, Write: write, Pending: dirty,
			ProfileSettings: profileSettings && (isProfileSettingsGroup(g.ID) || g.ID == "ai"),
			NoAdd:           googleProfileGroup(g, profileSettings) || profileSettings && g.ID == "ai"}
		snap, err := envfile.ReadFile(g.File)
		if err != nil {
			display.Error = err.Error()
		} else {
			display.Version = envfile.Digest(snap.Data)
			display.Rows = makeEnvRows(g, snap.Doc.Values, page.Query, profileSettings)
			if write {
				for i := range display.Rows {
					row := &display.Rows[i]
					if !row.File {
						if row.PathOnly {
							row.FileStatus = "Unavailable"
							if strings.TrimSpace(snap.Doc.Values[row.Key]) == "" {
								row.FileStatus = "Unset"
							}
						}
						continue
					}
					result := h.Env.ManagedFile(r.Context(), envfile.AssetRequest{Group: g.ID, Key: row.Key})
					row.FileStatus = managedFileStatus(result, row.FileUpload)
				}
			}
		}
		page.Groups = append(page.Groups, display)
		if dirty {
			page.PendingGroups = append(page.PendingGroups, g.Label)
			page.Affected = append(page.Affected, g.Services...)
		}
	}
	if profileSettings {
		moveFalKey(page.Groups)
	}
	slices.Sort(page.PendingGroups)
	slices.Sort(page.Affected)
	page.Affected = slices.Compact(page.Affected)
	page.Apply, page.Rollback = apply, rollback
	page.ProfileSettingsSection = profileSection
	page.ProfileLink = profileLink
	allReadable := len(page.Groups) == len(h.Env.Groups)
	for _, status := range h.Env.History() {
		if status.Group != "" && h.Auth.CheckUserPermission(user, h.envScope(status.Group), false) ||
			status.Group == "" && allReadable {
			page.History = append(page.History, status)
		}
	}

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_ = h.tmpl.ExecuteTemplate(w, "env.html", page)
}

func managedFileStatus(result envfile.ApplyResult, upload bool) string {
	if !result.OK || result.Asset == nil {
		return "Unavailable"
	}
	file := result.Asset
	if file.Exists && (strings.TrimSpace(file.Text) != "" || upload && file.Size > 0) {
		return "Set"
	}
	return "Unset"
}

// moveFalKey changes presentation only; the row keeps its original group and version.
func moveFalKey(groups []envGroup) {
	ai, pin := -1, -1
	for i := range groups {
		switch groups[i].ID {
		case "ai":
			ai = i
		case "pin_generator":
			pin = i
		}
	}
	if ai < 0 || pin < 0 || groups[ai].Error != "" || groups[pin].Error != "" {
		return
	}
	for i, row := range groups[pin].Rows {
		if row.Key != "FAL_KEY" {
			continue
		}
		row.SourceGroup, row.SourceVersion, row.SourceWrite = groups[pin].ID, groups[pin].Version, groups[pin].Write
		groups[pin].Rows = slices.Delete(groups[pin].Rows, i, i+1)
		pos := -1
		for j, candidate := range groups[ai].Rows {
			if candidate.Key == "PIN_FAL_MODEL" {
				pos = j
				break
			}
		}
		if pos < 0 {
			pos = len(groups[ai].Rows)
			row.Section = "OpenRouter (Fal)"
		} else if groups[ai].Rows[pos].Section != "" {
			row.Section, groups[ai].Rows[pos].Section = groups[ai].Rows[pos].Section, ""
		}
		groups[ai].Rows = slices.Insert(groups[ai].Rows, pos, row)
		return
	}
}

var profileSettingKeys = map[string][]string{
	"text_generator": {},
	"pin_generator":  {"FAL_KEY", "PIN_IMAGE_SIZE"},
	"uniqualizer":    {"UNIQ_MIN_SOURCE_ROW"},
	"publisher":      {"PUBLISHER_MAX_PARALLEL", "PUBLISHER_PINS_PER_ACCOUNT_PER_RUN", "AUDIENCE_TZ_OFFSET_HOURS"},
	"warmer":         {"WARMER_MAX_PARALLEL", "WARMER_SESSION_DURATION_MIN", "WARMER_SESSIONS_PER_DAY", "WARMER_WARMUP_DAYS", "WARMER_MAX_FOLLOWS_TOTAL"},
	"analytics":      {"ANALYTICS_STATS_SHEET_ID", "ANALYTICS_STATS_SHEET_NAME"},
}

func isProfileSettingsGroup(id string) bool {
	_, ok := profileSettingKeys[id]
	return ok || id == "pin_generator"
}

func visibleEnvKey(group, key string, profileSettings bool) bool {
	if !profileSettings {
		return true
	}
	if key == "PINTEREST_UI_LANG" {
		return false
	}
	if group == "ai" && key == "FAL_KEY" {
		return false
	}
	if (group == "text_generator" && key == "TEXT_GEN_MODEL") || (group == "uniqualizer" && key == "UNIQ_MODEL") {
		return false
	}
	if group == "telegram" && key == "PINPROFIT_TELEGRAM_TOPICS" {
		return false
	}
	if keys, ok := profileSettingKeys[group]; ok {
		return slices.Contains(keys, key)
	}
	return true
}

func googleCredentialPathKey(key string) bool {
	return key == "GOOGLE_SERVICE_ACCOUNT_PATH" || key == "GOOGLE_SA_FILE" || key == "GOOGLE_OAUTH_TOKEN_PATH"
}

func googleProfileGroup(g envfile.Group, profileSettings bool) bool {
	return g.ID == "google" && profileSettings
}

func aiFieldSection(key string) string {
	switch key {
	case "TEXT_OPENROUTER_MODEL", "TEXT_OPENROUTER_MODE":
		return "OpenRouter"
	case "PIN_OPENROUTER_MODEL", "PIN_OPENROUTER_MODE", "PIN_OPENROUTER_QUALITY":
		return "OpenRouter (Images)"
	case "OPENROUTER_API_KEY", "PIN_FAL_MODEL", "PIN_FAL_QUALITY", "CONSULTANT_OPENROUTER_MODEL":
		return "OpenRouter (Fal)"
	case "OPENAI_API_KEY", "CONSULTANT_OPENAI_MODEL":
		return "OpenAI"
	case "TEXT_OPENAI_MODEL", "TEXT_OPENAI_MODE", "TEXT_OPENAI_BATCH_MAX_SIZE":
		return "OpenAI: Text Generator & Uniqualizer"
	case "PIN_OPENAI_MODEL", "PIN_OPENAI_MODE", "PIN_OPENAI_QUALITY", "PIN_OPENAI_COMPLEXITY", "PIN_OPENAI_BATCH_MAX_SIZE":
		return "OpenAI: Pin Generator"
	case "OPENAI_BATCH_MAX_RETRIES", "OPENAI_BATCH_RETRY_DELAY", "OPENAI_BATCH_POLL_INTERVAL", "OPENAI_BATCH_STALL_ALERT_MIN":
		return "OpenAI: Batch"
	default:
		return "Shared AI settings"
	}
}

func profileDefault(group, key string) string {
	switch group {
	case "pin_generator":
		if key == "PIN_IMAGE_SIZE" {
			return "1024x1824"
		}
	case "ai":
		switch key {
		case "LLM_PROVIDER":
			return "openrouter"
		case "PIN_FAL_MODEL":
			return "openai/gpt-image-2.5/sunburst/edit"
		case "PIN_OPENAI_MODEL":
			return "gpt-image-2.5-sunburst"
		case "CONSULTANT_OPENROUTER_MODEL":
			return "openrouter/free"
		case "CONSULTANT_OPENAI_MODEL":
			return "gpt-6.1-terra"
		case "TEXT_OPENROUTER_MODEL":
			return "openai/gpt-6-luna"
		case "PIN_OPENROUTER_MODEL":
			return "openai/gpt-image-2.5-sunburst"
		case "PIN_OPENROUTER_MODE":
			return "fal"
		case "TEXT_OPENROUTER_MODE":
			return "standard"
		case "TEXT_OPENAI_MODEL":
			return "gpt-6-luna"
		case "TEXT_OPENAI_MODE", "PIN_OPENAI_MODE":
			return "standard"
		case "TEXT_OPENAI_BATCH_MAX_SIZE":
			return "50"
		case "PIN_OPENAI_BATCH_MAX_SIZE":
			return "20"
		case "PIN_OPENAI_QUALITY", "PIN_OPENROUTER_QUALITY", "PIN_FAL_QUALITY":
			return "low"
		case "PIN_OPENAI_COMPLEXITY":
			return "high"
		case "OPENAI_BATCH_MAX_RETRIES":
			return "2"
		case "OPENAI_BATCH_RETRY_DELAY", "OPENAI_BATCH_STALL_ALERT_MIN":
			return "60"
		case "OPENAI_BATCH_POLL_INTERVAL":
			return "30"
		}
	}
	return ""
}

func secretIsFilePath(key string) bool {
	return strings.HasSuffix(key, "_FILE") || strings.HasSuffix(key, "_PATH")
}

func (row envRow) ChoiceLabel(value string) string {
	if row.Key == "PIN_OPENROUTER_MODE" {
		switch value {
		case "fal":
			return "Fal"
		case "standard":
			return "GPT Image через OpenRouter — Standard"
		}
	}
	if value == "api_default" {
		return "По умолчанию API"
	}
	return value
}

func makeEnvRows(g envfile.Group, values map[string]string, filter string, profileSettings bool) []envRow {
	examples := envfile.ExampleFields(g.Example)
	keys := make([]string, 0, len(examples)+len(values))
	for key := range examples {
		keys = append(keys, key)
	}
	for key := range values {
		keys = append(keys, key)
	}
	if g.ID == "telegram" {
		keys = append(keys, "PINPROFIT_TELEGRAM_TIMEZONE")
	}
	if profileSettings {
		keys = append(keys, profileSettingKeys[g.ID]...)
		if g.ID == "google" {
			keys = append(keys, "GOOGLE_AUTH_MODE", "GOOGLE_SA_FILE", "GOOGLE_OAUTH_TOKEN_PATH")
		}
		if g.ID == "ai" {
			keys = append(keys, "LLM_PROVIDER", "OPENROUTER_API_KEY", "PIN_FAL_MODEL", "PIN_FAL_QUALITY", "CONSULTANT_OPENROUTER_MODEL",
				"TEXT_OPENROUTER_MODEL", "TEXT_OPENROUTER_MODE", "PIN_OPENROUTER_MODEL", "PIN_OPENROUTER_MODE", "PIN_OPENROUTER_QUALITY", "OPENAI_API_KEY", "PIN_OPENAI_MODEL", "CONSULTANT_OPENAI_MODEL", "TEXT_OPENAI_MODEL",
				"TEXT_OPENAI_MODE", "TEXT_OPENAI_BATCH_MAX_SIZE", "PIN_OPENAI_MODE", "PIN_OPENAI_QUALITY", "PIN_OPENAI_COMPLEXITY", "PIN_OPENAI_BATCH_MAX_SIZE",
				"OPENAI_BATCH_MAX_RETRIES", "OPENAI_BATCH_RETRY_DELAY", "OPENAI_BATCH_POLL_INTERVAL", "OPENAI_BATCH_STALL_ALERT_MIN")
		}
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	rows := make([]envRow, 0, len(keys))
	for _, key := range keys {
		if !visibleEnvKey(g.ID, key, profileSettings) || googleProfileGroup(g, profileSettings) && key == "GOOGLE_SERVICE_ACCOUNT_PATH" {
			continue
		}
		searchText := key + " " + examples[key]
		if profileSettings && g.ID == "ai" && (key == "TEXT_OPENROUTER_MODEL" || key == "TEXT_OPENAI_MODEL") {
			searchText += " Text Generator Uniqualizer"
		}
		if !strings.Contains(strings.ToLower(searchText), strings.ToLower(filter)) {
			continue
		}
		value, exists := values[key]
		choices := g.Choices[key]
		if profileSettings && g.ID == "google" && key == "GOOGLE_AUTH_MODE" {
			choices = []string{"oauth", "service_account"}
		}
		if profileSettings && g.ID == "ai" {
			if predefined := envfile.AIChoices(key); len(predefined) > 0 {
				choices = predefined
			}
		}
		if g.ID == "telegram" && key == "PINPROFIT_TELEGRAM_TIMEZONE" {
			choices = telegramTimezoneChoices()
			if !exists || value == "" {
				value = "GMT+8"
			}
		}
		asset, file := g.FileAsset(key, value)
		secret := g.Secret(key) || profileSettings && g.ID == "pin_generator" && key == "FAL_KEY"
		// A secret that merely resembles a filename is not a file reference.
		if secret && !secretIsFilePath(key) {
			file = false
		}
		secretFilled := secret && strings.TrimSpace(value) != ""
		label, fileLabel := key, ""
		defaultValue := ""
		if profileSettings && (!exists || value == "") {
			defaultValue = profileDefault(g.ID, key)
		}
		effectiveDefault := defaultValue != ""
		pathOnly := googleProfileGroup(g, profileSettings) && googleCredentialPathKey(key)
		if googleProfileGroup(g, profileSettings) {
			switch key {
			case "GOOGLE_SA_FILE":
				label, fileLabel = "Google Service Account", "Edit Google Service Account"
			case "GOOGLE_OAUTH_TOKEN_PATH":
				label, fileLabel = "Google OAuth Token", "Edit Google OAuth Token"
			}
			if pathOnly {
				secret = true
				if _, ok := g.GoogleAsset(key, value); !ok {
					value = ""
					file = false
				}
			}
		}
		if secret && !file && !pathOnly {
			value = ""
		}
		description := examples[key]
		if g.ID == "telegram" && key == "PINPROFIT_TELEGRAM_TIMEZONE" {
			description = "Timezone for Telegram publishing schedule. Default: GMT+8."
		}
		if profileSettings && g.ID == "pin_generator" && key == "PIN_IMAGE_SIZE" && description == "" {
			description = "Image output size shared by Fal, OpenRouter and OpenAI. Effective default: 1024x1824."
		}
		if profileSettings && g.ID == "ai" && key == "PIN_FAL_MODEL" && description == "" {
			description = "Fal endpoint for Pinterest pin image generation."
		}
		if profileSettings && g.ID == "ai" && key == "PIN_FAL_MODEL" {
			label = "Fal model for Pinterest pins"
			if !strings.Contains(strings.ToLower(description), "fal endpoint") {
				description = strings.TrimSpace(description + " Fal endpoint for Pinterest pin image generation.")
			}
		}
		if profileSettings && g.ID == "ai" && (key == "TEXT_OPENROUTER_MODEL" || key == "TEXT_OPENAI_MODEL") {
			label = "Shared text model for Text Generator and Uniqualizer"
			description = "Model shared by Text Generator and Uniqualizer."
		}
		if profileSettings && g.ID == "ai" {
			switch key {
			case "TEXT_OPENROUTER_MODE":
				description = "Standard runs synchronously. Batch runs asynchronously using the shared batch settings."
			case "PIN_OPENROUTER_MODE":
				label = "Генерация пинов (PIN_OPENROUTER_MODE)"
				description = "Fal использует FAL_KEY. GPT Image использует OPENROUTER_API_KEY. Оба варианта используют референсы профиля."
			case "PIN_OPENROUTER_MODEL":
				label, description = "Модель OpenRouter", "Генерация пинов через OpenRouter Standard."
			case "PIN_FAL_QUALITY", "PIN_OPENROUTER_QUALITY":
				label = "Качество Fal"
				if key == "PIN_OPENROUTER_QUALITY" {
					label = "Качество OpenRouter"
				}
				description = "По умолчанию low. Уровни xhigh и max доступны для GPT Image 2.5 и 2.6."
			case "TEXT_OPENAI_MODE", "PIN_OPENAI_MODE":
				description = "Standard runs synchronously. Flex may wait and Batch runs asynchronously; both offer 50% discount for eligible pricing. Batch sends remaining items immediately."
			case "TEXT_OPENAI_BATCH_MAX_SIZE", "PIN_OPENAI_BATCH_MAX_SIZE":
				description = "Maximum requests per batch (1–50000); remaining items are sent immediately."
			case "PIN_OPENAI_QUALITY":
				label, description = "Качество отрисовки", "Quality affects detail and cost. По умолчанию API omits quality from the request."
			case "PIN_OPENAI_COMPLEXITY":
				label, description = "Сложность композиции", "Complexity affects composition planning and time without a separate charge. По умолчанию API omits complexity from the request."
			case "OPENAI_BATCH_RETRY_DELAY", "OPENAI_BATCH_POLL_INTERVAL":
				description = "Interval in seconds, greater than zero."
			case "OPENAI_BATCH_STALL_ALERT_MIN":
				description = "Stall alert interval in minutes, greater than zero."
			case "OPENAI_BATCH_MAX_RETRIES":
				description = "Maximum retries after the initial request; zero disables retries."
			}
		}
		if pathOnly {
			description = ""
		}
		section := ""
		if profileSettings && g.ID == "ai" {
			section = aiFieldSection(key)
		}
		rows = append(rows, envRow{Key: key, Label: label, Value: value, DefaultValue: defaultValue, Description: description, FileLabel: fileLabel, Section: section,
			Secret: secret, SecretFilled: secretFilled, Exists: exists, File: file, FileUpload: file && asset.Upload(), PathOnly: pathOnly, EffectiveDefault: effectiveDefault, Choices: choices})
	}
	if profileSettings && g.ID == "ai" {
		sectionOrder := map[string]int{"Shared AI settings": 0, "OpenRouter (Fal)": 1, "OpenRouter": 2, "OpenRouter (Images)": 3, "OpenAI": 4, "OpenAI: Text Generator & Uniqualizer": 5, "OpenAI: Pin Generator": 6, "OpenAI: Batch": 7}
		slices.SortStableFunc(rows, func(a, b envRow) int {
			if sectionOrder[a.Section] != sectionOrder[b.Section] {
				return sectionOrder[a.Section] - sectionOrder[b.Section]
			}
			if a.Key == "TEXT_OPENROUTER_MODEL" && b.Key == "TEXT_OPENROUTER_MODE" {
				return -1
			}
			if b.Key == "TEXT_OPENROUTER_MODEL" && a.Key == "TEXT_OPENROUTER_MODE" {
				return 1
			}
			return strings.Compare(a.Key, b.Key)
		})
		previous := ""
		for i := range rows {
			if rows[i].Section == previous {
				rows[i].Section = ""
				continue
			}
			previous = rows[i].Section
		}
	}
	return rows
}

func (h *Handler) envSave(w http.ResponseWriter, r *http.Request) {
	if !h.envAuthorizedPost(w, r) {
		return
	}
	user := h.getCurrentUser(r)
	group, ok := h.Env.Group(r.PostForm.Get("group"))
	if !ok || !h.Auth.CheckUserPermission(user, h.envScope(group.ID), true) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	profileSettings := h.profileSettingsEnabled()
	key := r.PostForm.Get("key")
	if !visibleEnvKey(group.ID, key, profileSettings) || googleProfileGroup(group, profileSettings) && key == "GOOGLE_SERVICE_ACCOUNT_PATH" {
		http.Error(w, "Setting is managed automatically or by a content profile", http.StatusBadRequest)
		return
	}
	if group.ID == "telegram" && key == "PINPROFIT_TELEGRAM_TIMEZONE" && r.PostForm.Get("action") == "save" && !slices.Contains(telegramTimezoneChoices(), r.PostForm.Get("value")) {
		http.Error(w, "Invalid Telegram timezone", http.StatusBadRequest)
		return
	}
	action := r.PostForm.Get("action")
	if googleProfileGroup(group, profileSettings) && key == "GOOGLE_AUTH_MODE" && (action != "save" || !slices.Contains([]string{"oauth", "service_account"}, r.PostForm.Get("value"))) {
		http.Error(w, "Select oauth or service_account", http.StatusBadRequest)
		return
	}
	if action != "save" && action != "delete" {
		http.Error(w, "Unknown action", http.StatusBadRequest)
		return
	}
	// Existing file variables and Google credential paths must remain scoped files.
	snapshot, err := envfile.ReadFile(group.File)
	if err != nil {
		http.Error(w, "Cannot read settings", http.StatusBadRequest)
		return
	}
	_, wasFile := group.FileAsset(key, snapshot.Doc.Values[key])
	if group.Secret(key) && !secretIsFilePath(key) {
		wasFile = false
	}
	googleFile := googleProfileGroup(group, profileSettings) && googleCredentialPathKey(key)
	if googleFile || wasFile && action == "save" {
		value := r.PostForm.Get("value")
		asset, valid := group.FileAsset(key, value)
		if googleFile {
			asset, valid = group.GoogleAsset(key, value)
		}
		if action != "save" || !valid {
			http.Error(w, "Enter a valid managed file path", http.StatusBadRequest)
			return
		}
		if googleFile {
			other := "GOOGLE_SA_FILE"
			if key == other {
				other = "GOOGLE_OAUTH_TOKEN_PATH"
			}
			otherValue := snapshot.Doc.Values[other]
			if otherValue == "" {
				otherValue = "/app/google/service_account.json"
				if other == "GOOGLE_OAUTH_TOKEN_PATH" {
					otherValue = "/app/google/token.json"
				}
			}
			if otherAsset, ok := group.GoogleAsset(other, otherValue); ok && asset.Path == otherAsset.Path {
				http.Error(w, "Google credential files must have different paths", http.StatusBadRequest)
				return
			}
		}
	}
	if err := h.Env.Save(group.ID, r.PostForm.Get("version"), key,
		r.PostForm.Get("value"), action == "delete"); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, envfile.ErrVersion) {
			status = http.StatusConflict
		}
		h.renderEnv(w, r, status, err.Error())
		return
	}
	http.Redirect(w, r, h.url("/"), http.StatusSeeOther)
}

func telegramTimezoneChoices() []string {
	choices := make([]string, 0, 27)
	for offset := -12; offset <= 14; offset++ {
		choices = append(choices, "GMT"+signedOffset(offset))
	}
	return choices
}

func signedOffset(offset int) string {
	if offset >= 0 {
		return "+" + strconv.Itoa(offset)
	}
	return strconv.Itoa(offset)
}

func (h *Handler) envApply(w http.ResponseWriter, r *http.Request) {
	if !h.envAuthorizedPost(w, r) {
		return
	}
	user := h.getCurrentUser(r)
	rollback := r.PostForm.Get("action") == "rollback"
	var versions map[string]string
	if err := json.Unmarshal([]byte(r.PostForm.Get("versions")), &versions); err != nil {
		http.Error(w, "Reload to confirm the current versions.", http.StatusBadRequest)
		return
	}
	for _, g := range h.Env.Groups {
		if _, pending := versions[g.ID]; (pending || rollback && len(versions) == 0) &&
			!h.Auth.CheckUserPermission(user, h.envScope(g.ID), true) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
	}
	result, err := h.Env.Apply(r.Context(), rollback, versions)
	if err != nil {
		h.renderEnv(w, r, http.StatusConflict, err.Error())
		return
	}
	if !result.OK {
		h.renderEnv(w, r, http.StatusBadGateway, result.Message)
		return
	}
	h.renderEnv(w, r, http.StatusOK, result.Message)
}
