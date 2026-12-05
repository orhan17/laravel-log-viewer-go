package logviewer

import (
	"archive/zip"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/urls"
	"go.laravel.com/web"
)

// page answers the page, whose own router shows the paths under it.
func (v *LogViewer) page(r *web.Request) *web.Response {
	label := v.cfg.BackToSystemLabel
	if label == "" && v.app.Name != "" {
		label = "Back to " + v.app.Name
	}

	return web.View("log-viewer::index", map[string]any{
		"Title": strings.TrimSuffix("Log Viewer - "+v.app.Name, " - "),
		"Variables": map[string]any{
			"headers":                map[string]string{},
			"assets_outdated":        false,
			"version":                Version,
			"app_name":               v.app.Name,
			"path":                   v.cfg.Path,
			"back_to_system_url":     v.cfg.BackToSystemURL,
			"back_to_system_label":   label,
			"files_sort_by_time":     true,
			"max_log_size_formatted": bytesForHumans(int64(v.cfg.MaxEntrySize)),
			"show_support_link":      v.cfg.ShowSupportLink,
			"supports_hosts":         false,
			"hosts":                  localHosts,
			"per_page_options":       v.cfg.PerPageOptions,
			"defaults": map[string]any{
				"use_local_storage":    true,
				"log_sorting_order":    "desc",
				"per_page":             v.cfg.PerPage,
				"theme":                "System",
				"shorter_stack_traces": false,
			},
			"root_folder_prefix": v.cfg.RootFolderPrefix,
		},
	})
}

type host struct {
	Identifier string            `json:"identifier"`
	Name       string            `json:"name"`
	Host       *string           `json:"host"`
	Headers    map[string]string `json:"headers"`
	IsRemote   bool              `json:"is_remote"`
}

// localHosts is the only host: the package doesn't read other servers'
// logs.
var localHosts = []host{{Identifier: "local", Name: "Local", Headers: map[string]string{}}}

func (v *LogViewer) hosts(*web.Request) *web.Response {
	return web.JSON(localHosts)
}

type fileResource struct {
	Type                FileType `json:"type"`
	Identifier          string   `json:"identifier"`
	SubFolder           string   `json:"sub_folder"`
	SubFolderIdentifier string   `json:"sub_folder_identifier"`
	Path                string   `json:"path"`
	Name                string   `json:"name"`
	Size                int64    `json:"size"`
	SizeInMB            float64  `json:"size_in_mb"`
	SizeFormatted       string   `json:"size_formatted"`
	DownloadURL         string   `json:"download_url"`
	EarliestTimestamp   int64    `json:"earliest_timestamp"`
	LatestTimestamp     int64    `json:"latest_timestamp"`
	CanDownload         bool     `json:"can_download"`
	CanDelete           bool     `json:"can_delete"`
	Loading             bool     `json:"loading"`
	SelectedForDeletion bool     `json:"selected_for_deletion"`
}

type folderResource struct {
	Identifier        string         `json:"identifier"`
	Path              string         `json:"path"`
	CleanPath         string         `json:"clean_path"`
	IsRoot            bool           `json:"is_root"`
	EarliestTimestamp int64          `json:"earliest_timestamp"`
	LatestTimestamp   int64          `json:"latest_timestamp"`
	DownloadURL       string         `json:"download_url"`
	Files             []fileResource `json:"files"`
	CanDownload       bool           `json:"can_download"`
	CanDelete         bool           `json:"can_delete"`
	Loading           bool           `json:"loading"`
}

func (v *LogViewer) canDownload(r *web.Request, file *File) bool {
	return v.cfg.CanDownload == nil || v.cfg.CanDownload(r, file)
}

func (v *LogViewer) canDelete(r *web.Request, file *File) bool {
	return v.cfg.CanDelete == nil || v.cfg.CanDelete(r, file)
}

