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
	if googleProfileGroup(group, h.profileSettingsEnabled()) && r.PathValue("key") == "GOOGLE_SERVICE_ACCOUNT_PATH" {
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
		http.Error(w, "Managed file unavailable or could not be saved", http.StatusBadRequest)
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
	data, ok := h.parseAssetPost(w, r, asset.Upload(), asset.Limit(), false)
	if !ok {
		return
	}
	result := h.Env.ManagedFile(r.Context(), envfile.AssetRequest{
		Group: r.PathValue("group"), Key: asset.Key, Save: true, Version: r.PostForm.Get("version"), Data: data,
	})
	if !result.OK {
		http.Error(w, "Managed file unavailable or could not be saved", http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, h.url("/web/env/files/"+r.PathValue("group")+"/"+asset.Key)+"?saved=1", http.StatusSeeOther)
}

func (h *Handler) parseAssetPost(w http.ResponseWriter, r *http.Request, upload bool, limit int64, profile bool) ([]byte, bool) {
	bodyLimit := 3*limit + 4096
	if upload && !profile {
		bodyLimit = limit + 4096
	}
	r.Body = http.MaxBytesReader(w, r.Body, bodyLimit)
	if upload {
		if err := r.ParseMultipartForm(limit + 4096); err != nil {
			message := "Invalid or oversized upload"
			if profile {
				message = "Invalid upload"
			}
			http.Error(w, message, http.StatusBadRequest)
			return nil, false
		}
		defer r.MultipartForm.RemoveAll()
	}
	if !h.envAuthorizedPost(w, r) {
		return nil, false
	}
	data := []byte(strings.ReplaceAll(r.PostForm.Get("content"), "\r\n", "\n"))
	if upload {
		file, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "Choose a file", http.StatusBadRequest)
			return nil, false
		}
		defer file.Close()
		data, err = io.ReadAll(io.LimitReader(file, limit+1))
		if err != nil {
			message := "Invalid or oversized upload"
			if profile {
				message = "Cannot read file"
			}
			http.Error(w, message, http.StatusBadRequest)
			return nil, false
		}
	} else if !r.PostForm.Has("content") {
		message := "Missing or oversized file content"
		if profile {
			message = "Missing content"
		}
		http.Error(w, message, http.StatusBadRequest)
		return nil, false
	}
	if int64(len(data)) > limit {
		message := "Missing or oversized file content"
		if upload {
			message = "Invalid or oversized upload"
		}
		if profile {
			message = "File too large"
		}
		http.Error(w, message, http.StatusBadRequest)
		return nil, false
	}
	return data, true
}
