package web

import (
	"io"
	"net/http"
	"strings"

	"github.com/umputun/stash/app/envfile"
)

type envFilePage struct {
	BaseURL string
	Group   string
	CSRF    string
	Asset   envfile.Asset
	File    envfile.AssetSnapshot
	Saved   bool
}

func (h *Handler) editableFile(w http.ResponseWriter, r *http.Request) (envfile.Asset, bool) {
	w.Header().Set("Cache-Control", "no-store")
	group, ok := h.Env.Group(r.PathValue("group"))
	if !ok {
		http.NotFound(w, r)
		return envfile.Asset{}, false
	}
	if !h.Auth.CheckUserPermission(h.getCurrentUser(r), h.envScope(group.ID), true) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return envfile.Asset{}, false
	}
	snapshot, err := envfile.ReadFile(group.File)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return envfile.Asset{}, false
	}
	key := r.PathValue("key")
	asset, ok := group.FileAsset(key, snapshot.Doc.Values[key])
	if !ok {
		http.NotFound(w, r)
		return envfile.Asset{}, false
	}
	return asset, true
}

func (h *Handler) envFileOpen(w http.ResponseWriter, r *http.Request) {
	asset, ok := h.editableFile(w, r)
	if !ok {
		return
	}
	result := h.Env.ManagedFile(r.Context(), envfile.AssetRequest{Group: r.PathValue("group"), Key: asset.Key})
	if !result.OK || result.Asset == nil {
		http.Error(w, result.Message, http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = h.tmpl.ExecuteTemplate(w, "env_file.html", envFilePage{
		BaseURL: h.BaseURL, Group: r.PathValue("group"), CSRF: h.envToken(r), Asset: asset, File: *result.Asset,
		Saved: r.URL.Query().Get("saved") == "1",
	})
}

func (h *Handler) envFileSave(w http.ResponseWriter, r *http.Request) {
	asset, ok := h.editableFile(w, r)
	if !ok {
		return
	}
	limit := asset.Limit()
	if asset.Upload() {
		r.Body = http.MaxBytesReader(w, r.Body, limit+4096)
		if err := r.ParseMultipartForm(limit + 4096); err != nil {
			http.Error(w, "Invalid or oversized upload", http.StatusBadRequest)
			return
		}
		defer r.MultipartForm.RemoveAll()
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, 3*limit+4096)
	}
	if !h.envAuthorizedPost(w, r) {
		return
	}
	data := []byte(strings.ReplaceAll(r.PostForm.Get("content"), "\r\n", "\n"))
	if asset.Upload() {
		file, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "Choose a file", http.StatusBadRequest)
			return
		}
		defer file.Close()
		data, err = io.ReadAll(io.LimitReader(file, limit+1))
		if err != nil || int64(len(data)) > limit {
			http.Error(w, "Invalid or oversized upload", http.StatusBadRequest)
			return
		}
	} else if !r.PostForm.Has("content") || int64(len(data)) > limit {
		http.Error(w, "Missing or oversized file content", http.StatusBadRequest)
		return
	}
	result := h.Env.ManagedFile(r.Context(), envfile.AssetRequest{
		Group: r.PathValue("group"), Key: asset.Key, Save: true, Version: r.PostForm.Get("version"), Data: data,
	})
	if !result.OK {
		http.Error(w, result.Message, http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, h.url("/web/env/files/"+r.PathValue("group")+"/"+asset.Key)+"?saved=1", http.StatusSeeOther)
}