// timestamps returns the times of the file's first and last entries when
// it was indexed and hasn't changed since, and its last change otherwise.
func (v *LogViewer) timestamps(file *File) (int64, int64) {
	ix := v.indexes.cached(file.Path)
	if ix != nil && ix.size == file.Size && ix.mod.Equal(file.ModTime) && len(ix.entries) > 0 {
		first, last := ix.entries[0].at(), ix.entries[len(ix.entries)-1].at()
		if !first.IsZero() && !last.IsZero() {
			return first.Unix(), last.Unix()
		}
	}

	return file.ModTime.Unix(), file.ModTime.Unix()
}

func (v *LogViewer) fileResource(r *web.Request, file *File) (fileResource, error) {
	link, err := urls.Route(r, "log-viewer.files.request-download", "file", file.Identifier)
	if err != nil {
		return fileResource{}, err
	}
	earliest, latest := v.timestamps(file)

	return fileResource{
		Type:                file.Type,
		Identifier:          file.Identifier,
		SubFolder:           file.Folder,
		SubFolderIdentifier: v.folderIdentifier(file.Folder),
		Path:                file.Path,
		Name:                file.Name,
		Size:                file.Size,
		SizeInMB:            float64(file.Size) / (1 << 20),
		SizeFormatted:       bytesForHumans(file.Size),
		DownloadURL:         link,
		EarliestTimestamp:   earliest,
		LatestTimestamp:     latest,
		CanDownload:         v.canDownload(r, file),
		CanDelete:           v.canDelete(r, file),
	}, nil
}

func direction(r *web.Request) string {
	if r.URL.Query().Get("direction") == "asc" {
		return "asc"
	}

	return "desc"
}

// files answers the log files, newest first unless the direction is asc.
func (v *LogViewer) files(r *web.Request) *web.Response {
	files, err := v.listFiles()
	if err != nil {
		return web.Fail(err)
	}
	sortFiles(files, direction(r))
	resources := []fileResource{}
	for _, file := range files {
		resource, err := v.fileResource(r, file)
		if err != nil {
			return web.Fail(err)
		}
		resources = append(resources, resource)
	}

	return web.JSON(resources)
}

// folders answers the folders of log files with their files, the folder
// with the newest file first.
func (v *LogViewer) folders(r *web.Request) *web.Response {
	files, err := v.listFiles()
	if err != nil {
		return web.Fail(err)
	}
	resources := []folderResource{}
	for _, f := range v.group(files) {
		sortFiles(f.files, direction(r))
		link, err := urls.Route(r, "log-viewer.folders.request-download", "folder", f.identifier)
		if err != nil {
			return web.Fail(err)
		}
		resource := folderResource{
			Identifier:        f.identifier,
			Path:              v.folderPath(f.path),
			CleanPath:         v.cfg.RootFolderPrefix,
			IsRoot:            f.path == "",
			EarliestTimestamp: -1,
			DownloadURL:       link,
			CanDownload:       true,
			CanDelete:         true,
		}
		if f.path != "" {
			resource.CleanPath += "/" + f.path
		}
		for _, file := range f.files {
			fr, err := v.fileResource(r, file)
			if err != nil {
				return web.Fail(err)
			}
			resource.Files = append(resource.Files, fr)
			resource.CanDownload = resource.CanDownload && fr.CanDownload
			resource.CanDelete = resource.CanDelete && fr.CanDelete
			if resource.EarliestTimestamp < 0 || fr.EarliestTimestamp < resource.EarliestTimestamp {
				resource.EarliestTimestamp = fr.EarliestTimestamp
			}
			resource.LatestTimestamp = max(resource.LatestTimestamp, fr.LatestTimestamp)
		}
		resources = append(resources, resource)
	}
	slices.SortStableFunc(resources, func(a, b folderResource) int { return int(b.LatestTimestamp - a.LatestTimestamp) })

	return web.JSON(resources)
}

