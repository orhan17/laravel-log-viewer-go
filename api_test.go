package logviewer_test

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/web"

	logviewer "github.com/orhan17/laravel-log-viewer-go"
)

func TestThePageLoadsTheFrontendWithItsSettings(t *testing.T) {
	a := newApp(t, nil, func(cfg *logviewer.Config) { cfg.PerPage = 50 })

	page := a.Get("/log-viewer").AssertOK()
	page.AssertSee(`<meta name="csrf-token" content="`).
		AssertSee(`/vendor/log-viewer/app.js?id=`).
		AssertSee(`/vendor/log-viewer/app.css?id=`).
		AssertSee(`/vendor/log-viewer/img/log-viewer-32.png?id=`).
		AssertSee(`<title>Log Viewer - Shop</title>`)
	for _, setting := range []string{`"path":"log-viewer"`, `"app_name":"Shop"`, `"back_to_system_label":"Back to Shop"`, `"back_to_system_url":"/"`, `"per_page":50`, `"root_folder_prefix":"root"`, `"max_log_size_formatted":"128.00 KB"`, `"version":"` + logviewer.Version + `"`, `"show_support_link":true`, `"identifier":"local"`} {
		page.AssertSee(setting)
	}

	// The frontend's router shows the paths under the page.
	a.Get("/log-viewer/").AssertOK().AssertSee("window.LogViewer")
	a.Get("/log-viewer/anything/at/all").AssertOK().AssertSee("window.LogViewer")
	a.Get("/vendor/log-viewer/app.js").AssertOK()

	a.GetJSON("/log-viewer/api/hosts").AssertOK().AssertExactJSON([]any{map[string]any{"identifier": "local", "name": "Local", "host": nil, "headers": map[string]any{}, "is_remote": false}})
}

func TestSettingsComeFromTheEnvironment(t *testing.T) {
	a := newAppWith(t, map[string]string{"app.log": textLog}, map[string]string{
		"APP_ENV":                         "local",
		"LOG_VIEWER_ROUTE_PATH":           "/admin/logs/",
		"LOG_VIEWER_BACK_TO_SYSTEM_URL":   "/admin",
		"LOG_VIEWER_BACK_TO_SYSTEM_LABEL": "Dashboard",
		"LOG_VIEWER_TIMEZONE":             "America/New_York",
		"LOG_VIEWER_DATETIME_FORMAT":      "02.01.2006 15:04",
		"LOG_VIEWER_SHOW_SUPPORT_LINK":    "false",
	})

	a.Get("/admin/logs").AssertOK().
		AssertSee(`"path":"admin/logs"`).
		AssertSee(`"back_to_system_url":"/admin"`).
		AssertSee(`"back_to_system_label":"Dashboard"`).
		AssertSee(`"show_support_link":false`)
	a.Get("/log-viewer").AssertNotFound()

	files := a.GetJSON("/admin/logs/api/files").AssertOK().JSON[[]fileJSON]()
	got := a.GetJSON("/admin/logs/api/logs?direction=asc&file=" + files[0].Identifier).AssertOK().JSON[logsJSON]()
	if *got.Logs[0].Datetime != "03.12.2026 05:00" || *got.Logs[0].Time != "05:00:00" {
		t.Errorf("datetime %q %q", *got.Logs[0].Datetime, *got.Logs[0].Time)
	}
}

func TestOnlyTheLocalEnvironmentMayLookUnlessAuthorized(t *testing.T) {
	testing := newAppWith(t, nil, nil)
	testing.Get("/log-viewer").AssertForbidden()
	testing.GetJSON("/log-viewer/api/files").AssertForbidden()

	local := newAppWith(t, nil, map[string]string{"APP_ENV": "local"})
	local.Get("/log-viewer").AssertOK()

	admins := func(cfg *logviewer.Config) {
		cfg.Authorize = func(r *web.Request) bool { return r.Header.Get("X-Admin") == "yes" }
	}
	production := newAppWith(t, nil, map[string]string{"APP_ENV": "production"}, admins)
	production.GetJSON("/log-viewer/api/folders").AssertForbidden()
	production.WithHeader("X-Admin", "yes").GetJSON("/log-viewer/api/folders").AssertOK()

	// Authorize also overrides the local environment.
	newAppWith(t, nil, map[string]string{"APP_ENV": "local"}, admins).Get("/log-viewer").AssertForbidden()
}

