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
	Key, Value, Description string
	Exists, Secret, File    bool
	Choices                 []string
}

type envGroup struct {
	envfile.Group
	Rows            []envRow
	Version         string
	Error           string
	Write           bool
	Pending         bool
	ProfileSettings bool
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
	profileGroup, profileSettings := h.Env.Group("text_generator")
	profileSettings = profileSettings && profileGroup.ProfileRoot != ""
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
			ProfileSettings: profileSettings && isProfileSettingsGroup(g.ID)}
		snap, err := envfile.ReadFile(g.File)
		if err != nil {
			display.Error = err.Error()
		} else {
			display.Version = envfile.Digest(snap.Data)
			display.Rows = makeEnvRows(g, snap.Doc.Values, page.Query, profileSettings)
		}
		page.Groups = append(page.Groups, display)
		if dirty {
			page.PendingGroups = append(page.PendingGroups, g.Label)
			page.Affected = append(page.Affected, g.Services...)
		}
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

var profileSettingKeys = map[string][]string{
	"text_generator": {"TEXT_GEN_MODEL"},
	"pin_generator":  {"FAL_KEY", "PIN_OPENAI_MODEL", "PIN_OPENAI_SIZE"},
	"uniqualizer":    {"UNIQ_MODEL", "UNIQ_MIN_SOURCE_ROW"},
	"publisher":      {"PUBLISHER_MAX_PARALLEL", "PUBLISHER_PINS_PER_ACCOUNT_PER_RUN", "AUDIENCE_TZ_OFFSET_HOURS"},
	"warmer":         {"WARMER_MAX_PARALLEL", "WARMER_SESSION_DURATION_MIN", "WARMER_SESSIONS_PER_DAY", "WARMER_WARMUP_DAYS", "WARMER_MAX_FOLLOWS_TOTAL"},
	"analytics":      {"ANALYTICS_STATS_SHEET_ID", "ANALYTICS_STATS_SHEET_NAME"},
}

func isProfileSettingsGroup(id string) bool {
	_, ok := profileSettingKeys[id]
	return ok
}

func visibleEnvKey(group, key string, profileSettings bool) bool {
	if !profileSettings {
		return true
	}
	if group == "telegram" && key == "PINPROFIT_TELEGRAM_TOPICS" {
		return false
	}
	if keys, ok := profileSettingKeys[group]; ok {
		return slices.Contains(keys, key)
	}
	return true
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
	if profileSettings {
		keys = append(keys, profileSettingKeys[g.ID]...)
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	rows := make([]envRow, 0, len(keys))
	for _, key := range keys {
		if !visibleEnvKey(g.ID, key, profileSettings) {
			continue
		}
		if !strings.Contains(strings.ToLower(key+" "+examples[key]), strings.ToLower(filter)) {
			continue
		}
		value, exists := values[key]
		_, file := g.FileAsset(key, value)
		secret := g.Secret(key)
		if secret {
			value = ""
		}
		rows = append(rows, envRow{Key: key, Value: value, Description: examples[key], Secret: secret, Exists: exists, File: file, Choices: g.Choices[key]})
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
	profileGroup, profileSettings := h.Env.Group("text_generator")
	profileSettings = profileSettings && profileGroup.ProfileRoot != ""
	if !visibleEnvKey(group.ID, r.PostForm.Get("key"), profileSettings) {
		http.Error(w, "Setting is managed automatically or by a content profile", http.StatusBadRequest)
		return
	}
	action := r.PostForm.Get("action")
	if action != "save" && action != "delete" {
		http.Error(w, "Unknown action", http.StatusBadRequest)
		return
	}
	if err := h.Env.Save(group.ID, r.PostForm.Get("version"), r.PostForm.Get("key"),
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