func (v *LogViewer) foundFile(r *web.Request) (*File, *web.Response) {
	file, err := v.file(r.PathValue("file"))
	if err != nil {
		return nil, web.Fail(err)
	}
	if file == nil {
		return nil, web.Abort(http.StatusNotFound)
	}

	return file, nil
}

func (v *LogViewer) foundFolder(r *web.Request) (*folder, *web.Response) {
	f, err := v.folder(r.PathValue("folder"))
	if err != nil {
		return nil, web.Fail(err)
	}
	if f == nil {
		return nil, web.Abort(http.StatusNotFound)
	}

	return f, nil
}

// requestFileDownload answers a signed link that downloads the file for a
// minute, so a browser can download it without the API's headers.
func (v *LogViewer) requestFileDownload(r *web.Request) *web.Response {
	file, failed := v.foundFile(r)
	if failed != nil {
		return failed
	}
	if !v.canDownload(r, file) {
		return web.Abort(http.StatusForbidden)
	}
	link, err := urls.TemporarySignedRoute(r, "log-viewer.files.download", time.Minute, "file", file.Identifier)
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(map[string]string{"url": link})
}

func (v *LogViewer) downloadFile(r *web.Request) *web.Response {
	file, failed := v.foundFile(r)
	if failed != nil {
		return failed
	}
	if !v.canDownload(r, file) {
		return web.Abort(http.StatusForbidden)
	}

	return web.Download(file.Path, file.Name)
}

// requestFolderDownload answers a signed link that downloads the folder as
// a zip file for half an hour.
func (v *LogViewer) requestFolderDownload(r *web.Request) *web.Response {
	f, failed := v.foundFolder(r)
	if failed != nil {
		return failed
	}
	if !v.canDownloadAll(r, f) {
		return web.Abort(http.StatusForbidden)
	}
	link, err := urls.TemporarySignedRoute(r, "log-viewer.folders.download", 30*time.Minute, "folder", f.identifier)
	if err != nil {
		return web.Fail(err)
	}

	return web.JSON(map[string]string{"url": link})
}

func (v *LogViewer) canDownloadAll(r *web.Request, f *folder) bool {
	return !slices.ContainsFunc(f.files, func(file *File) bool { return !v.canDownload(r, file) })
}

func (v *LogViewer) downloadFolder(r *web.Request) *web.Response {
	f, failed := v.foundFolder(r)
	if failed != nil {
		return failed
	}
	if !v.canDownloadAll(r, f) {
		return web.Abort(http.StatusForbidden)
	}
	name := strings.ReplaceAll(path.Join(v.cfg.RootFolderPrefix, f.path), "/", "-") + ".zip"

	return web.StreamDownload(name, func(w io.Writer) error {
		archive := zip.NewWriter(w)
		for _, file := range f.files {
			if err := addToZip(archive, file); err != nil {
				return err
			}
		}

		return archive.Close()
	})
}

func addToZip(archive *zip.Writer, file *File) error {
	src, err := os.Open(file.Path)
	if err != nil {
		return err
	}
	defer src.Close()
	header := &zip.FileHeader{Name: file.Name, Method: zip.Deflate, Modified: file.ModTime}
	dst, err := archive.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)

	return err
}

type deleteFilesBody struct {
	Files []string `json:"files"`
}

var success = map[string]bool{"success": true}

func (v *LogViewer) clearFileCache(r *web.Request) *web.Response {
	file, failed := v.foundFile(r)
	if failed != nil {
		return failed
	}
	v.indexes.forget(file.Path)

	return web.JSON(success)
}

func (v *LogViewer) clearFolderCache(r *web.Request) *web.Response {
	f, failed := v.foundFolder(r)
	if failed != nil {
		return failed
	}
	for _, file := range f.files {
		v.indexes.forget(file.Path)
	}

	return web.JSON(success)
}

func (v *LogViewer) clearAllCaches(*web.Request) *web.Response {
	v.indexes.forgetAll()

	return web.JSON(success)
}

