package fakedocker

import (
	"archive/tar"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"testing/fstest"
)

func (e *Engine) archiveLocked(w http.ResponseWriter, r *http.Request, c *Container) {
	name := path.Clean(r.URL.Query().Get("path"))
	files := fstest.MapFS{}
	for key, data := range c.Files {
		if key != name && !strings.HasPrefix(key, strings.TrimSuffix(name, "/")+"/") {
			continue
		}
		file := &fstest.MapFile{Mode: 0600, Data: []byte(data)}
		if target, link := strings.CutPrefix(data, "->"); link {
			file.Mode = fs.ModeSymlink | 0777
			file.Data = []byte(strings.TrimSpace(target))
		}
		files[strings.TrimPrefix(key, "/")] = file
	}
	mounts := slices.Clone(c.Mounts)
	e.mu.Unlock()
	var source fs.FS = files
	rel := strings.TrimPrefix(name, "/")
	if len(files) == 0 {
		var target, host string
		for _, m := range mounts {
			if m.Type == "bind" && len(m.Destination) > len(target) && (name == m.Destination || strings.HasPrefix(name, strings.TrimSuffix(m.Destination, "/")+"/")) {
				target, host = m.Destination, m.Source
			}
		}
		if host == "" {
			fail(w, 404)
			return
		}
		root, err := os.OpenRoot(host)
		if err != nil {
			fail(w, 404)
			return
		}
		defer root.Close()
		source = root.FS()
		rel = strings.TrimPrefix(strings.TrimPrefix(name, target), "/")
	}
	if rel == "" {
		rel = "."
	}
	rootInfo, err := fs.Lstat(source, rel)
	if err != nil {
		fail(w, 404)
		return
	}
	e.mu.Lock()
	e.emitLocked("archive-path", c.ID, "path", name)
	e.mu.Unlock()
	w.Header().Set("Content-Type", "application/x-tar")
	tw := tar.NewWriter(w)
	defer tw.Close()
	var writeEntry func(string, fs.FileInfo) error
	writeEntry = func(file string, info fs.FileInfo) error {
		link := ""
		if info.Mode()&fs.ModeSymlink != 0 {
			var err error
			link, err = fs.ReadLink(source, file)
			if err != nil {
				return err
			}
		}
		header, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		header.Name = path.Join(path.Base(name), strings.TrimPrefix(strings.TrimPrefix(file, rel), "/"))
		if err := tw.WriteHeader(header); err != nil {
			return err
		}
		if info.IsDir() {
			children, err := fs.ReadDir(source, file)
			if err != nil {
				return err
			}
			for _, child := range children {
				entry, err := child.Info()
				if err != nil {
					return err
				}
				if err := writeEntry(path.Join(file, child.Name()), entry); err != nil {
					return err
				}
			}
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := source.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	}
	writeEntry(rel, rootInfo)
}