// noTeapots answers 418 to every request, as an application's own
// authentication middleware might answer 401.
type noTeapots struct{}

func (noTeapots) Handle(*web.Request, web.Next) *web.Response { return web.Abort(418) }

func TestMiddlewareRunsOnEveryRoute(t *testing.T) {
	a := newApp(t, map[string]string{"app.log": textLog}, func(cfg *logviewer.Config) {
		cfg.Middleware = []web.Middleware{noTeapots{}}
	})
	a.Get("/log-viewer").AssertStatus(418)
	a.GetJSON("/log-viewer/api/logs").AssertStatus(418)
}

func TestDisabledOrAPIOnly(t *testing.T) {
	off := newAppWith(t, nil, map[string]string{"APP_ENV": "local", "LOG_VIEWER_ENABLED": "false"})
	off.Get("/log-viewer").AssertNotFound()
	off.GetJSON("/log-viewer/api/files").AssertNotFound()
	off.Get("/vendor/log-viewer/app.js").AssertNotFound()

	api := newAppWith(t, nil, map[string]string{"APP_ENV": "local", "LOG_VIEWER_API_ONLY": "true"})
	api.Get("/log-viewer").AssertNotFound()
	api.GetJSON("/log-viewer/api/files").AssertOK()
}

func TestFoldersGroupTheFilesNewestFirst(t *testing.T) {
	a := newApp(t, map[string]string{
		"old.log":            textLog,
		"new.log":            textLog,
		"workers/a.log":      textLog,
		"workers/deep/b.log": textLog,
		"workers/notes.txt":  textLog,
	})
	a.touch(t, "old.log", day(1))
	a.touch(t, "new.log", day(5))
	a.touch(t, "workers/a.log", day(3))
	a.touch(t, "workers/deep/b.log", day(2))

	folders := a.GetJSON("/log-viewer/api/folders").AssertOK().JSON[[]folderJSON]()
	var got []string
	for _, f := range folders {
		var names []string
		for _, file := range f.Files {
			names = append(names, file.Name)
		}
		got = append(got, fmt.Sprintf("%s %t %v", f.CleanPath, f.IsRoot, names))
	}
	if want := []string{"root true [new.log old.log]", "root/workers false [a.log]", "root/workers/deep false [b.log]"}; !slices.Equal(got, want) {
		t.Errorf("folders %q", got)
	}

	root := folders[0]
	if root.Path != a.logDir || root.EarliestTimestamp != day(1).Unix() || root.LatestTimestamp != day(5).Unix() || !root.CanDownload || !root.CanDelete {
		t.Errorf("root %+v", root)
	}
	if !strings.HasPrefix(root.DownloadURL, "http://example.com/log-viewer/api/folders/"+root.Identifier+"/download/request") {
		t.Errorf("download url %q", root.DownloadURL)
	}
	file := folders[1].Files[0]
	if file.SubFolder != "workers" || file.SubFolderIdentifier != folders[1].Identifier || file.Path != filepath.Join(a.logDir, "workers", "a.log") {
		t.Errorf("file %+v", file)
	}
	if file.Size != int64(len(textLog)) || file.SizeFormatted != fmt.Sprintf("%d bytes", len(textLog)) || file.SizeInMB != float64(len(textLog))/(1<<20) {
		t.Errorf("size %d %q %v", file.Size, file.SizeFormatted, file.SizeInMB)
	}
	if !strings.HasSuffix(file.DownloadURL, "/log-viewer/api/files/"+file.Identifier+"/download/request") || !file.CanDownload || !file.CanDelete {
		t.Errorf("file %+v", file)
	}

	oldest := a.GetJSON("/log-viewer/api/folders?direction=asc").AssertOK().JSON[[]folderJSON]()
	if oldest[0].Files[0].Name != "old.log" {
		t.Errorf("oldest first: %s", oldest[0].Files[0].Name)
	}
	var names []string
	for _, f := range a.GetJSON("/log-viewer/api/files?direction=asc").AssertOK().JSON[[]fileJSON]() {
		names = append(names, f.Name)
	}
	if want := []string{"old.log", "b.log", "a.log", "new.log"}; !slices.Equal(names, want) {
		t.Errorf("files oldest first %q", names)
	}
}

