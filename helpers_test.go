package logviewer_test

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
	"go.laravel.com/web"

	logviewer "github.com/orhan17/laravel-log-viewer-go"
)

// Log files in each format the package reads.
const (
	// textLog is what Laravel Go's daily channel writes in the text format.
	textLog = `time=2026-12-03T10:00:00.000Z level=INFO msg="user signed in" user=7
time=2026-12-03T10:01:00.000Z level=WARN msg="slow query" ms=1200 sql="select * from \"orders\""
time=2026-12-03T10:02:00.000Z level=ERROR msg="payment failed" err="card declined" location=app/pay.go:12
time=2026-12-03T10:03:00.000Z level=DEBUG msg=cache hit=true
time=2026-12-03T10:04:00.000Z level=ERROR+4 msg="disk full"
`
	// jsonLog is what it writes in the JSON format.
	jsonLog = `{"time":"2026-12-03T09:00:00Z","level":"info","message":"started","context":{"request_id":"abc"}}
{"time":"2026-12-03T09:05:00.5Z","level":"error","message":"crashed","type":"*errors.errorString","stack":"goroutine 1 [running]:\nmain.main()"}
`
	// laravelLog is a PHP application's laravel.log.
	laravelLog = `[2026-12-01 08:00:00] production.INFO: Order shipped {"order":42} []
[2026-12-01 08:10:00] production.ERROR: Division by zero {"exception":"[object] (DivisionByZeroError(code: 0): Division by zero at /app/Http.php:10)
[stacktrace]
#0 /app/index.php(5): App\\Http\\Kernel->handle(\"x\")
#1 {main}
"}
[2026-12-01 08:20:00] local.NOTICE: Plain notice
[2026-12-01 08:30:00] production.CRITICAL: Context and extra {"user":{"id":1}} {"ip":"10.0.0.1"}
`
)

// app is an application under test with its log directory.
type app struct {
	*laraveltest.Client
	dir    string
	logDir string
}

// newApp builds an application whose storage/logs holds files, which
// everyone may view, and that shows times in UTC.
func newApp(t testing.TB, files map[string]string, configure ...func(cfg *logviewer.Config)) app {
	t.Helper()

	return newAppWith(t, files, nil, append([]func(cfg *logviewer.Config){func(cfg *logviewer.Config) {
		cfg.Authorize = func(*web.Request) bool { return true }
		cfg.Timezone = time.UTC
	}}, configure...)...)
}

// newAppWith is newApp with environment variables and without the
// settings newApp adds.
func newAppWith(t testing.TB, files map[string]string, vars map[string]string, configure ...func(cfg *logviewer.Config)) app {
	t.Helper()

	dir := t.TempDir()
	logs := filepath.Join(dir, "storage", "logs")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		t.Fatal(err)
	}
	a := app{dir: dir, logDir: logs}
	for name, content := range files {
		a.write(t, name, content)
	}

	env := map[string]string{
		"APP_BASE_PATH": dir,
		"APP_URL":       "http://example.com",
		"APP_NAME":      "Shop",
	}
	maps.Copy(env, vars)
	a.Client = laraveltest.New(t, laravel.Options{
		Packages: []laravel.Package{logviewer.New(configure...)},
	}, laraveltest.Env(env))

	return a
}

