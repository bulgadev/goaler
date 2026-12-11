package web

import (
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"goaler/internal/store"
	"goaler/internal/web/views"
)

func (h *handler) routesDocs(mux *http.ServeMux) {
	mux.HandleFunc("GET /docs", h.docsPage)
	mux.HandleFunc("GET /docs/{id}", h.docPage)
	mux.HandleFunc("GET /docs/{id}/editor", h.docEditor)
	mux.HandleFunc("POST /docs", h.createDoc)
	mux.HandleFunc("PUT /docs/{id}", h.updateDoc)
	mux.HandleFunc("POST /docs/{id}/move", h.moveDoc)
	mux.HandleFunc("GET /docs/{id}/export.md", h.exportDocMD)
	mux.HandleFunc("DELETE /docs/{id}", h.deleteDoc)

	mux.HandleFunc("POST /folders", h.createFolder)
	mux.HandleFunc("PUT /folders/{id}", h.renameFolder)
	mux.HandleFunc("POST /folders/{id}/move", h.moveFolder)
	mux.HandleFunc("DELETE /folders/{id}", h.deleteFolder)
}

func optionalID(r *http.Request, field string) (*int64, error) {
	raw := strings.TrimSpace(r.FormValue(field))
	if raw == "" || raw == "0" {
		return nil, nil
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return nil, store.ErrInvalidParent
	}
	return &id, nil
}