func TestTimestampsComeFromTheEntriesOnceAFileIsRead(t *testing.T) {
	a := newApp(t, map[string]string{"app.log": textLog})
	a.touch(t, "app.log", day(20))
	if f := a.files(t)["app.log"]; f.EarliestTimestamp != day(20).Unix() || f.LatestTimestamp != day(20).Unix() {
		t.Errorf("before reading: %d %d", f.EarliestTimestamp, f.LatestTimestamp)
	}

	f := a.files(t)["app.log"]
	a.logs(t, "file="+f.Identifier)
	first := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC).Unix()
	if f := a.files(t)["app.log"]; f.EarliestTimestamp != first || f.LatestTimestamp != first+4*60 {
		t.Errorf("after reading: %d %d", f.EarliestTimestamp, f.LatestTimestamp)
	}
}

func TestFilesCanBeLeftOutOrPickedByPatterns(t *testing.T) {
	files := map[string]string{"app.log": textLog, "workers/a.log": textLog, "workers/b.log": textLog, "archive/2025.log": textLog}
	a := newApp(t, files, func(cfg *logviewer.Config) {
		cfg.Exclude = []string{"archive/**", "workers/b.*"}
	})
	if got := a.files(t); len(got) != 2 || got["a.log"].Name == "" || got["app.log"].Name == "" {
		t.Errorf("files %v", got)
	}

	a = newApp(t, files, func(cfg *logviewer.Config) { cfg.Include = []string{"workers/*.log"} })
	if got := a.files(t); len(got) != 2 || got["b.log"].Name == "" {
		t.Errorf("files %v", got)
	}
}

func TestADirectoryIsRelativeToTheApplication(t *testing.T) {
	a := newApp(t, nil, func(cfg *logviewer.Config) { cfg.Directory = "var/log" })
	if err := os.MkdirAll(filepath.Join(a.dir, "var", "log"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.dir, "var", "log", "app.log"), []byte(textLog), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := a.files(t); got["app.log"].Path != filepath.Join(a.dir, "var", "log", "app.log") {
		t.Errorf("files %v", got)
	}
}

func TestAMissingDirectoryHasNoFiles(t *testing.T) {
	a := newApp(t, nil, func(cfg *logviewer.Config) { cfg.Directory = "storage/nowhere" })
	a.GetJSON("/log-viewer/api/folders").AssertOK().AssertExactJSON([]any{})
	a.GetJSON("/log-viewer/api/files").AssertOK().AssertExactJSON([]any{})
}

func TestSymbolicLinksAreNotFollowed(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.log"), []byte(textLog), 0o644); err != nil {
		t.Fatal(err)
	}
	a := newApp(t, map[string]string{"app.log": textLog})
	if err := os.Symlink(outside, filepath.Join(a.logDir, "linked")); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.log"), filepath.Join(a.logDir, "secret.log")); err != nil {
		t.Fatal(err)
	}
	if got := a.files(t); len(got) != 1 {
		t.Errorf("files %v", got)
	}
}

func TestFilesDownloadThroughSignedLinks(t *testing.T) {
	a := newApp(t, map[string]string{"app.log": textLog, "workers/a.log": "time=2026-12-03T10:00:00Z level=INFO msg=a\n", "workers/b.log": ""})
	id := a.id(t, "app.log")

	link := a.GetJSON("/log-viewer/api/files/" + id + "/download/request").AssertOK().JSON[map[string]string]()["url"]
	if !strings.Contains(link, "/log-viewer/api/files/"+id+"/download?") || !strings.Contains(link, "signature=") {
		t.Fatalf("link %q", link)
	}
	a.Get(link).AssertOK().AssertDownload("app.log").AssertSee("payment failed")
	a.Get("/log-viewer/api/files/" + id + "/download").AssertForbidden()
	a.Get(strings.Replace(link, "signature=", "signature=0", 1)).AssertForbidden()
	a.Travel(2 * time.Minute).Get(link).AssertForbidden()
	a.TravelBack()

	a.GetJSON("/log-viewer/api/files/nope/download/request").AssertNotFound()

	var workers folderJSON
	for _, f := range a.GetJSON("/log-viewer/api/folders").AssertOK().JSON[[]folderJSON]() {
		if f.CleanPath == "root/workers" {
			workers = f
		}
	}
	link = a.GetJSON("/log-viewer/api/folders/" + workers.Identifier + "/download/request").AssertOK().JSON[map[string]string]()["url"]
	res := a.Get(link).AssertOK().AssertDownload("root-workers.zip")
	archive, err := zip.NewReader(strings.NewReader(res.Body), int64(len(res.Body)))
	if err != nil {
		t.Fatal(err)
	}
	contents := map[string]string{}
	for _, f := range archive.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(r)
		r.Close()
		contents[f.Name] = string(data)
	}
	if fmt.Sprint(contents) != "map[a.log:time=2026-12-03T10:00:00Z level=INFO msg=a\n b.log:]" {
		t.Errorf("zip %q", contents)
	}
	a.Get("/log-viewer/api/folders/" + workers.Identifier + "/download").AssertForbidden()
	a.Travel(29 * time.Minute).Get(link).AssertOK()
	a.TravelBack()
	a.GetJSON("/log-viewer/api/folders/nope/download/request").AssertNotFound()
}