func (v *LogViewer) deleteFile(r *web.Request) *web.Response {
	file, failed := v.foundFile(r)
	if failed != nil {
		return failed
	}
	if !v.canDelete(r, file) {
		return web.Abort(http.StatusForbidden)
	}
	if err := v.removeFile(file); err != nil {
		return web.Fail(err)
	}

	return web.JSON(success)
}

// deleteFolder deletes the folder's files, when each of them may be
// deleted.
func (v *LogViewer) deleteFolder(r *web.Request) *web.Response {
	f, failed := v.foundFolder(r)
	if failed != nil {
		return failed
	}
	if slices.ContainsFunc(f.files, func(file *File) bool { return !v.canDelete(r, file) }) {
		return web.Abort(http.StatusForbidden)
	}
	for _, file := range f.files {
		if err := v.removeFile(file); err != nil {
			return web.Fail(err)
		}
	}

	return web.JSON(success)
}

// deleteFiles deletes the files the body names, skipping those that don't
// exist or may not be deleted, as the PHP package does.
func (v *LogViewer) deleteFiles(r *web.Request) *web.Response {
	body, err := r.JSON[deleteFilesBody]()
	if err != nil {
		return web.Fail(&web.Error{Status: http.StatusBadRequest, Message: "The body must be JSON with a files list.", Err: err})
	}
	files, err := v.listFiles()
	if err != nil {
		return web.Fail(err)
	}
	for _, file := range files {
		if slices.Contains(body.Files, file.Identifier) && v.canDelete(r, file) {
			if err := v.removeFile(file); err != nil {
				return web.Fail(err)
			}
		}
	}

	return web.JSON(success)
}

type logResource struct {
	Index          int            `json:"index"`
	FileIdentifier string         `json:"file_identifier"`
	FilePosition   int64          `json:"file_position"`
	Level          string         `json:"level"`
	LevelName      string         `json:"level_name"`
	LevelClass     string         `json:"level_class"`
	Datetime       *string        `json:"datetime"`
	Time           *string        `json:"time"`
	Message        string         `json:"message"`
	Context        any            `json:"context"`
	Extra          map[string]any `json:"extra"`
	URL            string         `json:"url"`
	FullText       *string        `json:"full_text,omitempty"`
}

type column struct {
	Label    string `json:"label"`
	DataPath string `json:"data_path"`
}

var (
	defaultColumns = []column{{"Datetime", "datetime"}, {"Severity", "level"}, {"Message", "message"}}
	laravelColumns = []column{{"Severity", "level"}, {"Datetime", "datetime"}, {"Env", "extra.environment"}, {"Message", "message"}}
)

// queryList returns a list parameter, sent as name[]=a&name[]=b.
func queryList(r *web.Request, name string) []string {
	query := r.URL.Query()

	return slices.Concat(query[name+"[]"], query[name])
}

