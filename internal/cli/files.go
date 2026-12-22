package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Crunging/Ludock/internal/api"
	"github.com/Crunging/Ludock/internal/files"
	"github.com/Crunging/Ludock/internal/helper"
)

func (c *command) files() (object, error) {
	server, err := c.lookup(c.args[0], c.name != "files list")
	if err != nil {
		return nil, err
	}
	id := field(server, "id")
	base := "/files/" + api.Segment(id)
	q := c.fields("root", "path", "sort", "limit")
	if c.name == "files list" {
		if c.flags.Has("search") {
			q.Set("q", c.flags.Get("search"))
		}
		return c.get(base, q)
	}
	detail := server
	roots, _ := detail["folders"].([]any)
	root := q.Get("root")
	if len(roots) == 0 {
		return nil, errors.New("no accessible data folders on this server")
	}
	if root == "" && len(roots) > 1 {
		return nil, usage("choose --root ID from ludock files list")
	}
	found := false
	for _, v := range roots {
		r, _ := v.(object)
		if root == "" || root == field(r, "id") {
			root = field(r, "id")
			found = true
			break
		}
	}
	if !found {
		return nil, errors.New("data folder not found")
	}
	q.Set("root", root)
	q.Set("bindingRevision", field(detail, "bindingRevision"))
	if c.name == "files upload" {
		return c.upload(base, q)
	}
	args := c.args[1:]
	switch c.name {
	case "files archive", "files move":
		args = args[1:]
	case "files delete":
	default:
		args = args[:1]
	}
	var folder string
	var names []string
	for i, raw := range args {
		name, err := files.NormalizeRelativePath(raw)
		if err != nil || name == "" && c.name != "files download" {
			return nil, usage("use a path relative to the data folder")
		}
		parent, file := path.Split(name)
		parent = strings.TrimSuffix(parent, "/")
		if i > 0 && parent != folder {
			return nil, usage("select items in the same folder")
		}
		folder = parent
		names = append(names, file)
	}
	q.Set("path", path.Join(folder, names[0]))
	switch c.name {
	case "files download":
		return c.download(base+"/download", q, c.args[2])
	case "files preview":
		return c.get(base+"/preview", q)
	case "files save":
		return c.saveText(base, q, c.args[2])
	case "files archive":
		q.Set("path", folder)
		q["name"] = names
		return c.download(base+"/download-selection", q, c.args[1])
	case "files mkdir":
		q.Set("path", folder)
		q.Set("name", names[0])
		return c.post(base+"/create", q)
	case "files rename":
		q.Set("name", c.args[2])
		return c.post(base+"/rename", q)
	case "files unpack":
		return c.post(base+"/unpack", q)
	case "files move":
		q.Set("path", folder)
		q["name"] = names
		q.Set("to", c.args[1])
		if err := c.confirm(fmt.Sprintf("Move %d items to %q on %s?", len(names), c.args[1], server["name"])); err != nil {
			return nil, err
		}
		return c.post(base+"/move", q)
	default:
		// Never allow a file replaced with a directory to turn a simple
		// deletion into an unintended recursive one.
		q.Set("path", folder)
		q.Set("limit", strconv.Itoa(api.MaxListing))
		list, err := c.get(base, q)
		if err != nil {
			return nil, err
		}
		q.Del("limit")
		if q.Get("bindingRevision") != field(list, "bindingRevision") {
			return nil, errors.New("the server changed, check the folder again")
		}
		kinds := map[string]string{}
		for _, row := range items(list) {
			kinds[field(row, "name")] = field(row, "type")
		}
		var codes strings.Builder
		for _, name := range names {
			switch kinds[name] {
			case "file":
				codes.WriteByte('f')
			case "directory":
				codes.WriteByte('d')
			case "symlink":
				codes.WriteByte('s')
			default:
				return nil, fmt.Errorf("cannot delete %q from this listing", name)
			}
		}
		if err := c.confirm(fmt.Sprintf("Delete %q and any contents from %s?", args, server["name"])); err != nil {
			return nil, err
		}
		q["row"] = names
		q.Set("type", codes.String())
		return c.post(base+"/delete-selection", q)
	}
}

func (c *command) put(endpoint string, q url.Values, body io.Reader, size int64) (object, error) {
	resp, err := c.do(c.ctx, "PUT", endpoint+"?"+q.Encode(), "application/octet-stream", body, size)
	if err != nil {
		return nil, err
	}
	return decodeResponse(resp)
}