func TestDownloadsCanBeRefused(t *testing.T) {
	a := newApp(t, map[string]string{"app.log": textLog, "secret.log": textLog}, func(cfg *logviewer.Config) {
		cfg.CanDownload = func(_ *web.Request, file *logviewer.File) bool { return file.Name != "secret.log" }
	})
	files := a.files(t)
	if !files["app.log"].CanDownload || files["secret.log"].CanDownload {
		t.Errorf("can download %t %t", files["app.log"].CanDownload, files["secret.log"].CanDownload)
	}
	a.GetJSON("/log-viewer/api/files/" + files["secret.log"].Identifier + "/download/request").AssertForbidden()
	a.GetJSON("/log-viewer/api/files/" + files["app.log"].Identifier + "/download/request").AssertOK()

	// A link from before the refusal doesn't download either.
	signed := a.TemporarySignedRoute("log-viewer.files.download", time.Minute, "file", files["secret.log"].Identifier)
	a.Get(signed).AssertForbidden()

	folders := a.GetJSON("/log-viewer/api/folders").AssertOK().JSON[[]folderJSON]()
	if folders[0].CanDownload {
		t.Error("a folder with a file that can't be downloaded can be")
	}
	a.GetJSON("/log-viewer/api/folders/" + folders[0].Identifier + "/download/request").AssertForbidden()
	a.Get(a.TemporarySignedRoute("log-viewer.folders.download", time.Minute, "folder", folders[0].Identifier)).AssertForbidden()
}

func TestFilesCanBeDeleted(t *testing.T) {
	a := newApp(t, map[string]string{"a.log": "", "b.log": "", "c.log": "", "d.log": "", "keep.log": "", "sub/e.log": "", "sub/f.log": ""}, func(cfg *logviewer.Config) {
		cfg.CanDelete = func(_ *web.Request, file *logviewer.File) bool { return file.Name != "keep.log" }
	})
	files := a.files(t)
	if files["keep.log"].CanDelete || !files["a.log"].CanDelete {
		t.Error("can delete")
	}

	a.DeleteJSON("/log-viewer/api/files/" + files["a.log"].Identifier).AssertOK().AssertExactJSON(map[string]any{"success": true})
	a.DeleteJSON("/log-viewer/api/files/" + files["a.log"].Identifier).AssertNotFound()
	a.DeleteJSON("/log-viewer/api/files/" + files["keep.log"].Identifier).AssertForbidden()

	a.PostJSON("/log-viewer/api/delete-multiple-files", map[string]any{"files": []string{files["b.log"].Identifier, files["c.log"].Identifier, files["keep.log"].Identifier, "nope"}}).AssertOK()
	a.PostBody("/log-viewer/api/delete-multiple-files", "application/json", []byte("{")).AssertBadRequest()

	folders := a.GetJSON("/log-viewer/api/folders").AssertOK().JSON[[]folderJSON]()
	var root, sub folderJSON
	for _, f := range folders {
		if f.IsRoot {
			root = f
		} else {
			sub = f
		}
	}
	if root.CanDelete || !sub.CanDelete {
		t.Errorf("can delete root %t, sub %t", root.CanDelete, sub.CanDelete)
	}
	a.DeleteJSON("/log-viewer/api/folders/" + root.Identifier).AssertForbidden()
	a.DeleteJSON("/log-viewer/api/folders/" + sub.Identifier).AssertOK()
	a.DeleteJSON("/log-viewer/api/folders/nope").AssertNotFound()

	var left []string
	for name := range a.files(t) {
		left = append(left, name)
	}
	slices.Sort(left)
	if want := []string{"d.log", "keep.log"}; !slices.Equal(left, want) {
		t.Errorf("left %q", left)
	}
}