func activeDocIDFromRequest(r *http.Request) int64 {
	raw := strings.TrimSpace(r.FormValue("active_doc_id"))
	if raw == "" {
		return 0
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

func (h *handler) loadTree(r *http.Request) ([]*store.FolderNode, []*store.Doc, []store.FolderOption, []*store.Doc, error) {
	us := h.userStore(r)
	folders, err := us.Folders()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	docs, err := us.Docs()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	roots, rootDocs := store.BuildFolderTree(folders, docs)
	opts := store.FlattenFolders(roots)
	return roots, rootDocs, opts, docs, nil
}

func (h *handler) renderTree(w http.ResponseWriter, r *http.Request, activeDocID int64) {
	roots, rootDocs, opts, docs, err := h.loadTree(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	var active *store.Doc
	if activeDocID > 0 {
		for _, d := range docs {
			if d.ID == activeDocID {
				active = d
				break
			}
		}
	}
	if active != nil {
		render(w, r, views.DocTree(roots, rootDocs, active.ID), views.DocFolderSelect(active, opts, true))
		return
	}
	render(w, r, views.DocTree(roots, rootDocs, 0))
}

func (h *handler) renderDocsPage(w http.ResponseWriter, r *http.Request, selectedID int64) {
	pts, err := h.userStore(r).Points()
	if err != nil {
		fail(w, r, err)
		return
	}
	roots, rootDocs, opts, docs, err := h.loadTree(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	var active *store.Doc
	if selectedID > 0 {
		for _, d := range docs {
			if d.ID == selectedID {
				active = d
				break
			}
		}
	}
	if active == nil && len(docs) > 0 {
		active = docs[0]
	}
	render(w, r, views.DocsPage(pts, roots, rootDocs, opts, active, isDesktopRequest(r), selectedID > 0))
}

func (h *handler) docsPage(w http.ResponseWriter, r *http.Request) {
	h.renderDocsPage(w, r, 0)
}

// docPage renders the workspace with doc {id} open. Unknown or foreign IDs
// redirect to /docs instead of showing another doc under the wrong URL.
func (h *handler) docPage(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		_, err = h.userStore(r).Doc(id)
	}
	if errors.Is(err, store.ErrNotFound) {
		http.Redirect(w, r, "/docs", http.StatusSeeOther)
		return
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	h.renderDocsPage(w, r, id)
}

func (h *handler) docEditor(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	us := h.userStore(r)
	d, err := us.Doc(id)
	if err != nil {
		fail(w, r, err)
		return
	}
	folders, err := us.Folders()
	if err != nil {
		fail(w, r, err)
		return
	}
	roots, _ := store.BuildFolderTree(folders, nil)
	opts := store.FlattenFolders(roots)
	render(w, r, views.DocPane(d, opts, false))
}

func (h *handler) createDoc(w http.ResponseWriter, r *http.Request) {
	title := strings.TrimSpace(r.FormValue("title"))
	content := r.FormValue("content")
	folderID, err := optionalID(r, "folder_id")
	if err != nil {
		http.Error(w, "invalid folder", http.StatusBadRequest)
		return
	}
	d, err := h.userStore(r).CreateDocInFolder(title, content, folderID)
	if err != nil {
		if errors.Is(err, store.ErrInvalidParent) {
			http.Error(w, "invalid folder", http.StatusBadRequest)
			return
		}
		fail(w, r, err)
		return
	}
	roots, rootDocs, opts, _, err := h.loadTree(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	w.Header().Set("HX-Push-Url", fmt.Sprintf("/docs/%d", d.ID))
	render(w, r, views.DocsWorkspace(roots, rootDocs, opts, d, true, true))
}

func (h *handler) updateDoc(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	title := strings.TrimSpace(r.FormValue("title"))
	content := r.FormValue("content")
	us := h.userStore(r)
	var d *store.Doc
	// With a version, only save over what this page loaded (409 otherwise);
	// without one, overwrite (the user chose to keep their copy).
	if base, err := strconv.ParseInt(r.FormValue("version"), 10, 64); err == nil {
		d, err = us.UpdateDocIfVersion(id, title, content, base)
		if errors.Is(err, store.ErrConflict) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if err != nil {
			fail(w, r, err)
			return
		}
	} else if d, err = us.UpdateDoc(id, title, content); err != nil {
		fail(w, r, err)
		return
	}
	w.Header().Set("X-Doc-Version", strconv.FormatInt(d.Version, 10))
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) moveDoc(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	folderID, err := optionalID(r, "folder_id")
	if err != nil {
		http.Error(w, "invalid folder", http.StatusBadRequest)
		return
	}
	if _, err := h.userStore(r).MoveDoc(id, folderID); err != nil {
		if errors.Is(err, store.ErrInvalidParent) {
			http.Error(w, "invalid folder", http.StatusBadRequest)
			return
		}
		fail(w, r, err)
		return
	}
	activeID := activeDocIDFromRequest(r)
	if activeID == 0 {
		activeID = id
	}
	h.renderTree(w, r, activeID)
}

func (h *handler) exportDocMD(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	d, err := h.userStore(r).Doc(id)
	if err != nil {
		fail(w, r, err)
		return
	}
	md := store.HTMLToMarkdown(d.Title, d.Content)
	filename := store.DocFilename(d.Title)
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	_, _ = w.Write([]byte(md))
}

func (h *handler) deleteDoc(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := h.userStore(r).DeleteDoc(id); err != nil {
		fail(w, r, err)
		return
	}
	roots, rootDocs, opts, docs, err := h.loadTree(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	// Same view as GET /docs: phones go back to the list, wider screens
	// open the most recent note.
	var active *store.Doc
	if len(docs) > 0 {
		active = docs[0]
	}
	w.Header().Set("HX-Push-Url", "/docs")
	render(w, r, views.DocsWorkspace(roots, rootDocs, opts, active, false, false))
}

// ---- folders ----

func (h *handler) createFolder(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		http.Error(w, "folder name required", http.StatusBadRequest)
		return
	}
	parentID, err := optionalID(r, "parent_id")
	if err != nil {
		http.Error(w, "invalid parent folder", http.StatusBadRequest)
		return
	}
	if _, err := h.userStore(r).CreateFolder(name, parentID); err != nil {
		if errors.Is(err, store.ErrInvalidParent) {
			http.Error(w, "invalid parent folder", http.StatusBadRequest)
			return
		}
		fail(w, r, err)
		return
	}
	h.renderTree(w, r, activeDocIDFromRequest(r))
}

func (h *handler) renameFolder(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		http.Error(w, "folder name required", http.StatusBadRequest)
		return
	}
	if _, err := h.userStore(r).RenameFolder(id, name); err != nil {
		fail(w, r, err)
		return
	}
	h.renderTree(w, r, activeDocIDFromRequest(r))
}

func (h *handler) moveFolder(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	parentID, err := optionalID(r, "parent_id")
	if err != nil {
		http.Error(w, "invalid parent folder", http.StatusBadRequest)
		return
	}
	if _, err := h.userStore(r).MoveFolder(id, parentID); err != nil {
		if errors.Is(err, store.ErrInvalidParent) {
			http.Error(w, "invalid parent folder", http.StatusBadRequest)
			return
		}
		fail(w, r, err)
		return
	}
	h.renderTree(w, r, activeDocIDFromRequest(r))
}

func (h *handler) deleteFolder(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := h.userStore(r).DeleteFolder(id); err != nil {
		fail(w, r, err)
		return
	}
	h.renderTree(w, r, activeDocIDFromRequest(r))
}