func (c *command) saveText(base string, q url.Values, local string) (object, error) {
	before, err := c.get(base+"/preview", q)
	if err != nil {
		return nil, err
	}
	if before["canEdit"] != true {
		return nil, errors.New("this file cannot be edited as text")
	}
	if field(before, "bindingRevision") != q.Get("bindingRevision") {
		return nil, errors.New("the server changed, open the file again")
	}
	if c.flags.Has("version") && c.flags.Get("version") != field(before, "version") {
		return nil, errors.New("the file changed, read the latest version first")
	}
	q.Set("version", field(before, "version"))
	for _, k := range []string{"crlf", "bom"} {
		if before[k] == true {
			q.Set(k, "1")
		}
	}
	if err := c.confirm("Replace the text in " + q.Get("path") + "?"); err != nil {
		return nil, err
	}
	read := func(r io.Reader) ([]byte, error) {
		return io.ReadAll(io.LimitReader(r, files.PreviewLimit+1))
	}
	var data []byte
	if local == "-" {
		data, err = readInput(c.ctx, func() ([]byte, error) { return read(c.in) })
	} else {
		var in *os.File
		in, err = os.Open(local)
		if err != nil {
			return nil, err
		}
		defer in.Close()
		data, err = read(in)
	}
	if err != nil {
		return nil, err
	}
	if len(data) > files.PreviewLimit {
		return nil, errors.New("text is too large to edit")
	}
	data = bytes.TrimPrefix(data, []byte("\ufeff"))
	return c.put(base+"/save", q, bytes.NewReader(data), int64(len(data)))
}

type sourceFile struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Replace bool   `json:"replace,omitempty"`
	local   string
	info    fs.FileInfo
}

func gather(inputs []string, replace bool) ([]sourceFile, error) {
	var sources []sourceFile
	seen := map[string]bool{}
	for _, input := range inputs {
		top := filepath.Clean(input)
		err := filepath.WalkDir(top, func(local string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("upload needs regular files, found %q", local)
			}
			rel, err := filepath.Rel(filepath.Dir(top), local)
			if err != nil || !filepath.IsLocal(rel) {
				return errors.New("choose a folder or file by name")
			}
			name := filepath.ToSlash(rel)
			// JSON would replace the bytes, storing the file under another name.
			if !utf8.ValidString(name) {
				return fmt.Errorf("cannot upload %q, its name is not valid UTF-8", local)
			}
			if seen[name] {
				return fmt.Errorf("more than one file would be named %q", name)
			}
			seen[name] = true
			sources = append(sources, sourceFile{Name: name, Size: info.Size(), Replace: replace, local: local, info: info})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if len(sources) == 0 {
		return nil, errors.New("no files to upload")
	}
	return sources, nil
}

func (c *command) upload(base string, q url.Values) (object, error) {
	filesToSend, err := gather(c.args[1:], c.flags.Has("replace"))
	if err != nil {
		return nil, err
	}
	if c.flags.Has("replace") {
		if err := c.confirm("Overwrite existing files with the same names?"); err != nil {
			return nil, err
		}
	}
	var results []any
	failed := false
	for len(filesToSend) > 0 {
		var sizes []int64
		var names []string
		count := 0
		for _, f := range filesToSend {
			sizes = append(sizes, f.Size)
			names = append(names, f.Name)
			if !files.BatchFits(sizes) || files.BatchFolders(names) > helper.UploadBatchFolders {
				break
			}
			count++
		}
		if count == 0 {
			return nil, errors.New("file exceeds the upload limits")
		}
		part, err := c.uploadBatch(base, q, filesToSend[:count])
		if err != nil {
			return object{"results": results}, err
		}
		rows, ok := part["results"].([]any)
		if !ok || len(rows) != count {
			return nil, errors.New("incomplete upload response")
		}
		for _, v := range rows {
			row, _ := v.(object)
			if field(row, "status") != "uploaded" {
				failed = true
			}
		}
		results = append(results, rows...)
		filesToSend = filesToSend[count:]
		if part["stop"] == true {
			failed = true
			break
		}
	}
	if failed {
		err = &failure{Code: "UPLOAD_FAILED", Message: "some uploads were refused or not confirmed, review the results"}
	}
	return object{"results": results}, err
}

func (c *command) uploadBatch(base string, q url.Values, batch []sourceFile) (object, error) {
	var line bytes.Buffer
	if err := json.NewEncoder(&line).Encode(object{"files": batch}); err != nil {
		return nil, err
	}
	size := int64(line.Len())
	readers := []io.Reader{&line}
	for _, file := range batch {
		src, err := os.Open(file.local)
		if err != nil {
			return nil, err
		}
		defer src.Close()
		stat, err := src.Stat()
		if err != nil || !os.SameFile(stat, file.info) || stat.Size() != file.Size || !stat.ModTime().Equal(file.info.ModTime()) {
			return nil, fmt.Errorf("local file changed before upload: %q", file.Name)
		}
		readers = append(readers, io.LimitReader(src, file.Size))
		size += file.Size
	}
	return c.put(base+"/upload", q, io.MultiReader(readers...), size)
}