func TestAGrowingFileHasOnlyItsNewEntriesRead(t *testing.T) {
	a := newApp(t, map[string]string{"app.log": textLog, "laravel.log": laravelLog})
	id := a.id(t, "app.log")
	if got := a.logs(t, "file="+id); got.Pagination.Total != 5 {
		t.Fatalf("total %d", got.Pagination.Total)
	}

	a.append(t, "app.log", "time=2026-12-03T10:05:00Z level=INFO msg=\"one more\"\n")
	got := a.logs(t, "file="+id)
	if got.Pagination.Total != 6 || got.Logs[0].Message != "one more" || got.Logs[1].Message != "disk full" {
		t.Errorf("after growing: %d %q", got.Pagination.Total, messages(got.Logs))
	}

	// A laravel.log entry may go on over the new lines.
	php := a.id(t, "laravel.log")
	a.logs(t, "file="+php)
	a.append(t, "laravel.log", "more of the last entry\n[2026-12-01 09:00:00] production.INFO: Next\n")
	got = a.logs(t, "file="+php)
	if got.Pagination.Total != 5 || !strings.HasSuffix(*got.Logs[1].FullText, "more of the last entry") || got.Logs[0].Message != "Next" {
		t.Errorf("after growing: %d %q", got.Pagination.Total, messages(got.Logs))
	}

	// A bigger file that starts differently is read again from its start.
	a.write(t, "app.log", "time=2026-12-03T09:00:00Z level=INFO msg=\"a new start\"\n"+textLog)
	got = a.logs(t, "direction=asc&file="+id)
	if want := []string{"a new start", "user signed in", "slow query", "payment failed", "cache", "disk full"}; !slices.Equal(messages(got.Logs), want) {
		t.Errorf("after replacing: %q", messages(got.Logs))
	}
	a.write(t, "app.log", "time=2026-12-03T12:00:00Z level=INFO msg=rotated\n")
	got = a.logs(t, "file="+id)
	if got.Pagination.Total != 1 || got.Logs[0].Message != "rotated" {
		t.Errorf("after rotating: %d %q", got.Pagination.Total, messages(got.Logs))
	}
	// Same size, but changed.
	a.write(t, "app.log", "time=2026-12-03T12:00:00Z level=WARN msg=rotated\n")
	if got := a.logs(t, "file="+id); got.Logs[0].Level != "WARNING" {
		t.Errorf("after rewriting: %+v", got.Logs[0])
	}
	// An empty file has no entries, then gets some.
	a.write(t, "app.log", "")
	if got := a.logs(t, "file="+id); got.Pagination.Total != 0 {
		t.Errorf("empty: %d", got.Pagination.Total)
	}
	a.append(t, "app.log", "time=2026-12-03T13:00:00Z level=INFO msg=first\n")
	if got := a.logs(t, "file="+id); got.Pagination.Total != 1 || got.Logs[0].Level != "INFO" {
		t.Errorf("after the first entry: %+v", got.Logs)
	}
}

