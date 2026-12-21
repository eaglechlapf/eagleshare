package main

import (
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Folders only exist in EagleShare. On the disk all files stay side by side,
// so sorting them never moves anything and cannot break a link.

const (
	maxFolderName = 80
	maxQuery      = 100
)

var errNameTaken = errors.New("name already taken")

func (s *state) folder(id string) (folder, bool) {
	for _, f := range s.Folders {
		if f.ID == id {
			return f, true
		}
	}
	return folder{}, false
}

// addFolder expects a name from cleanFolderName.
func (s *state) addFolder(name string) (folder, error) {
	if s.folderNameTaken(name, "") {
		return folder{}, errNameTaken
	}
	f := folder{ID: randomID(), Name: name, CreatedAt: time.Now().UTC()}
	s.Folders = append(s.Folders, f)
	return f, nil
}

func (s *state) folderNameTaken(name, exceptID string) bool {
	for _, f := range s.Folders {
		if f.ID != exceptID && searchKey(f.Name) == searchKey(name) {
			return true
		}
	}
	return false
}

func cleanFolderName(raw string) (string, bool) {
	name := strings.TrimSpace(strings.Map(func(r rune) rune {
		if isInvisible(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(raw, "")))
	return name, name != "" && utf8.RuneCountInString(name) <= maxFolderName
}

func (a *app) handleFolderCreate(w http.ResponseWriter, r *http.Request) {
	name, ok := readFolderName(w, r)
	if !ok {
		return
	}
	var f folder
	err := a.store.update(func(s *state) (err error) {
		f, err = s.addFolder(name)
		return err
	})
	if err != nil {
		writeFolderError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, f)
}

func (a *app) handleFolderRename(w http.ResponseWriter, r *http.Request) {
	name, ok := readFolderName(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	err := a.store.update(func(s *state) error {
		if s.folderNameTaken(name, id) {
			return errNameTaken
		}
		for i := range s.Folders {
			if s.Folders[i].ID == id {
				s.Folders[i].Name = name
				return nil
			}
		}
		return errNotFound
	})
	if err != nil {
		writeFolderError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleFolderDelete keeps the files, they just have no folder afterwards.
func (a *app) handleFolderDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := a.store.update(func(s *state) error {
		for i := range s.Folders {
			if s.Folders[i].ID == id {
				s.Folders = append(s.Folders[:i], s.Folders[i+1:]...)
				for j := range s.Files {
					if s.Files[j].FolderID == id {
						s.Files[j].FolderID = ""
					}
				}
				return nil
			}
		}
		return errNotFound
	})
	if err != nil {
		writeFolderError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleFilesMove sorts files into a folder, which it can create on the way.
// Publishing has to be asked for explicitly; moving alone never publishes.
func (a *app) handleFilesMove(w http.ResponseWriter, r *http.Request) {
	var in struct {
		FileIDs   []string `json:"fileIds"`
		FolderID  string   `json:"folderId"` // empty: no folder
		NewFolder *string  `json:"newFolder"`
		Publish   bool     `json:"publish"`
	}
	if !readJSON(w, r, listBody, &in) {
		return
	}
	var newName string
	if in.NewFolder != nil {
		var ok bool
		if newName, ok = cleanFolderName(*in.NewFolder); !ok {
			writeBadFolderName(w)
			return
		}
	}
	move := map[string]bool{}
	for _, id := range in.FileIDs {
		move[id] = true
	}
	target := in.FolderID
	err := a.store.update(func(s *state) error {
		if newName != "" {
			f, err := s.addFolder(newName)
			if err != nil {
				return err
			}
			target = f.ID
		} else if target != "" {
			if _, ok := s.folder(target); !ok {
				return errNotFound
			}
		}
		for i := range s.Files {
			if move[s.Files[i].ID] {
				s.Files[i].FolderID = target
				s.Files[i].Public = s.Files[i].Public || in.Publish
			}
		}
		return nil
	})
	if err != nil {
		writeFolderError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"folderId": target})
}

func readFolderName(w http.ResponseWriter, r *http.Request) (string, bool) {
	var in struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, smallBody, &in) {
		return "", false
	}
	name, ok := cleanFolderName(in.Name)
	if !ok {
		writeBadFolderName(w)
	}
	return name, ok
}

func writeBadFolderName(w http.ResponseWriter) {
	writeError(w, http.StatusBadRequest, "A folder needs a name of up to 80 characters.")
}

func writeFolderError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNameTaken):
		writeError(w, http.StatusConflict, "There is already a folder with this name.")
	case errors.Is(err, errNotFound):
		writeError(w, http.StatusNotFound, "This folder no longer exists.")
	default:
		writeDiskError(w, err)
	}
}

// --- Public pages ----------------------------------------------------------

type publicFolder struct {
	ID    string
	Name  string
	Count int
}

type publicPage struct {
	Folder  *publicFolder // set on the page of a folder
	Query   string        // set on the search results
	Folders []publicFolder
	Files   []fileView
}

// publicFiles returns the published files that match and still exist. All
// public pages get their files here and nowhere else, so none of them can show
// a file that is only shared by link.
func (a *app) publicFiles(s *state, match func(file) bool) []fileView {
	var files []fileView
	for _, f := range s.Files {
		if f.Public && match(f) {
			if v := a.fileView(f); !v.Missing {
				files = append(files, v)
			}
		}
	}
	newestFirst(files)
	return files
}

func (a *app) handleHome(w http.ResponseWriter, r *http.Request) {
	s := a.store.snapshot()
	if query := strings.TrimSpace(r.URL.Query().Get("q")); query != "" {
		a.renderSearch(w, r, s, query)
		return
	}
	var page publicPage
	counts := map[string]int{}
	for _, f := range a.publicFiles(s, func(file) bool { return true }) {
		if f.FolderID == "" {
			page.Files = append(page.Files, f)
		} else {
			counts[f.FolderID]++
		}
	}
	// A folder without public files stays invisible, its name included.
	for _, f := range s.Folders {
		if n := counts[f.ID]; n > 0 {
			page.Folders = append(page.Folders, publicFolder{f.ID, f.Name, n})
		}
	}
	sort.Slice(page.Folders, func(i, j int) bool {
		return searchKey(page.Folders[i].Name) < searchKey(page.Folders[j].Name)
	})
	a.render(w, r, http.StatusOK, "home.html", page)
}

func (a *app) handlePublicFolder(w http.ResponseWriter, r *http.Request) {
	s := a.store.snapshot()
	folder, ok := s.folder(r.PathValue("folder"))
	files := a.publicFiles(s, func(f file) bool { return ok && f.FolderID == folder.ID })
	if len(files) == 0 {
		a.renderUnavailable(w, r)
		return
	}
	a.render(w, r, http.StatusOK, "home.html", publicPage{Folder: &publicFolder{folder.ID, folder.Name, len(files)}, Files: files})
}

// renderSearch finds files whose name or folder contains every word.
func (a *app) renderSearch(w http.ResponseWriter, r *http.Request, s *state, query string) {
	query = strings.ToValidUTF8(query, "")
	if runes := []rune(query); len(runes) > maxQuery {
		query = string(runes[:maxQuery])
	}
	folders := map[string]string{}
	for _, f := range s.Folders {
		folders[f.ID] = f.Name
	}
	words := strings.Fields(searchKey(query))
	files := a.publicFiles(s, func(f file) bool {
		text := searchKey(f.Name + "\n" + folders[f.FolderID])
		for _, word := range words {
			if !strings.Contains(text, word) {
				return false
			}
		}
		return true
	})
	for i := range files {
		files[i].Folder = folders[files[i].FolderID]
	}
	a.render(w, r, http.StatusOK, "home.html", publicPage{Query: query, Files: files})
}

// macOS writes "ä" as "a" plus a separate accent. Dropping the separate accents
// and mapping the composed letters makes both spellings match, and lets people
// type "u" for "ü".
var plainLetters = strings.NewReplacer(
	"ä", "a", "á", "a", "à", "a", "â", "a", "ã", "a", "å", "a", "ç", "c", "é", "e", "è", "e", "ê", "e", "ë", "e",
	"í", "i", "ì", "i", "î", "i", "ï", "i", "ñ", "n", "ö", "o", "ó", "o", "ò", "o", "ô", "o", "õ", "o",
	"ü", "u", "ú", "u", "ù", "u", "û", "u", "š", "s", "ž", "z", "č", "c", "ć", "c", "ß", "ss",
)

func searchKey(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
	return plainLetters.Replace(s)
}