// write writes a file in the log directory.
func (a app) write(t testing.TB, name, content string) {
	t.Helper()
	path := filepath.Join(a.logDir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// append appends to a file in the log directory.
func (a app) append(t testing.TB, name, content string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(a.logDir, name), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
}

// touch sets a file's modification time.
func (a app) touch(t testing.TB, name string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(filepath.Join(a.logDir, name), at, at); err != nil {
		t.Fatal(err)
	}
}

type fileJSON struct {
	Type struct {
		Value string `json:"value"`
		Name  string `json:"name"`
	} `json:"type"`
	Identifier          string  `json:"identifier"`
	SubFolder           string  `json:"sub_folder"`
	SubFolderIdentifier string  `json:"sub_folder_identifier"`
	Path                string  `json:"path"`
	Name                string  `json:"name"`
	Size                int64   `json:"size"`
	SizeInMB            float64 `json:"size_in_mb"`
	SizeFormatted       string  `json:"size_formatted"`
	DownloadURL         string  `json:"download_url"`
	EarliestTimestamp   int64   `json:"earliest_timestamp"`
	LatestTimestamp     int64   `json:"latest_timestamp"`
	CanDownload         bool    `json:"can_download"`
	CanDelete           bool    `json:"can_delete"`
}

type folderJSON struct {
	Identifier        string     `json:"identifier"`
	Path              string     `json:"path"`
	CleanPath         string     `json:"clean_path"`
	IsRoot            bool       `json:"is_root"`
	EarliestTimestamp int64      `json:"earliest_timestamp"`
	LatestTimestamp   int64      `json:"latest_timestamp"`
	DownloadURL       string     `json:"download_url"`
	Files             []fileJSON `json:"files"`
	CanDownload       bool       `json:"can_download"`
	CanDelete         bool       `json:"can_delete"`
}

type logJSON struct {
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
	FullText       *string        `json:"full_text"`
}

type linkJSON struct {
	URL    *string `json:"url"`
	Label  string  `json:"label"`
	Active bool    `json:"active"`
}

type logsJSON struct {
	File        *fileJSON `json:"file"`
	LevelCounts []struct {
		Level      string `json:"level"`
		LevelName  string `json:"level_name"`
		LevelClass string `json:"level_class"`
		Count      int    `json:"count"`
		Selected   bool   `json:"selected"`
	} `json:"levelCounts"`
	Logs    []logJSON `json:"logs"`
	Columns []struct {
		Label    string `json:"label"`
		DataPath string `json:"data_path"`
	} `json:"columns"`
	Pagination *struct {
		CurrentPage  int        `json:"current_page"`
		FirstPageURL string     `json:"first_page_url"`
		From         *int       `json:"from"`
		LastPage     int        `json:"last_page"`
		LastPageURL  string     `json:"last_page_url"`
		Links        []linkJSON `json:"links"`
		LinksShort   []linkJSON `json:"links_short"`
		NextPageURL  *string    `json:"next_page_url"`
		Path         string     `json:"path"`
		PerPage      int        `json:"per_page"`
		PrevPageURL  *string    `json:"prev_page_url"`
		To           *int       `json:"to"`
		Total        int        `json:"total"`
	} `json:"pagination"`
	ExpandAutomatically bool    `json:"expandAutomatically"`
	HasMoreResults      bool    `json:"hasMoreResults"`
	PercentScanned      float64 `json:"percentScanned"`
	Error               string  `json:"error"`
	Performance         struct {
		MemoryUsage string `json:"memoryUsage"`
		RequestTime string `json:"requestTime"`
		Version     string `json:"version"`
	} `json:"performance"`
}

// files returns the listed files by name.
func (a app) files(t testing.TB) map[string]fileJSON {
	t.Helper()
	files := map[string]fileJSON{}
	for _, f := range a.GetJSON("/log-viewer/api/files").AssertOK().JSON[[]fileJSON]() {
		files[f.Name] = f
	}

	return files
}

// id returns the identifier of the listed file with the name.
func (a app) id(t testing.TB, name string) string {
	t.Helper()
	f, ok := a.files(t)[name]
	if !ok {
		t.Fatalf("%s isn't listed", name)
	}

	return f.Identifier
}

// logs gets the logs API with the query.
func (a app) logs(t testing.TB, query string) logsJSON {
	t.Helper()

	return a.GetJSON("/log-viewer/api/logs?" + query).AssertOK().JSON[logsJSON]()
}

func messages(logs []logJSON) []string {
	var out []string
	for _, l := range logs {
		out = append(out, l.Message)
	}

	return out
}

// day returns noon UTC on a day of December 2026.
func day(n int) time.Time {
	return time.Date(2026, 12, n, 12, 0, 0, 0, time.UTC)
}