func TestCachesCanBeCleared(t *testing.T) {
	a := newApp(t, map[string]string{"app.log": textLog, "sub/b.log": textLog})
	id := a.id(t, "app.log")
	a.logs(t, "file="+id)
	ok := map[string]any{"success": true}
	a.PostJSON("/log-viewer/api/files/"+id+"/clear-cache", nil).AssertOK().AssertExactJSON(ok)
	a.PostJSON("/log-viewer/api/files/nope/clear-cache", nil).AssertNotFound()
	a.PostJSON("/log-viewer/api/clear-cache-all", nil).AssertOK().AssertExactJSON(ok)
	folders := a.GetJSON("/log-viewer/api/folders").AssertOK().JSON[[]folderJSON]()
	a.PostJSON("/log-viewer/api/folders/"+folders[0].Identifier+"/clear-cache", nil).AssertOK().AssertExactJSON(ok)
	a.PostJSON("/log-viewer/api/folders/nope/clear-cache", nil).AssertNotFound()

	// Timestamps go back to the files' last change once the cache is gone.
	a.logs(t, "file="+id)
	a.touch(t, "app.log", day(20))
	a.logs(t, "file="+id)
	a.PostJSON("/log-viewer/api/files/"+id+"/clear-cache", nil).AssertOK()
	if f := a.files(t)["app.log"]; f.EarliestTimestamp != day(20).Unix() {
		t.Errorf("earliest %d", f.EarliestTimestamp)
	}
	a.logs(t, "file="+id)
	a.PostJSON("/log-viewer/api/clear-cache-all", nil).AssertOK()
	if f := a.files(t)["app.log"]; f.EarliestTimestamp != day(20).Unix() {
		t.Errorf("earliest %d", f.EarliestTimestamp)
	}
}

func TestPagesAreLinkedAsLaravelsPaginatorDoes(t *testing.T) {
	var log strings.Builder
	for i := range 60 {
		fmt.Fprintf(&log, "time=2026-12-03T10:%02d:00Z level=INFO msg=\"entry %d\"\n", i, i)
	}
	a := newApp(t, map[string]string{"app.log": log.String()})
	id := a.id(t, "app.log")
	labels := func(links []linkJSON) string {
		var out []string
		for _, l := range links {
			label := l.Label
			if l.Active {
				label = "[" + label + "]"
			}
			out = append(out, label)
		}

		return strings.Join(out, " ")
	}

	for _, c := range []struct {
		query           string
		page            int
		links, short    string
		from, to, total int
	}{
		{"per_page=10", 1, "&laquo; Previous [1] 2 3 4 5 6 Next &raquo;", "&laquo; Previous [1] 2 3 4 5 6 Next &raquo;", 1, 10, 60},
		{"per_page=2&page=1", 1, "&laquo; Previous [1] 2 3 4 5 6 7 8 9 10 ... 29 30 Next &raquo;", "&laquo; Previous [1] 2 3 4 ... 29 30 Next &raquo;", 1, 2, 60},
		{"per_page=2&page=15", 15, "&laquo; Previous 1 2 ... 12 13 14 [15] 16 17 18 ... 29 30 Next &raquo;", "&laquo; Previous 1 2 ... [15] ... 29 30 Next &raquo;", 29, 30, 60},
		{"per_page=2&page=30", 30, "&laquo; Previous 1 2 ... 21 22 23 24 25 26 27 28 29 [30] Next &raquo;", "&laquo; Previous 1 2 ... 27 28 29 [30] Next &raquo;", 59, 60, 60},
		{"per_page=2&page=99", 30, "", "", 59, 60, 60},
		{"per_page=2&page=-3", 1, "", "", 1, 2, 60},
		{"per_page=2&page=x", 1, "", "", 1, 2, 60},
		{"per_page=0", 1, "", "", 1, 25, 60},
		{"per_page=9999", 1, "", "", 1, 60, 60},
	} {
		got := a.logs(t, c.query+"&direction=asc&file="+id)
		p := got.Pagination
		if p.CurrentPage != c.page || *p.From != c.from || *p.To != c.to || p.Total != c.total || len(got.Logs) != c.to-c.from+1 {
			t.Errorf("%s: page %d, %d-%d of %d, %d logs", c.query, p.CurrentPage, *p.From, *p.To, p.Total, len(got.Logs))
		}
		if got.Logs[0].Message != fmt.Sprintf("entry %d", c.from-1) {
			t.Errorf("%s: first %q", c.query, got.Logs[0].Message)
		}
		if c.links != "" && labels(p.Links) != c.links {
			t.Errorf("%s: links %s", c.query, labels(p.Links))
		}
		if c.short != "" && labels(p.LinksShort) != c.short {
			t.Errorf("%s: short links %s", c.query, labels(p.LinksShort))
		}
	}

	p := a.logs(t, "per_page=2&page=15&file="+id).Pagination
	base := "http://example.com/log-viewer/api/logs"
	if p.Path != base || p.FirstPageURL != base+"?page=1" || p.LastPageURL != base+"?page=30" || *p.PrevPageURL != base+"?page=14" || *p.NextPageURL != base+"?page=16" || p.LastPage != 30 || p.PerPage != 2 {
		t.Errorf("urls %+v", p)
	}
	if *p.Links[0].URL != base+"?page=14" || p.Links[3].URL != nil || *p.Links[4].URL != base+"?page=12" {
		t.Errorf("link urls %v %v %v", *p.Links[0].URL, p.Links[3].URL, *p.Links[4].URL)
	}
	first := a.logs(t, "per_page=2&page=1&file="+id).Pagination
	if first.PrevPageURL != nil || first.Links[0].URL != nil {
		t.Error("the first page links to a previous one")
	}
	last := a.logs(t, "per_page=2&page=30&file="+id).Pagination
	if last.NextPageURL != nil || last.Links[len(last.Links)-1].URL != nil {
		t.Error("the last page links to a next one")
	}

	empty := a.logs(t, "query=nothing-matches&file="+id).Pagination
	if empty.Total != 0 || empty.LastPage != 1 || empty.From != nil || empty.To != nil || labels(empty.Links) != "&laquo; Previous [1] Next &raquo;" {
		t.Errorf("empty %+v", empty)
	}
}

