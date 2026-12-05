package logviewer

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// FileType is what wrote a log file, and so how the package reads it.
type FileType struct {
	Value string `json:"value"`
	Name  string `json:"name"`
}

var (
	// LaravelGo is a log file of a Laravel Go application's daily channel,
	// in the text or the JSON format.
	LaravelGo = FileType{Value: "laravel-go", Name: "Laravel Go"}
	// Laravel is a laravel.log file of a PHP Laravel application.
	Laravel = FileType{Value: "laravel", Name: "Laravel"}
	// Unknown is a file in another format, shown as plain lines.
	Unknown = FileType{Value: "unknown", Name: "Unknown"}
)

// File is a log file the page lists.
type File struct {
	// Identifier names the file in the API and its URLs.
	Identifier string
	// Path is the file's absolute path, and Name its base name.
	Path string
	Name string
	// Folder is the folder the file is in, relative to Config.Directory:
	// "" for the directory itself.
	Folder string
	// Type is what wrote the file.
	Type FileType
	// Size and ModTime are the file's when the page listed it.
	Size    int64
	ModTime time.Time
}

// folder is a folder of log files.
type folder struct {
	identifier string
	path       string // relative to Config.Directory, "" for the directory
	files      []*File
}

// folderPath returns the absolute path of a folder, given relative to
// Config.Directory with slashes, as File.Folder is.
func (v *LogViewer) folderPath(folder string) string {
	return filepath.Join(v.cfg.Directory, filepath.FromSlash(folder))
}

// folderIdentifier names a folder in the API. Both a folder and the files in
// it name it with this, so they match on every system.
func (v *LogViewer) folderIdentifier(folder string) string {
	return shortHash(v.folderPath(folder))
}

// shortHash returns the first 8 hex digits of the SHA-256 of s.
func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))

	return hex.EncodeToString(sum[:4])
}

// listFiles finds the log files under Config.Directory that Include names
// and Exclude doesn't. Config.Directory may itself be a symbolic link, such
// as to a mounted volume, but links under it aren't followed, so a link
// can't lead the page outside the directory. It forgets the indexes of the
// files it doesn't list.
func (v *LogViewer) listFiles() ([]*File, error) {
	root, err := filepath.EvalSymlinks(v.cfg.Directory)
	if errors.Is(err, fs.ErrNotExist) {
		v.indexes.prune(nil)

		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("logviewer: listing %s: %w", v.cfg.Directory, err)
	}
	var files []*File
	listed := map[string]bool{}
	err = filepath.WalkDir(root, func(found string, entry fs.DirEntry, err error) error {
		if err != nil {
			if found == root && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}

			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, found)
		if err != nil {
			return err
		}
		// Paths are under Config.Directory as it is set, not as resolved.
		full := filepath.Join(v.cfg.Directory, rel)
		rel = filepath.ToSlash(rel)
		if !matchesAny(v.cfg.Include, rel) || matchesAny(v.cfg.Exclude, rel) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil // removed while listing
		}
		fileType, err := detect(found)
		if err != nil {
			return nil
		}
		if fileType == Unknown && !v.cfg.ShowUnknownFiles {
			return nil
		}
		dir := path.Dir(rel)
		if dir == "." {
			dir = ""
		}
		files = append(files, &File{
			Identifier: shortHash(full) + "-" + entry.Name(),
			Path:       full,
			Name:       entry.Name(),
			Folder:     dir,
			Type:       fileType,
			Size:       info.Size(),
			ModTime:    info.ModTime(),
		})
		listed[full] = true

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("logviewer: listing %s: %w", v.cfg.Directory, err)
	}
	v.indexes.prune(listed)

	return files, nil
}

// file returns the listed file with the identifier, or nil. Requests name
// files only by identifier, so they can't reach a path the page doesn't list.
func (v *LogViewer) file(identifier string) (*File, error) {
	files, err := v.listFiles()
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if file.Identifier == identifier {
			return file, nil
		}
	}

	return nil, nil
}

// group returns the files' folders.
func (v *LogViewer) group(files []*File) []*folder {
	byPath := map[string]*folder{}
	var folders []*folder
	for _, file := range files {
		f := byPath[file.Folder]
		if f == nil {
			f = &folder{identifier: v.folderIdentifier(file.Folder), path: file.Folder}
			byPath[file.Folder] = f
			folders = append(folders, f)
		}
		f.files = append(f.files, file)
	}

	return folders
}

// folder returns the folder with the identifier, or nil.
func (v *LogViewer) folder(identifier string) (*folder, error) {
	files, err := v.listFiles()
	if err != nil {
		return nil, err
	}
	for _, f := range v.group(files) {
		if f.identifier == identifier {
			return f, nil
		}
	}

	return nil, nil
}

// sortFiles sorts files by their last change, oldest first for "asc" and
// newest first otherwise, then by name.
func sortFiles(files []*File, direction string) {
	slices.SortStableFunc(files, func(a, b *File) int {
		c := a.ModTime.Compare(b.ModTime)
		if c == 0 {
			c = cmp.Compare(a.Name, b.Name)
		}
		if direction != "asc" {
			c = -c
		}

		return c
	})
}

// checkPattern reports a pattern that path.Match would reject.
func checkPattern(pattern string) error {
	for segment := range strings.SplitSeq(pattern, "/") {
		if _, err := path.Match(segment, ""); err != nil {
			return fmt.Errorf("the file pattern %q is malformed", pattern)
		}
	}

	return nil
}

func matchesAny(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool {
		return match(strings.Split(pattern, "/"), strings.Split(name, "/"))
	})
}

// match matches a path's segments against a pattern's, where ** stands for
// any number of segments and the others for one, as in path.Match.
func match(pattern, name []string) bool {
	if len(pattern) == 0 {
		return len(name) == 0
	}
	if pattern[0] == "**" {
		for i := 0; i <= len(name); i++ {
			if match(pattern[1:], name[i:]) {
				return true
			}
		}

		return false
	}
	if len(name) == 0 {
		return false
	}
	ok, _ := path.Match(pattern[0], name[0])

	return ok && match(pattern[1:], name[1:])
}

// removeFile deletes the file and forgets its index.
func (v *LogViewer) removeFile(file *File) error {
	v.indexes.forget(file.Path)
	if err := os.Remove(file.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	return nil
}

// bytesForHumans formats a size as the PHP package does, such as "1.50 MB".
func bytesForHumans(size int64) string {
	switch {
	case size >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(size)/(1<<30))
	case size >= 1<<20:
		return fmt.Sprintf("%.2f MB", float64(size)/(1<<20))
	case size >= 1<<10:
		return fmt.Sprintf("%.2f KB", float64(size)/(1<<10))
	}

	return fmt.Sprintf("%d bytes", size)
}
