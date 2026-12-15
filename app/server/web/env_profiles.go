package web

import (
	"io"
	"net/http"
	"strings"

	"github.com/umputun/stash/app/envfile"
)

type profilePage struct {
	BaseURL, Group, CSRF, ID, Field string
	Profiles                        []envfile.ProfileEntry
	Asset                           envfile.AssetSnapshot
	Upload, Saved                   bool
}

func (h *Handler) profileGroup(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	g, ok := h.Env.Group(r.PathValue("group"))
	if !ok || g.ProfileRoot == "" {
		http.NotFound(w, r)
		return false
	}
	if !h.Auth.CheckUserPermission(h.getCurrentUser(r), h.envScope(g.ID), true) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return false
	}
	return true
}
func (h *Handler) profilesList(w http.ResponseWriter, r *http.Request) {
	if !h.profileGroup(w, r) {
		return
	}
	res := h.Env.Profiles(r.Context(), envfile.ProfileRequest{Group: r.PathValue("group"), Action: "list"})
	if !res.OK || res.Profile == nil {
		http.Error(w, res.Message, 400)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = h.tmpl.ExecuteTemplate(w, "env_profiles.html", profilePage{BaseURL: h.BaseURL, Group: r.PathValue("group"), CSRF: h.envToken(r), Profiles: res.Profile.Profiles})
}
func (h *Handler) profilesCreate(w http.ResponseWriter, r *http.Request) {
	if !h.profileGroup(w, r) || !h.envAuthorizedPost(w, r) {
		return
	}
	res := h.Env.Profiles(r.Context(), envfile.ProfileRequest{Group: r.PathValue("group"), ID: r.PostForm.Get("id"), Action: "create"})
	if !res.OK {
		http.Error(w, res.Message, 400)
		return
	}
	http.Redirect(w, r, h.url("/web/env/profiles/"+r.PathValue("group")), http.StatusSeeOther)
}
func (h *Handler) profileOpen(w http.ResponseWriter, r *http.Request) {
	if !h.profileGroup(w, r) {
		return
	}
	group, id, field := r.PathValue("group"), r.PathValue("id"), r.PathValue("field")
	res := h.Env.Profiles(r.Context(), envfile.ProfileRequest{Group: group, ID: id, Field: field, Action: "read"})
	if !res.OK || res.Profile == nil || res.Profile.Asset == nil {
		http.Error(w, res.Message, 400)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = h.tmpl.ExecuteTemplate(w, "env_profile_file.html", profilePage{BaseURL: h.BaseURL, Group: group, ID: id, Field: field, CSRF: h.envToken(r), Asset: *res.Profile.Asset, Upload: strings.HasPrefix(field, "ref"), Saved: r.URL.Query().Get("saved") == "1"})
}
func (h *Handler) profileSave(w http.ResponseWriter, r *http.Request) {
	if !h.profileGroup(w, r) {
		return
	}
	group, id, field := r.PathValue("group"), r.PathValue("id"), r.PathValue("field")
	upload := strings.HasPrefix(field, "ref")
	limit := int64(1 << 20)
	if upload {
		limit = envfile.ImageLimit
	}
	r.Body = http.MaxBytesReader(w, r.Body, 3*limit+4096)
	if upload {
		if err := r.ParseMultipartForm(limit + 4096); err != nil {
			http.Error(w, "Invalid upload", 400)
			return
		}
		defer r.MultipartForm.RemoveAll()
	}
	if !h.envAuthorizedPost(w, r) {
		return
	}
	data := []byte(strings.ReplaceAll(r.PostForm.Get("content"), "\r\n", "\n"))
	if upload {
		file, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "Choose a file", 400)
			return
		}
		defer file.Close()
		data, err = io.ReadAll(io.LimitReader(file, limit+1))
		if err != nil {
			http.Error(w, "Cannot read file", 400)
			return
		}
	} else if !r.PostForm.Has("content") {
		http.Error(w, "Missing content", 400)
		return
	}
	if int64(len(data)) > limit {
		http.Error(w, "File too large", 400)
		return
	}
	res := h.Env.Profiles(r.Context(), envfile.ProfileRequest{Group: group, ID: id, Field: field, Action: "save", Version: r.PostForm.Get("version"), Data: data})
	if !res.OK {
		http.Error(w, res.Message, 400)
		return
	}
	http.Redirect(w, r, h.url("/web/env/profiles/"+group+"/"+id+"/"+field)+"?saved=1", http.StatusSeeOther)
}