func TestBadSettingsStopTheApplication(t *testing.T) {
	for _, c := range []struct {
		name      string
		env       map[string]string
		configure func(cfg *logviewer.Config)
		want      string
	}{
		{"time zone", map[string]string{"LOG_VIEWER_TIMEZONE": "Mars/Base"}, nil, "LOG_VIEWER_TIMEZONE"},
		{"nil time zone", nil, func(cfg *logviewer.Config) { cfg.Timezone = nil }, "time zone is nil"},
		{"format", nil, func(cfg *logviewer.Config) { cfg.DatetimeFormat = "" }, "datetime format is empty"},
		{"path", map[string]string{"LOG_VIEWER_ROUTE_PATH": "/"}, nil, "path is empty"},
		{"page size", nil, func(cfg *logviewer.Config) { cfg.PerPage = 7 }, "page size 7"},
		{"page sizes", nil, func(cfg *logviewer.Config) { cfg.PerPageOptions = []int{0, 25} }, "page size 25"},
		{"entry size", nil, func(cfg *logviewer.Config) { cfg.MaxEntrySize = 0 }, "maximum entry size"},
		{"include", nil, func(cfg *logviewer.Config) { cfg.Include = []string{"[.log"} }, `"[.log" is malformed`},
		{"exclude", nil, func(cfg *logviewer.Config) { cfg.Exclude = []string{"a/[b"} }, `"a/[b" is malformed`},
	} {
		var configure []func(cfg *logviewer.Config)
		if c.configure != nil {
			configure = append(configure, c.configure)
		}
		_, err := laravel.New(laravel.Options{
			Config:   laraveltest.Config(),
			Env:      config.NewEnv(c.env),
			Packages: []laravel.Package{logviewer.New(configure...)},
		})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error with %q", c.name, err, c.want)
		}
	}
}

func TestTheConfigIsAvailable(t *testing.T) {
	pkg := logviewer.New(func(cfg *logviewer.Config) { cfg.Path = "/logs/" })
	laraveltest.New(t, laravel.Options{Packages: []laravel.Package{pkg}})
	got := pkg.Config()
	if got.Path != "logs" || got.PerPage != 25 || got.RootFolderPrefix != "root" || !got.Enabled || got.APIOnly || got.MaxEntrySize != 128*1024 || got.Timezone != time.Local {
		t.Errorf("config %+v", got)
	}
	if !filepath.IsAbs(got.Directory) || !strings.HasSuffix(got.Directory, filepath.Join("storage", "logs")) {
		t.Errorf("directory %q", got.Directory)
	}
}

func TestPagesAreNoBiggerThanTheBiggestOption(t *testing.T) {
	a := newApp(t, map[string]string{"app.log": textLog}, func(cfg *logviewer.Config) {
		cfg.PerPageOptions = []int{2, 3}
		cfg.PerPage = 2
	})
	if got := a.logs(t, "per_page=9999&file="+a.id(t, "app.log")); got.Pagination.PerPage != 3 || len(got.Logs) != 3 {
		t.Errorf("per page %d, %d logs", got.Pagination.PerPage, len(got.Logs))
	}
}