// logs answers a page of a file's entries, or of every file's entries that
// match a query, in the shape of the PHP package's API.
func (v *LogViewer) logs(r *web.Request) *web.Response {
	started := time.Now()
	query := r.URL.Query()
	excludeLevels := queryList(r, "exclude_levels")
	perPage, err := strconv.Atoi(query.Get("per_page"))
	if err != nil || perPage < 1 {
		perPage = v.cfg.PerPage
	}
	perPage = min(perPage, slices.Max(v.cfg.PerPageOptions))
	page, err := strconv.Atoi(query.Get("page"))
	if err != nil {
		page = 1
	}

	files, err := v.listFiles()
	if err != nil {
		return web.Fail(err)
	}
	var (
		file    *File
		targets []*File
		columns any
	)
	for _, f := range files {
		if f.Identifier == query.Get("file") {
			file, targets = f, []*File{f}
			columns = defaultColumns
			if f.Type == Laravel {
				columns = laravelColumns
			}
		}
	}
	if file == nil && query.Get("query") != "" {
		excludedTypes := queryList(r, "exclude_file_types")
		for _, f := range files {
			if !slices.Contains(excludedTypes, f.Type.Value) {
				targets = append(targets, f)
			}
		}
		sortFiles(targets, direction(r))
		columns = defaultColumns
	}

	answer := map[string]any{
		"file":                 nil,
		"levelCounts":          []levelCount{},
		"logs":                 []logResource{},
		"columns":              columns,
		"pagination":           nil,
		"expandAutomatically":  false,
		"cacheRecentlyCleared": false,
		"hasMoreResults":       false,
		"percentScanned":       100,
	}
	if file != nil {
		resource, err := v.fileResource(r, file)
		if err != nil {
			return web.Fail(err)
		}
		answer["file"] = resource
		answer["expandAutomatically"] = strings.HasPrefix(query.Get("query"), logIndexPrefix)
	}

	if targets != nil {
		found, err := v.run(r.Context(), targets, search{query: query.Get("query"), desc: direction(r) == "desc", excludeLevels: excludeLevels})
		if err != nil {
			answer["error"] = err.Error()
			answer["expandAutomatically"] = false
		} else {
			p, start, end := paginate(urls.To(r, r.URL.Path), len(found.refs), perPage, page)
			logs, err := v.entries(r, found, found.refs[start:end], query.Get("exclude_full_text") == "true" || query.Get("exclude_full_text") == "1")
			if err != nil {
				return web.Fail(err)
			}
			answer["logs"] = logs
			answer["levelCounts"] = found.levelCounts(excludeLevels)
			answer["pagination"] = p
		}
	}

	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	answer["performance"] = map[string]string{
		"memoryUsage": fmt.Sprintf("%.2f MB", float64(memory.HeapAlloc)/(1<<20)),
		"requestTime": fmt.Sprintf("%dms", time.Since(started).Milliseconds()),
		"version":     Version,
	}

	return web.JSON(answer)
}

// entries reads and decodes the found entries on a page.
func (v *LogViewer) entries(r *web.Request, found *searched, refs []ref, withoutText bool) ([]logResource, error) {
	open := map[int32]*os.File{}
	defer func() {
		for _, f := range open {
			f.Close()
		}
	}()

	logs := []logResource{}
	for _, ref := range refs {
		file, ix := found.files[ref.file], found.indexes[ref.file]
		f := open[ref.file]
		if f == nil {
			var err error
			if f, err = os.Open(file.Path); err != nil {
				return nil, err
			}
			open[ref.file] = f
		}
		m, length := ix.entries[ref.entry], ix.length(int(ref.entry))
		text, err := readAt(f, m.pos, length, v.cfg.MaxEntrySize)
		if err != nil {
			return nil, err
		}
		d := decode(ix.format, text)

		resource := logResource{
			Index:          int(ref.entry),
			FileIdentifier: file.Identifier,
			FilePosition:   m.pos,
			Level:          m.levelName(),
			LevelName:      levelName(m.levelName()),
			LevelClass:     levelClass(m.levelName()),
			Message:        d.message,
			Context:        []any{},
			Extra:          map[string]any{},
		}
		if len(d.context) > 0 {
			resource.Context = d.context
		}
		maps.Copy(resource.Extra, d.extra)
		if length > int64(v.cfg.MaxEntrySize) {
			resource.Extra["log_text_incomplete"] = true
			resource.Extra["log_size_formatted"] = bytesForHumans(length)
		}
		if at := m.at(); !at.IsZero() {
			at = at.In(v.cfg.Timezone)
			datetime, clock := at.Format(v.cfg.DatetimeFormat), at.Format(time.TimeOnly)
			resource.Datetime, resource.Time = &datetime, &clock
		}
		if !withoutText {
			resource.FullText = &text
		}
		resource.URL = urls.To(r, "/"+v.cfg.Path) + "?" + url.Values{"file": {file.Identifier}, "query": {logIndexPrefix + strconv.Itoa(int(ref.entry))}}.Encode()
		logs = append(logs, resource)
	}

	return logs, nil
}
